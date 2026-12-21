package orch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
)

// Reading a project's remote and bringing its folder up to date. The
// computer's own git goes first (it may have credentials, or the repository
// is public). When it cannot read a GitHub repository, the GitHub sign-in
// does it in a container of its own, as for clones: Brine never reads the
// token, and it never reaches the project's folder.

// ErrCannotUpdate: the project's folder is in a state Brine will not touch.
// The message says why.
var ErrCannotUpdate = errors.New("the project was not updated")

// ProjectUpdate is what UpdateProject did.
type ProjectUpdate struct {
	Branch string `json:"branch"`
	Old    string `json:"old"`
	New    string `json:"new"`
	// Commits is how many new commits came in (0: it was up to date).
	Commits int `json:"commits"`
	// Backup is the branch that keeps what the folder was at, when it had
	// commits of its own. Merged: they are in the new code too.
	Backup string `json:"backup,omitempty"`
	Merged bool   `json:"merged,omitempty"`
}

const gitAsGitHub = `remote() { git -c credential.helper= -c 'credential.https://github.com.helper=!gh auth git-credential' "$@"; }
`

// headsScript prints the remote's branches: $1 URL, $2 extra safe.directory
// (or "").
const headsScript = `set -eu
[ -n "$2" ] && git config --global --add safe.directory "$2"
` + gitAsGitHub + `remote ls-remote --symref "$1" HEAD 'refs/heads/*'
`

// bundleScript fetches branch $2 of $1 and leaves what the folder does not
// have (it is at commit $3) as /workspace/update.bundle; nothing new, no
// bundle. $4 is an extra safe.directory (or "").
const bundleScript = `set -eu
[ -n "$4" ] && git config --global --add safe.directory "$4"
` + gitAsGitHub + `git init -q --bare /tmp/update
cd /tmp/update
remote fetch -q --no-tags "$1" "refs/heads/$2:refs/heads/$2"
if ! git cat-file -e "$3^{commit}" 2>/dev/null; then
  git bundle create -q /workspace/update.bundle "refs/heads/$2"
elif ! git merge-base --is-ancestor "refs/heads/$2" "$3"; then
  git bundle create -q /workspace/update.bundle "refs/heads/$2" "^$3"
fi
`

// noAccessRe matches git's ways of saying that it may not read a repository.
var noAccessRe = regexp.MustCompile(`(?i)could not read (username|password)|authentication failed|repository not found|permission denied|and the repository exists|terminal prompts disabled`)

// source is where a GitHub remote is read from in the container. ok is false
// for remotes elsewhere.
func (g *GitHubRepos) source(remote string) (url, safe string, mounts []env.Mount, ok bool) {
	if g.testRemote != nil {
		m := g.testRemote
		return "file://" + m.Target, m.Target, []env.Mount{*m}, true
	}
	url, ok = GitHubURL(remote)
	return url, "", nil, ok
}

// signInFor decides what follows when the computer's git could not read
// remote: the sign-in folder of project's GitHub account to try with, else
// the error to show.
func (g *GitHubRepos) signInFor(ctx context.Context, project string, ok bool, hostErr error) (string, error) {
	if !ok {
		return "", hostErr
	}
	login, err := g.GitHub.dir(ctx, project, "")
	switch {
	case err == nil:
		return login, nil
	case noAccessRe.MatchString(hostErr.Error()):
		return "", fmt.Errorf("%w. This repository is private or does not exist", err)
	default:
		return "", hostErr
	}
}

func githubSays(out, errOut []byte) error {
	msg := lastLines(strings.TrimSpace(string(errOut)+string(out)), 3)
	if noAccessRe.MatchString(msg) {
		return errors.New("the GitHub account this project uses cannot read this repository (choose another in the project's settings, or connect it under Settings → Accounts → GitHub)")
	}
	return fmt.Errorf("GitHub: %s", msg)
}

// ListHeads answers `git ls-remote --symref` for project's remote with its
// GitHub account, after the computer's own git failed with hostErr.
func (g *GitHubRepos) ListHeads(ctx context.Context, project, remote string, hostErr error) (string, error) {
	url, safe, mounts, ok := g.source(remote)
	login, err := g.signInFor(ctx, project, ok, hostErr)
	if err != nil {
		return "", err
	}
	r, err := g.run(ctx, login, mounts, []string{"sh", "-c", headsScript, "sh", url, safe}, time.Minute)
	if err != nil {
		return "", err
	}
	if r.Code != 0 {
		return "", githubSays(nil, r.Stderr)
	}
	if r.Truncated {
		return "", errors.New("too many branches on the remote")
	}
	return string(r.Stdout), nil
}

