package chip

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/saltbe"
)

var ctx = context.Background()

// fakeChip is a small Chip server: projects, keys, /mcp and memory, each
// checking its bearer as Chip does.
type fakeChip struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	token    string          // the Saltbe access token it accepts
	keys     map[string]bool // live keys
	made     int
	projects map[string]string
	offline  bool
	notes    []map[string]any
	calls    []string
}

func newFakeChip(t *testing.T) *fakeChip {
	f := &fakeChip{t: t, token: "at-ok", keys: map[string]bool{}, projects: map[string]string{}}
	mux := http.NewServeMux()
	account := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			ok := r.Header.Get("Authorization") == "Bearer "+f.token
			offline := f.offline
			f.mu.Unlock()
			if !ok {
				w.WriteHeader(401)
				_, _ = w.Write([]byte(`{"error":"that Saltbe token is not valid for Chip"}`))
				return
			}
			if offline && strings.HasPrefix(r.URL.Path, "/api/v1/memory") {
				w.WriteHeader(503)
				_, _ = w.Write([]byte(`{"error":"vault_offline","message":"start chip-vault"}`))
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("POST /api/v1/projects", account(func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			ID, Name string
			Ensure   bool
		}
		_ = json.NewDecoder(r.Body).Decode(&p)
		f.mu.Lock()
		f.projects[p.ID] = p.Name
		f.mu.Unlock()
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{}`))
	}))
	mux.HandleFunc("POST /api/v1/keys", account(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Project, Label string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		defer f.mu.Unlock()
		if _, ok := f.projects[in.Project]; !ok || in.Label != "Brine" {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"no such project"}`))
			return
		}
		f.made++
		k := fmt.Sprintf("chip_k_%d_secret", f.made)
		f.keys[k] = true
		_, _ = fmt.Fprintf(w, `{"secret":%q}`, k)
	}))
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		var req struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		live, offline := f.keys[key], f.offline
		f.calls = append(f.calls, req.Method+" "+r.Header.Get("Mcp-Session-Id")+" "+string(req.Params))
		f.mu.Unlock()
		if !live {
			w.WriteHeader(401)
			return
		}
		if req.Method == "initialize" {
			w.Header().Set("Mcp-Session-Id", "s-1")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
			return
		}
		if offline {
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":"vault_offline"}`))
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}`))
	})
	mux.HandleFunc("POST /api/v1/memory", account(func(w http.ResponseWriter, r *http.Request) {
		var n map[string]any
		_ = json.NewDecoder(r.Body).Decode(&n)
		f.mu.Lock()
		f.notes = append(f.notes, n)
		f.mu.Unlock()
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{}`))
	}))
	mux.HandleFunc("GET /api/v1/memory/status", account(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"on":true}`))
	}))
	mux.HandleFunc("GET /api/v1/memory/brief", account(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"on":true,"brief":"the brief"}`))
	}))
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeChip) revoke() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = map[string]bool{}
}

type vaultMem struct {
	mu sync.Mutex
	m  map[string]string
}

func (v *vaultMem) Get(_ context.Context, k string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	s, ok := v.m[k]
	if !ok {
		return nil, errors.New("not found")
	}
	return []byte(s), nil
}
func (v *vaultMem) Put(_ context.Context, k string, b []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.m[k] = string(b)
	return nil
}
func (v *vaultMem) Delete(_ context.Context, k string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.m, k)
	return nil
}

func newClient(f *fakeChip) (*Client, *vaultMem) {
	v := &vaultMem{m: map[string]string{}}
	return &Client{Server: f.srv.URL, Secrets: v, Token: func(context.Context) (string, error) { return "at-ok", nil }}, v
}

var api = Project{ID: "p-api", Name: "api"}

// One key per project, made once, kept in the vault and reused.
func TestKeyIsMadeOnceAndKept(t *testing.T) {
	f := newFakeChip(t)
	c, v := newClient(f)
	for range 3 {
		out, err := c.Call(ctx, api, "claude", "memory_search", json.RawMessage(`{"query":"x"}`))
		if err != nil || out != "ok" {
			t.Fatalf("call: %q %v", out, err)
		}
	}
	if f.made != 1 || f.projects["p-api"] != "api" {
		t.Fatalf("keys made %d, projects %v", f.made, f.projects)
	}
	if !strings.HasPrefix(v.m["chip.key.p-api"], "chip_k_") {
		t.Fatalf("vault: %v", v.m)
	}
	// The CLI is named once, in the MCP session the calls then use.
	if !strings.Contains(f.calls[0], `"name":"claude"`) || !strings.HasPrefix(f.calls[1], "tools/call s-1 ") {
		t.Fatalf("calls: %q", f.calls)
	}
}

