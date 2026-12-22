package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/events"
	"github.com/LucasUltremare/brine/internal/execx"
	"github.com/LucasUltremare/brine/internal/gitx"
	"github.com/LucasUltremare/brine/internal/store"
)

// fakeBackend keeps containers in memory.
type fakeBackend struct {
	mu        sync.Mutex
	state     map[string]env.Container
	specs     map[string]env.Spec
	execs     [][]string
	stdins    []string
	failExec  bool
	failStart bool
	// run, when set, answers an exec instead (nil: the default answer).
	run func(argv []string) *execx.Result
	// runIn is run with the exec's stdin too.
	runIn func(argv []string, stdin []byte) *execx.Result
	// oldLauncher: the image's brine-launch predates `brine-launch protocol`;
	// each container keeps the launcher of the image it was created from.
	oldLauncher bool
	oldIn       map[string]bool
	creates     int
	onCreate    func() // called as a container is being made
}

func newFake() *fakeBackend {
	return &fakeBackend{state: map[string]env.Container{}, specs: map[string]env.Spec{}}
}

func (f *fakeBackend) Name() string { return "fake" }
func (f *fakeBackend) Detect(context.Context) (env.Info, error) {
	return env.Info{Backend: "fake"}, nil
}
func (f *fakeBackend) ImagePresent(context.Context, string) (bool, error) { return true, nil }
func (f *fakeBackend) Create(ctx context.Context, s env.Spec) error {
	if f.onCreate != nil {
		f.onCreate()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, mt := range s.Mounts { // as the real ones do
		if _, err := os.Stat(mt.Source); err != nil && (mt.Target == env.Workdir || mt.Target == env.HomeDir) {
			return fmt.Errorf("bind source path does not exist: %s", mt.Source)
		}
	}
	if _, err := env.CreateArgs(s, false, false); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state[s.Name] = env.Container{Name: s.Name, State: "running", SessionID: s.Labels[env.LabelSession], Instance: s.Labels[env.LabelInstance]}
	f.specs[s.Name] = s
	if f.oldIn == nil {
		f.oldIn = map[string]bool{}
	}
	f.oldIn[s.Name] = f.oldLauncher
	f.creates++
	return nil
}
func (f *fakeBackend) Exec(_ context.Context, name string, argv []string, o env.ExecOpts) (execx.Result, error) {
	var in []byte
	if o.Stdin != nil {
		in, _ = io.ReadAll(o.Stdin)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, append([]string{name}, argv...))
	f.stdins = append(f.stdins, string(in))
	if f.failExec {
		return execx.Result{Code: 1, Stderr: []byte("boom")}, nil
	}
	if f.run != nil {
		if r := f.run(argv); r != nil {
			return *r, nil
		}
	}
	if f.runIn != nil {
		if r := f.runIn(argv, in); r != nil {
			return *r, nil
		}
	}
	if len(argv) == 2 && argv[0] == "printenv" {
		return execx.Result{Stdout: []byte(f.specs[name].Env[argv[1]] + "\n")}, nil
	}
	if len(argv) == 2 && argv[0] == "brine-launch" && argv[1] == "protocol" {
		if f.oldIn[name] {
			return execx.Result{Code: 2, Stderr: []byte("usage: brine-launch init | start --cli NAME")}, nil
		}
		return execx.Result{Stdout: []byte(fmt.Sprintf("%d\n", LauncherProtocol))}, nil
	}
	return execx.Result{}, nil
}
func (f *fakeBackend) set(name, st string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.state[name]
	if !ok {
		return errors.New("no such container")
	}
	c.State = st
	f.state[name] = c
	return nil
}
func (f *fakeBackend) Pause(_ context.Context, n string) error   { return f.set(n, "paused") }
func (f *fakeBackend) Unpause(_ context.Context, n string) error { return f.set(n, "running") }
func (f *fakeBackend) Stop(_ context.Context, n string) error    { return f.set(n, "exited") }
func (f *fakeBackend) Start(_ context.Context, n string) error {
	if f.failStart {
		return errors.New("cannot start")
	}
	return f.set(n, "running")
}
func (f *fakeBackend) Remove(_ context.Context, n string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.state[n]; !ok {
		return errors.New("no such container")
	}
	delete(f.state, n)
	return nil
}
func (f *fakeBackend) List(context.Context) ([]env.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []env.Container
	for _, c := range f.state {
		out = append(out, c)
	}
	return out, nil
}
func (f *fakeBackend) AttachCommand(name string) (string, []string, []string, error) {
	return "/bin/sh", []string{"-c", "cat"}, nil, nil
}
func (f *fakeBackend) RunCommand(s env.Spec) (string, []string, []string, error) {
	args, err := env.InteractiveArgs(s, false, false)
	return "docker", args, nil, err
}
func (f *fakeBackend) Stats(_ context.Context, names []string) (map[string]env.Stats, error) {
	out := map[string]env.Stats{}
	for _, n := range names {
		out[n] = env.Stats{CPUPercent: 1.5, MemBytes: 100 << 20, MemLimit: 4 << 30}
	}
	return out, nil
}

func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=T", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	return dir
}