// folderGit runs the computer's git in a project's folder (the user's own,
// never a session clone). It never asks for anything and runs no hooks.
func folderGit(ctx context.Context, timeout time.Duration, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "core.hooksPath=" + os.DevNull}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never", "GIT_ASKPASS=", "SSH_ASKPASS=", "LC_ALL=C")
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	// git's helpers may keep the pipes open after it was killed.
	cmd.WaitDelay = 5 * time.Second
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		msg := credentialsRe.ReplaceAllString(lastLines(strings.TrimSpace(errOut.String()), 4), "://")
		if ctx.Err() != nil {
			msg = "timed out"
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", args[0], msg)
	}
	return strings.TrimSpace(out.String()), nil
}

var credentialsRe = regexp.MustCompile(`://[^/@\s]+@`)

// UpdateProject brings the branch checked out in dir, project's folder, up to
// its remote. A folder with changes that are not committed stays as it is;
// one with commits of its own follows how (see diverged.go). Sessions
// already running keep their own copies; new ones start from the new code.
func (g *GitHubRepos) UpdateProject(ctx context.Context, project, dir, how string) (ProjectUpdate, error) {
	var u ProjectUpdate
	no := func(format string, a ...any) (ProjectUpdate, error) {
		return u, fmt.Errorf("%w: %s", ErrCannotUpdate, fmt.Sprintf(format, a...))
	}
	g.mu.Lock()
	if g.updating == nil {
		g.updating = map[string]bool{}
	}
	if g.updating[dir] {
		g.mu.Unlock()
		return no("another update of it is running")
	}
	g.updating[dir] = true
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.updating, dir)
		g.mu.Unlock()
	}()

	const short = 30 * time.Second
	remote, err := folderGit(ctx, short, dir, "remote", "get-url", "origin")
	if err != nil {
		return no(`its folder has no "origin" remote`)
	}
	if u.Branch, err = folderGit(ctx, short, dir, "symbolic-ref", "--short", "-q", "HEAD"); err != nil {
		return no("its folder is not on a branch")
	}
	if !validBranch(u.Branch) {
		return no("bad branch name %q", u.Branch)
	}
	if u.Old, err = folderGit(ctx, short, dir, "rev-parse", "--verify", "HEAD"); err != nil {
		return u, err
	}
	u.New = u.Old

	tracking := "refs/remotes/origin/" + u.Branch
	if err := g.fetchBranch(ctx, project, dir, remote, u.Branch, u.Old, tracking); err != nil {
		return u, err
	}
	head, err := folderGit(ctx, short, dir, "rev-parse", "--verify", tracking)
	if err != nil {
		return u, err
	}
	if _, err := folderGit(ctx, short, dir, "merge-base", "--is-ancestor", head, u.Old); err == nil {
		return u, nil // up to date, or ahead
	}
	if dirty, err := folderGit(ctx, time.Minute, dir, "status", "--porcelain", "--untracked-files=no"); err != nil {
		return u, err
	} else if dirty != "" {
		return no("its folder has changes that are not committed")
	}
	if _, err := folderGit(ctx, short, dir, "merge-base", "--is-ancestor", u.Old, head); err != nil {
		err := g.reconcile(ctx, dir, head, how, &u)
		return u, err
	}
	n, err := folderGit(ctx, short, dir, "rev-list", "--count", u.Old+".."+head)
	if err != nil {
		return u, err
	}
	// git itself refuses to overwrite untracked files.
	if _, err := folderGit(ctx, 5*time.Minute, dir, "merge", "--ff-only", "--quiet", head); err != nil {
		return no("%v", err)
	}
	u.New = head
	u.Commits, _ = strconv.Atoi(n)
	return u, nil
}

// fetchBranch makes tracking in dir the remote's branch, fetching what is
// missing. have is the commit dir is at.
func (g *GitHubRepos) fetchBranch(ctx context.Context, project, dir, remote, branch, have, tracking string) error {
	spec := "+refs/heads/" + branch + ":" + tracking
	_, hostErr := folderGit(ctx, 5*time.Minute, dir, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "origin", spec)
	if hostErr == nil {
		return nil
	}
	return g.fetchAsGitHub(ctx, project, dir, remote, branch, have, tracking, hostErr)
}

