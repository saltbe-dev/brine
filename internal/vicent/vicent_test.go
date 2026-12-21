package vicent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/execx"
	"github.com/LucasUltremare/brine/internal/update"
)

// elfOf holds a real Linux program per CPU: fakevicent, cross-built.
var elfOf = map[string][]byte{}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "vicent-test")
	if err != nil {
		panic(err)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		out := filepath.Join(dir, arch)
		cmd := exec.Command("go", "build", "-ldflags=-s -w", "-o", out, "github.com/LucasUltremare/brine/internal/vicent/fakevicent")
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
		if b, err := cmd.CombinedOutput(); err != nil {
			panic(string(b))
		}
		elfOf[arch], _ = os.ReadFile(out)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type entry struct {
	name string
	body []byte
	typ  byte
	link string
}

func tgz(t *testing.T, es ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range es {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o755, Size: int64(len(e.body)), Typeflag: typ, Linkname: e.link}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(e.body)
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

// releases is a fake GitHub: API and downloads.
type releases struct {
	mu       sync.Mutex
	tag      string // "" : no release (404)
	assets   map[string][]byte
	sums     string // SHA256SUMS ("" : computed)
	cut      bool   // the download stops half way
	stall    chan struct{}
	requests []string
}

func (r *releases) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.requests = append(r.requests, req.URL.Path)
		if req.Header.Get("Authorization") != "" {
			t.Errorf("a token reached %s", req.URL.Path)
		}
		if r.tag == "" {
			http.NotFound(w, req)
			return
		}
		if req.URL.Path == "/repos/"+Repo+"/releases/latest" {
			var as []string
			for n, b := range r.assets {
				as = append(as, fmt.Sprintf(`{"name":%q,"size":%d}`, n, len(b)))
			}
			fmt.Fprintf(w, `{"tag_name":%q,"assets":[%s]}`, r.tag, strings.Join(as, ","))
			return
		}
		name, ok := strings.CutPrefix(req.URL.Path, "/"+Repo+"/releases/download/"+r.tag+"/")
		if !ok {
			http.NotFound(w, req)
			return
		}
		if name == "SHA256SUMS" {
			if r.sums != "" {
				io.WriteString(w, r.sums)
				return
			}
			for n, b := range r.assets {
				s := sha256.Sum256(b)
				fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(s[:]), n)
			}
			return
		}
		b, ok := r.assets[name]
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(b)))
		if r.stall != nil {
			_, _ = w.Write(b[:len(b)/3])
			w.(http.Flusher).Flush()
			stall := r.stall
			r.mu.Unlock()
			select {
			case <-stall:
			case <-req.Context().Done():
			}
			r.mu.Lock()
			return
		}
		if r.cut {
			_, _ = w.Write(b[:len(b)/2])
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (r *releases) release(t *testing.T, version, arch string, es ...entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(es) == 0 {
		es = []entry{{name: "vicent_" + version + "_linux_" + arch + "/vicent", body: elfOf[arch]}}
	}
	r.tag = "v" + version
	r.assets = map[string][]byte{"vicent_" + version + "_linux_" + arch + ".tar.gz": tgz(t, es...)}
}

// fakeBackend plays the container runtime.
type fakeBackend struct {
	mu       sync.Mutex
	state    map[string]string
	specs    []env.Spec
	execs    [][]string
	stdins   []string
	cpu      float64
	procs    string
	healthy  bool
	busy     *bool // what /healthz says; nil: an older Vicent that does not say
	running  bool  // Vicent runs in the container
	launcher string
}

func (f *fakeBackend) Name() string                                       { return "fake" }
func (f *fakeBackend) Detect(context.Context) (env.Info, error)           { return env.Info{}, nil }
func (f *fakeBackend) ImagePresent(context.Context, string) (bool, error) { return true, nil }
func (f *fakeBackend) Create(_ context.Context, s env.Spec) error {
	if _, err := env.CreateArgs(s, false, false); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state[s.Name] = "running"
	f.specs = append(f.specs, s)
	f.running = false
	return nil
}
func (f *fakeBackend) Exec(_ context.Context, name string, argv []string, o env.ExecOpts) (execx.Result, error) {
	var in []byte
	if o.Stdin != nil {
		in, _ = io.ReadAll(o.Stdin)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, argv)
	f.stdins = append(f.stdins, string(in))
	if f.state[name] != "running" {
		return execx.Result{Code: 1, Stderr: []byte("container is not running")}, nil
	}
	switch argv[0] {
	case "brine-launch":
		if f.launcher == "old" {
			return execx.Result{Code: 2, Stderr: []byte("usage: brine-launch init | start")}, nil
		}
		if argv[2] == "stop" {
			f.running = false
			return execx.Result{}, nil
		}
		if f.running && !strings.Contains(strings.Join(argv, " "), "--restart") {
			return execx.Result{Stdout: []byte("running\n")}, nil
		}
		f.running = true
		return execx.Result{Stdout: []byte("started\n")}, nil
	case "curl":
		if f.healthy && f.running {
			if f.busy != nil {
				return execx.Result{Stdout: []byte(fmt.Sprintf(`{"ok":true,"busy":%t}`, *f.busy))}, nil
			}
			return execx.Result{Stdout: []byte(`{"ok":true}`)}, nil
		}
		return execx.Result{Code: 7}, nil
	case "ps":
		return execx.Result{Stdout: []byte(f.procs)}, nil
	}
	return execx.Result{Code: 127}, nil
}
func (f *fakeBackend) set(name, st string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.state[name]; !ok {
		return errors.New("no such container: " + name)
	}
	f.state[name] = st
	if st == "exited" {
		f.running = false
	}
	return nil
}
func (f *fakeBackend) Pause(_ context.Context, n string) error   { return f.set(n, "paused") }
func (f *fakeBackend) Unpause(_ context.Context, n string) error { return f.set(n, "running") }
func (f *fakeBackend) Stop(_ context.Context, n string) error    { return f.set(n, "exited") }
func (f *fakeBackend) Start(_ context.Context, n string) error   { return f.set(n, "running") }
func (f *fakeBackend) Remove(_ context.Context, n string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.state, n)
	f.running = false
	return nil
}
func (f *fakeBackend) List(context.Context) ([]env.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []env.Container
	for n, s := range f.state {
		out = append(out, env.Container{Name: n, State: s})
	}
	return out, nil
}
func (f *fakeBackend) Stats(_ context.Context, names []string) (map[string]env.Stats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return map[string]env.Stats{names[0]: {CPUPercent: f.cpu}}, nil
}
func (f *fakeBackend) AttachCommand(string) (string, []string, []string, error) {
	return "", nil, nil, nil
}
func (f *fakeBackend) RunCommand(env.Spec) (string, []string, []string, error) {
	return "", nil, nil, nil
}

