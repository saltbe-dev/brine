package orch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/store"
)

// ErrNotGitHub marks a project whose origin is missing or not on GitHub:
// Brine cannot open a pull request for it, but can merge its branch in the
// project's own folder (MergeLocal).
var ErrNotGitHub = errors.New("the project's origin is not on GitHub")

// OnGitHub reports whether a project's origin is a GitHub repository, so a
// pull request can be opened for it.
func (p *Publisher) OnGitHub(ctx context.Context, projectID string) bool {
	proj, err := p.St.Project(ctx, projectID)
	if err != nil {
		return true // say nothing rather than a wrong thing
	}
	origin, err := hostGit(ctx, proj.HostPath, "remote", "get-url", "origin")
	if err != nil || origin == "" {
		return false
	}
	_, ok := GitHubURL(origin)
	return ok
}

// localGitArgs keep the project's hooks and fsmonitor out of every git
// MergeLocal runs.
var localGitArgs = []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "protocol.file.allow=always"}

func localGit(ctx context.Context, dir string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", append(append(append([]string{}, localGitArgs...), "-C", dir), args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		msg := ""
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			msg = lastLine(string(ee.Stderr))
		}
		if msg == "" {
			msg = "git " + args[0] + " failed"
		}
		return "", errors.New(msg)
	}
	return strings.TrimSpace(string(out)), nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// MergeLocal merges a session's branch into the branch checked out in the
// project's own folder, with a merge commit. It is what approving a task does
// for a project that is not on GitHub. The folder must be on a branch and
// clean; a merge that conflicts is undone. The session's clone is untrusted,
// so its commits are fetched, never run. It returns the branch merged into.
func (p *Publisher) MergeLocal(ctx context.Context, x store.Session, title string) (string, error) {
	if !validBranch(x.Branch) {
		return "", fmt.Errorf("bad branch name %q", x.Branch)
	}
	proj, err := p.St.Project(ctx, x.ProjectID)
	if err != nil {
		return "", err
	}
	cur, err := localGit(ctx, proj.HostPath, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return "", errors.New("the project's folder is not on a branch: check one out first")
	}
	if st, err := localGit(ctx, proj.HostPath, "status", "--porcelain", "--untracked-files=no"); err != nil {
		return "", err
	} else if st != "" {
		return "", fmt.Errorf("the project's folder (%s) has uncommitted changes: commit or stash them first", cur)
	}
	ref := "refs/brine-merge/" + x.ID
	if _, err := localGit(ctx, proj.HostPath, "fetch", "--no-tags", "--no-write-fetch-head", x.ClonePath, "+refs/heads/"+x.Branch+":"+ref); err != nil {
		return "", err
	}
	defer func() { _, _ = localGit(context.WithoutCancel(ctx), proj.HostPath, "update-ref", "-d", ref) }()
	msg := "Merge " + x.Branch
	if title = strings.TrimSpace(title); title != "" {
		title, _, _ = strings.Cut(title, "\n")
		if len(title) > 120 {
			title = title[:120]
		}
		msg += ": " + title
	}
	// A computer may have no git identity, and signing could ask for a password.
	args := []string{"-c", "commit.gpgsign=false"}
	if _, err := localGit(ctx, proj.HostPath, "config", "user.email"); err != nil {
		args = append(args, "-c", "user.name=Brine", "-c", "user.email=brine@localhost")
	}
	if _, err := localGit(ctx, proj.HostPath, append(args, "merge", "--no-ff", "--no-edit", "-m", msg, ref)...); err != nil {
		_, _ = localGit(context.WithoutCancel(ctx), proj.HostPath, "merge", "--abort")
		return "", fmt.Errorf("the merge into %s failed and was undone: %w", cur, err)
	}
	return cur, nil
}
