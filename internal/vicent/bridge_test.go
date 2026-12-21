package vicent

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/execx"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/session/bridgetest"
	"github.com/LucasUltremare/brine/internal/store"
	"github.com/LucasUltremare/brine/internal/vicent/fakebridge"
)

type fakeSessions struct {
	mu      sync.Mutex
	dirs    map[string]string // id -> clone
	status  map[string]string
	working map[string]bool
	told    []string
	ran     bridgetest.Ran
	woke    int
	stills  int
	// stillDelay slows each picture; stillIn and stillArgv are what each got.
	stillDelay time.Duration
	stillIn    []string
	stillArgv  []string
	stillBroke map[string]bool // paths whose page is broken
	stillFail  map[string]bool // paths whose page does not load
}

func (f *fakeSessions) Get(_ context.Context, id string) (store.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.dirs[id]; !ok {
		return store.Session{}, errors.New("no session " + id)
	}
	st := f.status[id]
	if st == "" {
		st = store.StatusRunning
	}
	return store.Session{ID: id, Name: id, Status: st}, nil
}

func (f *fakeSessions) Workspace(ctx context.Context, id string) (session.Workspace, error) {
	x, err := f.Get(ctx, id)
	if err != nil {
		return session.Workspace{}, err
	}
	if x.Status != store.StatusRunning {
		return session.Workspace{}, errors.New("session is " + x.Status)
	}
	ws := bridgetest.Local(nil, f.dirs[id], &f.ran)
	run := ws.Exec
	// The image's headless Chrome is not here: a picture stands in.
	ws.Exec = func(ctx context.Context, argv []string, o env.ExecOpts) (execx.Result, error) {
		if len(argv) > 3 && argv[3] == "brine-still" {
			var in []byte
			if o.Stdin != nil {
				in, _ = io.ReadAll(o.Stdin)
			}
			f.mu.Lock()
			f.stills++
			f.stillIn = append(f.stillIn, string(in))
			f.stillArgv = append(f.stillArgv, strings.Join(argv, " "))
			d, broke, fail := f.stillDelay, f.stillBroke[argv[5]], f.stillFail[argv[5]]
			f.mu.Unlock()
			time.Sleep(d)
			if broke {
				return execx.Result{Code: 7}, nil
			}
			if fail {
				return execx.Result{Code: 8}, nil
			}
			return execx.Result{Stdout: fakebridge.PNG}, nil
		}
		return run(ctx, argv, o)
	}
	return ws, nil
}

func (f *fakeSessions) Working(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.working[id]
}

func (f *fakeSessions) Wake(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[id] = ""
	f.woke++
	return nil
}

func (f *fakeSessions) Tell(_ context.Context, id, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.told = append(f.told, id+": "+text)
	return nil
}

type bridgeHarness struct {
	t      *testing.T
	b      *Bridge
	v      *fakebridge.Server
	ss     *fakeSessions
	audit  []store.AuditEntry
	events []string
	mu     sync.Mutex
}

func newBridgeHarness(t *testing.T) *bridgeHarness {
	t.Helper()
	data := t.TempDir()
	bin := filepath.Join(data, "vicent-bin")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := New(Config{DataDir: data, Instance: "i1", EnvBin: bin, Settings: &memSettings{m: map[string]string{}}})
	m.state, m.secret = StateReady, "s3cret"
	v := &fakebridge.Server{Secret: "s3cret", Dir: t.TempDir()}
	srv := httptest.NewServer(v)
	t.Cleanup(srv.Close)
	addr := strings.TrimPrefix(srv.URL, "http://")
	h := &bridgeHarness{t: t, v: v, ss: &fakeSessions{dirs: map[string]string{}, status: map[string]string{}, working: map[string]bool{}}}
	h.b = &Bridge{M: m, Sessions: h.ss,
		Dial: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
		Audit: func(_ context.Context, e store.AuditEntry) {
			h.mu.Lock()
			h.audit = append(h.audit, e)
			h.mu.Unlock()
		},
		Publish: func(typ string, d any) {
			h.mu.Lock()
			h.events = append(h.events, typ)
			h.mu.Unlock()
		},
	}
	return h
}

