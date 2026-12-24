package orch

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/store"
)

// Publisher pushes a session's branch to the project's GitHub repository.
//
// The session's clone is untrusted (the CLI could have planted git hooks or
// config), so it is never pushed from directly: a short-lived container
// mounts it read-only, fetches the branch into an empty bare repository and
// pushes from there with the GitHub sign-in (gh as git's credential helper).
// Force pushes are never made.
type Publisher struct {
	Backend  env.Backend
	Image    string
	Instance string
	// GitHub finds the sign-in folder a project uses (Settings → Accounts).
	GitHub GitHubDir
	// Remote overrides the push URL (tests): returns the URL and an extra
	// mount for it.
	Remote func(ctx context.Context, x store.Session) (string, *env.Mount, error)
	// SafeDirs are extra git safe.directory entries (tests: a local remote).
	SafeDirs []string
	St       *store.Store
}

// signIn mounts the GitHub account of x's project (nothing for the tests'
// local remote).
func (p *Publisher) signIn(ctx context.Context, x store.Session) ([]env.Mount, error) {
	if p.Remote != nil {
		return nil, nil
	}
	dir, err := p.GitHub.dir(ctx, x.ProjectID, "")
	if err != nil {
		return nil, err
	}
	return []env.Mount{{Source: dir, Target: "/home/brine/.config/gh"}}, nil
}

// PublishPlan says where a push goes.
type PublishPlan struct {
	Repo      string `json:"repo"` // https://github.com/owner/repo.git
	To        string `json:"to"`
	Default   string `json:"default_branch"`
	ToDefault bool   `json:"to_default"`
	// Tag is created on the pushed commit, in the same push ("" for none).
	Tag   string `json:"tag,omitempty"`
	mount *env.Mount
}

var (
	branchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	ghSSH    = regexp.MustCompile(`^(?:ssh://)?git@github\.com[:/]([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/?$`)
	ghHTTPS  = regexp.MustCompile(`^https://(?:[^@/]+@)?github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/?$`)
)

// GitHubURL turns a GitHub remote (https or ssh) into a credential-free https
// URL; ok is false for other hosts.
func GitHubURL(remote string) (string, bool) {
	remote = strings.TrimSpace(remote)
	for _, re := range []*regexp.Regexp{ghHTTPS, ghSSH} {
		if m := re.FindStringSubmatch(remote); m != nil {
			return "https://github.com/" + m[1] + "/" + m[2] + ".git", true
		}
	}
	return "", false
}

func validBranch(b string) bool {
	return branchRe.MatchString(b) && !strings.Contains(b, "..") && !strings.HasSuffix(b, ".lock") &&
		!strings.HasSuffix(b, "/") && !strings.Contains(b, "//") && !strings.HasSuffix(b, ".")
}

func hostGit(ctx context.Context, dir string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "git", append([]string{"-C", dir}, args...)...).Output()
	return strings.TrimSpace(string(out)), err
}

