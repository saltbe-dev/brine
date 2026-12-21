package chat

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/events"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

// What each CLI prints at its usage limit (captured from the versions in the
// session image, against a server that answers 429).
func TestUsageLimits(t *testing.T) {
	now := time.Now()
	reset := now.Add(2 * time.Hour).Truncate(time.Minute).UTC()
	for _, c := range []struct {
		cli   string
		lines []string
		reset int64
	}{
		{"claude", []string{
			`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1797880850,"rateLimitType":"five_hour"}}`,
			`{"type":"assistant","is_api_error_message":true,"error":"rate_limit","message":{"content":[{"type":"text","text":"You've hit your 5-hour limit · resets 7:20pm (UTC)"}]}}`,
			`{"type":"result","subtype":"success","is_error":true,"api_error":"usage_limit_reached","result":"You've hit your 5-hour limit · resets 7:20pm (UTC)"}`,
		}, 1797880850000},
		{"claude", []string{ // with an API key, after minutes of its own retries
			`{"type":"system","subtype":"api_retry","attempt":10,"max_retries":10,"retry_delay_ms":32000,"error_status":429,"error":"rate_limit"}`,
			`{"type":"assistant","is_api_error_message":true,"message":{"content":[{"type":"text","text":"API Error: Request rejected (429) · This request would exceed your account's rate limit. Please try again later."}]}}`,
			`{"type":"result","subtype":"success","is_error":true,"result":"API Error: Request rejected (429) · This request would exceed your account's rate limit. Please try again later."}`,
		}, 0},
		{"codex", []string{
			`{"type":"turn.failed","error":{"message":"You’ve hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/settings/usage to purchase more credits or try again at ` + reset.Format("3:04 PM") + `."}}`,
		}, reset.UnixMilli()},
		{"gemini", []string{
			`{"type":"result","status":"error","error":{"type":"Error","message":"[API Error: You have exhausted your daily quota on this model.]\nPlease wait and try again later."}}`,
		}, 0},
		{"antigravity", []string{
			`{"event":"result","result":{"status":"ERROR","error":"You have used up your Antigravity quota (usage limit)."}}`,
		}, 0},
	} {
		b := feedAll(parserFor(c.cli), c.lines...)
		if !b.limited || b.resetsAt != c.reset || b.err == "" || len(b.parts) != 0 {
			t.Errorf("%s: %+v, want reset %d", c.cli, b, c.reset)
		}
	}
	// Other failures are not a limit.
	for _, msg := range []string{"401 Unauthorized", "stream disconnected", "Stopped.", "Invalid API key"} {
		b := &builder{}
		b.fail(msg)
		if b.limited {
			t.Errorf("%q taken for a usage limit", msg)
		}
	}
}

func TestResetIn(t *testing.T) {
	now := time.Date(2026, 12, 21, 23, 0, 0, 0, time.UTC)
	for msg, want := range map[string]time.Time{
		"try again at 11:30 PM.":                  time.Date(2026, 12, 21, 23, 30, 0, 0, time.UTC),
		"try again at 1:05 AM.":                   time.Date(2026, 12, 22, 1, 5, 0, 0, time.UTC),
		"or try again at Dec 25th, 2026 7:20 PM.": time.Date(2026, 12, 25, 19, 20, 0, 0, time.UTC),
	} {
		if got := resetIn(msg, now); got != want.UnixMilli() {
			t.Errorf("%q: %s", msg, time.UnixMilli(got).UTC())
		}
	}
	if resetIn("try again later", now) != 0 {
		t.Error("made up a time")
	}
}

