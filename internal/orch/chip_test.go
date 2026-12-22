package orch

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/LucasUltremare/brine/internal/chip"
	"github.com/LucasUltremare/brine/internal/memory"
)

type fakeChip struct {
	mu     sync.Mutex
	active bool
	err    error
	calls  []string
}

func (f *fakeChip) Active(context.Context) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active
}

func (f *fakeChip) Call(_ context.Context, p chip.Project, cli, tool string, args json.RawMessage) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("call %s/%s %s %s %s", p.ID, p.Name, cli, tool, args))
	return "from chip", f.err
}

func (f *fakeChip) Raw(_ context.Context, method, path string, body any) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := json.Marshal(body)
	f.calls = append(f.calls, fmt.Sprintf("raw %s %s %s", method, path, b))
	return `{"from":"chip"}`, f.err
}

func (f *fakeChip) Ensure(_ context.Context, p chip.Project) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("ensure %s/%s", p.ID, p.Name))
	return f.err
}

func (f *fakeChip) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return ""
	}
	return f.calls[len(f.calls)-1]
}

// While Chip is active the memory tools go to Chip, never to Brine's own
// memory, even when Chip cannot reach the notes.
func TestMemoryToolsGoToChip(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	withMemory(t, r)
	_ = r.st.SetSetting(ctx, memory.SettingEnabled, "true")
	fc := &fakeChip{}
	r.o.Chip = fc
	if _, err := r.m.AddProject(ctx, gitRepo(t), "web"); err != nil {
		t.Fatal(err)
	}
	sa := newSession(t, r, "api", "claude")
	ca := Caller{Actor: "agent:" + sa.Name, Self: sa.ID}

	// Off: Brine's memory, as before.
	if _, err := r.o.Call(ctx, ca, "memory_write", []byte(`{"note":"kept by Brine"}`)); err != nil || fc.last() != "" {
		t.Fatalf("chip off: %v %q", err, fc.last())
	}

	fc.active = true
	text, err := r.o.Call(ctx, ca, "memory_write", []byte(`{"note":"kept by Chip","kind":"fact","pin":true,"project":"api"}`))
	if err != nil || text != "from chip" {
		t.Fatalf("write: %q %v", text, err)
	}
	got := fc.last()
	if !strings.HasPrefix(got, "call ") || !strings.Contains(got, "/api claude memory_write") ||
		strings.Contains(got, "pin") || strings.Contains(got, `"project"`) || !strings.Contains(got, "kept by Chip") {
		t.Fatalf("forwarded as %q", got)
	}
	// A session cannot reach another project through Chip either.
	if _, err := r.o.Call(ctx, ca, "memory_search", []byte(`{"query":"x","project":"web"}`)); err == nil || !strings.Contains(err.Error(), "own project") {
		t.Fatalf("other project: %v", err)
	}
	if _, err := r.o.Call(ctx, ca, "memory_forget", []byte(`{"all":true}`)); err == nil {
		t.Fatal("a session forgot everything through Chip")
	}

	// Brine's own agent (or a CLI connected to Brine) sees every project,
	// through Chip's API.
	ext := Caller{Actor: "mcp"}
	if _, err := r.o.Call(ctx, ext, "memory_search", []byte(`{"query":"routing chi","project":"web"}`)); err != nil {
		t.Fatal(err)
	}
	if got := fc.last(); !strings.HasPrefix(got, "raw GET /api/v1/memory?") || !strings.Contains(got, "q=routing+chi") {
		t.Fatalf("search as %q", got)
	}
	// The project is registered with Chip first: Chip does not know a
	// project nothing has used there yet.
	if n := len(fc.calls); n < 2 || !strings.HasPrefix(fc.calls[n-2], "ensure ") || !strings.HasSuffix(fc.calls[n-2], "/web") {
		t.Fatalf("project not registered first: %v", fc.calls)
	}
	if _, err := r.o.Call(ctx, ext, "memory_write", []byte(`{"note":"global"}`)); err != nil ||
		!strings.Contains(fc.last(), `"author":"orchestrator"`) {
		t.Fatalf("orchestrator write: %v %q", err, fc.last())
	}

	// The vault is offline: the tool says so, and nothing is written here.
	fc.err = chip.ErrVaultOffline
	_, err = r.o.Call(ctx, ca, "memory_write", []byte(`{"note":"lost"}`))
	if err == nil || !strings.Contains(err.Error(), "chip-vault is offline") {
		t.Fatalf("vault offline: %v", err)
	}
	st, _ := r.o.Memory.Store(ctx)
	hits, err := st.Search(ctx, memory.Query{Text: "Chip lost"})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hits {
		if strings.Contains(h.Memory.Body, "Chip") || strings.Contains(h.Memory.Body, "lost") {
			t.Fatalf("written to Brine's memory: %+v", h.Memory)
		}
	}
}

// While Chip is active the memory tools and the instructions say the notes
// are in Chip.
func TestMemoryToolsSayChip(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	fc := &fakeChip{active: true}
	r.o.Chip = fc
	for _, tool := range r.o.memoryTools() {
		if !strings.Contains(tool.Description, "in Chip") {
			t.Fatalf("%s: %q", tool.Name, tool.Description)
		}
	}
	if !strings.Contains(r.o.instructions(ctx), "in Chip") {
		t.Fatal("instructions do not say Chip")
	}
	fc.active = false
	withMemory(t, r)
	_ = r.st.SetSetting(ctx, memory.SettingEnabled, "true")
	for _, tool := range r.o.memoryTools() {
		if strings.Contains(tool.Description, "in Chip") {
			t.Fatalf("Chip off, %s still says Chip", tool.Name)
		}
	}
}

// With Brine's memory off, Chip alone lists the memory tools.
func TestChipListsTheMemoryTools(t *testing.T) {
	r := setup(t)
	r.o.Chip = &fakeChip{active: true}
	for _, n := range []string{"memory_search", "memory_related", "memory_write", "memory_timeline", "memory_forget"} {
		if !hasTool(r.o, n) {
			t.Fatalf("%s missing", n)
		}
	}
	r.o.Chip = &fakeChip{}
	if hasTool(r.o, "memory_search") {
		t.Fatal("listed with Chip off and memory off")
	}
}
