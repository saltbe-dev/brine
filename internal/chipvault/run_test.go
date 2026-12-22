package chipvault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// fakeChip hands out batches in turn and records what the vault sent.
type fakeChip struct {
	mu      sync.Mutex
	batches [][]Request
	final   int    // status once the batches run out (0: empty batches)
	kind    string // its error
	fails   int    // first polls answered 500
	tokens  []string
	replies []Reply
	vaults  map[string]bool
	protos  []int
	mode    string // every batch's mode (ModeExport: the account may only export)
}

func (f *fakeChip) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != http.MethodPost || r.URL.Path != PollPath {
		w.WriteHeader(404)
		return
	}
	f.tokens = append(f.tokens, r.Header.Get("Authorization"))
	var p Poll
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil || p.Vault == "" || p.Session == "" {
		w.WriteHeader(400)
		return
	}
	if f.vaults == nil {
		f.vaults = map[string]bool{}
	}
	f.vaults[p.Vault] = true
	f.protos = append(f.protos, p.Proto)
	f.replies = append(f.replies, p.Replies...)
	if f.fails > 0 {
		f.fails--
		w.WriteHeader(500)
		return
	}
	if len(f.batches) > 0 {
		b := f.batches[0]
		f.batches = f.batches[1:]
		_ = json.NewEncoder(w).Encode(Batch{Requests: b, Mode: f.mode, ExportUntil: 1_900_000_000})
		return
	}
	if f.final != 0 {
		w.WriteHeader(f.final)
		fmt.Fprintf(w, `{"error":%q,"message":"stop"}`, f.kind)
		return
	}
	_ = json.NewEncoder(w).Encode(Batch{Requests: []Request{}})
}

func runner(t *testing.T, f *fakeChip, token func(context.Context) (string, error)) *Runner {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &Runner{Server: srv.URL, Store: s, VaultID: NewID(), Token: token, Retry: 5 * time.Millisecond}
}

