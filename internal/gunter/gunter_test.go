package gunter

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/execx"
	"github.com/LucasUltremare/brine/internal/store"
)

// ---------- fakes

type fakeSettings struct {
	mu sync.Mutex
	m  map[string]string
}

func (f *fakeSettings) Setting(_ context.Context, k string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[k]
	return v, ok, nil
}

func (f *fakeSettings) SetSetting(_ context.Context, k, v string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil {
		f.m = map[string]string{}
	}
	f.m[k] = v
	return nil
}

type fakeSecrets struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (f *fakeSecrets) Get(_ context.Context, k string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[k]
	if !ok {
		return nil, store.ErrNotFound
	}
	return v, nil
}

func (f *fakeSecrets) Put(_ context.Context, k string, v []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil {
		f.m = map[string][]byte{}
	}
	f.m[k] = v
	return nil
}

func (f *fakeSecrets) Delete(_ context.Context, k string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.m, k)
	return nil
}

// fakeGunter is Gunter's HTTP API, as much as the bridge uses.
type fakeGunter struct {
	t       *testing.T
	mu      sync.Mutex
	ok      bool
	down    bool
	admin   string
	httpTok string

	approvals []Approval
	decided   map[string]bool
	requests  []Request
	answers   map[string]Answer
	doneJob   string
	doneNote  string
	doneCode  int    // status of /done (0: 200)
	doneState string // job status /done answers
	approved  []string
	cancelled []string
	modes     map[string]string
	mcpAuth   []string
	mcpCookie []string
}

func newFakeGunter(t *testing.T) (*fakeGunter, *httptest.Server) {
	g := &fakeGunter{t: t, ok: true, decided: map[string]bool{}, answers: map[string]Answer{}, modes: map[string]string{}}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	return g, srv
}

func (g *fakeGunter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.down {
		w.WriteHeader(500)
		return
	}
	if r.Host != Address {
		w.WriteHeader(403)
		_, _ = w.Write([]byte(`{"error":"bad Host or Origin"}`))
		return
	}
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(r.URL.Path, "/mcp/") {
		g.mcpAuth = append(g.mcpAuth, auth)
		g.mcpCookie = append(g.mcpCookie, r.Header.Get("Cookie"))
		if auth != "Bearer "+g.httpTok {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "x=1")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"server":"` + strings.TrimPrefix(r.URL.Path, "/mcp/") + `"}}`))
		return
	}
	if auth != "Bearer "+g.admin {
		w.WriteHeader(401)
		return
	}
	write := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	p := r.URL.Path
	switch {
	case p == "/v1/health":
		write(Health{OK: g.ok, Version: "v1.0.0"})
	case p == "/v1/approvals" && r.Method == http.MethodGet:
		var open []Approval
		for _, a := range g.approvals {
			if _, ok := g.decided[a.ID]; !ok {
				open = append(open, a)
			}
		}
		if open == nil {
			open = []Approval{}
		}
		write(open)
	case strings.HasPrefix(p, "/v1/approvals/"):
		var b struct {
			Approved bool   `json:"approved"`
			By       string `json:"by"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		g.decided[strings.TrimPrefix(p, "/v1/approvals/")] = b.Approved
		write(map[string]bool{"ok": true})
	case p == "/v1/requests" && r.Method == http.MethodGet:
		var open []Request
		for _, q := range g.requests {
			if _, ok := g.answers[q.ID]; !ok {
				open = append(open, q)
			}
		}
		if open == nil {
			open = []Request{}
		}
		write(open)
	case strings.HasPrefix(p, "/v1/requests/"):
		var a Answer
		_ = json.NewDecoder(r.Body).Decode(&a)
		g.answers[strings.TrimPrefix(p, "/v1/requests/")] = a
		write(map[string]bool{"ok": true})
	case p == "/v1/fix/mode":
		var b struct{ Mode string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		g.modes[r.URL.Query().Get("path")] = b.Mode
		write(map[string]bool{"ok": true})
	case strings.HasSuffix(p, "/done"):
		var b struct{ Note string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		g.doneJob, g.doneNote = strings.TrimSuffix(strings.TrimPrefix(p, "/v1/fix/"), "/done"), b.Note
		if g.doneCode != 0 {
			w.WriteHeader(g.doneCode)
			_, _ = w.Write([]byte(`{"error":"app unreachable"}`))
			return
		}
		write(Job{ID: g.doneJob, Status: g.doneState})
	case strings.HasSuffix(p, "/approve") && strings.HasPrefix(p, "/v1/fix/"):
		g.approved = append(g.approved, strings.TrimSuffix(strings.TrimPrefix(p, "/v1/fix/"), "/approve"))
		write(map[string]bool{"ok": true})
	case strings.HasSuffix(p, "/cancel"):
		g.cancelled = append(g.cancelled, strings.TrimSuffix(strings.TrimPrefix(p, "/v1/fix/"), "/cancel"))
		write(map[string]bool{"ok": true})
	default:
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":"unknown route"}`))
	}
}