// Plan works out where a session's branch would go.
func (p *Publisher) Plan(ctx context.Context, x store.Session, to string) (PublishPlan, error) {
	var plan PublishPlan
	if to == "" {
		to = x.Branch
	}
	if !validBranch(to) {
		return plan, fmt.Errorf("bad branch name %q", to)
	}
	plan.To = to
	proj, err := p.St.Project(ctx, x.ProjectID)
	if err != nil {
		return plan, err
	}
	if p.Remote != nil {
		plan.Repo, plan.mount, err = p.Remote(ctx, x)
		if err != nil {
			return plan, err
		}
	} else {
		origin, err := hostGit(ctx, proj.HostPath, "remote", "get-url", "origin")
		if err != nil || origin == "" {
			return plan, fmt.Errorf("project %s has no \"origin\" remote", proj.Name)
		}
		u, ok := GitHubURL(origin)
		if !ok {
			return plan, fmt.Errorf("project %s's origin is not on GitHub; only GitHub is supported: %w", proj.Name, ErrNotGitHub)
		}
		plan.Repo = u
	}
	if ref, err := hostGit(ctx, proj.HostPath, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil && strings.HasPrefix(ref, "origin/") {
		plan.Default = strings.TrimPrefix(ref, "origin/")
	}
	plan.ToDefault = to == plan.Default || (plan.Default == "" && (to == "main" || to == "master"))
	return plan, nil
}

// pushScript runs in the publish container. $1 branch, $2 target, $3 URL,
// $4 extra safe.directory (or ""), $5 the remote's default branch when the
// target is another one (or ""), $6 a tag to create with the push (or ""):
// both land or neither does.
//
// Before anything leaves, gitleaks scans every commit the repository does not
// have yet, on any branch; stopping what is already there would protect
// nothing and block the project for good. When the repository's branches
// cannot be read, the branch's whole history is scanned. Any
// finding stops the push. Only the rule, file, line and commit of a finding
// are printed (the report is redacted); never the secret. Without gitleaks
// (an image older than this check) nothing is pushed either.
const pushScript = `set -eu
[ -n "$4" ] && git config --global --add safe.directory "$4"
git init -q --bare /tmp/mirror
git -C /tmp/mirror fetch -q --no-tags file:///workspace "refs/heads/$1:refs/heads/$1"
command -v gitleaks >/dev/null || { echo "brine-scan: unavailable"; exit 4; }
remote() { git -C /tmp/mirror -c credential.helper= -c 'credential.https://github.com.helper=!gh auth git-credential' "$@"; }
# All or nothing: a half read remote must not hide a commit from the scan.
remote fetch -q --no-tags --atomic "$3" "+refs/heads/*:refs/brine/remote/*" 2>/dev/null || true
new="refs/heads/$1 --not --glob=refs/brine/remote/*"
# set -f: the pattern is git's, not the shell's. rev-list also proves that git
# takes these arguments; gitleaks reports a failing git log as a clean scan.
set -f
n=$(git -C /tmp/mirror rev-list --count $new)
set +e
gitleaks git --log-opts="$new" --no-banner --redact --log-level error --exit-code 3 \
  --report-format json --report-path /tmp/leaks.json /tmp/mirror >/dev/null 2>/tmp/scan.err
code=$?
set -e
if [ "$code" = 3 ]; then
  echo "brine-scan: leaks $(jq length /tmp/leaks.json) in $n new commits"
  jq -r '.[] | "brine-leak: \(.RuleID) \(.File):\(.StartLine) \(.Commit[0:8])"' /tmp/leaks.json | head -20
  exit 3
elif [ "$code" != 0 ]; then
  echo "brine-scan: failed"; tail -3 /tmp/scan.err; exit 4
fi
echo "brine-scan: ok $n new commits"
# A branch with nothing new would only leave an empty branch behind. When the
# default branch cannot be read, the push goes ahead and says why if it fails.
if [ -n "$5" ] && git -C /tmp/mirror rev-parse -q --verify "refs/brine/remote/$5" >/dev/null &&
  [ "$(git -C /tmp/mirror rev-list --count "refs/brine/remote/$5..refs/heads/$1")" = 0 ]; then
  echo "brine-push: empty"; exit 5
fi
if [ -n "$6" ]; then
  git -C /tmp/mirror tag "$6" "refs/heads/$1"
  remote push --porcelain --atomic "$3" "refs/heads/$1:refs/heads/$2" "refs/tags/$6" 2>&1
else
  remote push --porcelain "$3" "refs/heads/$1:refs/heads/$2" 2>&1
fi
`

// nothingNew explains a branch with no commits of its own.
func nothingNew(branch, def string) error {
	return fmt.Errorf("%s has no commits that %s does not already have: the CLI has not committed its work yet, or it is already in %s", branch, def, def)
}

// Push publishes. The result is git's porcelain summary.
func (p *Publisher) Push(ctx context.Context, x store.Session, plan PublishPlan) (string, error) {
	login, err := p.signIn(ctx, x)
	if err != nil {
		return "", err
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	name := "brine-l-" + hex.EncodeToString(b)
	mounts := append([]env.Mount{{Source: x.ClonePath, Target: env.Workdir, ReadOnly: true}}, login...)
	if plan.mount != nil {
		mounts = append(mounts, *plan.mount)
	}
	spec := env.Spec{
		Name: name, Image: p.Image, Hostname: "brine-publish",
		Labels:    map[string]string{env.LabelLogin: "publish", env.LabelInstance: p.Instance},
		Mounts:    mounts,
		Env:       map[string]string{"TERM": "dumb"},
		Limits:    env.Limits{CPUs: 1, MemoryMB: 1024, PIDs: 256},
		Cmd:       []string{"brine-launch", "init"},
		HomeTmpfs: true,
	}
	if err := p.Backend.Create(ctx, spec); err != nil {
		return "", fmt.Errorf("publish container: %w", err)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_ = p.Backend.Remove(cctx, name)
	}()
	safe := ""
	if len(p.SafeDirs) > 0 {
		safe = p.SafeDirs[0]
	}
	def := plan.Default
	if plan.ToDefault {
		def = ""
	}
	r, err := p.Backend.Exec(ctx, name, []string{"sh", "-c", pushScript, "sh", x.Branch, plan.To, plan.Repo, safe, def, plan.Tag}, env.ExecOpts{Timeout: 3 * time.Minute})
	if err != nil {
		return "", err
	}
	out := strings.TrimSpace(string(r.Stdout) + "\n" + string(r.Stderr))
	rest, scan := scanResult(out)
	if r.Code != 0 {
		if scan != nil {
			return "", scan
		}
		if strings.Contains(out, "brine-push: empty") {
			return "", nothingNew(x.Branch, def)
		}
		if plan.Tag != "" && strings.Contains(rest, "already exists") {
			return "", fmt.Errorf("the tag %s already exists on GitHub; nothing was pushed", plan.Tag)
		}
		return "", pushError(rest, plan.To)
	}
	return fmt.Sprintf("Pushed %s to %s on %s.\n%s\n%s", x.Branch, plan.To, plan.Repo, scanOK(out), lastLines(rest, 6)), nil
}

// ErrWorkflowScope is GitHub refusing a push that changes a file in
// .github/workflows: the GitHub sign-in was made without the workflow
// permission (before Brine asked for it).
var ErrWorkflowScope = errors.New("GitHub refused the push: it changes files in .github/workflows, and Brine's GitHub sign-in " +
	"does not have the workflow permission. Nothing was pushed. The user reconnects GitHub in Settings → Accounts (Brine asks " +
	"for that permission now), then publish again. Do not move, delete or rewrite the workflow files to get around it")

// ErrSecrets is the push refused because the secret scan found something.
var ErrSecrets = errors.New("secret scan found possible secrets; nothing was pushed")

// scanResult reads the secret scan's lines out of the push script's output:
// the output without them, and an error when the scan stopped the push.
func scanResult(out string) (string, error) {
	var keep, leaks []string
	var err error
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(l, "brine-scan: leaks"):
			err = fmt.Errorf("%w (%s)", ErrSecrets, strings.TrimPrefix(l, "brine-scan: "))
		case strings.HasPrefix(l, "brine-scan: unavailable"):
			err = errors.New("the secret scan is not in this session image; update Brine so the image has gitleaks. Nothing was pushed")
		case strings.HasPrefix(l, "brine-scan: failed"):
			err = errors.New("the secret scan failed, so nothing was pushed")
		case strings.HasPrefix(l, "brine-leak: "):
			leaks = append(leaks, strings.TrimPrefix(l, "brine-leak: "))
		case strings.HasPrefix(l, "brine-scan: "):
		default:
			keep = append(keep, l)
		}
	}
	if err != nil && len(leaks) > 0 {
		err = fmt.Errorf("%w:\n%s\nRemove them from the branch's history (rewrite the commits that added them) and rotate anything real", err, strings.Join(leaks, "\n"))
	}
	return strings.Join(keep, "\n"), err
}