func TestRunKeepsWhatChipSendsAndStopsWhenReplaced(t *testing.T) {
	f := &fakeChip{
		fails: 1, // an error first: the vault tries again
		batches: [][]Request{
			{{ID: 1, Op: OpManifest}},
			{{ID: 2, Op: OpPut, Blobs: []Blob{{Ref: ref(0, 1), Data: []byte("sealed-0")}}},
				{ID: 3, Op: OpCommit, Manifest: []byte("sealed-m"), Keep: []Ref{ref(0, 1)}}},
			{{ID: 4, Op: OpManifest}, {ID: 5, Op: OpGet, Refs: []Ref{ref(0, 1)}}},
			{{ID: 6, Op: OpReset}},
			{{ID: 7, Op: OpManifest}},
		},
		final: http.StatusConflict, kind: "replaced",
	}
	// The access token is renewed between polls: each poll uses the
	// current one.
	var n int
	var mu sync.Mutex
	tok := func(context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		n++
		return fmt.Sprintf("at-%d", (n+1)/2), nil
	}
	r := runner(t, f, tok)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.Run(ctx); !errors.Is(err, ErrReplaced) {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	byID := map[uint64]Reply{}
	for _, rep := range f.replies {
		if rep.Error != "" {
			t.Fatalf("reply %d: %s", rep.ID, rep.Error)
		}
		byID[rep.ID] = rep
	}
	if m := byID[1].Manifest; m != nil {
		t.Fatal("a manifest before any commit")
	}
	if string(byID[4].Manifest) != "sealed-m" || len(byID[5].Blobs) != 1 || string(byID[5].Blobs[0]) != "sealed-0" {
		t.Fatal(byID[4], byID[5])
	}
	if _, ok := byID[7]; !ok || byID[7].Manifest != nil {
		t.Fatal("reset did not forget the manifest", byID[7])
	}
	seen := map[string]bool{}
	for _, h := range f.tokens {
		seen[h] = true
	}
	if !seen["Bearer at-1"] || len(seen) < 3 {
		t.Fatal("the renewed tokens were not used:", f.tokens)
	}
	if len(f.vaults) != 1 {
		t.Fatal("one vault id per vault", f.vaults)
	}
	if st := r.State(); st.Connected {
		t.Fatal("still connected after stopping", st)
	}
}

func TestRunStopsWhenTheNotesAreInTheCloud(t *testing.T) {
	f := &fakeChip{final: http.StatusConflict, kind: "cloud"}
	r := runner(t, f, func(context.Context) (string, error) { return "at", nil })
	if err := r.Run(context.Background()); !errors.Is(err, ErrCloud) {
		t.Fatal(err)
	}
}

// Every poll says which protocol the vault speaks, and a server too old for
// it stops the vault (it is not retried in a loop).
func TestRunSendsItsProtocolAndStopsOnAnOlderServer(t *testing.T) {
	f := &fakeChip{batches: [][]Request{{{ID: 1, Op: OpManifest}}}, final: http.StatusConflict, kind: "proto"}
	r := runner(t, f, func(context.Context) (string, error) { return "at", nil })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.Run(ctx); !errors.Is(err, ErrOldServer) {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.protos) != 2 {
		t.Fatal("polled again after the server refused the protocol:", len(f.protos))
	}
	for _, p := range f.protos {
		if p != Version {
			t.Fatal("a poll without the protocol version:", f.protos)
		}
	}
}

func TestRunSaysWhenItIsConnected(t *testing.T) {
	f := &fakeChip{batches: [][]Request{{{ID: 1, Op: OpManifest}}}}
	r := runner(t, f, func(context.Context) (string, error) { return "at", nil })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for !r.State().Connected || r.State().LastSync.IsZero() {
		if time.Now().After(deadline) {
			t.Fatal("never connected", r.State())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestCheckServer(t *testing.T) {
	for _, ok := range []string{"https://chip.saltbe.cloud", "http://127.0.0.1:7650", "http://localhost:1"} {
		if err := CheckServer(ok); err != nil {
			t.Error(ok, err)
		}
	}
	for _, bad := range []string{"http://chip.saltbe.cloud", "https://u:p@chip.example", "https://chip.example/x", "ftp://x", ""} {
		if CheckServer(bad) == nil {
			t.Error("accepted", bad)
		}
	}
}

// In export mode the vault keeps answering reads and refuses every write;
// when the time to export is over (403 no_product) it stops for good.
func TestRunReadsOnlyInExportModeAndStopsAfterIt(t *testing.T) {
	put := Request{ID: 1, Op: OpPut, Blobs: []Blob{{Ref: Ref{Index: 0, Gen: 1}, Data: []byte("sealed")}}}
	f := &fakeChip{mode: ModeExport, batches: [][]Request{{put, {ID: 2, Op: OpCommit, Manifest: []byte("m")}, {ID: 3, Op: OpReset}, {ID: 4, Op: OpManifest}}},
		final: http.StatusForbidden, kind: "no_product"}
	r := runner(t, f, func(context.Context) (string, error) { return "at", nil })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.Run(ctx); !errors.Is(err, ErrNoProduct) {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.replies) != 4 {
		t.Fatalf("replies: %+v", f.replies)
	}
	for _, rp := range f.replies[:3] {
		if rp.Error == "" {
			t.Fatalf("a write in export mode: %+v", rp)
		}
	}
	if f.replies[3].Error != "" {
		t.Fatalf("a read refused: %+v", f.replies[3])
	}
	if len(f.protos) != 2 {
		t.Fatal("polled again after the time to export was over:", len(f.protos))
	}
	if m, _ := r.Store.Manifest(); m != nil {
		t.Fatal("the vault changed in export mode")
	}
	if _, err := r.Store.Get([]Ref{{Index: 0, Gen: 1}}); err == nil {
		t.Fatal("a chunk was kept in export mode")
	}
}