// fakeCreds: Claude's account (connected), and the other CLIs' (other).
type fakeCreds struct {
	connected bool
	mu        sync.Mutex
	other     map[string]map[string]string // connected CLI -> its secrets
}

func (c *fakeCreds) Connected(_ context.Context, cli string) bool {
	if cli == "claude" {
		return c.connected
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.other[cli] != nil
}
func (c *fakeCreds) Launch(_ context.Context, cli string) (env.Launch, error) {
	if cli == "claude" {
		if !c.connected {
			return env.Launch{}, nil
		}
		// Another CLI's variable in Claude's launch never goes.
		return env.Launch{Secrets: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "tok-123", "OPENAI_API_KEY": "not-for-vicent"}}, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return env.Launch{Secrets: maps.Clone(c.other[cli])}, nil
}
func (c *fakeCreds) Mounts(cli string) []env.Mount {
	if cli == "codex" {
		return []env.Mount{{Source: "/data/accounts/codex", Target: "/home/brine/.codex"}}
	}
	return nil
}
func (c *fakeCreds) set(cli string, secrets map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.other == nil {
		c.other = map[string]map[string]string{}
	}
	if secrets == nil {
		delete(c.other, cli)
	} else {
		c.other[cli] = secrets
	}
}

type memSettings struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSettings) Setting(_ context.Context, k string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	return v, ok, nil
}
func (s *memSettings) SetSetting(_ context.Context, k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = v
	return nil
}

