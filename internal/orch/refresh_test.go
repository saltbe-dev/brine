package orch

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/execx"
)

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.test"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// refreshWorld is a remote, a project's folder cloned from it and someone
// else's clone, all under root.
type refreshWorld struct{ remote, folder, other string }

func newRefreshWorld(t *testing.T, root string) refreshWorld {
	t.Helper()
	w := refreshWorld{filepath.Join(root, "remote.git"), filepath.Join(root, "folder"), filepath.Join(root, "other")}
	testGit(t, root, "init", "-q", "--bare", "-b", "main", w.remote)
	testGit(t, root, "init", "-q", "-b", "main", w.other)
	testGit(t, w.other, "remote", "add", "origin", w.remote)
	w.push(t, "a.txt", "one")
	testGit(t, root, "clone", "-q", w.remote, w.folder)
	return w
}

func (w refreshWorld) push(t *testing.T, file, text string) string {
	t.Helper()
	write(t, filepath.Join(w.other, file), text)
	testGit(t, w.other, "add", ".")
	testGit(t, w.other, "commit", "-qm", text)
	testGit(t, w.other, "push", "-q", "origin", "main")
	return testGit(t, w.other, "rev-parse", "HEAD")
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestUpdateProject(t *testing.T) {
	ctx := context.Background()
	w := newRefreshWorld(t, t.TempDir())
	g, be := newGitHubRepos(t, false)

	u, err := g.UpdateProject(ctx, "", w.folder, DivergedAsk)
	if err != nil || u.Commits != 0 || u.Old != u.New || u.Branch != "main" {
		t.Fatalf("up to date: %+v %v", u, err)
	}

	w.push(t, "a.txt", "two")
	head := w.push(t, "b.txt", "three")
	// A hook in the folder does not run.
	hook := filepath.Join(w.folder, ".git", "hooks", "post-merge")
	_ = os.MkdirAll(filepath.Dir(hook), 0o755)
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch HOOKED\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Files git does not know do not stop it.
	write(t, filepath.Join(w.folder, "notes.txt"), "mine")
	u, err = g.UpdateProject(ctx, "", w.folder, DivergedAsk)
	if err != nil || u.Commits != 2 || u.New != head || testGit(t, w.folder, "rev-parse", "HEAD") != head {
		t.Fatalf("update: %+v %v", u, err)
	}
	if read(t, filepath.Join(w.folder, "a.txt")) != "two" || read(t, filepath.Join(w.folder, "notes.txt")) != "mine" {
		t.Fatal("wrong files after the update")
	}
	if _, err := os.Stat(filepath.Join(w.folder, "HOOKED")); err == nil {
		t.Fatal("a hook ran")
	}
	if len(be.execs) != 0 {
		t.Fatalf("a container ran although git could read the remote: %v", be.execs)
	}

	// Changes that are not committed: nothing moves.
	w.push(t, "a.txt", "four")
	write(t, filepath.Join(w.folder, "a.txt"), "my edit")
	if _, err := g.UpdateProject(ctx, "", w.folder, DivergedAsk); !errors.Is(err, ErrCannotUpdate) || !strings.Contains(err.Error(), "not committed") {
		t.Fatalf("dirty folder: %v", err)
	}
	if read(t, filepath.Join(w.folder, "a.txt")) != "my edit" || testGit(t, w.folder, "rev-parse", "HEAD") != head {
		t.Fatal("a dirty folder was changed")
	}

	// Commits of its own, and others on the remote: nothing moves either.
	testGit(t, w.folder, "commit", "-qam", "mine")
	mine := testGit(t, w.folder, "rev-parse", "HEAD")
	if _, err := g.UpdateProject(ctx, "", w.folder, DivergedAsk); !errors.Is(err, ErrCannotUpdate) || !strings.Contains(err.Error(), "only in its folder") {
		t.Fatalf("diverged folder: %v", err)
	}
	if testGit(t, w.folder, "rev-parse", "HEAD") != mine {
		t.Fatal("a diverged folder was changed")
	}

	// An untracked file in the way is not overwritten.
	testGit(t, w.folder, "reset", "-q", "--hard", "origin/main")
	w.push(t, "notes.txt", "theirs")
	if _, err := g.UpdateProject(ctx, "", w.folder, DivergedAsk); !errors.Is(err, ErrCannotUpdate) {
		t.Fatalf("untracked file in the way: %v", err)
	}
	if read(t, filepath.Join(w.folder, "notes.txt")) != "mine" {
		t.Fatal("an untracked file was overwritten")
	}

	testGit(t, w.folder, "checkout", "-q", "--detach")
	if _, err := g.UpdateProject(ctx, "", w.folder, DivergedAsk); !errors.Is(err, ErrCannotUpdate) {
		t.Fatalf("detached: %v", err)
	}
	testGit(t, w.folder, "checkout", "-q", "main")
	testGit(t, w.folder, "remote", "remove", "origin")
	if _, err := g.UpdateProject(ctx, "", w.folder, DivergedAsk); !errors.Is(err, ErrCannotUpdate) {
		t.Fatalf("no origin: %v", err)
	}
}

// shFake runs the container's scripts on this computer, with the mounts'
// paths put in place of the container's.
type shFake struct {
	*fake
	spec env.Spec
	runs int
}

func (f *shFake) Create(ctx context.Context, s env.Spec) error {
	f.spec = s
	return f.fake.Create(ctx, s)
}

func (f *shFake) Exec(ctx context.Context, _ string, argv []string, _ env.ExecOpts) (execx.Result, error) {
	f.runs++
	dir, err := os.MkdirTemp("", "shfake-")
	if err != nil {
		return execx.Result{}, err
	}
	defer os.RemoveAll(dir)
	args := append([]string{}, argv[1:]...)
	for i := range args {
		args[i] = strings.ReplaceAll(args[i], "/tmp/update", filepath.Join(dir, "update"))
		for _, m := range f.spec.Mounts {
			args[i] = strings.ReplaceAll(args[i], m.Target, m.Source)
		}
	}
	cmd := exec.CommandContext(ctx, argv[0], args...)
	cmd.Env = append(os.Environ(), "HOME="+dir, "GIT_CONFIG_GLOBAL="+filepath.Join(dir, "gitconfig"))
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	runErr := cmd.Run()
	r := execx.Result{Stdout: []byte(out.String()), Stderr: []byte(errOut.String())}
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		r.Code = ee.ExitCode()
		runErr = nil
	}
	return r, runErr
}