func setup(t *testing.T, max int) (*Manager, *fakeBackend, string) {
	t.Helper()
	data := t.TempDir()
	st, err := store.Open(filepath.Join(data, "brine.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	fb := newFake()
	m := New(st, fb, gitx.New(), Config{DataDir: data, Image: "brine-base:test", MaxActive: max})
	if _, err := m.AddProject(context.Background(), gitRepo(t), "api"); err != nil {
		t.Fatal(err)
	}
	return m, fb, data
}

func TestCreateLifecycleDelete(t *testing.T) {
	ctx := context.Background()
	m, fb, data := setup(t, 8)

	x, tm, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "claude", WaitReady: true})
	if err != nil {
		t.Fatal(err)
	}
	if x.Name != "api-1" || x.Branch != "brine/api-1" || x.Status != store.StatusRunning || tm.TotalMs < 0 {
		t.Fatalf("unexpected session %+v", x)
	}
	spec := fb.specs[x.ContainerName]
	if spec.Labels[env.LabelInstance] != InstanceID(data) {
		t.Fatalf("instance label missing: %v", spec.Labels)
	}
	if len(spec.Mounts) != 2 || spec.Mounts[0].Source != x.ClonePath {
		t.Fatalf("mounts: %+v", spec.Mounts)
	}
	if _, err := os.Stat(filepath.Join(x.ClonePath, ".git")); err != nil {
		t.Fatalf("clone missing: %v", err)
	}
	if !slices.ContainsFunc(fb.execs, func(c []string) bool {
		return slices.Equal(c[1:], []string{"brine-launch", "start", "--cli", "claude", "--full"})
	}) {
		t.Fatalf("launch not called: %v", fb.execs)
	}

	for _, step := range []struct {
		a    Action
		want string
	}{{Pause, store.StatusPaused}, {Resume, store.StatusRunning}, {Stop, store.StatusStopped}, {Start, store.StatusRunning}} {
		got, err := m.Do(ctx, x.Name, step.a)
		if err != nil || got.Status != step.want {
			t.Fatalf("%s: %+v %v", step.a, got, err)
		}
	}
	if _, err := m.Do(ctx, x.Name, Resume); !errors.Is(err, ErrConflict) {
		t.Fatalf("resume of running session: %v", err)
	}

	views, err := m.List(ctx, true)
	if err != nil || len(views) != 1 || views[0].Stats == nil || views[0].Project != "api" {
		t.Fatalf("list: %+v %v", views, err)
	}

	// delete without purge keeps the workspace
	if err := m.Delete(ctx, x.Name, DeleteKeep); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(x.ClonePath); err != nil {
		t.Fatal("workspace removed without purge")
	}
	y, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(ctx, y.ID, DeletePurge); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(y.ClonePath)); !os.IsNotExist(err) {
		t.Fatal("purge kept the session dir")
	}
	if len(fb.state) != 0 {
		t.Fatalf("containers left: %v", fb.state)
	}
}

func TestCreateValidationAndCap(t *testing.T) {
	ctx := context.Background()
	m, _, _ := setup(t, 2)
	bad := []CreateRequest{
		{Project: "api", CLI: "rm -rf"},
		{Project: "nope", CLI: "claude"},
		{Project: "api", CLI: "claude", Name: "Bad Name"},
		{Project: "api", CLI: "claude", Ref: "--upload-pack=x"},
	}
	for _, r := range bad {
		if _, _, err := m.Create(ctx, r); err == nil {
			t.Errorf("accepted %+v", r)
		}
	}
	// concurrent creates never exceed the cap
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell"})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	ok, limited := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrLimit):
			limited++
		default:
			t.Errorf("unexpected: %v", err)
		}
	}
	if ok != 2 || limited != 3 {
		t.Fatalf("ok=%d limited=%d", ok, limited)
	}
}