type harness struct {
	m    *Manager
	rel  *releases
	be   *fakeBackend
	cred *fakeCreds
	data string
	free uint64
}

func newHarness(t *testing.T, arch string, signed update.Signed) *harness {
	t.Helper()
	h := &harness{rel: &releases{}, be: &fakeBackend{state: map[string]string{}, healthy: true}, cred: &fakeCreds{connected: true},
		data: t.TempDir(), free: 8 << 30}
	srv := h.rel.serve(t)
	h.m = New(Config{DataDir: h.data, Instance: "i-test", Image: "brine-base:test", Backend: h.be, Creds: h.cred,
		Settings: &memSettings{m: map[string]string{}}, Arch: arch, HealthTimeout: 2 * time.Second,
		Fetcher:    &update.Fetcher{Repo: Repo, API: srv.URL, Download: srv.URL, UserAgent: "brine/test", Signed: signed},
		FreeMemory: func(context.Context) (uint64, bool) { return h.free, true }})
	return h
}

// install runs an install to its end.
func (h *harness) install(t *testing.T) Status {
	t.Helper()
	if err := h.m.Install(); err != nil {
		t.Fatal(err)
	}
	h.m.Wait()
	return h.m.Status(context.Background())
}

func (h *harness) leftovers(t *testing.T) {
	t.Helper()
	es, _ := filepath.Glob(filepath.Join(h.m.Dir(), ".install-*"))
	if len(es) > 0 {
		t.Fatalf("left behind: %v", es)
	}
}

func waitState(t *testing.T, m *Manager, want string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if m.getState() == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("state %q, want %q", m.getState(), want)
}

func TestInstallsTheRightRelease(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			h := newHarness(t, arch, nil)
			st := h.m.Status(context.Background())
			if st.State != StateAbsent || st.Installed {
				t.Fatalf("before: %+v", st)
			}
			if len(h.be.specs) != 0 || len(h.rel.requests) != 0 {
				t.Fatal("something happened before the person asked")
			}
			h.rel.release(t, "1.2.3", arch)
			h.m.CheckRelease(true)
			for i := 0; h.m.Status(context.Background()).Release == "checking" && i < 200; i++ {
				time.Sleep(10 * time.Millisecond)
			}
			st = h.m.Status(context.Background())
			if st.Release != "available" || st.ReleaseVersion != "1.2.3" || st.ReleaseSize == 0 {
				t.Fatalf("release: %+v", st)
			}
			st = h.install(t)
			if st.Install == nil || st.Install.Phase != "done" || st.Install.Done != st.Install.Total || st.Version != "1.2.3" || !st.Installed {
				t.Fatalf("after: %+v %+v", st, st.Install)
			}
			b, _ := os.ReadFile(filepath.Join(h.m.Dir(), "vicent"))
			if !bytes.Equal(b, elfOf[arch]) {
				t.Fatal("not the release's binary")
			}
			h.leftovers(t)
			waitState(t, h.m, StateReady) // it opens by itself
		})
	}
}