// What agy printed for a turn that used one of Brine's tools.
func TestAgyParser(t *testing.T) {
	b := feedAll(parserFor("antigravity"),
		`{"event":"init","conversation_id":"c-1","init":{"cwd":"/w"}}`,
		`{"event":"step_update","step_update":{"step_index":0,"state":"DONE","step_type":"user_input"}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"Let me "}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"look."}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{"Arguments":{"session":"api"},"ServerName":"brine","ToolName":"send_input"}}}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{"Arguments":{"session":"api"},"ServerName":"brine","ToolName":"send_input"},"output":"sent"}}}`,
		`{"event":"step_update","step_update":{"step_index":3,"state":"ERROR","step_type":"tool","tool_info":{"name":"run_command","error":{"type":"TOOL_ERROR","message":"denied"}}}}`,
		`{"event":"step_update","step_update":{"step_index":4,"state":"DONE","step_type":"agent_response","text_delta":"Done."}}`,
		`{"event":"result","result":{"status":"SUCCESS","response":"Done."}}`,
	)
	if b.session != "c-1" || b.err != "" || len(b.parts) != 4 || b.parts[0].Text != "Let me look." || b.parts[3].Text != "Done." {
		t.Fatalf("%+v", b)
	}
	if tl := b.parts[1]; tl.Name != "send_input" || tl.Input != `{"session":"api"}` || tl.Status != "done" || tl.Output != "sent" {
		t.Fatalf("tool %+v", tl)
	}
	if tl := b.parts[2]; tl.Name != "run_command" || tl.Status != "error" || tl.Output != "denied" {
		t.Fatalf("refused tool %+v", tl)
	}
}

type recordedEvents struct {
	mu   sync.Mutex
	seen []events.Event
}

func (r *recordedEvents) Publish(typ string, data any) events.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := events.Event{Type: typ, Data: data}
	r.seen = append(r.seen, e)
	return e
}

