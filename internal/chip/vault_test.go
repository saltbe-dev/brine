package chip

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/chipvault"
	"github.com/LucasUltremare/brine/internal/saltbe"
)

// lockedAccount is a fakeAccount the vault's goroutine may read.
type lockedAccount struct {
	mu sync.Mutex
	p  saltbe.Profile
}

func (a *lockedAccount) Enabled() bool { return true }
func (a *lockedAccount) Profile(context.Context) (saltbe.Profile, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.p, true
}
func (a *lockedAccount) Refresh(ctx context.Context) (saltbe.Profile, error) {
	p, _ := a.Profile(ctx)
	return p, nil
}
func (a *lockedAccount) AccessToken(context.Context) (string, error) { return "at-ok", nil }
func (a *lockedAccount) products(p ...string) {
	a.mu.Lock()
	a.p.Products = p
	a.mu.Unlock()
}

type lockedSettings struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *lockedSettings) Setting(_ context.Context, k string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	return v, ok, nil
}
func (s *lockedSettings) SetSetting(_ context.Context, k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = v
	return nil
}

func TestBrineIsTheVault(t *testing.T) {
	var replaced atomic.Bool
	var polls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case chipvault.PollPath:
			polls.Add(1)
			if r.Header.Get("Authorization") != "Bearer at-ok" {
				w.WriteHeader(401)
				return
			}
			if replaced.Load() {
				w.WriteHeader(409)
				_, _ = w.Write([]byte(`{"error":"replaced","message":"another chip-vault took over this account"}`))
				return
			}
			// Keep a sealed chunk, as Chip's server would.
			_ = json.NewEncoder(w).Encode(chipvault.Batch{Requests: []chipvault.Request{
				{ID: uint64(polls.Load()), Op: chipvault.OpPut, Blobs: []chipvault.Blob{{Ref: chipvault.Ref{Index: 0, Gen: 1}, Data: []byte("sealed")}}},
			}})
		default:
			_, _ = w.Write([]byte(`{"enabled":true,"vault":"online"}`))
		}
	}))
	t.Cleanup(srv.Close)
	acc := &lockedAccount{p: saltbe.Profile{Email: "a@example.test", Scopes: []string{"chip"}}}
	dir := filepath.Join(t.TempDir(), "chip-vault")
	s := &Service{Server: srv.URL, Account: acc, Settings: &lockedSettings{m: map[string]string{}},
		Secrets: &vaultMem{m: map[string]string{}}, VaultDir: dir}
	_ = s.SetWanted(ctx, true)

	// Chip Cloud: the notes are in Chip's cloud, Brine keeps nothing.
	acc.products("chip", "chip_cloud")
	if s.VaultWanted(ctx) || s.Status(ctx).Vault != nil {
		t.Fatal("a vault for a Chip Cloud account")
	}
	acc.products("chip")
	if !s.VaultWanted(ctx) {
		t.Fatal("no vault for a Chip account")
	}

	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { s.RunVault(rctx, 10*time.Millisecond); close(done) }()
	wait := func(state string) VaultStatus {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if v := s.Status(ctx).Vault; v != nil && v.State == state {
				return *v
			}
			if time.Now().After(deadline) {
				t.Fatalf("never %s: %+v", state, s.Status(ctx).Vault)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	v := wait("connected")
	if v.LastSync.IsZero() || v.Size == 0 {
		t.Fatalf("connected: %+v", v)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatal(fi, err)
	}

	// Another computer takes the notes over: Brine stops and says so.
	replaced.Store(true)
	wait("replaced")
	n := polls.Load()
	time.Sleep(50 * time.Millisecond)
	if polls.Load() != n {
		t.Fatal("kept polling after it was replaced")
	}
	// Turning Chip off and on brings the notes back here.
	replaced.Store(false)
	_ = s.SetWanted(ctx, false)
	if s.Status(ctx).Vault != nil {
		t.Fatal("a vault while Chip is off")
	}
	_ = s.SetWanted(ctx, true)
	wait("connected")

	// No product any more: the vault stops; what it keeps stays on disk.
	acc.products()
	s.Wake()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.vmu.Lock()
		running := s.vrun != nil
		s.vmu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("still running without the product")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(dir, "chunks", chipvault.Ref{Index: 0, Gen: 1}.Name())); err != nil {
		t.Fatal("the sealed notes were removed", err)
	}
	cancel()
	<-done
}