func TestInstallRefusesWhatItShould(t *testing.T) {
	cases := map[string]func(t *testing.T, h *harness){
		"bad checksum": func(t *testing.T, h *harness) {
			h.rel.release(t, "1.0.0", "amd64")
			h.rel.sums = strings.Repeat("0", 64) + "  vicent_1.0.0_linux_amd64.tar.gz\n"
		},
		"cut download": func(t *testing.T, h *harness) {
			h.rel.release(t, "1.0.0", "amd64")
			h.rel.cut = true
		},
		"another CPU's binary": func(t *testing.T, h *harness) {
			h.rel.release(t, "1.0.0", "amd64", entry{name: "vicent", body: elfOf["arm64"]})
		},
		"not a program": func(t *testing.T, h *harness) {
			h.rel.release(t, "1.0.0", "amd64", entry{name: "vicent", body: []byte("#!/bin/sh\necho hi\n")})
		},
		"path out of the folder": func(t *testing.T, h *harness) {
			h.rel.release(t, "1.0.0", "amd64", entry{name: "vicent", body: elfOf["amd64"]},
				entry{name: "../../../escape", body: []byte("x")})
		},
		"absolute path": func(t *testing.T, h *harness) {
			h.rel.release(t, "1.0.0", "amd64", entry{name: "/etc/vicent", body: elfOf["amd64"]})
		},
		"symlink": func(t *testing.T, h *harness) {
			h.rel.release(t, "1.0.0", "amd64", entry{name: "vicent", typ: tar.TypeSymlink, link: "/bin/sh"})
		},
		"no binary": func(t *testing.T, h *harness) {
			h.rel.release(t, "1.0.0", "amd64", entry{name: "README", body: []byte("x")})
		},
		"no release": func(t *testing.T, h *harness) {},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, "amd64", nil)
			setup(t, h)
			st := h.install(t)
			if st.Installed || st.Install == nil || st.Install.Phase != "failed" || st.State != StateAbsent {
				t.Fatalf("%+v %+v", st, st.Install)
			}
			if strings.Contains(st.Install.Error, h.data) {
				t.Errorf("error names a local path: %q", st.Install.Error)
			}
			if _, err := os.Stat(filepath.Join(h.data, "escape")); err == nil {
				t.Fatal("a file escaped")
			}
			h.leftovers(t)
			if len(h.be.specs) != 0 {
				t.Fatal("a container was made")
			}
			// Retry after the failure: a good release installs.
			h.rel.mu.Lock()
			h.rel.sums, h.rel.cut = "", false
			h.rel.mu.Unlock()
			h.rel.release(t, "1.0.1", "amd64")
			if st := h.install(t); !st.Installed || st.Version != "1.0.1" {
				t.Fatalf("retry: %+v %+v", st, st.Install)
			}
			waitState(t, h.m, StateReady)
		})
	}
}

