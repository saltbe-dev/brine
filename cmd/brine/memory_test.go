package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LucasUltremare/brine/internal/chip"
	"github.com/LucasUltremare/brine/internal/memory"
	"github.com/LucasUltremare/brine/internal/saltbe"
	"github.com/LucasUltremare/brine/internal/store"
)

type chipAccount struct{ p saltbe.Profile }

func (a chipAccount) Enabled() bool                                   { return true }
func (a chipAccount) Profile(context.Context) (saltbe.Profile, bool)  { return a.p, true }
func (a chipAccount) Refresh(context.Context) (saltbe.Profile, error) { return a.p, nil }
func (a chipAccount) AccessToken(context.Context) (string, error)     { return "at-test", nil }

// A coding session's brief comes from Chip while it is active, and never
// from Brine's own memory then, even when Chip cannot give it.
func TestSessionBriefNeverFallsBack(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "brine.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	sw := &memory.Switch{Settings: st, Path: filepath.Join(t.TempDir(), "memory.db")}
	t.Cleanup(func() { sw.Close() })
	_ = st.SetSetting(ctx, memory.SettingEnabled, "true")
	_ = st.SetSetting(ctx, memory.SettingBrief, "true")
	ms, err := sw.Store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ms.Write(ctx, memory.WriteRequest{ProjectID: "p-1", ProjectName: "api", Kind: memory.KindDecision,
		Author: memory.AuthorUser, Body: "Brine's own note: use chi for routing"}); err != nil {
		t.Fatal(err)
	}

	var offline atomic.Bool
	var wrote []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && !offline.Load() {
			b, _ := io.ReadAll(r.Body)
			wrote = append(wrote, r.URL.Path+" "+string(b))
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer at-test" {
			w.WriteHeader(401)
			return
		}
		if offline.Load() {
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":"vault_offline","message":"vault_offline: the vault is offline"}`))
			return
		}
		if r.URL.Path == "/api/v1/memory/brief" && r.URL.Query().Get("project") == "p-1" {
			_, _ = w.Write([]byte(`{"on":true,"brief":"Chip's note: the build needs Go 1.27"}`))
			return
		}
		w.WriteHeader(404)
	}))
	t.Cleanup(srv.Close)
	chipOn := &settingsMap{m: map[string]string{chip.SettingEnabled: "true"}}
	svc := &chip.Service{Server: srv.URL, Settings: chipOn,
		Account: chipAccount{p: saltbe.Profile{Scopes: []string{saltbe.ScopeChip}, Products: []string{"chip"}}}}
	tm := taskMemory{sw: sw, chip: svc}
	x := store.Session{ID: "s-1", Name: "fix-build", ProjectID: "p-1", CLI: "codex"}

	if !tm.MemoryOn(ctx) {
		t.Fatal("memory off with Chip on")
	}
	if b := tm.SessionBrief(ctx, x); b != "Chip's note: the build needs Go 1.27" {
		t.Fatalf("Chip's brief: %q", b)
	}
	offline.Store(true)
	if b := tm.SessionBrief(ctx, x); b != "" {
		t.Fatalf("Chip offline, brief %q", b)
	}

	// A finished task's note goes to Chip (its project registered first),
	// not to Brine's memory.
	offline.Store(false)
	tm.TaskReviewed(ctx, store.Task{ID: "t-1", ProjectID: "p-1", SessionID: "s-1", Title: "Bump Go"}, "Go 1.27 now")
	if len(wrote) != 2 || !strings.HasPrefix(wrote[0], "/api/v1/projects ") || !strings.HasPrefix(wrote[1], "/api/v1/memory ") ||
		!strings.Contains(wrote[1], `"author":"task"`) {
		t.Fatalf("task note: %q", wrote)
	}
	if hits, _ := ms.Search(ctx, memory.Query{Text: "Bump Go"}); len(hits) != 0 {
		t.Fatalf("written to Brine's memory: %+v", hits)
	}

	// Chip turned off: Brine's own memory, as before.
	chipOn.m[chip.SettingEnabled] = ""
	if b := tm.SessionBrief(ctx, x); !strings.Contains(b, "Brine's own note") {
		t.Fatalf("Brine's brief: %q", b)
	}
	_ = st.SetSetting(ctx, memory.SettingEnabled, "")
	if tm.MemoryOn(ctx) || tm.SessionBrief(ctx, x) != "" {
		t.Fatal("memory off, still a brief")
	}
}

type settingsMap struct{ m map[string]string }

func (s *settingsMap) Setting(_ context.Context, k string) (string, bool, error) {
	v, ok := s.m[k]
	return v, ok, nil
}
func (s *settingsMap) SetSetting(_ context.Context, k, v string) error {
	s.m[k] = v
	return nil
}