// The computer's git cannot read the remote: the GitHub sign-in does.
func TestUpdatePrivateProject(t *testing.T) {
	ctx := context.Background()
	w := newRefreshWorld(t, t.TempDir())
	signedIn := false
	be := &shFake{fake: &fake{state: map[string]env.Container{}, specs: map[string]env.Spec{}}}
	g := &GitHubRepos{Backend: be, Image: "brine-base:dev", Instance: "i-test", GitHub: signIns(func() bool { return signedIn }),
		Dir:        filepath.Join(t.TempDir(), "repos"),
		testRemote: &env.Mount{Source: w.remote, Target: "/remote"}}
	// Nothing listens there: git on this computer fails.
	testGit(t, w.folder, "remote", "set-url", "origin", filepath.Join(filepath.Dir(w.remote), "gone.git"))
	head := w.push(t, "a.txt", "two")

	if _, err := g.UpdateProject(ctx, "", w.folder, DivergedAsk); err == nil || be.runs != 0 {
		t.Fatalf("signed out: %v, %d runs", err, be.runs)
	}
	private := errors.New("git ls-remote: fatal: could not read Username for 'https://github.com': terminal prompts disabled")
	if _, err := g.ListHeads(ctx, "", "https://github.com/octo/private.git", private); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("signed out, private: %v", err)
	}

	signedIn = true
	u, err := g.UpdateProject(ctx, "", w.folder, DivergedAsk)
	if err != nil || u.New != head || u.Commits != 1 || read(t, filepath.Join(w.folder, "a.txt")) != "two" {
		t.Fatalf("update: %+v %v", u, err)
	}
	if testGit(t, w.folder, "rev-parse", "origin/main") != head {
		t.Fatal("origin/main did not move")
	}
	for _, m := range be.spec.Mounts {
		if strings.HasPrefix(w.folder, m.Source) && m.Source != "" {
			t.Fatalf("the project's folder is in the container: %+v", m)
		}
	}
	// Again: nothing new, so no bundle.
	if u, err = g.UpdateProject(ctx, "", w.folder, DivergedAsk); err != nil || u.Commits != 0 {
		t.Fatalf("up to date: %+v %v", u, err)
	}
	out, err := g.ListHeads(ctx, "p-work", "https://github.com/octo/private.git", private)
	if !slices.ContainsFunc(be.spec.Mounts, func(m env.Mount) bool { return m.Source == "/gh/p-work" }) {
		t.Fatalf("not the project's account: %+v", be.spec.Mounts)
	}
	if err != nil || !strings.Contains(out, "ref: refs/heads/main\tHEAD") || !strings.Contains(out, head+"\trefs/heads/main") {
		t.Fatalf("heads: %q %v", out, err)
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(g.Dir), "fetch-*"))
	if len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}

	// Elsewhere than GitHub the sign-in is of no use.
	g.testRemote = nil
	runs := be.runs
	if _, err := g.ListHeads(ctx, "", "https://git.example.test/a/b.git", private); err != private || be.runs != runs {
		t.Fatalf("not GitHub: %v", err)
	}
}

