package projfiles

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

type memSecrets map[string][]byte

func (m memSecrets) Get(_ context.Context, n string) ([]byte, error) {
	if b, ok := m[n]; ok {
		return b, nil
	}
	return nil, store.ErrNotFound
}
func (m memSecrets) Put(_ context.Context, n string, b []byte) error { m[n] = b; return nil }
func (m memSecrets) Delete(_ context.Context, n string) error        { delete(m, n); return nil }

// gitPusher pushes with plain git to a local "GitHub", whose hook can
// refuse the default branch the way a protected branch does.
type gitPusher struct {
	t      *testing.T
	origin string
	prs    []string
}

func (g *gitPusher) Push(_ context.Context, x store.Session, to string) (string, error) {
	out, err := exec.Command("git", "-C", x.ClonePath, "push", "--porcelain", g.origin, "refs/heads/"+x.Branch+":refs/heads/"+to).CombinedOutput()
	if err != nil {
		return "", errors.New("push failed: " + string(out))
	}
	return string(out), nil
}

func (g *gitPusher) OpenPR(_ context.Context, _ store.Session, to, title, _ string) (string, error) {
	g.prs = append(g.prs, to+": "+title)
	return "https://github.com/o/r/pull/1", nil
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=T", "-c", "user.email=t@x", "-c", "init.defaultBranch=main"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

type env struct {
	s       *Service
	p       store.Project
	origin  string
	other   string // someone else's clone, to move main
	outside string
	push    *gitPusher
}

func setup(t *testing.T) env {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	base := t.TempDir()
	origin, seed, folder, other, outside := filepath.Join(base, "origin.git"), filepath.Join(base, "seed"),
		filepath.Join(base, "folder"), filepath.Join(base, "other"), filepath.Join(base, "secret")
	git(t, base, "init", "-q", "--bare", "-b", "main", origin)
	git(t, base, "init", "-q", "-b", "main", seed)
	write(t, filepath.Join(outside, "key"), "TOP SECRET")
	write(t, filepath.Join(seed, "README.md"), "# App\nline two\n")
	write(t, filepath.Join(seed, "src", "app.go"), "package app\n")
	_ = os.Symlink(filepath.Join(outside, "key"), filepath.Join(seed, "leak"))
	_ = os.Symlink(outside, filepath.Join(seed, "out"))
	_ = os.Symlink(".git", filepath.Join(seed, "g"))
	git(t, seed, "add", "-A")
	git(t, seed, "commit", "-q", "-m", "first")
	git(t, seed, "push", "-q", origin, "main")
	git(t, base, "clone", "-q", origin, folder)
	git(t, base, "clone", "-q", origin, other)
	// The protected branch, when the flag file is there.
	write(t, filepath.Join(origin, "hooks", "pre-receive"), "#!/bin/sh\nwhile read o n r; do\n  if [ \"$r\" = refs/heads/main ] && [ -f \""+base+"/protect\" ]; then echo 'remote: error: GH006: Protected branch update failed for refs/heads/main.' >&2; exit 1; fi\ndone\n")
	_ = os.Chmod(filepath.Join(origin, "hooks", "pre-receive"), 0o755)

	st, err := store.Open(filepath.Join(base, "brine.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p := store.Project{ID: "p1", Name: "app", HostPath: folder, CreatedAt: time.Now()}
	if err := st.AddProject(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	push := &gitPusher{t: t, origin: origin}
	s := &Service{St: st, DataDir: filepath.Join(base, "data"), Secrets: memSecrets{}, Pusher: push,
		Identity: func(context.Context, store.Project) (string, string) {
			return "Lucas", "lucas@users.noreply.github.com"
		}}
	return env{s: s, p: p, origin: origin, other: other, outside: outside, push: push}
}

func TestDraftSurvivesAndIsReviewed(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	st, err := e.s.Open(ctx, e.p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Default != "main" || len(st.Changes) != 0 || st.Base == "" || st.Base != st.Main {
		t.Fatalf("open: %+v", st)
	}
	f, err := e.s.Read(ctx, e.p.ID, "README.md")
	if err != nil || f.Content != "# App\nline two\n" {
		t.Fatalf("read: %+v %v", f, err)
	}
	if _, err := e.s.Write(ctx, e.p.ID, "README.md", f.Version, []byte("# App\nline 2\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Write(ctx, e.p.ID, "README.md", f.Version, []byte("x")); !errors.Is(err, session.ErrConflict) {
		t.Fatalf("stale save: %v", err)
	}
	if err := e.s.Mkdir(ctx, e.p.ID, "docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Write(ctx, e.p.ID, "docs/new.md", "", []byte("new\n")); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Move(ctx, e.p.ID, "src/app.go", "src/main.go"); err != nil {
		t.Fatal(err)
	}

	// Closing the page is a new Service over the same data: the draft is there.
	again := &Service{St: e.s.St, DataDir: e.s.DataDir}
	st, err = again.Open(ctx, e.p.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range st.Changes {
		got[c.Path] = c.Status
	}
	want := map[string]string{"README.md": "modified", "docs/new.md": "added", "src/app.go": "deleted", "src/main.go": "added"}
	if len(got) != len(want) {
		t.Fatalf("changes %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("changes %v", got)
		}
	}
	d, err := again.Diff(ctx, e.p.ID)
	if err != nil || d.Total != 3 {
		t.Fatalf("diff: %+v %v", d, err)
	}
	for _, f := range d.Files {
		if f.Path == "README.md" && (f.Added != 1 || f.Removed != 1 || len(f.Hunks) != 1) ||
			f.Path == "src/main.go" && (f.Status != "renamed" || f.OldPath != "src/app.go") {
			t.Fatalf("diff %+v", f)
		}
	}
	// Discarding one file leaves the rest.
	if st, err := again.Discard(ctx, e.p.ID, "docs/new.md"); err != nil || len(st.Changes) != 3 {
		t.Fatalf("discard: %v %v", st.Changes, err)
	}

	sent, err := e.s.Send(ctx, e.p.ID, SendRequest{Message: "Fix the README\n\nBy hand."}, "Phone")
	if err != nil {
		t.Fatal(err)
	}
	if head := git(t, e.origin, "rev-parse", "main"); head != sent.Commit {
		t.Fatalf("origin main %s, sent %s", head, sent.Commit)
	}
	if a := git(t, e.origin, "log", "-1", "--format=%an <%ae>|%s", "main"); a != "Lucas <lucas@users.noreply.github.com>|Fix the README" {
		t.Fatalf("commit: %q", a)
	}
	if st, _ := e.s.Open(ctx, e.p.ID); len(st.Changes) != 0 || st.Base != sent.Commit {
		t.Fatalf("after: %+v", st)
	}
	if _, err := e.s.Send(ctx, e.p.ID, SendRequest{Message: "x"}, ""); !errors.Is(err, session.ErrBadRequest) {
		t.Fatalf("nothing to send: %v", err)
	}
}

func TestMainMovedConflict(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	if _, err := e.s.Open(ctx, e.p.ID); err != nil {
		t.Fatal(err)
	}
	f, _ := e.s.Read(ctx, e.p.ID, "README.md")
	if _, err := e.s.Write(ctx, e.p.ID, "README.md", f.Version, []byte("# App\nmine\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Write(ctx, e.p.ID, "notes.txt", "", []byte("only mine\n")); err != nil {
		t.Fatal(err)
	}
	// Meanwhile someone pushes to main, on the same line.
	write(t, filepath.Join(e.other, "README.md"), "# App\ntheirs\n")
	write(t, filepath.Join(e.other, "CHANGELOG.md"), "news\n")
	git(t, e.other, "commit", "-q", "-am", "theirs")
	git(t, e.other, "add", "-A")
	git(t, e.other, "commit", "-q", "-m", "changelog")
	git(t, e.other, "push", "-q", "origin", "main")

	if _, err := e.s.Send(ctx, e.p.ID, SendRequest{Message: "mine"}, ""); !errors.Is(err, ErrBehind) {
		t.Fatalf("send while behind: %v", err)
	}
	st, err := e.s.BringIn(ctx, e.p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c := st.Conflicts(); len(c) != 1 || c[0] != "README.md" || st.Behind != 0 {
		t.Fatalf("conflicts %v behind %d", c, st.Behind)
	}
	if _, err := e.s.Read(ctx, e.p.ID, "CHANGELOG.md"); err != nil {
		t.Fatalf("main's new file: %v", err)
	}
	if b, _ := e.s.Read(ctx, e.p.ID, "notes.txt"); b.Content != "only mine\n" {
		t.Fatal("the draft's new file is gone")
	}
	f, _ = e.s.Read(ctx, e.p.ID, "README.md")
	if !f.Conflict || !strings.Contains(f.Content, "<<<<<<<") {
		t.Fatalf("conflict file: %+v", f)
	}
	if _, err := e.s.Send(ctx, e.p.ID, SendRequest{Message: "mine"}, ""); !errors.Is(err, session.ErrConflict) || errors.Is(err, ErrBehind) {
		t.Fatalf("send with conflicts: %v", err)
	}
	// Solved by hand: saved without markers.
	if _, err := e.s.Write(ctx, e.p.ID, "README.md", f.Version, []byte("# App\ntheirs and mine\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Send(ctx, e.p.ID, SendRequest{Message: "Merge by hand"}, ""); err != nil {
		t.Fatal(err)
	}
	if got := git(t, e.origin, "show", "main:README.md"); got != "# App\ntheirs and mine" {
		t.Fatalf("main README %q", got)
	}
	if got := git(t, e.origin, "show", "main:CHANGELOG.md"); got != "news" {
		t.Fatal("their commit was lost")
	}
}

func TestResolveBySide(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	_, _ = e.s.Open(ctx, e.p.ID)
	f, _ := e.s.Read(ctx, e.p.ID, "README.md")
	_, _ = e.s.Write(ctx, e.p.ID, "README.md", f.Version, []byte("# App\nmine\n"))
	write(t, filepath.Join(e.other, "README.md"), "# App\ntheirs\n")
	git(t, e.other, "commit", "-q", "-am", "theirs")
	git(t, e.other, "push", "-q", "origin", "main")
	if _, err := e.s.BringIn(ctx, e.p.ID); err != nil {
		t.Fatal(err)
	}
	st, err := e.s.Resolve(ctx, e.p.ID, "README.md", "mine")
	if err != nil || len(st.Conflicts()) != 0 {
		t.Fatalf("resolve: %v %v", st.Changes, err)
	}
	if f, _ := e.s.Read(ctx, e.p.ID, "README.md"); f.Content != "# App\nmine\n" {
		t.Fatalf("took %q", f.Content)
	}
}

func TestProtectedMainGoesAsBranch(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	_, _ = e.s.Open(ctx, e.p.ID)
	f, _ := e.s.Read(ctx, e.p.ID, "README.md")
	_, _ = e.s.Write(ctx, e.p.ID, "README.md", f.Version, []byte("# App\nprotected\n"))
	write(t, filepath.Join(filepath.Dir(e.origin), "protect"), "")
	before := git(t, e.origin, "rev-parse", "main")

	_, err := e.s.Send(ctx, e.p.ID, SendRequest{Message: "Try main"}, "")
	if !errors.Is(err, ErrProtected) {
		t.Fatalf("protected: %v", err)
	}
	st, _ := e.s.Open(ctx, e.p.ID)
	if len(st.Changes) != 1 || st.Base != before {
		t.Fatalf("the draft must stay as it was: %+v", st)
	}
	sent, err := e.s.Send(ctx, e.p.ID, SendRequest{Message: "Try main\n\nWhy.", AsBranch: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sent.Branch, "brine/files-") || sent.PR == "" || len(e.push.prs) != 1 || e.push.prs[0] != sent.Branch+": Try main" {
		t.Fatalf("sent %+v prs %v", sent, e.push.prs)
	}
	if got := git(t, e.origin, "show", sent.Branch+":README.md"); got != "# App\nprotected" {
		t.Fatalf("branch README %q", got)
	}
	if git(t, e.origin, "rev-parse", "main") != before {
		t.Fatal("main moved")
	}
	if st, _ := e.s.Open(ctx, e.p.ID); len(st.Changes) != 0 {
		t.Fatalf("the draft went with the branch: %+v", st.Changes)
	}
}

func TestStaysInside(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	_, _ = e.s.Open(ctx, e.p.ID)
	bad := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, session.ErrBadRequest) {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err := e.s.Read(ctx, e.p.ID, "leak")
	bad("read through a link", err)
	_, err = e.s.Write(ctx, e.p.ID, "leak", "any", []byte("pwned"))
	bad("write through a link", err)
	_, err = e.s.Write(ctx, e.p.ID, "out/new", "", []byte("pwned"))
	bad("new file through a linked folder", err)
	_, _, err = e.s.List(ctx, e.p.ID, "out")
	bad("list through a link", err)
	bad("mkdir through a link", e.s.Mkdir(ctx, e.p.ID, "out/d"))
	bad("move out", e.s.Move(ctx, e.p.ID, "README.md", "out/x"))
	_, err = e.s.Read(ctx, e.p.ID, "g/config")
	bad("into .git through a link", err)
	_, err = e.s.Write(ctx, e.p.ID, "g/hooks/post-commit", "", []byte("#!/bin/sh\n"))
	bad("a hook through a link", err)
	_, err = e.s.Read(ctx, e.p.ID, "../secret/key")
	bad("dot-dot", err)
	_, err = e.s.Write(ctx, e.p.ID, ".env", "", []byte("A=1"))
	bad(".env in git", err)
	if b, _ := os.ReadFile(filepath.Join(e.outside, "key")); string(b) != "TOP SECRET" {
		t.Fatalf("the secret changed: %q", b)
	}
	if ents, _ := os.ReadDir(e.outside); len(ents) != 1 {
		t.Fatalf("something appeared outside: %v", ents)
	}
	// The link itself may go; its target stays.
	if err := e.s.Delete(ctx, e.p.ID, "leak"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.outside, "key")); err != nil {
		t.Fatal("the target went with the link")
	}
}

func TestProjectEnvOutsideGit(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	_, _ = e.s.Open(ctx, e.p.ID)
	if _, err := e.s.EnvWrite(ctx, e.p.ID, ".env", "", []byte("API_KEY=sk-1\nexport B=2\n# c\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.EnvWrite(ctx, e.p.ID, "apps/web/.env.local", "", []byte("A=1\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.EnvWrite(ctx, e.p.ID, "config.json", "", []byte("{}")); !errors.Is(err, session.ErrBadRequest) {
		t.Fatalf("not a .env: %v", err)
	}
	l, err := e.s.EnvList(ctx, e.p.ID)
	if err != nil || len(l) != 2 || l[0].Path != ".env" || l[0].Vars != 2 {
		t.Fatalf("list %+v %v", l, err)
	}
	f, err := e.s.EnvRead(ctx, e.p.ID, ".env")
	if err != nil || !f.OutsideGit || !strings.Contains(f.Content, "sk-1") {
		t.Fatalf("read %+v %v", f, err)
	}
	if _, err := e.s.EnvWrite(ctx, e.p.ID, ".env", "0000000000000000000000000000000000000000000000000000000000000000", []byte("x")); !errors.Is(err, session.ErrConflict) {
		t.Fatalf("stale: %v", err)
	}
	// Kept in the vault only: not in the working copy, not in a draft.
	sec := e.s.Secrets.(memSecrets)
	if !strings.Contains(string(sec[envSecret+e.p.ID]), "sk-1") {
		t.Fatal("not in the vault")
	}
	if _, err := os.Stat(filepath.Join(e.s.Dir(e.p.ID), ".env")); !os.IsNotExist(err) {
		t.Fatal(".env in the working copy")
	}
	if st, _ := e.s.Open(ctx, e.p.ID); len(st.Changes) != 0 {
		t.Fatalf("draft %+v", st.Changes)
	}
	files, err := e.s.EnvFiles(ctx, e.p.ID)
	if err != nil || string(files["apps/web/.env.local"]) != "A=1\n" || len(files) != 2 {
		t.Fatalf("for sessions: %v %v", files, err)
	}
	if err := e.s.EnvDelete(ctx, e.p.ID, ".env"); err != nil {
		t.Fatal(err)
	}
	if l, _ := e.s.EnvList(ctx, e.p.ID); len(l) != 1 {
		t.Fatalf("after delete %+v", l)
	}
}

func TestSessionsHearAboutMain(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	old := store.Session{ID: "s-old", ProjectID: e.p.ID, CreatedAt: time.Now().Add(-time.Hour)}
	if e.s.News(ctx, old) != nil {
		t.Fatal("news before anything was sent")
	}
	_, _ = e.s.Open(ctx, e.p.ID)
	f, _ := e.s.Read(ctx, e.p.ID, "README.md")
	_, _ = e.s.Write(ctx, e.p.ID, "README.md", f.Version, []byte("new\n"))
	sent, err := e.s.Send(ctx, e.p.ID, SendRequest{Message: "New README"}, "")
	if err != nil {
		t.Fatal(err)
	}
	n := e.s.News(ctx, old)
	if n == nil || n.Commit != sent.Commit || n.Title != "New README" {
		t.Fatalf("news %+v", n)
	}
	fresh := store.Session{ID: "s-new", ProjectID: e.p.ID, CreatedAt: time.Now().Add(time.Minute)}
	if e.s.News(ctx, fresh) != nil {
		t.Fatal("a session that started on the new main has no news")
	}
	if err := e.s.Seen(ctx, old.ID, sent.Commit); err != nil {
		t.Fatal(err)
	}
	if e.s.News(ctx, old) != nil {
		t.Fatal("told twice")
	}
}

// A git whose template has no info/ (init.templateDir, GIT_TEMPLATE_DIR), and
// a working copy a failure left half made: Open makes or finishes it.
func TestTemplateWithoutInfo(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	empty := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	write(t, cfg, "[init]\n\ttemplateDir = "+empty+"\n")
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	t.Setenv("GIT_TEMPLATE_DIR", empty)

	// Half made: a .git without info/ and no checkout.
	dir := e.s.Dir(e.p.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q")
	if _, err := os.Stat(filepath.Join(dir, ".git", "info")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the template made info/: %v", err)
	}
	write(t, filepath.Join(dir, "README.md"), "left over\n")
	st, err := e.s.Open(ctx, e.p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Base == "" || st.Base != st.Main || len(st.Changes) != 0 {
		t.Fatalf("state: %+v", st)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "README.md")); string(b) != "# App\nline two\n" {
		t.Fatalf("checkout: %q", b)
	}
	ex, _ := os.ReadFile(filepath.Join(dir, ".git", "info", "exclude"))
	if string(ex) != ".env\n.env.*\n" {
		t.Fatalf("exclude: %q", ex)
	}

	// A fresh one, and the exclude file lost later: made again, once.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Open(ctx, e.p.ID); err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(filepath.Join(dir, ".git", "info"))
	for range 2 {
		if _, err := e.s.Open(ctx, e.p.ID); err != nil {
			t.Fatal(err)
		}
	}
	if ex, _ := os.ReadFile(filepath.Join(dir, ".git", "info", "exclude")); string(ex) != ".env\n.env.*\n" {
		t.Fatalf("exclude again: %q", ex)
	}
	write(t, filepath.Join(dir, ".env"), "K=1\n")
	if out := git(t, dir, "status", "--porcelain", "--untracked-files=all"); strings.Contains(out, ".env") {
		t.Fatalf("git sees .env: %q", out)
	}
}

func TestNoRemote(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	git(t, e.p.HostPath, "remote", "remove", "origin")
	git(t, e.p.HostPath, "update-ref", "-d", "refs/remotes/origin/main")
	_, err := e.s.Open(ctx, e.p.ID)
	if !errors.Is(err, ErrNoRemote) || !strings.Contains(err.Error(), "git remote add origin") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(e.s.Dir(e.p.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a working copy was made: %v", err)
	}
}