func TestFailedLaunchCleansUp(t *testing.T) {
	ctx := context.Background()
	m, fb, _ := setup(t, 8)
	fb.failExec = true
	x, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "claude"})
	if err == nil {
		t.Fatal("expected failure")
	}
	if x.Status != store.StatusError || len(fb.state) != 0 {
		t.Fatalf("not cleaned: %+v %v", x, fb.state)
	}
	if _, err := os.Stat(filepath.Dir(x.ClonePath)); !os.IsNotExist(err) {
		t.Fatal("session dir left behind")
	}
}

func TestReconcile(t *testing.T) {
	ctx := context.Background()
	m, fb, _ := setup(t, 8)
	a, _, _ := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell"})
	b, _, _ := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell"})
	fb.set(a.ContainerName, "exited")
	fb.Remove(ctx, b.ContainerName)
	// an orphan of this instance and a container of another instance
	fb.state["brine-s-aaaaaaaaaaaa"] = env.Container{Name: "brine-s-aaaaaaaaaaaa", State: "running", Instance: m.instance}
	fb.state["brine-s-bbbbbbbbbbbb"] = env.Container{Name: "brine-s-bbbbbbbbbbbb", State: "running", Instance: "i-other"}
	// Vicent's container is no session, and outlives restarts.
	fb.state["brine-a-cccccccccccc"] = env.Container{Name: "brine-a-cccccccccccc", State: "paused", Instance: m.instance}

	rep, err := m.Reconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(rep.MarkedStopped) != "[api-1]" || fmt.Sprint(rep.MarkedMissing) != "[api-2]" || fmt.Sprint(rep.RemovedOrphans) != "[brine-s-aaaaaaaaaaaa]" {
		t.Fatalf("report: %+v", rep)
	}
	if _, ok := fb.state["brine-s-bbbbbbbbbbbb"]; !ok {
		t.Fatal("removed another instance's container")
	}
	if c, ok := fb.state["brine-a-cccccccccccc"]; !ok || c.State != "paused" {
		t.Fatalf("touched the app's container: %+v", c)
	}
}

func TestSpareClones(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	st, err := store.Open(filepath.Join(data, "brine.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := New(st, newFake(), gitx.New(), Config{DataDir: data, Image: "brine-base:test", Spares: 1})
	src := gitRepo(t)
	p, err := m.AddProject(ctx, src, "api")
	if err != nil {
		t.Fatal(err)
	}
	m.WaitSpares()

	x, tm, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell"})
	if err != nil || !tm.FromSpare {
		t.Fatalf("expected spare: %+v %v", tm, err)
	}
	if b, _ := exec.Command("git", "-C", x.ClonePath, "branch", "--show-current").Output(); string(b) != "brine/api-1\n" {
		t.Fatalf("branch = %q", b)
	}
	m.WaitSpares()

	// The host moves on: the spare is stale and must not be used.
	cmd := exec.Command("git", "-c", "user.name=T", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "next")
	cmd.Dir = src
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	y, tm, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell"})
	if err != nil || tm.FromSpare {
		t.Fatalf("stale spare used: %+v %v", tm, err)
	}
	head := func(dir string) string {
		b, _ := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
		return string(b)
	}
	if head(y.ClonePath) != head(src) {
		t.Fatal("fresh clone is not at host HEAD")
	}
	m.WaitSpares()
	_ = p

	if n := m.DropSpares(); n != 1 {
		t.Fatalf("dropped %d spares, want 1", n)
	}
	if left, _ := filepath.Glob(filepath.Join(data, "spares", p.ID, "*")); len(left) != 0 {
		t.Fatalf("spares left on disk: %v", left)
	}
	if _, tm, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell"}); err != nil || tm.FromSpare {
		t.Fatalf("after dropping: %+v %v", tm, err)
	}
	m.WaitSpares()
	if n := m.DropSpares(); n != 1 {
		t.Fatalf("spares not refilled after a new session: %d", n)
	}

	// WarmUp wipes leftovers and refills.
	junk := filepath.Join(data, "spares", "p-x", "c-junk")
	os.MkdirAll(junk, 0o700)
	if err := m.WarmUp(ctx); err != nil {
		t.Fatal(err)
	}
	m.WaitSpares()
	if _, err := os.Stat(junk); !os.IsNotExist(err) {
		t.Fatal("WarmUp kept leftovers")
	}
}

type recorder struct {
	mu  sync.Mutex
	evs []string
}

func (r *recorder) Publish(typ string, data any) events.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := typ
	if v, ok := data.(View); ok {
		s += ":" + v.Name + ":" + v.Status + ":" + v.Project
	}
	r.evs = append(r.evs, s)
	return events.Event{}
}