// Claude Code stops at its limit in the middle of the work; the person goes
// on with Codex, which is told what happened, and later comes back.
func TestContinueWithAnotherCLI(t *testing.T) {
	var mu sync.Mutex
	var calls []string // argv and stdin of each turn
	answers := []string{
		`{"type":"system","subtype":"init","session_id":"x"}` + "\n" +
			`{"type":"assistant","message":{"content":[{"type":"text","text":"Starting it."},{"type":"tool_use","id":"t1","name":"mcp__brine__create_session","input":{"project":"api"}}]}}` + "\n" +
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"api-1 is running"}]}}` + "\n" +
			`{"type":"result","is_error":true,"api_error":"usage_limit_reached","result":"You've hit your 5-hour limit"}`,
		`{"type":"thread.started","thread_id":"th-9"}` + "\n" + `{"type":"item.completed","item":{"type":"agent_message","text":"Carried on."}}` + "\n" + `{"type":"turn.completed"}`,
		`{"type":"thread.started","thread_id":"th-9"}` + "\n" + `{"type":"item.completed","item":{"type":"agent_message","text":"Sure."}}` + "\n" + `{"type":"turn.completed"}`,
		`{"type":"system","subtype":"init","session_id":"y"}` + "\n" + `{"type":"result","subtype":"success","result":"Back."}`,
	}
	run := func(_ context.Context, _ string, args, _ []string, stdin io.Reader) (io.ReadCloser, func() (string, error), error) {
		in, _ := io.ReadAll(stdin)
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, strings.Join(args, " ")+"\n"+string(in))
		return io.NopCloser(strings.NewReader(answers[len(calls)-1] + "\n")), func() (string, error) { return "", nil }, nil
	}
	s, _ := newService(t, run)
	hub := &recordedEvents{}
	s.Hub = hub
	ctx := context.Background()
	sent, err := s.Send(ctx, "", "claude", "Fix the login in api")
	if err != nil {
		t.Fatal(err)
	}
	id := sent.Thread.ID
	waitIdle(t, s, id)
	_, msgs, _, _ := s.Thread(ctx, id)
	if last := msgs[1]; !last.Limited || last.CLI != "claude" || len(last.Parts) != 2 {
		t.Fatalf("limited reply %+v", last)
	}
	limits := func() map[string]int64 {
		l, err := s.St.ChatLimits(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	if _, ok := limits()["claude"]; !ok || len(limits()) != 1 {
		t.Fatalf("limits %v", limits())
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		hub.mu.Lock()
		told := slices.ContainsFunc(hub.seen, func(e events.Event) bool {
			l, ok := e.Data.(LimitEvent)
			return e.Type == EventLimit && ok && l.Thread == id && l.CLI == "claude"
		})
		hub.mu.Unlock()
		if told {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no event for the limit")
		}
		time.Sleep(5 * time.Millisecond)
	}

	got, err := s.Continue(ctx, id, "codex", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.User != nil || got.Thread.CLI != "codex" || got.Assistant.CLI != "codex" {
		t.Fatalf("continued %+v", got)
	}
	waitIdle(t, s, id)
	if _, err := s.Send(ctx, id, "", "and the tests?"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s, id)
	if _, err := s.Continue(ctx, id, "claude", ""); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s, id)

	if len(calls) != 4 {
		t.Fatalf("%d calls", len(calls))
	}
	runOf := func(call string) string { return strings.Fields(call[strings.Index(call, "--thread ")+9:])[0] }
	if runOf(calls[0]) != id || strings.Contains(calls[0], "<conversation>") {
		t.Fatalf("first turn: %s", calls[0])
	}
	// Codex starts a history of its own, told what was asked and done.
	if runOf(calls[1]) == id || strings.Contains(calls[1], "--resume") {
		t.Fatalf("codex resumed Claude's history: %s", calls[1])
	}
	for _, want := range []string{"--cli codex", "Fix the login in api", "Starting it.", "used create_session", "api-1 is running", "cut short", goOn} {
		if !strings.Contains(calls[1], want) {
			t.Errorf("codex was not told %q: %s", want, calls[1])
		}
	}
	// Then it has its own memory.
	if runOf(calls[2]) != runOf(calls[1]) || !strings.Contains(calls[2], "--resume th-9") || strings.Contains(calls[2], "<conversation>") {
		t.Fatalf("codex's second turn: %s", calls[2])
	}
	// Back on Claude Code: a new run, since its old history lacks the rest.
	if r := runOf(calls[3]); r == id || r == runOf(calls[1]) || !strings.Contains(calls[3], "Carried on.") || !strings.Contains(calls[3], "and the tests?") {
		t.Fatalf("back on claude: %s", calls[3])
	}
	if l := limits(); len(l) != 0 {
		t.Fatalf("still limited after a reply that worked: %v", l)
	}
	if _, msgs, _, _ := s.Thread(ctx, id); len(msgs) != 6 {
		t.Fatalf("%d messages", len(msgs))
	}

	if _, err := s.Continue(ctx, id, "", ""); !errors.Is(err, session.ErrBadRequest) {
		t.Fatalf("no CLI: %v", err)
	}
	if _, err := s.Continue(ctx, "nope", "codex", ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("no conversation: %v", err)
	}
}

func TestHistoryIsBounded(t *testing.T) {
	var msgs []store.ChatMessage
	for i := range 100 {
		msgs = append(msgs, store.ChatMessage{Role: "user", Parts: []store.ChatPart{{Type: "text", Text: strings.Repeat("x", 2000) + " n" + string(rune('A'+i%26))}}})
	}
	msgs = append(msgs, store.ChatMessage{Role: "user", Parts: []store.ChatPart{{Type: "text", Text: "the latest"}}})
	h := history(msgs)
	if len(h) > maxHistory+2000 || !strings.Contains(h, "the latest") || !strings.Contains(h, "left out") {
		t.Fatalf("%d bytes", len(h))
	}
	if history(nil) != "" || history([]store.ChatMessage{{Role: "assistant"}}) != "" {
		t.Fatal("told an empty conversation")
	}
}

// While Claude Code retries at a rate limit, the reply says so; the retry
// goes once something gets through.
func TestRetryingAtALimit(t *testing.T) {
	p, b := parserFor("claude"), &builder{}
	p.feed([]byte(`{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"retry_delay_ms":500,"error_status":500,"error":"server_error"}`), b)
	if b.retry != nil {
		t.Fatalf("a server error taken for a limit: %+v", b.retry)
	}
	p.feed([]byte(`{"type":"system","subtype":"api_retry","attempt":3,"max_retries":10,"retry_delay_ms":4000,"error_status":429,"error":"rate_limit"}`), b)
	if b.retry == nil || b.retry.Attempt != 3 || b.retry.Max != 10 {
		t.Fatalf("retry %+v", b.retry)
	}
	p.feed([]byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"Done."}]}}`), b)
	if b.retry != nil || b.limited {
		t.Fatalf("after it got through: %+v %v", b.retry, b.limited)
	}
}