// A key revoked in Chip is replaced by a new one, once.
func TestRevokedKeyIsReplaced(t *testing.T) {
	f := newFakeChip(t)
	c, v := newClient(f)
	if _, err := c.Call(ctx, api, "codex", "memory_search", nil); err != nil {
		t.Fatal(err)
	}
	f.revoke()
	if _, err := c.Call(ctx, api, "codex", "memory_search", nil); err != nil {
		t.Fatal(err)
	}
	if f.made != 2 || v.m["chip.key.p-api"] != "chip_k_2_secret" {
		t.Fatalf("made %d, vault %v", f.made, v.m)
	}
}

func TestVaultOffline(t *testing.T) {
	f := newFakeChip(t)
	c, _ := newClient(f)
	f.offline = true
	if _, err := c.Call(ctx, api, "claude", "memory_search", nil); !errors.Is(err, ErrVaultOffline) {
		t.Fatalf("call: %v", err)
	}
	if err := c.WriteTaskNote(ctx, Note{Project: api, Title: "t"}); !errors.Is(err, ErrVaultOffline) {
		t.Fatalf("note: %v", err)
	}
	if h := c.Check(ctx); !h.Reachable || h.Vault != "offline" {
		t.Fatalf("check: %+v", h)
	}
	f.offline = false
	if h := c.Check(ctx); h.Vault != "online" {
		t.Fatalf("check: %+v", h)
	}
	f.srv.Close()
	if h := c.Check(ctx); h.Reachable || h.Vault != "unknown" {
		t.Fatalf("server down: %+v", h)
	}
}

func TestTaskNoteAndBrief(t *testing.T) {
	f := newFakeChip(t)
	c, _ := newClient(f)
	err := c.WriteTaskNote(ctx, Note{Project: api, Title: "Fix login", Body: "Fix login\n\nPinned authlib.", Files: []string{"auth/login.go"}})
	if err != nil {
		t.Fatal(err)
	}
	n := f.notes[0]
	if n["author"] != "task" || n["kind"] != "task" || n["project"] != "p-api" || !strings.Contains(n["body"].(string), "Files: auth/login.go") {
		t.Fatalf("note: %v", n)
	}
	if b, err := c.Brief(ctx, api); err != nil || b != "the brief" {
		t.Fatalf("brief: %q %v", b, err)
	}
}

func TestLesson(t *testing.T) {
	f := newFakeChip(t)
	c, _ := newClient(f)
	if err := c.WriteLesson(ctx, api, "Gunter: a security lesson", "IDOR fixed in 2 attempts", []string{"gunter", "security", "idor-lookup"}); err != nil {
		t.Fatal(err)
	}
	n := f.notes[0]
	tags, _ := n["tags"].([]any)
	if n["kind"] != "fix" || n["project"] != "p-api" || len(tags) != 3 || tags[2] != "idor-lookup" || n["body"] != "IDOR fixed in 2 attempts" {
		t.Fatalf("note: %v", n)
	}
}

// A refused Saltbe token is an error, never a fallback.
func TestBadTokenIsAnError(t *testing.T) {
	f := newFakeChip(t)
	c, _ := newClient(f)
	f.token = "other"
	if _, err := c.Call(ctx, api, "claude", "memory_search", nil); err == nil || !strings.Contains(err.Error(), "not valid") {
		t.Fatalf("got %v", err)
	}
}

func TestValidServer(t *testing.T) {
	for s, ok := range map[string]bool{
		"https://chip.saltbe.cloud": true, "http://127.0.0.1:7650": true, "http://localhost:7650": true,
		"http://chip.saltbe.cloud": false, "ftp://x": false, "https://u:p@chip.saltbe.cloud": false, "": false,
	} {
		if (ValidServer(s) == nil) != ok {
			t.Errorf("%q: %v", s, ValidServer(s))
		}
	}
	if ServerOr("") != DefaultServer || ServerOr("off") != "off" || ServerOr("http://127.0.0.1:1/") != "http://127.0.0.1:1" {
		t.Fatal("ServerOr")
	}
}