func (h *bridgeHarness) session(id string) string {
	h.t.Helper()
	dir := h.t.TempDir()
	h.git(dir, "init", "-q", "-b", "main")
	write(h.t, dir, "app/login.tsx", "export const Login = 1\n")
	write(h.t, dir, "app/home.tsx", "export const Home = 1\n")
	write(h.t, dir, ".gitignore", ".env.local\n")
	h.git(dir, "add", "-A")
	h.git(dir, "commit", "-q", "-m", "one")
	write(h.t, dir, ".env.local", "API_KEY=very-secret\n")
	h.ss.dirs[id] = dir
	return dir
}

func (h *bridgeHarness) git(dir string, args ...string) string {
	h.t.Helper()
	c := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := c.CombinedOutput()
	if err != nil {
		h.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return "<none>"
	}
	return string(b)
}

// From the session to Vicent and back, with the session moving on.
func TestBridgeRoundTrip(t *testing.T) {
	ctx := context.Background()
	h := newBridgeHarness(t)
	dir := h.session("web")
	_, err := h.b.Open(ctx, OpenRequest{Session: "web", Paths: []string{"/login"}, By: "owner"})
	var q *SettingsQuestion
	if !errors.As(err, &q) || len(q.Files) != 1 || q.Files[0].Name != ".env.local" || !slices.Equal(q.Files[0].Vars, []string{"API_KEY"}) {
		t.Fatalf("settings question: %v %+v", err, q)
	}
	if strings.Contains(err.Error(), "very-secret") || len(h.v.Calls) != 0 {
		t.Fatal("asked with a value, or after calling Vicent")
	}
	// By conversation: it opens without them, and the question stays.
	ob, err := h.b.Open(ctx, OpenRequest{Session: "web", Paths: []string{"/login"}, WithoutSettings: true, By: "agent"})
	if err != nil || !ob.SettingsAsked {
		t.Fatalf("without settings: %+v %v", ob, err)
	}
	if p, _ := h.v.Project(ob.Project); len(p.Env) != 0 {
		t.Fatal("settings sent without an answer")
	}
	if _, err := h.b.Open(ctx, OpenRequest{Session: "web", Paths: []string{"/login"}}); !errors.As(err, &q) {
		t.Fatalf("the question is gone: %v", err)
	}
	// No: the screen opens all the same, and the question is not asked again.
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Paths: []string{"/login", "/", "//evil.example", "/login"}, Settings: "no", By: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	p, ok := h.v.Project(o.Project)
	if !ok || o.Path != "/p/"+o.Project {
		t.Fatalf("opened %+v", o)
	}
	if !slices.Equal(p.Meta.Paths, []string{"/login", "/"}) || p.Meta.Session != "web" || !slices.Equal(p.Meta.Missing, []string{".env.local"}) {
		t.Fatalf("meta %+v", p.Meta)
	}

	// Vicent redesigns the login; the session commits elsewhere meanwhile.
	if _, err := h.v.Edit(o.Project, map[string]string{"app/login.tsx": "export const Login = 2\n", "vicent.json": "{}\n"}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "app/home.tsx", "export const Home = 2\n")
	h.git(dir, "commit", "-q", "-am", "session work")
	before := h.git(dir, "rev-parse", "HEAD")

	// The review changes nothing.
	rv, err := h.b.Review(ctx, o.Project, "owner", false)
	if err != nil {
		t.Fatal(err)
	}
	if rv.Diff.Total != 1 || rv.Diff.Files[0].Path != "app/login.tsx" || len(rv.Conflicts) != 0 {
		t.Fatalf("review %+v", rv)
	}
	if h.git(dir, "rev-parse", "HEAD") != before || read(dir, "app/login.tsx") != "export const Login = 1\n" {
		t.Fatal("the review changed the session")
	}

	// The agent works: accepting waits.
	h.ss.working["web"] = true
	if _, err := h.b.Accept(ctx, o.Project, rv.Head, "owner", false); !errors.Is(err, ErrAgentWorking) {
		t.Fatalf("accepted while the agent works: %v", err)
	}
	h.ss.working["web"] = false
	if _, err := h.b.Accept(ctx, o.Project, strings.Repeat("a", 40), "owner", false); !errors.Is(err, ErrReviewChanged) {
		t.Fatalf("another head: %v", err)
	}
	res, err := h.b.Accept(ctx, o.Project, rv.Head, "owner", false)
	if err != nil {
		t.Fatal(err)
	}
	if read(dir, "app/login.tsx") != "export const Login = 2\n" || read(dir, "app/home.tsx") != "export const Home = 2\n" || read(dir, "vicent.json") != "<none>" {
		t.Fatal("not merged")
	}
	if h.git(dir, "rev-parse", "HEAD^") != before || res.Commit != h.git(dir, "rev-parse", "HEAD") || !res.CanUndo {
		t.Fatalf("one commit: %+v", res)
	}
	if p, _ := h.v.Project(o.Project); p.Base != rv.Head {
		t.Error("Vicent was not told what was accepted")
	}
	if _, err := h.b.Review(ctx, o.Project, "owner", false); !errors.Is(err, ErrNothingNew) {
		t.Errorf("after accepting: %v", err)
	}

	// Undo.
	if _, err := h.b.Undo(ctx, o.Project, "owner", false); err != nil {
		t.Fatal(err)
	}
	if read(dir, "app/login.tsx") != "export const Login = 1\n" || read(dir, "app/home.tsx") != "export const Home = 2\n" {
		t.Fatal("undo")
	}
	if _, err := h.b.Undo(ctx, o.Project, "owner", false); !errors.Is(err, ErrNothingToUndo) {
		t.Errorf("undo twice: %v", err)
	}
	// Vicent's base is back to before: the changes are unsent again, and
	// can be sent again, on a paused session once it is resumed.
	if p, _ := h.v.Project(o.Project); p.Base != rv.Base {
		t.Fatalf("Vicent's base %s, want %s", p.Base, rv.Base)
	}
	h.ss.status["web"] = store.StatusPaused
	var off *SessionOffError
	if _, err := h.b.Review(ctx, o.Project, "owner", false); !errors.As(err, &off) {
		t.Fatalf("review on a paused session: %v", err)
	}
	rv2, err := h.b.Review(ctx, o.Project, "owner", true)
	if err != nil || rv2.Head != rv.Head || rv2.Diff.Total != 1 {
		t.Fatalf("sent again: %+v %v", rv2, err)
	}
	h.ss.status["web"] = store.StatusPaused
	if _, err := h.b.Accept(ctx, o.Project, rv2.Head, "owner", false); !errors.As(err, &off) {
		t.Fatalf("accept on a paused session: %v", err)
	}
	if _, err := h.b.Accept(ctx, o.Project, rv2.Head, "owner", true); err != nil || read(dir, "app/login.tsx") != "export const Login = 2\n" {
		t.Fatalf("accepted again: %v", err)
	}

	// Opening again with unsent changes asks first; replace updates the copy.
	if _, err := h.v.Edit(o.Project, map[string]string{"app/home.tsx": "vicent home\n"}); err != nil {
		t.Fatal(err)
	}
	_, err = h.b.Open(ctx, OpenRequest{Session: "web", Paths: []string{"/"}})
	var ue *UnsentError
	if !errors.As(err, &ue) || ue.Project != o.Project {
		t.Fatalf("unsent: %v", err)
	}
	o2, err := h.b.Open(ctx, OpenRequest{Session: "web", Paths: []string{"/"}, Replace: true})
	if err != nil || o2.Project != o.Project {
		t.Fatalf("replace: %+v %v", o2, err)
	}

	// Nothing secret anywhere.
	for _, e := range h.audit {
		if strings.Contains(e.Detail+e.Outcome, "very-secret") {
			t.Errorf("audit %+v", e)
		}
	}
	for _, a := range []string{"open_in_vicent", "review_from_vicent", "accept_from_vicent", "undo_from_vicent"} {
		if !slices.ContainsFunc(h.audit, func(e store.AuditEntry) bool { return e.Action == a }) {
			t.Errorf("no audit of %s", a)
		}
	}
}

