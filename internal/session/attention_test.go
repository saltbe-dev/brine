package session

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/store"
)

func writeAttn(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, p); err != nil {
		t.Fatal(err)
	}
}

func TestAttention(t *testing.T) {
	ctx := context.Background()
	m, _, _ := setup(t, 8)
	rec := &recorder{}
	m.SetEvents(rec)
	x, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell"})
	if err != nil {
		t.Fatal(err)
	}
	p := m.attentionFile(x.ID)
	now := strconv.FormatInt(time.Now().UnixMilli(), 10)

	m.pollAttention(ctx)
	if st, _ := m.Attention(x.ID); st != "" {
		t.Fatalf("state before any hook: %q", st)
	}
	writeAttn(t, p, "done "+now+"\n")
	m.pollAttention(ctx)
	if st, _ := m.Attention(x.ID); st != AttentionDone {
		t.Fatalf("got %q", st)
	}
	vs, _ := m.List(ctx, false)
	if vs[0].Attention != AttentionDone || vs[0].AttentionAt == nil {
		t.Fatalf("list: %+v", vs[0])
	}
	// WaitAttention returns at once for done
	if st, err := m.WaitAttention(ctx, x.ID, time.Second); err != nil || st != AttentionDone {
		t.Fatalf("wait: %q %v", st, err)
	}
	// input → working, and the wait then blocks until the file changes
	m.MarkInput(ctx, x)
	if st, _ := m.Attention(x.ID); st != AttentionWorking {
		t.Fatalf("after input: %q", st)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(100 * time.Millisecond)
		future := time.Now().Add(2 * time.Second)
		writeAttn(t, p, "waiting "+now+"\n")
		_ = os.Chtimes(p, future, future)
		m.pollAttention(ctx)
	}()
	if st, _ := m.WaitAttention(ctx, x.ID, 5*time.Second); st != AttentionWaiting {
		t.Fatalf("wait 2: %q", st)
	}
	<-done
	// garbage and links are ignored
	writeAttn(t, p, "rm -rf / 1\n")
	if _, _, _, ok := readAttention(p); ok {
		t.Fatal("accepted garbage")
	}
	os.Remove(p)
	target := filepath.Join(t.TempDir(), "x")
	os.WriteFile(target, []byte("done 1\n"), 0o600)
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok := readAttention(p); ok {
		t.Fatal("followed a link")
	}
	// events: a session.attention for each change
	n := 0
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, e := range rec.evs {
		if e == EventSessionAttention {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("attention events: %d in %v", n, rec.evs)
	}
}

type connectedCreds struct {
	fakeCreds
	on map[string]bool
}

func (c *connectedCreds) Connected(_ context.Context, cli string) bool { return c.on[cli] }

func TestAgentCLIPicksAConnectedAccount(t *testing.T) {
	m := &Manager{}
	ctx := context.Background()
	if got := m.agentCLI(ctx); got != "claude" {
		t.Fatalf("no accounts: %q", got)
	}
	m.SetCredentials(&connectedCreds{on: map[string]bool{"codex": true, "gemini": true}})
	if got := m.agentCLI(ctx); got != "codex" {
		t.Fatalf("codex and gemini connected: %q", got)
	}
	m.SetCredentials(&connectedCreds{on: map[string]bool{"gemini": true}})
	if got := m.agentCLI(ctx); got != "gemini" {
		t.Fatalf("only gemini: %q", got)
	}
	m.SetCredentials(&connectedCreds{on: map[string]bool{"claude": true, "gemini": true}})
	if got := m.agentCLI(ctx); got != "claude" {
		t.Fatalf("claude first: %q", got)
	}
}

// A new conversation does not start on an account at its usage limit.
func TestAgentCLISkipsALimitedAccount(t *testing.T) {
	ctx := context.Background()
	m, _, _ := setup(t, 8)
	creds := &connectedCreds{on: map[string]bool{"claude": true, "antigravity": true}}
	m.SetCredentials(creds)
	now := time.Now().UnixMilli()
	if err := m.st.AddChatThread(ctx, store.ChatThread{ID: "t", CLI: "claude"}); err != nil {
		t.Fatal(err)
	}
	put := func(msg store.ChatMessage) {
		t.Helper()
		msg.ThreadID, msg.Role, msg.CLI = "t", "assistant", "claude"
		if err := m.st.PutChatMessage(ctx, msg); err != nil {
			t.Fatal(err)
		}
	}
	put(store.ChatMessage{ID: "1", Error: "limit", Limited: true, ResetsAt: now + 60_000, CreatedAt: now})
	if got := m.agentCLI(ctx); got != "antigravity" {
		t.Fatalf("claude at its limit: %q", got)
	}
	creds.on["antigravity"] = false
	if got := m.agentCLI(ctx); got != "claude" {
		t.Fatalf("nothing else connected: %q", got)
	}
	creds.on["antigravity"] = true
	put(store.ChatMessage{ID: "1", Error: "limit", Limited: true, ResetsAt: now - 1, CreatedAt: now})
	if got := m.agentCLI(ctx); got != "claude" {
		t.Fatalf("the limit ended: %q", got)
	}
	put(store.ChatMessage{ID: "2", Error: "limit", Limited: true, CreatedAt: now + 1})
	if got := m.agentCLI(ctx); got != "antigravity" {
		t.Fatalf("a limit with no end given: %q", got)
	}
	put(store.ChatMessage{ID: "3", Parts: []store.ChatPart{{Type: "text", Text: "ok"}}, CreatedAt: now + 2})
	if got := m.agentCLI(ctx); got != "claude" {
		t.Fatalf("it answered since: %q", got)
	}
}

func TestMachineIsNeverWaiting(t *testing.T) {
	ctx := context.Background()
	m, _, _ := setup(t, 8)
	m.SetAgent(AgentConfig{MCPURL: "http://127.0.0.1:1/mcp", Token: func(string) string { return "t" }})
	p, err := m.EnsureAgentProject(ctx)
	if err != nil {
		t.Fatal(err)
	}
	x, _, err := m.Create(ctx, CreateRequest{Project: p.ID, CLI: "shell", Name: MachineName})
	if err != nil {
		t.Fatal(err)
	}
	// A chat turn that failed (signed out) left "waiting" behind, as an older image does.
	writeAttn(t, m.attentionFile(x.ID), "waiting "+strconv.FormatInt(time.Now().UnixMilli(), 10)+"\n")
	m.pollAttention(ctx)
	if st, _ := m.Attention(x.ID); st != "" {
		t.Fatalf("the machine shows %q", st)
	}
}