// FetchTracking makes refs/remotes/origin/branch in dir, project's folder,
// what the remote has, with the project's GitHub account, after the
// computer's own git failed with hostErr. Nothing else in the folder moves.
func (g *GitHubRepos) FetchTracking(ctx context.Context, project, dir, branch string, hostErr error) error {
	if !validBranch(branch) {
		return hostErr
	}
	remote, err := folderGit(ctx, 30*time.Second, dir, "remote", "get-url", "origin")
	if err != nil {
		return err
	}
	tracking := "refs/remotes/origin/" + branch
	have, err := folderGit(ctx, 30*time.Second, dir, "rev-parse", "--verify", tracking)
	if err != nil {
		return err
	}
	return g.fetchAsGitHub(ctx, project, dir, remote, branch, have, tracking, hostErr)
}

// fetchAsGitHub is fetchBranch with the GitHub sign-in, in a container.
func (g *GitHubRepos) fetchAsGitHub(ctx context.Context, project, dir, remote, branch, have, tracking string, hostErr error) error {
	_, _, _, ok := g.source(remote)
	login, err := g.signInFor(ctx, project, ok, hostErr)
	if err != nil {
		return err
	}
	return g.fetchWith(ctx, login, dir, remote, branch, have, tracking)
}

// fetchWith fetches branch into tracking in dir, in a container with the
// GitHub sign-in folder login, through a bundle.
func (g *GitHubRepos) fetchWith(ctx context.Context, login, dir, remote, branch, have, tracking string) error {
	spec := "+refs/heads/" + branch + ":" + tracking
	url, safe, mounts, ok := g.source(remote)
	if !ok {
		return fmt.Errorf("%s is not on GitHub", remote)
	}
	// Next to the clones: a folder the container runtime can mount.
	if err := os.MkdirAll(g.Dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(g.Dir), "fetch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	r, err := g.run(ctx, login, append(mounts, env.Mount{Source: tmp, Target: env.Workdir}),
		[]string{"sh", "-c", bundleScript, "sh", url, branch, have, safe}, 10*time.Minute)
	if err != nil {
		return err
	}
	if r.Code != 0 {
		return githubSays(r.Stdout, r.Stderr)
	}
	// A bundle is plain data: no configuration or hooks come with it.
	bundle := filepath.Join(tmp, "update.bundle")
	if _, err := os.Stat(bundle); errors.Is(err, os.ErrNotExist) {
		_, err = folderGit(ctx, 30*time.Second, dir, "update-ref", tracking, have)
		return err
	}
	_, err = folderGit(ctx, 5*time.Minute, dir, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", bundle, spec)
	return err
}

// FetchClone brings a clone made by Clone that is not a project up to date
// with GitHub, read with account: only its default branch's tracking ref
// moves (nobody works in it). It answers the folder and that ref.
func (g *GitHubRepos) FetchClone(ctx context.Context, account, full string) (dir, ref string, err error) {
	dir, err = g.Clone(ctx, account, full)
	if err != nil {
		return "", "", err
	}
	branch := ""
	if h, err := folderGit(ctx, 30*time.Second, dir, "symbolic-ref", "refs/remotes/origin/HEAD"); err == nil {
		branch = strings.TrimPrefix(h, "refs/remotes/origin/")
	}
	if !validBranch(branch) {
		if branch, err = folderGit(ctx, 30*time.Second, dir, "symbolic-ref", "--short", "HEAD"); err != nil || !validBranch(branch) {
			return "", "", fmt.Errorf("the clone of %s has no branch to read", full)
		}
	}
	ref = "refs/remotes/origin/" + branch
	have, err := folderGit(ctx, 30*time.Second, dir, "rev-parse", "--verify", ref)
	if err != nil {
		have, err = folderGit(ctx, 30*time.Second, dir, "rev-parse", "--verify", "refs/heads/"+branch)
		if err != nil {
			return "", "", err
		}
	}
	remote, err := folderGit(ctx, 30*time.Second, dir, "remote", "get-url", "origin")
	if err != nil {
		return "", "", err
	}
	login, err := g.GitHub.dir(ctx, "", account)
	if err != nil {
		return "", "", err
	}
	if err := g.fetchWith(ctx, login, dir, remote, branch, have, ref); err != nil {
		return "", "", err
	}
	return dir, ref, nil
}