func TestEventsFollowLifecycle(t *testing.T) {
	ctx := context.Background()
	m, _, _ := setup(t, 8)
	rec := &recorder{}
	m.SetEvents(rec)
	x, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell"})
	if err != nil {
		t.Fatal(err)
	}
	m.Do(ctx, x.Name, Pause)
	m.Delete(ctx, x.Name, DeletePurge)
	want := []string{
		"session.updated:api-1:creating:api",
		"session.updated:api-1:running:api",
		"session.updated:api-1:paused:api",
		"session.deleted",
	}
	if fmt.Sprint(rec.evs) != fmt.Sprint(want) {
		t.Fatalf("events:\n got %v\nwant %v", rec.evs, want)
	}
}

type fakeCreds struct{ calls int }

func (c *fakeCreds) Launch(_ context.Context, cli string) (env.Launch, error) {
	c.calls++
	if cli != "claude" {
		return env.Launch{AuthMode: "none"}, nil
	}
	return env.Launch{AuthMode: "subscription", Secrets: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-BRINECANARY"}}, nil
}

func (c *fakeCreds) Mounts(cli string) []env.Mount {
	if cli == "codex" {
		return []env.Mount{{Source: "/tmp/brine-test-codex", Target: env.HomeDir + "/.codex"}}
	}
	return nil
}

func TestCredentialsOnStdinOnly(t *testing.T) {
	ctx := context.Background()
	m, fb, data := setup(t, 8)
	creds := &fakeCreds{}
	m.SetCredentials(creds)

	x, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	// The token reaches brine-launch's stdin and nothing else.
	var sawStdin bool
	for i, c := range fb.execs {
		if strings.Contains(strings.Join(c, " "), "BRINECANARY") {
			t.Fatalf("token in exec argv: %v", c)
		}
		if slices.Contains(c, "start") && fb.stdins[i] == "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-BRINECANARY\n" {
			sawStdin = true
		}
	}
	if !sawStdin {
		t.Fatalf("token not on stdin: %q", fb.stdins)
	}
	spec := fb.specs[x.ContainerName]
	args, _ := env.CreateArgs(spec, false, false)
	if strings.Contains(strings.Join(args, " "), "BRINECANARY") {
		t.Fatal("token in the container spec")
	}
	got, _ := m.Get(ctx, x.ID)
	if got.AuthMode != "subscription" {
		t.Fatalf("auth mode %q", got.AuthMode)
	}
	// Claude's first-run screen is marked done; the file holds no secret.
	b, err := os.ReadFile(filepath.Join(data, "sessions", x.ID, "home", ".claude.json"))
	if err != nil || !strings.Contains(string(b), "hasCompletedOnboarding") || strings.Contains(string(b), "BRINECANARY") {
		t.Fatalf("claude.json: %s %v", b, err)
	}

	// A restart asks for the credentials again (the CLI starts fresh).
	before := creds.calls
	if _, err := m.Do(ctx, x.Name, Stop); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Do(ctx, x.Name, Start); err != nil {
		t.Fatal(err)
	}
	if creds.calls != before+1 {
		t.Fatalf("credentials asked %d times on restart", creds.calls-before)
	}

	// Codex sessions get the sign-in folder mounted.
	y, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if ms := fb.specs[y.ContainerName].Mounts; len(ms) != 3 || ms[2].Target != env.HomeDir+"/.codex" {
		t.Fatalf("codex mounts: %+v", ms)
	}
}