func TestInstallCancel(t *testing.T) {
	h := newHarness(t, "amd64", nil)
	h.rel.release(t, "1.0.0", "amd64")
	h.rel.stall = make(chan struct{})
	defer close(h.rel.stall)
	if err := h.m.Install(); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Install(); !errors.Is(err, ErrBusy) {
		t.Fatalf("second install: %v", err)
	}
	for i := 0; i < 200; i++ {
		if st := h.m.Status(context.Background()); st.State == StateInstalling && st.Install.Done > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	st := h.m.Status(context.Background())
	if st.State != StateInstalling || st.Install.Done == 0 || st.Install.Total == 0 || st.Install.Done >= st.Install.Total {
		t.Fatalf("progress: %+v %+v", st, st.Install)
	}
	h.m.Cancel()
	st = h.m.Status(context.Background())
	if st.Installed || st.Install != nil || st.State != StateAbsent {
		t.Fatalf("after cancel: %+v", st)
	}
	h.leftovers(t)
}

// fakeSigned reads a private repository: the API answers 404 without it.
type fakeSigned struct {
	rel *releases
	srv string
	err error
}

func (f *fakeSigned) LatestTag(context.Context, string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	return f.rel.tag, nil
}
func (f *fakeSigned) Subjects(context.Context, string, string, string) ([]string, error) {
	return nil, nil
}
func (f *fakeSigned) DownloadRelease(ctx context.Context, repo, tag string, files ...string) (string, error) {
	dir, _ := os.MkdirTemp("", "signed-")
	for _, n := range files {
		f.rel.mu.Lock()
		b, ok := f.rel.assets[n]
		f.rel.mu.Unlock()
		if n == "SHA256SUMS" {
			for name, a := range f.rel.assets {
				s := sha256.Sum256(a)
				b = append(b, []byte(hex.EncodeToString(s[:])+"  "+name+"\n")...)
			}
			ok = true
		}
		if !ok {
			return "", errors.New("release asset not found")
		}
		_ = os.WriteFile(filepath.Join(dir, n), b, 0o600)
	}
	return dir, nil
}

func TestPrivateRepository(t *testing.T) {
	// No access: the page says "Coming soon", no error.
	h := newHarness(t, "amd64", nil)
	h.m.cfg.Fetcher.Signed = &fakeSigned{rel: h.rel, err: errors.New("HTTP 404: Not Found")}
	h.m.CheckRelease(true)
	for i := 0; h.m.Status(context.Background()).Release == "checking" && i < 200; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if st := h.m.Status(context.Background()); st.Release != "none" {
		t.Fatalf("no access: %+v", st)
	}
	// With access through the sign-in: the public API still answers 404.
	pub := newHarness(t, "amd64", nil)
	priv := &releases{}
	priv.release(t, "2.0.0", "amd64")
	pub.m.cfg.Fetcher.Signed = &fakeSigned{rel: priv}
	if st := pub.install(t); !st.Installed || st.Version != "2.0.0" {
		t.Fatalf("private install: %+v %+v", st, st.Install)
	}
	waitState(t, pub.m, StateReady)
}

func TestStartsIsolatedWithTheClaudeAccount(t *testing.T) {
	h := newHarness(t, "amd64", nil)
	h.rel.release(t, "1.0.0", "amd64")
	h.install(t)
	waitState(t, h.m, StateReady)
	h.be.mu.Lock()
	sp := h.be.specs[0]
	stdin := strings.Join(h.be.stdins, "")
	h.be.mu.Unlock()
	if sp.Name != h.m.Container() || !env.IsAppName(sp.Name) || sp.Labels[env.LabelApp] != "vicent" || sp.Labels[env.LabelSession] != "" {
		t.Fatalf("spec: %+v", sp)
	}
	if sp.Limits != env.DefaultLimits {
		t.Errorf("limits %+v", sp.Limits)
	}
	args, _ := env.CreateArgs(sp, false, false)
	joined := strings.Join(args, " ")
	for _, want := range []string{"--cap-drop ALL", "--read-only", "no-new-privileges", "src=" + h.m.Bin() + ",dst=/opt/vicent/bin/vicent,readonly",
		"src=" + h.m.Home() + ",dst=/home/brine"} {
		if !strings.Contains(joined, want) {
			t.Errorf("run args lack %q: %s", want, joined)
		}
	}
	if !strings.Contains(stdin, "CLAUDE_CODE_OAUTH_TOKEN=tok-123") || strings.Contains(stdin, "OPENAI") {
		t.Errorf("stdin: what reaches Vicent: %q", strings.ReplaceAll(stdin, "tok-123", "…"))
	}
	if strings.Contains(joined, "tok-123") || strings.Contains(joined, h.m.Secret()) {
		t.Fatal("a secret is on the command line")
	}
	if len(h.m.Secret()) < 32 || !strings.Contains(stdin, "VICENT_EMBED_SECRET="+h.m.Secret()) {
		t.Fatal("no secret for this run")
	}
	fi, err := os.Stat(h.m.secretFile())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("secret file: %v %v", fi, err)
	}

	// Brine restarts: a new manager finds Vicent running, keeps its secret.
	first := h.m.Secret()
	m2 := New(h.m.cfg)
	m2.Sync(context.Background())
	waitState(t, m2, StateReady)
	if m2.Secret() != first {
		t.Fatal("a restart of Brine changed the running Vicent's secret")
	}
	// A restart of Vicent gives a new one.
	if err := m2.Restart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m2.Secret() == first || m2.Secret() == "" {
		t.Fatal("same secret after a restart")
	}
}