// A conflict changes nothing; the agent can take it.
func TestBridgeConflict(t *testing.T) {
	ctx := context.Background()
	h := newBridgeHarness(t)
	dir := h.session("web")
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Paths: []string{"/login"}, Settings: "no"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.v.Edit(o.Project, map[string]string{"app/login.tsx": "export const Login = 'vicent'\n"}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "app/login.tsx", "export const Login = 'session'\n") // uncommitted
	rv, err := h.b.Review(ctx, o.Project, "owner", false)
	if err != nil || !slices.Equal(rv.Conflicts, []string{"app/login.tsx"}) {
		t.Fatalf("review %+v %v", rv, err)
	}
	_, err = h.b.Accept(ctx, o.Project, rv.Head, "owner", false)
	var ce *session.ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("accept: %v", err)
	}
	if read(dir, "app/login.tsx") != "export const Login = 'session'\n" {
		t.Fatal("the session's newer work was overwritten")
	}
	if err := h.b.HandToAgent(ctx, o.Project, "owner"); err != nil {
		t.Fatal(err)
	}
	if len(h.ss.told) != 1 || !strings.Contains(h.ss.told[0], "git diff "+rv.Base+" "+rv.Head) || !strings.Contains(h.ss.told[0], "`app/login.tsx`") {
		t.Fatalf("told %q", h.ss.told)
	}
	if strings.Contains(h.ss.told[0], "vicent'") {
		t.Error("a file's content reached the agent")
	}
}