type fixture struct {
	m        *Manager
	g        *fakeGunter
	settings *fakeSettings
	secrets  *fakeSecrets
	projects []store.Project
	events   []string
	emu      sync.Mutex
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	g, srv := newFakeGunter(t)
	f := &fixture{g: g, settings: &fakeSettings{}, secrets: &fakeSecrets{}}
	bin := filepath.Join(t.TempDir(), "gunter")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	addr := srv.Listener.Addr().String()
	f.m = New(Config{DataDir: t.TempDir(), Instance: "test", Image: "brine:test", EnvBin: bin,
		Settings: f.settings, Secrets: f.secrets,
		Projects: func(context.Context) ([]store.Project, error) { return f.projects, nil },
		Publish: func(typ string, _ any) {
			f.emu.Lock()
			f.events = append(f.events, typ)
			f.emu.Unlock()
		},
		Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Dial: func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", addr) }})
	admin, _ := f.m.token(context.Background(), secretAdmin)
	httpTok, _ := f.m.HTTPToken(context.Background())
	g.admin, g.httpTok = admin, httpTok
	return f
}

func (f *fixture) on(t *testing.T, project store.Project, mode string) {
	t.Helper()
	ctx := context.Background()
	f.projects = append(f.projects, project)
	_ = f.settings.SetSetting(ctx, SettingEnabled, "true")
	_ = f.settings.SetSetting(ctx, SettingProject+project.ID, mode)
}

// ---------- the on/off rule

func TestRouteFollowsTheRule(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	p := store.Project{ID: "p1", Name: "app", HostPath: "/srv/app"}
	f.projects = []store.Project{p}
	if err := f.m.PutServer(ctx, Server{Name: "github", Upstream: "https://api.example.com/mcp/"}, "", false); err != nil {
		t.Fatal(err)
	}

	// Off (the default): as without Gunter.
	names, err := f.m.Route(ctx, "p1")
	if names != nil || err != nil {
		t.Fatalf("off: %v %v", names, err)
	}
	// On, but off for the project: the same.
	_ = f.settings.SetSetting(ctx, SettingEnabled, "true")
	if names, err := f.m.Route(ctx, "p1"); names != nil || err != nil {
		t.Fatalf("project off: %v %v", names, err)
	}
	// On and healthy: the servers, through Gunter.
	_ = f.settings.SetSetting(ctx, SettingProject+"p1", ModeFind)
	if names, err := f.m.Route(ctx, "p1"); err != nil || len(names) != 1 || names[0] != "github" {
		t.Fatalf("on: %v %v", names, err)
	}
	// On and not ok: denied.
	f.g.mu.Lock()
	f.g.ok = false
	f.g.mu.Unlock()
	if _, err := f.m.Route(ctx, "p1"); !errors.Is(err, ErrDenied) {
		t.Fatalf("not ok: %v", err)
	}
	// On and not answering: denied.
	f.g.mu.Lock()
	f.g.ok, f.g.down = true, true
	f.g.mu.Unlock()
	if _, err := f.m.Route(ctx, "p1"); !errors.Is(err, ErrDenied) {
		t.Fatalf("down: %v", err)
	}
	// A passed check stands for a moment only; a failed one never does.
	f.g.mu.Lock()
	f.g.down = false
	f.g.mu.Unlock()
	if _, err := f.m.Route(ctx, "p1"); err != nil {
		t.Fatalf("back: %v", err)
	}
}

func TestProxyChecksTokenModeAndHealth(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.on(t, store.Project{ID: "p1", Name: "app", HostPath: "/srv/app"}, ModeFind)
	f.projects = append(f.projects, store.Project{ID: "p2", Name: "other", HostPath: "/srv/other"})
	if err := f.m.PutServer(ctx, Server{Name: "files", Command: []string{"mcp-server-filesystem", "/data"}}, "", false); err != nil {
		t.Fatal(err)
	}
	sessions := map[string]store.Session{
		"tok1": {ID: "s-1", ProjectID: "p1"},
		"tok2": {ID: "s-2", ProjectID: "p2"},
	}
	px := &Proxy{M: f.m, Session: func(_ context.Context, tok string) (store.Session, bool) {
		x, ok := sessions[tok]
		return x, ok
	}}
	call := func(tok, server string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, PathPrefix+server, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		r.Header.Set("Cookie", "brine=secret")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		px.ServeHTTP(w, r)
		return w
	}
	if w := call("", "files"); w.Code != 401 {
		t.Fatalf("no token: %d", w.Code)
	}
	if w := call("nope", "files"); w.Code != 401 {
		t.Fatalf("bad token: %d", w.Code)
	}
	if w := call("tok2", "files"); w.Code != 404 {
		t.Fatalf("project off: %d", w.Code)
	}
	if w := call("tok1", "other"); w.Code != 404 {
		t.Fatalf("unknown server: %d", w.Code)
	}
	w := call("tok1", "files")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"server":"files"`) {
		t.Fatalf("through Gunter: %d %s", w.Code, w.Body)
	}
	if w.Header().Get("Set-Cookie") != "" {
		t.Fatal("a cookie of Gunter's reached the session")
	}
	f.g.mu.Lock()
	auth, cookie := f.g.mcpAuth[len(f.g.mcpAuth)-1], f.g.mcpCookie[len(f.g.mcpCookie)-1]
	f.g.ok = false
	f.g.mu.Unlock()
	if auth != "Bearer "+f.g.httpTok || cookie != "" {
		t.Fatalf("Gunter got %q / %q", auth, cookie)
	}
	// Gunter on but not ok: denied, never sent elsewhere.
	time.Sleep(healthFresh + 100*time.Millisecond)
	if w := call("tok1", "files"); w.Code != 503 || !strings.Contains(w.Body.String(), "not reachable") {
		t.Fatalf("down: %d %s", w.Code, w.Body)
	}
}

// ---------- configuration

func TestBridgeJSONAndSecrets(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.on(t, store.Project{ID: "p1", Name: "app", HostPath: "/srv/app"}, ModeFix)
	f.projects = append(f.projects, store.Project{ID: "p2", Name: "etc", HostPath: "/etc"})
	_ = f.settings.SetSetting(ctx, SettingProject+"p2", ModeFind) // a system folder: never mounted
	if err := f.m.PutServer(ctx, Server{Name: "github", Upstream: "https://api.example.com/mcp/"}, "ghp_secret", false); err != nil {
		t.Fatal(err)
	}
	b, err := f.m.BridgeJSON(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["listen"] != Address {
		t.Fatalf("listen %v", cfg["listen"])
	}
	if s := string(b); strings.Contains(s, "ghp_secret") || !strings.Contains(s, `"upstream_bearer_env": "GUNTER_UP_GITHUB"`) {
		t.Fatalf("bridge.json: %s", s)
	}
	roots, _ := cfg["project_roots"].([]any)
	if len(roots) != 1 || roots[0] != "/srv/app" {
		t.Fatalf("roots %v", roots)
	}
	sec, err := f.m.secrets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sec["GUNTER_UP_GITHUB"] != "ghp_secret" || len(sec["GUNTER_ADMIN_TOKEN"]) < 32 || sec["GUNTER_ADMIN_TOKEN"] == sec["GUNTER_HTTP_TOKEN"] {
		t.Fatalf("secrets %v", len(sec))
	}
}

func TestServerValidation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	bad := []Server{
		{Name: "brine", Upstream: "https://x.example/mcp"},
		{Name: "a.b", Upstream: "https://x.example/mcp"},
		{Name: "-x", Upstream: "https://x.example/mcp"},
		{Name: "x", Upstream: "https://user:pw@x.example/mcp"},
		{Name: "x", Upstream: "ftp://x.example/mcp"},
		{Name: "x"},
		{Name: "x", Upstream: "https://x.example/mcp", Command: []string{"a"}},
	}
	for _, s := range bad {
		if err := f.m.PutServer(ctx, s, "", false); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%+v: %v", s, err)
		}
	}
	if err := f.m.PutServer(ctx, Server{Name: "files", Command: []string{"x"}}, "tok", false); !errors.Is(err, ErrBadRequest) {
		t.Errorf("token for a command: %v", err)
	}
	_ = f.m.PutServer(ctx, Server{Name: "a_b", Upstream: "https://x.example/mcp"}, "", false)
	if err := f.m.PutServer(ctx, Server{Name: "a-b", Upstream: "https://x.example/mcp"}, "", false); !errors.Is(err, ErrBadRequest) {
		t.Errorf("same variable: %v", err)
	}
	if err := f.m.DeleteServer(ctx, "a_b"); err != nil || len(f.m.Servers(ctx)) != 0 {
		t.Fatalf("delete: %v", err)
	}
}

func TestRootOK(t *testing.T) {
	for p, ok := range map[string]bool{
		"/srv/app": true, "/home/me/code/app": true, "/home/brine/code/app": true,
		"/": false, "/etc": false, "/usr/src/app": false, "/home": false, "/home/brine": false, "/tmp/x": false, "/srv/a,b": false, "relative": false,
	} {
		if got := RootOK(p) == nil; got != ok {
			t.Errorf("%s: %v", p, got)
		}
	}
}

// fakeBackend records what the manager asks of the runtime.
type fakeBackend struct {
	onExec  func(n int) // called with how many commands ran so far
	mu      sync.Mutex
	created []env.Spec
	execs   [][]string
	stdin   []string
	state   map[string]string
}

func (b *fakeBackend) Name() string                                       { return "fake" }
func (b *fakeBackend) Detect(context.Context) (env.Info, error)           { return env.Info{}, nil }
func (b *fakeBackend) ImagePresent(context.Context, string) (bool, error) { return true, nil }
func (b *fakeBackend) Create(_ context.Context, s env.Spec) error {
	if err := s.Validate(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.created = append(b.created, s)
	if b.state == nil {
		b.state = map[string]string{}
	}
	b.state[s.Name] = "running"
	return nil
}
func (b *fakeBackend) Exec(_ context.Context, _ string, argv []string, o env.ExecOpts) (execx.Result, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	in := ""
	if o.Stdin != nil {
		x, _ := io.ReadAll(o.Stdin)
		in = string(x)
	}
	b.execs = append(b.execs, argv)
	b.stdin = append(b.stdin, in)
	if b.onExec != nil {
		b.onExec(len(b.execs))
	}
	return execx.Result{Stdout: []byte("started\n")}, nil
}
func (b *fakeBackend) set(n, s string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state[n] = s
	return nil
}
func (b *fakeBackend) Pause(_ context.Context, n string) error   { return b.set(n, "paused") }
func (b *fakeBackend) Unpause(_ context.Context, n string) error { return b.set(n, "running") }
func (b *fakeBackend) Stop(_ context.Context, n string) error    { return b.set(n, "exited") }
func (b *fakeBackend) Start(_ context.Context, n string) error   { return b.set(n, "running") }
func (b *fakeBackend) Remove(_ context.Context, n string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.state, n)
	return nil
}
func (b *fakeBackend) List(context.Context) ([]env.Container, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []env.Container
	for n, s := range b.state {
		out = append(out, env.Container{Name: n, State: s})
	}
	return out, nil
}
func (b *fakeBackend) Stats(context.Context, []string) (map[string]env.Stats, error) { return nil, nil }
func (b *fakeBackend) AttachCommand(string) (string, []string, []string, error) {
	return "", nil, nil, nil
}
func (b *fakeBackend) RunCommand(env.Spec) (string, []string, []string, error) {
	return "", nil, nil, nil
}

func TestStartRunsGunterInItsOwnContainer(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	be := &fakeBackend{}
	f.m.cfg.Backend = be
	f.on(t, store.Project{ID: "p1", Name: "app", HostPath: "/srv/app"}, ModeFind)
	_ = f.m.PutServer(ctx, Server{Name: "github", Upstream: "https://api.example.com/mcp/"}, "ghp_secret", false)
	if err := f.m.start(ctx); err != nil {
		t.Fatal(err)
	}
	if f.m.getState() != StateReady {
		t.Fatalf("state %s", f.m.getState())
	}
	if len(be.created) != 1 {
		t.Fatalf("created %d", len(be.created))
	}
	sp := be.created[0]
	if sp.Labels[env.LabelApp] != "gunter" || !env.ValidName(sp.Name) {
		t.Fatalf("spec %+v", sp)
	}
	targets := map[string]bool{}
	for _, mt := range sp.Mounts {
		targets[mt.Target] = mt.ReadOnly
		if strings.Contains(mt.Source, "sock") || strings.Contains(mt.Source, "workspace") {
			t.Fatalf("mount %+v", mt)
		}
	}
	if ro, ok := targets["/srv/app"]; !ok || ro {
		t.Fatalf("project root %v", targets)
	}
	if !targets[binDir+"/gunter"] {
		t.Fatal("binary not read-only")
	}
	for k, v := range sp.Env {
		if strings.Contains(v, "ghp_secret") || strings.Contains(k, "TOKEN") {
			t.Fatalf("secret in the container's configuration: %s", k)
		}
	}
	in := be.stdin[len(be.stdin)-1]
	if !strings.Contains(in, "GUNTER_UP_GITHUB=ghp_secret") || !strings.Contains(in, "GUNTER_HTTP_TOKEN=") || !strings.Contains(in, "GUNTER_ADMIN_TOKEN=") {
		t.Fatal("tokens not on the launcher's stdin")
	}
	b, err := os.ReadFile(filepath.Join(f.m.Home(), ".gunter", "bridge.json"))
	if err != nil || strings.Contains(string(b), "ghp_secret") {
		t.Fatalf("bridge.json: %v", err)
	}
	if fi, _ := os.Stat(filepath.Join(f.m.Home(), ".gunter", "bridge.json")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	// Started again with the same configuration: nothing is made again.
	if err := f.m.start(ctx); err != nil || len(be.created) != 1 {
		t.Fatalf("again: %v %d", err, len(be.created))
	}
	// Another server: made again.
	_ = f.m.PutServer(ctx, Server{Name: "files", Command: []string{"x"}}, "", false)
	waitFor(t, func() bool { return !f.m.starting.Load() })
	if err := f.m.start(ctx); err != nil {
		t.Fatal(err)
	}
	if len(be.created) != 2 {
		t.Fatalf("not made again: %d", len(be.created))
	}
	// Off: the container goes.
	if err := f.m.SetEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.m.lookup(ctx); st != "" {
		t.Fatalf("still %s", st)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ---------- approvals

type fakeGate struct {
	mu    sync.Mutex
	asked []Question
	yes   bool
}

func (g *fakeGate) Ask(_ context.Context, q Question) (bool, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, q)
	return g.yes, "user", nil
}

func TestForwardApprovals(t *testing.T) {
	f := newFixture(t)
	f.on(t, store.Project{ID: "p1", Name: "app", HostPath: "/srv/app"}, ModeFind)
	f.m.setState(StateReady, "")
	f.g.approvals = []Approval{{ID: "a1", Kind: "call", Server: "github", Tool: "delete_repo", ArgsPreview: `{"repo":"<b>x</b>"}`,
		Reason: "unknown tool", Expires: time.Now().Add(time.Minute)}}
	gate := &fakeGate{yes: true}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.m.Forward(ctx, gate); close(done) }()
	waitFor(t, func() bool {
		f.g.mu.Lock()
		defer f.g.mu.Unlock()
		_, ok := f.g.decided["a1"]
		return ok
	})
	cancel()
	<-done
	if !f.g.decided["a1"] {
		t.Fatal("not approved")
	}
	q := gate.asked[0]
	if !strings.Contains(q.Untrusted, "delete_repo") || strings.Contains(q.Summary, "delete_repo") || q.Deadline.IsZero() {
		t.Fatalf("question %+v", q)
	}
}

// ---------- requests

func TestRequestsMemoryAndUnknown(t *testing.T) {
	f := newFixture(t)
	f.on(t, store.Project{ID: "p1", Name: "app", HostPath: "/srv/app"}, ModeFix)
	var got []string
	h := Hooks{Lesson: func(_ context.Context, pid, text string, tags []string) error {
		got = append(got, pid, text, strings.Join(tags, ","))
		return nil
	}}
	ctx := context.Background()
	payload, _ := json.Marshal(MemoryNote{Project: "/srv/app", Text: "IDOR fixed", Tags: []string{"gunter", "idor-lookup"}})
	if a := f.m.handle(ctx, h, Request{ID: "1", Kind: KindMemory, Payload: payload}); !a.OK {
		t.Fatalf("memory: %+v", a)
	}
	if strings.Join(got, "|") != "p1|IDOR fixed|gunter,idor-lookup" {
		t.Fatalf("lesson %v", got)
	}
	payload, _ = json.Marshal(MemoryNote{Project: "/elsewhere", Text: "x"})
	if a := f.m.handle(ctx, h, Request{ID: "2", Kind: KindMemory, Payload: payload}); a.OK {
		t.Fatal("unknown project accepted")
	}
	if a := f.m.handle(ctx, h, Request{ID: "3", Kind: "launch_missiles"}); a.OK || a.Error != "unsupported" {
		t.Fatalf("unknown kind: %+v", a)
	}
}

func TestServeAnswersEachRequestOnce(t *testing.T) {
	f := newFixture(t)
	f.on(t, store.Project{ID: "p1", Name: "app", HostPath: "/srv/app"}, ModeFix)
	f.m.setState(StateReady, "")
	f.g.requests = []Request{{ID: "r1", Kind: "nope"}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.m.Serve(ctx, Hooks{}); close(done) }()
	waitFor(t, func() bool {
		f.g.mu.Lock()
		defer f.g.mu.Unlock()
		_, ok := f.g.answers["r1"]
		return ok
	})
	cancel()
	<-done
	if a := f.g.answers["r1"]; a.OK || a.Error != "unsupported" {
		t.Fatalf("answer %+v", a)
	}
}

// A Gunter that dies as it starts (it read bridge.json too early) is run
// again, in the same container.
func TestStartRunsADeadGunterAgain(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	be := &fakeBackend{}
	f.m.cfg.Backend = be
	f.on(t, store.Project{ID: "p1", Name: "app", HostPath: "/srv/app"}, ModeFind)
	f.g.down = true
	be.onExec = func(n int) {
		if n == 2 { // the second launch is the one that stays up
			f.g.mu.Lock()
			f.g.down = false
			f.g.mu.Unlock()
		}
	}
	if err := f.m.start(ctx); err != nil {
		t.Fatal(err)
	}
	if f.m.getState() != StateReady || len(be.created) != 1 || len(be.execs) != 2 {
		t.Fatalf("state %s, %d containers, %d launches", f.m.getState(), len(be.created), len(be.execs))
	}
	if be.stdin[1] != be.stdin[0] || strings.Contains(strings.Join(be.execs[1], " "), "--restart") {
		t.Fatal("the second launch is not the same one")
	}
}

// Turning a project to "fix" reaches Gunter, with the admin token.
func TestSetProjectModeReachesGunter(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.m.cfg.Backend = &fakeBackend{}
	f.on(t, store.Project{ID: "p1", Name: "app", HostPath: "/srv/app"}, ModeOff)
	if err := f.m.SetProjectMode(ctx, "p1", ModeFix); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		f.g.mu.Lock()
		mode := f.g.modes["/srv/app"]
		f.g.mu.Unlock()
		if mode == ModeFix {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("Gunter never got the project's mode")
}

// Gunter's container outlives a Brine restart: the new Brine finds it ready
// (approvals and fixes wait for that state) without making it again.
func TestRunningGunterIsReadyAfterABrineRestart(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	be := &fakeBackend{}
	f.m.cfg.Backend = be
	f.on(t, store.Project{ID: "p1", Name: "app", HostPath: "/srv/app"}, ModeFind)
	if err := f.m.start(ctx); err != nil {
		t.Fatal(err)
	}
	again := New(f.m.cfg)
	again.tick(ctx)
	for range 100 {
		if again.getState() == StateReady {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if again.getState() != StateReady || len(be.created) != 1 {
		t.Fatalf("state %s, %d containers", again.getState(), len(be.created))
	}
}