func TestPausesWhenIdleNeverAtWork(t *testing.T) {
	h := newHarness(t, "amd64", nil)
	h.rel.release(t, "1.0.0", "amd64")
	h.install(t)
	waitState(t, h.m, StateReady)
	h.m.cfg.IdleAfter = time.Millisecond
	ctx := context.Background()

	end := h.m.Track() // a tab has it open
	time.Sleep(5 * time.Millisecond)
	h.m.idleCheck(ctx)
	if h.m.getState() != StateReady {
		t.Fatal("paused while open")
	}
	end()
	time.Sleep(5 * time.Millisecond)
	h.be.procs = "docker-init\nbrine-launch\ntmux: server\nvicent\nclaude\n"
	h.m.idleCheck(ctx)
	if h.m.getState() != StateReady {
		t.Fatal("paused while Claude works")
	}
	h.be.procs = "vicent\nffmpeg\n"
	h.m.idleCheck(ctx)
	if h.m.getState() != StateReady {
		t.Fatal("paused while rendering")
	}
	h.be.procs, h.be.cpu = "vicent\nnode\n", 40
	h.m.idleCheck(ctx)
	if h.m.getState() != StateReady {
		t.Fatal("paused while busy")
	}
	h.be.cpu = 0.3
	h.m.idleCheck(ctx)
	if h.m.getState() != StatePaused || h.be.state[h.m.Container()] != "paused" {
		t.Fatalf("not paused: %s", h.m.getState())
	}
	// Opening it brings it back at once.
	if err := h.m.Wake(ctx); err != nil || h.be.state[h.m.Container()] != "running" || h.m.getState() != StateReady {
		t.Fatalf("wake: %v %s", err, h.m.getState())
	}
	// It stops answering: the tab offers a restart.
	h.be.mu.Lock()
	h.be.healthy = false
	h.be.mu.Unlock()
	h.m.idleCheck(ctx)
	if h.m.getState() != StateUnresponsive {
		t.Fatalf("state %s", h.m.getState())
	}
}

// Vicent says whether it is at work in /healthz; that is what counts, and
// what Brine sees from outside does not.
func TestBusyFromHealthz(t *testing.T) {
	h := newHarness(t, "amd64", nil)
	h.rel.release(t, "1.0.0", "amd64")
	h.install(t)
	waitState(t, h.m, StateReady)
	h.m.cfg.IdleAfter = time.Millisecond
	ctx := context.Background()
	yes, no := true, false

	h.be.mu.Lock()
	h.be.busy, h.be.procs, h.be.cpu = &yes, "vicent\n", 0
	h.be.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	h.m.idleCheck(ctx)
	if h.m.getState() != StateReady {
		t.Fatal("paused while Vicent says it is busy")
	}
	h.be.mu.Lock()
	h.be.busy, h.be.procs, h.be.cpu = &no, "vicent\nclaude\n", 40
	h.be.mu.Unlock()
	h.m.idleCheck(ctx)
	if h.m.getState() != StatePaused {
		t.Fatalf("not paused when Vicent says it is idle: %s", h.m.getState())
	}
}

// A Vicent in use that falls (its container removed or stopped, or Vicent
// itself gone) is noticed within a few seconds, and Restart brings it back.
func TestWatchNoticesAFall(t *testing.T) {
	h := newHarness(t, "amd64", nil)
	h.rel.release(t, "1.0.0", "amd64")
	h.install(t)
	waitState(t, h.m, StateReady)
	ctx := context.Background()
	curls := func() int {
		h.be.mu.Lock()
		defer h.be.mu.Unlock()
		n := 0
		for _, a := range h.be.execs {
			if a[0] == "curl" {
				n++
			}
		}
		return n
	}
	end := h.m.Track() // the tab is open

	// One miss is not a fall.
	h.be.mu.Lock()
	h.be.healthy = false
	h.be.mu.Unlock()
	h.m.watch(ctx)
	if h.m.getState() != StateReady {
		t.Fatal("one missed check made it unresponsive")
	}
	h.be.mu.Lock()
	h.be.healthy = true
	h.be.mu.Unlock()
	h.m.watch(ctx)
	h.m.watch(ctx)
	if h.m.getState() != StateReady {
		t.Fatal("misses that were not in a row counted")
	}

	// Its container goes (docker rm, a crash, a reboot of the runtime).
	_ = h.be.Remove(ctx, h.m.Container())
	h.m.watch(ctx)
	h.m.watch(ctx)
	if h.m.getState() != StateUnresponsive {
		t.Fatalf("state %s after the container went", h.m.getState())
	}
	if err := h.m.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if h.m.getState() != StateReady || h.be.state[h.m.Container()] != "running" {
		t.Fatalf("restart: %s %v", h.m.getState(), h.be.state)
	}

	// Vicent stops in a running container.
	h.be.mu.Lock()
	h.be.running = false
	h.be.mu.Unlock()
	h.m.watch(ctx)
	h.m.watch(ctx)
	if h.m.getState() != StateUnresponsive {
		t.Fatalf("state %s after Vicent stopped", h.m.getState())
	}
	if err := h.m.Restart(ctx); err != nil || h.m.getState() != StateReady {
		t.Fatalf("restart: %v %s", err, h.m.getState())
	}

	// Not in use: not asked.
	end()
	h.m.mu.Lock()
	h.m.last = time.Now().Add(-time.Hour)
	h.m.mu.Unlock()
	before := curls()
	h.m.watch(ctx)
	if curls() != before {
		t.Fatal("an idle Vicent was checked")
	}
}