func TestBridgeRefusals(t *testing.T) {
	ctx := context.Background()
	h := newBridgeHarness(t)
	h.session("web")
	h.v.Old = true
	if _, err := h.b.Open(ctx, OpenRequest{Session: "web", Settings: "no"}); !errors.Is(err, ErrOldVicent) {
		t.Fatalf("old Vicent: %v", err)
	}
	h.v.Old = false
	h.ss.status["web"] = store.StatusPaused
	var off *SessionOffError
	if _, err := h.b.Open(ctx, OpenRequest{Session: "web", Settings: "no"}); !errors.As(err, &off) || h.ss.woke != 0 {
		t.Fatalf("a paused session: %v", err)
	}
	if _, err := h.b.Open(ctx, OpenRequest{Session: "web", Settings: "no", StartSession: true}); err != nil || h.ss.woke != 1 {
		t.Fatalf("resume and open: %v", err)
	}
	h.b.M.cfg.EnvBin = filepath.Join(t.TempDir(), "none")
	if _, err := h.b.Open(ctx, OpenRequest{Session: "web", Settings: "no"}); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("not installed: %v", err)
	}
	if _, err := h.b.Review(ctx, "p9", "owner", false); !errors.Is(err, ErrNoLink) {
		t.Fatalf("unknown project: %v", err)
	}
}

// The agent's tools: screens, asks, state, a look, and a proposal that only
// opens the review.
func TestBridgeForTheAgent(t *testing.T) {
	ctx := context.Background()
	h := newBridgeHarness(t)
	dir := h.session("web")
	var pushed []string
	h.b.Notify = func(_ context.Context, title, body, url string) { pushed = append(pushed, title+"|"+url) }
	if _, err := h.b.Ask(ctx, "web", "more modern", "", "agent"); !errors.Is(err, ErrNoLink) {
		t.Fatalf("ask before open: %v", err)
	}
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Paths: []string{"/"}, Settings: "no", By: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.b.AddScreen(ctx, "web", "", "/login", "agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.b.Ask(ctx, "web", "make the login more modern", "/login", "agent"); err != nil {
		t.Fatal(err)
	}
	st, err := h.b.State(ctx, "web")
	if err != nil || st.Run == nil || st.Run.State != "done" || len(st.Frames) != 2 || st.Unsent.Files != 1 {
		t.Fatalf("state %+v %v", st, err)
	}
	png, f, err := h.b.Shot(ctx, "web", "/login")
	if err != nil || f.Path != "/login" || string(png[:4]) != "\x89PNG" {
		t.Fatalf("shot %v %+v", err, f)
	}
	head := h.git(dir, "rev-parse", "HEAD")
	p, err := h.b.Propose(ctx, "web", "agent")
	if err != nil || p.Diff.Total != 1 {
		t.Fatalf("propose %+v %v", p, err)
	}
	if h.git(dir, "rev-parse", "HEAD") != head || read(dir, "styles.css") != "<none>" {
		t.Fatal("a proposal changed the session")
	}
	if len(pushed) != 1 || !strings.HasSuffix(pushed[0], "/vicent/p/"+o.Project) {
		t.Fatalf("pushed %q", pushed)
	}
	if _, ok := h.b.PendingReview(o.Project); !ok {
		t.Fatal("no review waiting")
	}
}
