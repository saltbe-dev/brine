package session_test

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/session/bridgetest"
)

type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *repo {
	r := &repo{t: t, dir: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	return r
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	c := exec.Command("git", append([]string{"-C", r.dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := c.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *repo) write(name, body string) {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) read(name string) string {
	b, err := os.ReadFile(filepath.Join(r.dir, name))
	if err != nil {
		return "<none>"
	}
	return string(b)
}

func (r *repo) file(name string) []byte {
	b, _ := os.ReadFile(filepath.Join(r.dir, name))
	return b
}

// vicentCopy is Vicent's side: the bundle cloned, edited, committed.
type vicentCopy struct {
	*repo
	base string
}

func receive(t *testing.T, s session.Snapshot) *vicentCopy {
	v := &vicentCopy{repo: newRepo(t), base: s.Base}
	b := filepath.Join(t.TempDir(), "in.bundle")
	if err := os.WriteFile(b, s.Bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	v.git("fetch", "-q", b, "+refs/*:refs/remotes/brine/*")
	v.git("checkout", "-q", "-B", "work", s.Base)
	return v
}

func (v *vicentCopy) commit(files map[string]string, gone ...string) string {
	for k, body := range files {
		v.write(k, body)
	}
	for _, k := range gone {
		v.git("rm", "-q", "--", k)
	}
	v.git("add", "-A")
	v.git("commit", "-q", "-m", "design")
	return v.git("rev-parse", "HEAD")
}

func (v *vicentCopy) bundle() []byte {
	f := filepath.Join(v.t.TempDir(), "out.bundle")
	v.git("bundle", "create", "-q", f, "work", "^"+v.base)
	b, err := os.ReadFile(f)
	if err != nil {
		v.t.Fatal(err)
	}
	return b
}

func (v *vicentCopy) files() []string {
	return strings.Split(strings.TrimRight(v.git("ls-files", "-z"), "\x00"), "\x00")
}

const link = "0123456789abcdef01234567"

// The session's work goes as it is (committed, changed, new), without
// ignored or .env files, and nothing of the session's git state moves.
func TestBridgeSnapshot(t *testing.T) {
	ctx := context.Background()
	r := newRepo(t)
	r.write(".gitignore", "node_modules/\n.env.local\ndist/\n")
	r.write("app/page.tsx", "export default 1\n")
	r.write(".env", "TRACKED_SECRET=1\n")
	r.write(".env.example", "KEY=\n")
	r.write("README.md", "hi\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "one")
	r.write("app/page.tsx", "export default 2\n") // changed
	r.write("app/new.tsx", "new\n")               // new
	r.write("staged.txt", "staged\n")             // staged
	r.git("add", "staged.txt")
	r.write("node_modules/x/index.js", "dep\n")  // ignored
	r.write(".env.local", "SECRET=1\n")          // ignored
	r.write("app/.env.production", "SECRET=2\n") // not ignored
	r.write("dist/out.js", "built\n")            // ignored
	r.write("we ird\n\"name\".txt", "odd\n")     // hostile name
	if err := os.Symlink("/etc/passwd", filepath.Join(r.dir, "link")); err != nil {
		t.Fatal(err)
	}
	r.write("README.md", "hi there\n")
	r.git("stash", "push", "-q", "--", "README.md")
	stash := r.git("rev-parse", "refs/stash")
	head, branch := r.git("rev-parse", "HEAD"), r.git("symbolic-ref", "HEAD")
	index := r.file(".git/index")
	status := r.git("status", "--porcelain=v1", "-z")
	index = r.file(".git/index") // status may refresh it

	s, err := bridgetest.Local(t, r.dir, nil).Snapshot(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	if string(r.file(".git/index")) != string(index) {
		t.Error("the session's index changed")
	}
	if r.git("rev-parse", "HEAD") != head || r.git("symbolic-ref", "HEAD") != branch || r.git("rev-parse", "refs/stash") != stash {
		t.Error("the session's branch or stash moved")
	}
	if r.git("status", "--porcelain=v1", "-z") != status {
		t.Error("the session's files changed")
	}
	v := receive(t, s)
	got := v.files()
	for _, want := range []string{".env.example", ".gitignore", "README.md", "app/new.tsx", "app/page.tsx", "link", "staged.txt", "we ird\n\"name\".txt"} {
		if !slices.Contains(got, want) {
			t.Errorf("%q did not go: %q", want, got)
		}
	}
	for _, never := range []string{".env", ".env.local", "app/.env.production", "node_modules/x/index.js", "dist/out.js"} {
		if slices.Contains(got, never) {
			t.Errorf("%s went to Vicent", never)
		}
	}
	if v.read("app/page.tsx") != "export default 2\n" {
		t.Error("the uncommitted change did not go")
	}
	if v.git("cat-file", "-p", "HEAD:link") != "/etc/passwd" {
		t.Error("a link must go as a link, never what it points to")
	}
	if p := v.git("log", "--format=%P", "-1", s.Base); p != "" {
		t.Errorf("the snapshot carries the history: parents %q", p)
	}
	if !slices.Equal(s.Missing, []string{".env", ".env.local", "app/.env.production"}) {
		t.Errorf("missing %q", s.Missing)
	}
	if strings.Contains(string(s.Bundle), "SECRET") {
		t.Error("a secret is in the bundle")
	}
}

// The repository's own config and hooks never run, here or in the container.
func TestBridgeHostileRepo(t *testing.T) {
	ctx := context.Background()
	r := newRepo(t)
	r.write("a.txt", "a\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "one")
	marker := filepath.Join(t.TempDir(), "ran")
	hook := "#!/bin/sh\necho \"$0\" >> " + marker + "\n"
	hooks := filepath.Join(r.dir, ".git", "hooks")
	for _, h := range []string{"pre-commit", "post-commit", "commit-msg", "post-checkout", "reference-transaction", "post-index-change", "pre-auto-gc", "fsmonitor"} {
		if err := os.WriteFile(filepath.Join(hooks, h), []byte(hook), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.git("config", "core.fsmonitor", filepath.Join(hooks, "fsmonitor"))
	r.git("config", "core.hooksPath", hooks)
	r.git("config", "diff.external", filepath.Join(hooks, "fsmonitor"))
	if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	ws := bridgetest.Local(t, r.dir, nil)
	s, err := ws.Snapshot(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	v := receive(t, s)
	head := v.commit(map[string]string{"a.txt": "b\n"})
	if err := ws.Fetch(ctx, link, s.Base, head, v.bundle()); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Review(ctx, s.Base, head); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Apply(ctx, s.Base, head, "Design from Vicent"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(marker); err == nil {
		t.Fatalf("the repository's hooks ran: %s", b)
	}
}

// Vicent's changes come back by a three-way merge, while the session moved
// on; a conflict changes nothing; undo puts things back.
func TestBridgeReturn(t *testing.T) {
	ctx := context.Background()
	r := newRepo(t)
	r.write("page.css", "a\nb\nc\nd\ne\nf\ng\n")
	r.write("login.tsx", "login\n")
	r.write("gone.txt", "bye\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "one")
	r.write("draft.txt", "uncommitted\n")
	ws := bridgetest.Local(t, r.dir, nil)
	s, err := ws.Snapshot(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	v := receive(t, s)
	head := v.commit(map[string]string{"page.css": "A\nb\nc\nd\ne\nf\ng\n", "new.tsx": "new\n", "vicent.json": "{}\n", "sub/.env": "X=1\n"}, "gone.txt")

	// Meanwhile the session commits another part of the same file, and
	// stages something unrelated.
	r.write("page.css", "a\nb\nc\nd\ne\nf\nG\n")
	r.git("commit", "-q", "-am", "session")
	r.write("other.txt", "staged\n")
	r.git("add", "other.txt")
	if err := ws.Fetch(ctx, link, s.Base, head, v.bundle()); err != nil {
		t.Fatal(err)
	}
	if err := ws.Fetch(ctx, link, s.Base, strings.Repeat("e", 40), v.bundle()); err == nil {
		t.Error("took a head the bundle does not have")
	}
	rv, err := ws.Review(ctx, s.Base, head)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range rv.Diff.Files {
		paths = append(paths, f.Path+":"+f.Status)
	}
	slices.Sort(paths)
	if !slices.Equal(paths, []string{"gone.txt:deleted", "new.tsx:added", "page.css:modified"}) || len(rv.Conflicts) != 0 {
		t.Fatalf("review: %q conflicts %q", paths, rv.Conflicts)
	}
	before := r.git("rev-parse", "HEAD")
	a, err := ws.Apply(ctx, s.Base, head, "Design from Vicent")
	if err != nil {
		t.Fatal(err)
	}
	if r.read("page.css") != "A\nb\nc\nd\ne\nf\nG\n" || r.read("new.tsx") != "new\n" || r.read("gone.txt") != "<none>" {
		t.Fatalf("not merged: %q %q %q", r.read("page.css"), r.read("new.tsx"), r.read("gone.txt"))
	}
	if r.read("vicent.json") != "<none>" || r.read("sub/.env") != "<none>" {
		t.Error("Vicent's own file or a .env came back")
	}
	if r.git("rev-parse", "HEAD^") != before || r.git("rev-parse", "HEAD") != a.Commit {
		t.Error("not one commit on the branch")
	}
	if got := r.git("show", "--name-only", "--format=", "HEAD"); got != "gone.txt\nnew.tsx\npage.css" {
		t.Errorf("the commit holds %q", got)
	}
	if st := r.git("status", "--porcelain"); st != "A  other.txt\n?? draft.txt" {
		t.Errorf("the rest of the work moved: %q", st)
	}

	// Undo, after the session changed something else.
	r.write("login.tsx", "login 2\n")
	if _, err := ws.Apply(ctx, a.Tree, s.Base, "Undo design from Vicent"); err != nil {
		t.Fatal(err)
	}
	if r.read("page.css") != "a\nb\nc\nd\ne\nf\nG\n" || r.read("new.tsx") != "<none>" || r.read("gone.txt") != "bye\n" || r.read("login.tsx") != "login 2\n" {
		t.Fatalf("undo: %q %q %q %q", r.read("page.css"), r.read("new.tsx"), r.read("gone.txt"), r.read("login.tsx"))
	}
	if st := r.git("status", "--porcelain"); st != "M login.tsx\nA  other.txt\n?? draft.txt" {
		t.Errorf("after undo: %q", st)
	}

	// A conflict: the session changed the same line; nothing moves.
	r.write("page.css", "Z\nb\nc\nd\ne\nf\nG\n")
	headNow, st := r.git("rev-parse", "HEAD"), r.git("status", "--porcelain")
	_, err = ws.Apply(ctx, s.Base, head, "Design from Vicent")
	var ce *session.ConflictError
	if !errors.As(err, &ce) || !slices.Equal(ce.Files, []string{"page.css"}) {
		t.Fatalf("conflict: %v", err)
	}
	if rv, _ := ws.Review(ctx, s.Base, head); !slices.Equal(rv.Conflicts, []string{"page.css"}) {
		t.Errorf("review conflicts %q", rv.Conflicts)
	}
	if r.git("rev-parse", "HEAD") != headNow || r.git("status", "--porcelain") != st || r.read("page.css") != "Z\nb\nc\nd\ne\nf\nG\n" {
		t.Error("a conflict changed the session")
	}
}

func TestBridgeTooLarge(t *testing.T) {
	if testing.Short() {
		t.Skip("writes over 100 MB")
	}
	r := newRepo(t)
	big := make([]byte, session.MaxBundle+1<<20)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, "video.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := bridgetest.Local(t, r.dir, nil).Snapshot(context.Background(), link)
	if !errors.Is(err, session.ErrTooLarge) {
		t.Fatalf("got %v", err)
	}
}

// The commit holds Vicent's changes only: the session's uncommitted edits,
// even in the same file, stay uncommitted. When they cannot be told apart,
// nothing is committed and the review says so.
func TestBridgeCommitHoldsOnlyVicent(t *testing.T) {
	ctx := context.Background()
	r := newRepo(t)
	r.write("page.css", "a\nb\nc\nd\ne\nf\ng\nh\ni\n")
	r.write("other.css", "x\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "one")
	ws := bridgetest.Local(t, r.dir, nil)
	s, err := ws.Snapshot(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	v := receive(t, s)
	head := v.commit(map[string]string{"page.css": "A\nb\nc\nd\ne\nf\ng\nh\ni\n"})
	// The session's own edit, uncommitted, at the other end of the file.
	r.write("page.css", "a\nb\nc\nd\ne\nf\ng\nh\nI\n")
	if err := ws.Fetch(ctx, link, s.Base, head, v.bundle()); err != nil {
		t.Fatal(err)
	}
	if rv, err := ws.Review(ctx, s.Base, head); err != nil || rv.Uncommitted {
		t.Fatalf("review: %+v %v", rv, err)
	}
	a, err := ws.Apply(ctx, s.Base, head, "Design from Vicent")
	if err != nil || a.Commit == "" {
		t.Fatalf("apply: %+v %v", a, err)
	}
	if got := r.git("show", "HEAD:page.css"); got != "A\nb\nc\nd\ne\nf\ng\nh\ni" {
		t.Errorf("the commit holds %q", got)
	}
	if r.read("page.css") != "A\nb\nc\nd\ne\nf\ng\nh\nI\n" {
		t.Errorf("work tree %q", r.read("page.css"))
	}
	if st := r.git("status", "--porcelain"); st != "M page.css" {
		t.Errorf("the session's edit is not left uncommitted: %q", st)
	}

	// Vicent changed a line the session had edited, uncommitted, before the
	// copy: no commit, everything in the work tree.
	r2 := newRepo(t)
	r2.write("page.css", "a\nb\nc\n")
	r2.git("add", "-A")
	r2.git("commit", "-q", "-m", "one")
	r2.write("page.css", "a\nB\nc\n")
	ws2 := bridgetest.Local(t, r2.dir, nil)
	s2, err := ws2.Snapshot(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	v2 := receive(t, s2)
	head2 := v2.commit(map[string]string{"page.css": "a\nBB\nc\n"})
	if err := ws2.Fetch(ctx, link, s2.Base, head2, v2.bundle()); err != nil {
		t.Fatal(err)
	}
	if rv, _ := ws2.Review(ctx, s2.Base, head2); !rv.Uncommitted {
		t.Error("the review does not say it stays uncommitted")
	}
	before := r2.git("rev-parse", "HEAD")
	a, err = ws2.Apply(ctx, s2.Base, head2, "Design from Vicent")
	if err != nil || a.Commit != "" {
		t.Fatalf("apply: %+v %v", a, err)
	}
	if r2.git("rev-parse", "HEAD") != before || r2.read("page.css") != "a\nBB\nc\n" {
		t.Errorf("head moved or not applied: %q", r2.read("page.css"))
	}
}

// A project with no .gitignore after npm install: node_modules and build
// output neither go to Vicent nor come back, at any depth.
func TestBridgeLeavesBuildOut(t *testing.T) {
	ctx := context.Background()
	r := newRepo(t)
	r.write("index.html", "<p>hi</p>\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "one")
	meta := "node_modules/.vite/deps/_metadata.json"
	r.write(meta, "{\"hash\":\"a\"}\n")
	r.write("node_modules/x/index.js", "x\n")
	r.write("web/node_modules/y.js", "y\n")
	r.write("dist/out.js", "out\n")
	r.write("app/.next/cache.json", "{}\n")
	r.write("src/builder.js", "keep\n")
	ws := bridgetest.Local(t, r.dir, nil)
	s, err := ws.Snapshot(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	v := receive(t, s)
	if got := v.files(); !slices.Equal(got, []string{"index.html", "src/builder.js"}) {
		t.Fatalf("went to Vicent: %q", got)
	}
	// Vicent installs and builds too, with nothing to ignore it.
	head := v.commit(map[string]string{"index.html": "<p>hello</p>\n", meta: "{\"hash\":\"b\"}\n",
		"node_modules/z.js": "z\n", "dist/out.js": "new\n"})
	if err := ws.Fetch(ctx, link, s.Base, head, v.bundle()); err != nil {
		t.Fatal(err)
	}
	rv, err := ws.Review(ctx, s.Base, head)
	if err != nil {
		t.Fatal(err)
	}
	if rv.Diff.Total != 1 || len(rv.Diff.Files) != 1 || rv.Diff.Files[0].Path != "index.html" {
		t.Fatalf("review: %d files %+v", rv.Diff.Total, rv.Diff.Files)
	}
	if _, err := ws.Apply(ctx, s.Base, head, "Design from Vicent"); err != nil {
		t.Fatal(err)
	}
	if r.read("index.html") != "<p>hello</p>\n" || r.read(meta) != "{\"hash\":\"a\"}\n" || r.read("node_modules/z.js") != "<none>" || r.read("dist/out.js") != "out\n" {
		t.Fatalf("came back: %q %q %q", r.read(meta), r.read("node_modules/z.js"), r.read("dist/out.js"))
	}
	if got := r.git("show", "--name-only", "--format=", "HEAD"); got != "index.html" {
		t.Errorf("the commit holds %q", got)
	}
}