// scanOK is the scan's summary line for a successful push.
func scanOK(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if n, ok := strings.CutPrefix(l, "brine-scan: ok "); ok {
			return "Secret scan (gitleaks): " + n + ", no leaks found."
		}
	}
	return ""
}

// pushError explains a failed push from git's output.
func pushError(out, to string) error {
	if strings.Contains(out, "without `workflow` scope") || strings.Contains(out, "without 'workflow' scope") {
		return ErrWorkflowScope
	}
	if strings.Contains(out, "non-fast-forward") || strings.Contains(out, "[rejected]") {
		return fmt.Errorf("the remote branch %s has commits the session does not have; Brine never force-pushes. Pull them into the session first, or push another branch", to)
	}
	// The repository has a branch named like a folder of this one ("brine"
	// blocks "brine/x"), and git cannot hold both.
	const tail, head = "' exists; cannot create", "'refs/heads/"
	if i := strings.Index(out, tail); i > 0 {
		if j := strings.LastIndex(out[:i], head); j >= 0 {
			return fmt.Errorf("the repository already has a branch named %q, so %s cannot sit next to it. Publish to another name, for example %s",
				out[j+len(head):i], to, strings.ReplaceAll(to, "/", "-"))
		}
	}
	return fmt.Errorf("push failed: %s", lastLines(out, 8))
}