// The service is active only when turned on and the account has Chip.
type fakeAccount struct {
	p      saltbe.Profile
	signed bool
	reads  int
}

func (a *fakeAccount) Enabled() bool { return true }
func (a *fakeAccount) Profile(context.Context) (saltbe.Profile, bool) {
	return a.p, a.signed
}
func (a *fakeAccount) Refresh(context.Context) (saltbe.Profile, error) {
	a.reads++
	return a.p, nil
}
func (a *fakeAccount) AccessToken(context.Context) (string, error) { return "at-ok", nil }

type settingsMem struct{ m map[string]string }

func (s *settingsMem) Setting(_ context.Context, k string) (string, bool, error) {
	v, ok := s.m[k]
	return v, ok, nil
}
func (s *settingsMem) SetSetting(_ context.Context, k, v string) error {
	s.m[k] = v
	return nil
}

func TestServiceGate(t *testing.T) {
	f := newFakeChip(t)
	acc := &fakeAccount{signed: true, p: saltbe.Profile{Email: "a@example.test"}}
	now := time.Unix(0, 0)
	s := &Service{Server: f.srv.URL, Account: acc, Settings: &settingsMem{m: map[string]string{}},
		Secrets: &vaultMem{m: map[string]string{}}, now: func() time.Time { return now }}
	if !s.Available() || s.Active(ctx) {
		t.Fatal("off by default")
	}
	if err := s.SetWanted(ctx, true); err != nil {
		t.Fatal(err)
	}
	st := s.Status(ctx)
	if !st.Enabled || st.Scope || st.HasChip || st.Active || s.Active(ctx) {
		t.Fatalf("on, without the scope: %+v", st)
	}
	acc.p.Scopes = []string{"chip"}
	if st = s.Status(ctx); st.HasChip || st.Active || st.Health != nil {
		t.Fatalf("scope, no product: %+v", st)
	}
	acc.p.Products = []string{"chip"}
	now = now.Add(refreshEvery)
	st = s.Status(ctx)
	if !st.Active || !s.Active(ctx) || st.Health == nil || st.Health.Vault != "online" || acc.reads != 2 {
		t.Fatalf("active: %+v reads %d", st, acc.reads)
	}
	s.Note(ErrVaultOffline)
	if st = s.Status(ctx); st.Health.Vault != "offline" {
		t.Fatalf("noted offline: %+v", st.Health)
	}
	_ = s.SetWanted(ctx, false)
	if s.Active(ctx) {
		t.Fatal("still active when turned off")
	}
	var nilService *Service
	if nilService.Available() || nilService.Active(ctx) || nilService.Status(ctx).Available {
		t.Fatal("a nil service is available")
	}
}

// A key whose account lost Chip: Chip says so in plain text on /mcp.
func TestNoChipIsRecognised(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			http.Error(w, "this Saltbe account does not have Chip", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"secret":"chip_k_1_s"}`))
	}))
	t.Cleanup(srv.Close)
	c := &Client{Server: srv.URL, Secrets: &vaultMem{m: map[string]string{}}, Token: func(context.Context) (string, error) { return "at", nil }}
	if _, err := c.Call(ctx, api, "claude", "memory_search", nil); !errors.Is(err, ErrNoChip) {
		t.Fatalf("got %v", err)
	}
}

func TestOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://chip.saltbe.cloud":     "https://chip.saltbe.cloud",
		"https://chip.saltbe.cloud/":    "https://chip.saltbe.cloud",
		"http://127.0.0.1:7640":         "http://127.0.0.1:7640",
		"http://chip.example.com":       "",
		"off":                           "",
		"https://u:p@chip.saltbe.cloud": "",
	} {
		if got := Origin(in); got != want {
			t.Errorf("Origin(%q) = %q, want %q", in, got, want)
		}
	}
	s := &Service{Server: "off", Account: &fakeAccount{}}
	if s.FrameOrigin() != "" {
		t.Fatal("framed while off")
	}
	s.Server = DefaultServer
	if s.FrameOrigin() != "https://chip.saltbe.cloud" {
		t.Fatalf("frame origin %q", s.FrameOrigin())
	}
}
