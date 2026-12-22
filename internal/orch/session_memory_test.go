package orch

import (
	"context"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/memory"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

// memorySessions accepts the memory tokens of r's coding sessions.
func memorySessions(r *rig) {
	r.tok.MemorySession = func(ctx context.Context, id string) (string, bool) {
		x, err := r.m.Get(ctx, id)
		if err != nil || r.m.IsAgent(ctx, x) || x.Status == store.StatusTrashed {
			return "", false
		}
		return x.Name, true
	}
}

func listedNames(t *testing.T, out map[string]any) []string {
	t.Helper()
	res, _ := out["result"].(map[string]any)
	list, ok := res["tools"].([]any)
	if !ok {
		t.Fatalf("no tools list: %v", out)
	}
	var names []string
	for _, x := range list {
		names = append(names, x.(map[string]any)["name"].(string))
	}
	return names
}

// A coding session's CLI reaches Brine's MCP endpoint with a memory token:
// it sees only the memory tools, which go to Chip with its own project
// while Chip is active, and nothing else of Brine.
func TestSessionMemoryToken(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	memorySessions(r)
	fc := &fakeChip{active: true}
	r.o.Chip = fc
	for _, cli := range []string{"claude", "codex", "gemini", "antigravity"} {
		x := newSession(t, r, "api", cli)
		tok := r.tok.Memory(x.ID)
		if !strings.HasPrefix(tok, "brine_mem_") || tok == r.tok.Agent(x.ID) {
			t.Fatalf("%s: token %q", cli, tok)
		}

		code, out := rpc(t, r, tok, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
		if code != 200 {
			t.Fatalf("%s: initialize %d", cli, code)
		}
		ins := out["result"].(map[string]any)["instructions"].(string)
		if !strings.Contains(ins, "memory_search") || !strings.Contains(ins, "in Chip") || strings.Contains(ins, "create_session") {
			t.Fatalf("%s: instructions %q", cli, ins)
		}

		_, out = rpc(t, r, tok, "tools/list", nil)
		names := listedNames(t, out)
		if len(names) != 5 {
			t.Fatalf("%s: tools %v", cli, names)
		}
		for _, n := range names {
			if !strings.HasPrefix(n, "memory_") {
				t.Fatalf("%s: a session sees %s", cli, n)
			}
		}

		// Brine's own tools are refused, even by name.
		for _, n := range []string{"create_session", "host_exec", "list_sessions", "send_input"} {
			if text, isErr := callTool(t, r, tok, n, map[string]any{}); !isErr || !strings.Contains(text, "unknown tool") {
				t.Fatalf("%s: %s answered %q", cli, n, text)
			}
		}

		// The memory tools reach Chip as this session's CLI, for its project.
		text, isErr := callTool(t, r, tok, "memory_search", map[string]any{"query": "build error"})
		if isErr || text != "from chip" {
			t.Fatalf("%s: search %q", cli, text)
		}
		if got := fc.last(); !strings.HasPrefix(got, "call "+x.ProjectID+"/api "+cli+" memory_search") {
			t.Fatalf("%s: forwarded as %q", cli, got)
		}
	}

	// An agent session's token is not a memory token, and a memory token
	// of Brine's agent is refused.
	if code, _ := rpc(t, r, "brine_mem_nope_0000", "initialize", nil); code != 401 {
		t.Fatalf("forged token: %d", code)
	}
	x := newSession(t, r, "api", "claude")
	if code, _ := rpc(t, r, r.tok.Agent(x.ID), "initialize", nil); code != 401 {
		t.Fatalf("a coding session used an agent token: %d", code)
	}
	if err := r.m.Delete(ctx, x.ID, session.DeleteTrash); err != nil {
		t.Fatal(err)
	}
	if code, _ := rpc(t, r, r.tok.Memory(x.ID), "initialize", nil); code != 401 {
		t.Fatalf("trashed session: %d", code)
	}
}

// With memory off a session's server lists nothing; with Brine's own memory
// on, the tools are Brine's (and say nothing of Chip).
func TestSessionMemoryOff(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	memorySessions(r)
	r.o.Chip = &fakeChip{}
	x := newSession(t, r, "api", "codex")
	tok := r.tok.Memory(x.ID)
	_, out := rpc(t, r, tok, "tools/list", nil)
	if names := listedNames(t, out); len(names) != 0 {
		t.Fatalf("memory off: %v", names)
	}
	withMemory(t, r)
	_ = r.st.SetSetting(ctx, memory.SettingEnabled, "true")
	_, out = rpc(t, r, tok, "tools/list", nil)
	if names := listedNames(t, out); len(names) != 5 {
		t.Fatalf("Brine's memory: %v", names)
	}
	_, out = rpc(t, r, tok, "initialize", nil)
	if ins := out["result"].(map[string]any)["instructions"].(string); strings.Contains(ins, "Chip") {
		t.Fatalf("instructions: %q", ins)
	}
	if text, isErr := callTool(t, r, tok, "memory_write", map[string]any{"note": "the build needs Go 1.27"}); isErr {
		t.Fatalf("write: %s", text)
	}
}

// Antigravity reads the brief in the MCP instructions (the other CLIs get
// it from brine-launch, so it is not sent twice).
func TestSessionBriefInInstructions(t *testing.T) {
	r := setup(t)
	memorySessions(r)
	r.o.Chip = &fakeChip{active: true}
	r.o.SessionBrief = func(context.Context, string) string { return "decision: use chi for routing" }
	for cli, want := range map[string]bool{"antigravity": true, "claude": false, "codex": false, "gemini": false} {
		x := newSession(t, r, "api", cli)
		_, out := rpc(t, r, r.tok.Memory(x.ID), "initialize", nil)
		ins := out["result"].(map[string]any)["instructions"].(string)
		if strings.Contains(ins, "use chi for routing") != want {
			t.Fatalf("%s: instructions %q", cli, ins)
		}
	}
}