func TestGithubSays(t *testing.T) {
	if err := githubSays(nil, []byte("remote: Repository not found.\nfatal: repository 'x' not found")); !strings.Contains(err.Error(), "cannot read this repository") {
		t.Fatal(err)
	}
	if err := githubSays(nil, []byte("fatal: unable to access: Could not resolve host")); !strings.Contains(err.Error(), "resolve host") {
		t.Fatal(err)
	}
}

// TestUpdateProjectIntegration does it in a real container (see
// TestPublishIntegration for the variables).
func TestUpdateProjectIntegration(t *testing.T) {
	root := os.Getenv("BRINE_IT_DIR")
	if root == "" {
		t.Skip("set BRINE_IT_DIR to run against a real container runtime")
	}
	image := os.Getenv("BRINE_IT_IMAGE")
	if image == "" {
		image = "brine-base:dev"
	}
	ctx := context.Background()
	be, _, err := env.Choose(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "refresh-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	w := newRefreshWorld(t, dir)
	gh := filepath.Join(dir, "gh")
	if err := os.Mkdir(gh, 0o700); err != nil {
		t.Fatal(err)
	}
	g := &GitHubRepos{Backend: be, Image: image, Instance: "i-test", Dir: filepath.Join(dir, "data", "repos"),
		GitHub:     func(context.Context, string, string) (string, error) { return gh, nil },
		testRemote: &env.Mount{Source: w.remote, Target: "/remote"}}
	testGit(t, w.folder, "remote", "set-url", "origin", filepath.Join(dir, "gone.git"))
	head := w.push(t, "a.txt", "two")
	u, err := g.UpdateProject(ctx, "", w.folder, DivergedAsk)
	if err != nil || u.New != head || u.Commits != 1 {
		t.Fatalf("update: %+v %v", u, err)
	}
	if u, err = g.UpdateProject(ctx, "", w.folder, DivergedAsk); err != nil || u.Commits != 0 {
		t.Fatalf("up to date: %+v %v", u, err)
	}
	if out, err := g.ListHeads(ctx, "", "", errors.New("no")); err != nil || !strings.Contains(out, head) {
		t.Fatalf("heads: %q %v", out, err)
	}
}

// A new session's look at a remote that the computer's git cannot read: only
// the tracking branch moves, with the project's account.
func TestFetchTracking(t *testing.T) {
	ctx := context.Background()
	w := newRefreshWorld(t, t.TempDir())
	signedIn := false
	be := &shFake{fake: &fake{state: map[string]env.Container{}, specs: map[string]env.Spec{}}}
	g := &GitHubRepos{Backend: be, Image: "brine-base:dev", Instance: "i-test", GitHub: signIns(func() bool { return signedIn }),
		Dir:        filepath.Join(t.TempDir(), "repos"),
		testRemote: &env.Mount{Source: w.remote, Target: "/remote"}}
	old := testGit(t, w.folder, "rev-parse", "HEAD")
	head := w.push(t, "a.txt", "two")
	hostErr := errors.New("git fetch: fatal: could not read Username")

	if err := g.FetchTracking(ctx, "p-work", w.folder, "main", hostErr); !errors.Is(err, ErrNotSignedIn) || be.runs != 0 {
		t.Fatalf("signed out: %v, %d runs", err, be.runs)
	}
	signedIn = true
	for range 2 { // the second time there is nothing new
		if err := g.FetchTracking(ctx, "p-work", w.folder, "main", hostErr); err != nil {
			t.Fatal(err)
		}
		if testGit(t, w.folder, "rev-parse", "origin/main") != head {
			t.Fatal("origin/main is not what the remote has")
		}
	}
	if !slices.ContainsFunc(be.spec.Mounts, func(m env.Mount) bool { return m.Source == "/gh/p-work" }) {
		t.Fatalf("not the project's account: %+v", be.spec.Mounts)
	}
	if testGit(t, w.folder, "rev-parse", "HEAD") != old || read(t, filepath.Join(w.folder, "a.txt")) != "one" {
		t.Fatal("the folder moved")
	}
	if err := g.FetchTracking(ctx, "", w.folder, "--x", hostErr); err != hostErr {
		t.Fatalf("bad branch: %v", err)
	}
}

// A clone that is not a project (a reference for Vicent): its default
// branch's tracking ref follows GitHub, with the account it was cloned with.
func TestFetchClone(t *testing.T) {
	ctx := context.Background()
	w := newRefreshWorld(t, t.TempDir())
	be := &shFake{fake: &fake{state: map[string]env.Container{}, specs: map[string]env.Spec{}}}
	g := &GitHubRepos{Backend: be, Image: "brine-base:dev", Instance: "i-test", GitHub: signIns(func() bool { return true }),
		Dir:        filepath.Join(t.TempDir(), "repos"),
		testRemote: &env.Mount{Source: w.remote, Target: "/remote"}}
	dest := g.Path("octo/site")
	_ = os.MkdirAll(filepath.Dir(dest), 0o700)
	testGit(t, filepath.Dir(dest), "clone", "-q", w.remote, dest)
	testGit(t, dest, "remote", "set-url", "origin", "https://github.com/octo/site.git")
	old := testGit(t, dest, "rev-parse", "HEAD")
	head := w.push(t, "a.txt", "two")

	dir, ref, err := g.FetchClone(ctx, "acct1", "octo/site")
	if err != nil || dir != dest || ref != "refs/remotes/origin/main" {
		t.Fatalf("%q %q %v", dir, ref, err)
	}
	if testGit(t, dest, "rev-parse", ref) != head || testGit(t, dest, "rev-parse", "HEAD") != old {
		t.Fatal("not fetched, or the folder moved")
	}
	if !slices.ContainsFunc(be.spec.Mounts, func(m env.Mount) bool { return m.Source == "/gh/acct1" }) {
		t.Fatalf("not the account's sign-in: %+v", be.spec.Mounts)
	}
}