func TestStartStates(t *testing.T) {
	h := newHarness(t, "amd64", nil)
	h.rel.release(t, "1.0.0", "amd64")
	h.cred.connected = false
	h.install(t)
	waitState(t, h.m, StateNoAccount)
	if len(h.be.specs) != 0 {
		t.Fatal("started without an account")
	}
	h.cred.connected, h.free = true, 100<<20
	if err := h.m.start(context.Background()); !errors.Is(err, ErrNotReady) || h.m.getState() != StateNoMemory {
		t.Fatalf("low memory: %v %s", err, h.m.getState())
	}
	h.free = 8 << 30
	h.be.launcher = "old"
	if err := h.m.start(context.Background()); !errors.Is(err, ErrNotReady) || h.m.getState() != StateOldImage {
		t.Fatalf("old image: %v %s", err, h.m.getState())
	}
	h.be.launcher = ""
	if err := h.m.start(context.Background()); err != nil || h.m.getState() != StateReady {
		t.Fatalf("start: %v %s", err, h.m.getState())
	}
}

func TestUpdateAndRemove(t *testing.T) {
	h := newHarness(t, "amd64", nil)
	h.rel.release(t, "1.0.0", "amd64")
	h.install(t)
	waitState(t, h.m, StateReady)
	ctx := context.Background()
	_ = os.WriteFile(filepath.Join(h.m.Home(), "project.json"), []byte("{}"), 0o600)

	h.rel.release(t, "1.1.0", "amd64")
	h.m.CheckRelease(true)
	for i := 0; i < 200 && !h.m.Status(ctx).Update; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if st := h.m.Status(ctx); !st.Update || st.Version != "1.0.0" {
		t.Fatalf("no update offered: %+v", st)
	}
	if h.m.Version() != "1.0.0" {
		t.Fatal("updated by itself")
	}
	if st := h.install(t); st.Version != "1.1.0" || st.Update {
		t.Fatalf("update: %+v", st)
	}
	waitState(t, h.m, StateReady)

	if err := h.m.Remove(ctx, true); err != nil {
		t.Fatal(err)
	}
	if h.m.Installed() || h.be.state[h.m.Container()] != "" || !exists(filepath.Join(h.m.Home(), "project.json")) {
		t.Fatal("remove the app: projects must stay, the rest go")
	}
	h.install(t)
	waitState(t, h.m, StateReady)
	if err := h.m.Remove(ctx, false); err != nil {
		t.Fatal(err)
	}
	if exists(h.m.Home()) || h.m.Installed() {
		t.Fatal("remove the app and the projects: the home stayed")
	}
}

func TestExternalBinary(t *testing.T) {
	h := newHarness(t, "amd64", nil)
	bin := filepath.Join(t.TempDir(), "vicent")
	_ = os.WriteFile(bin, elfOf["amd64"], 0o755)
	h.m.cfg.EnvBin = bin
	if st := h.m.Status(context.Background()); !st.Installed || !st.External {
		t.Fatalf("%+v", st)
	}
	if err := h.m.Install(); !errors.Is(err, ErrExternal) {
		t.Fatal(err)
	}
	if err := h.m.Remove(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if !exists(bin) {
		t.Fatal("removed the person's own binary")
	}
}
