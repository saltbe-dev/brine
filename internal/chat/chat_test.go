package chat

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/execx"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

func feedAll(p parser, lines ...string) *builder {
	b := &builder{}
	for _, l := range lines {
		p.feed([]byte(l), b)
	}
	return b
}

func TestClaudeParser(t *testing.T) {
	b := feedAll(&claudeParser{},
		`{"type":"system","subtype":"init","session_id":"abc"}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Let me "}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"look."}}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Let me look."},{"type":"tool_use","id":"t1","name":"mcp__brine__list_sessions","input":{}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"api-1 running"}]}]}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"One session."}}}`,
		`not json`,
		`{"type":"result","subtype":"success","is_error":false,"result":"One session."}`,
	)
	if b.session != "abc" || b.err != "" {
		t.Fatalf("session %q err %q", b.session, b.err)
	}
	if len(b.parts) != 3 || b.parts[0].Text != "Let me look." || b.parts[2].Text != "One session." {
		t.Fatalf("parts %+v", b.parts)
	}
	if tl := b.parts[1]; tl.Name != "list_sessions" || tl.Status != "done" || tl.Output != "api-1 running" || tl.Input != "{}" {
		t.Fatalf("tool %+v", tl)
	}

	// No partial messages: the whole text blocks are used. Errors surface.
	b = feedAll(&claudeParser{},
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Hi"}]}}`,
		`{"type":"result","subtype":"success","is_error":true,"result":"Invalid API key"}`,
	)
	if len(b.parts) != 1 || b.parts[0].Text != "Hi" || b.err != "Invalid API key" {
		t.Fatalf("parts %+v err %q", b.parts, b.err)
	}
}

func TestCodexParser(t *testing.T) {
	b := feedAll(&codexParser{},
		`{"type":"thread.started","thread_id":"th-9"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"i0","type":"reasoning","text":"thinking"}}`,
		`{"type":"item.started","item":{"id":"i1","type":"mcp_tool_call","server":"brine","tool":"list_sessions","arguments":{"all":true},"status":"in_progress"}}`,
		`{"type":"item.completed","item":{"id":"i1","type":"mcp_tool_call","server":"brine","tool":"list_sessions","arguments":{"all":true},"result":{"content":[{"type":"text","text":"none"}]},"status":"completed"}}`,
		`{"type":"item.completed","item":{"id":"i2","type":"agent_message","text":"No sessions."}}`,
		`{"type":"turn.completed","usage":{}}`,
	)
	if b.session != "th-9" || b.err != "" || len(b.parts) != 2 {
		t.Fatalf("%+v", b)
	}
	if tl := b.parts[0]; tl.Name != "list_sessions" || tl.Status != "done" || tl.Output != "none" || tl.Input != `{"all":true}` {
		t.Fatalf("tool %+v", tl)
	}
	b = feedAll(&codexParser{}, `{"type":"turn.failed","error":{"message":"401 Unauthorized"}}`)
	if b.err != "401 Unauthorized" {
		t.Fatalf("err %q", b.err)
	}
	// A retry that then succeeds is not an error; one that never does is.
	p := &codexParser{}
	b = feedAll(p, `{"type":"error","message":"Reconnecting... 2/5"}`, `{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"OK."}}`, `{"type":"turn.completed"}`)
	p.end(b)
	if b.err != "" {
		t.Fatalf("err %q", b.err)
	}
	p = &codexParser{}
	b = feedAll(p, `{"type":"error","message":"stream disconnected"}`)
	p.end(b)
	if b.err != "stream disconnected" {
		t.Fatalf("err %q", b.err)
	}
}

func TestGeminiParser(t *testing.T) {
	b := feedAll(&geminiParser{},
		`{"type":"init","session_id":"g1","model":"x"}`,
		`{"type":"message","role":"user","content":"hi"}`,
		`{"type":"tool_use","tool_name":"list_sessions","tool_id":"c1","parameters":{}}`,
		`{"type":"tool_result","tool_id":"c1","status":"error","error":{"message":"denied"}}`,
		`{"type":"message","role":"assistant","content":"It was ","delta":true}`,
		`{"type":"message","role":"assistant","content":"denied.","delta":true}`,
		`{"type":"error","severity":"warning","message":"loop"}`,
		`{"type":"result","status":"success"}`,
	)
	if b.session != "g1" || b.err != "" || len(b.parts) != 2 || b.parts[1].Text != "It was denied." {
		t.Fatalf("%+v", b)
	}
	if b.parts[0].Status != "error" || b.parts[0].Output != "denied" {
		t.Fatalf("tool %+v", b.parts[0])
	}
}

func TestClip(t *testing.T) {
	if got := clip("ação", 2); got != "a…" {
		t.Fatalf("%q", got)
	}
	if got := title("  fix   the\nlogin  "); got != "fix the login" {
		t.Fatalf("%q", got)
	}
}

// fakeMachine stands in for the session manager.
type fakeMachine struct {
	be      *fakeBackend
	secrets map[string]string
	mu      sync.Mutex
	forgot  []string
}

func (f *fakeMachine) ForgetMachine(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgot = append(f.forgot, name)
}

func (f *fakeMachine) BrineMachine(context.Context) (store.Session, error) {
	return store.Session{ID: "s-1", ContainerName: "brine-s-1"}, nil
}

func (f *fakeMachine) ChatCLI(_ context.Context, want string) (string, error) {
	if want == "" {
		return "claude", nil
	}
	return want, nil
}

func (f *fakeMachine) ChatSecrets(context.Context, store.Session, string) (map[string]string, error) {
	return f.secrets, nil
}

func (f *fakeMachine) Backend() env.Backend { return f.be }

type fakeBackend struct {
	env.Backend
	mu    sync.Mutex
	execs [][]string
}

func (f *fakeBackend) ExecCommand(name string, argv []string) (string, []string, []string, error) {
	return "docker", append([]string{"exec", "-i", name}, argv...), nil, nil
}

func (f *fakeBackend) Exec(_ context.Context, _ string, argv []string, _ env.ExecOpts) (execx.Result, error) {
	f.mu.Lock()
	f.execs = append(f.execs, argv)
	f.mu.Unlock()
	return execx.Result{}, nil
}

func newService(t *testing.T, run Runner) (*Service, *fakeBackend) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "brine.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	be := &fakeBackend{}
	return &Service{St: st, M: &fakeMachine{be: be, secrets: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "tok"}}, Run: run}, be
}

func waitIdle(t *testing.T, s *Service, thread string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(s.Running()) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("turn did not end")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSendRunsATurnAndResumes(t *testing.T) {
	var mu sync.Mutex
	var calls []struct {
		args  []string
		stdin string
	}
	run := func(_ context.Context, _ string, args, _ []string, stdin io.Reader) (io.ReadCloser, func() (string, error), error) {
		in, _ := io.ReadAll(stdin)
		mu.Lock()
		calls = append(calls, struct {
			args  []string
			stdin string
		}{args, string(in)})
		mu.Unlock()
		out := `{"type":"system","subtype":"init","session_id":"x"}` + "\n" +
			`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Hello"}}}` + "\n" +
			`{"type":"result","subtype":"success","result":"Hello"}` + "\n"
		return io.NopCloser(strings.NewReader(out)), func() (string, error) { return "", nil }, nil
	}
	s, _ := newService(t, run)
	ctx := context.Background()
	sent, err := s.Send(ctx, "", "", "  what is running?  ")
	if err != nil {
		t.Fatal(err)
	}
	if sent.Thread.CLI != "claude" || sent.Thread.Title != "what is running?" {
		t.Fatalf("thread %+v", sent.Thread)
	}
	waitIdle(t, s, sent.Thread.ID)
	_, msgs, running, err := s.Thread(ctx, sent.Thread.ID)
	if err != nil || running || len(msgs) != 2 {
		t.Fatalf("msgs %+v running %v err %v", msgs, running, err)
	}
	if msgs[0].Role != "user" || msgs[1].Role != "assistant" || msgs[1].Parts[0].Text != "Hello" || msgs[1].Error != "" {
		t.Fatalf("msgs %+v", msgs)
	}
	if _, err := s.Send(ctx, sent.Thread.ID, "", "and now?"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s, sent.Thread.ID)
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("calls %d", len(calls))
	}
	first := strings.Join(calls[0].args, " ")
	if !strings.Contains(first, "brine-launch chat --cli claude --thread "+sent.Thread.ID) || strings.Contains(first, "--resume") {
		t.Fatalf("first call %s", first)
	}
	if !strings.HasSuffix(strings.Join(calls[1].args, " "), "--resume 1") {
		t.Fatalf("second call %v", calls[1].args)
	}
	// The secret goes on stdin only, before the message.
	if calls[0].stdin != "CLAUDE_CODE_OAUTH_TOKEN=tok\n---\nwhat is running?\n" || strings.Contains(first, "tok") {
		t.Fatalf("stdin %q", calls[0].stdin)
	}
}

func TestStopAndFailure(t *testing.T) {
	release := make(chan struct{})
	run := func(ctx context.Context, _ string, _, _ []string, _ io.Reader) (io.ReadCloser, func() (string, error), error) {
		pr, pw := io.Pipe()
		go func() {
			pw.Write([]byte(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Working"}}}` + "\n"))
			select {
			case <-ctx.Done():
			case <-release:
			}
			pw.Close()
		}()
		return pr, func() (string, error) {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "boom: no credentials\n", errors.New("exit status 1")
		}, nil
	}
	s, be := newService(t, run)
	ctx := context.Background()
	sent, err := s.Send(ctx, "", "claude", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, sent.Thread.ID, "", "again"); err == nil {
		t.Fatal("second turn in a busy conversation accepted")
	}
	// A watcher sees the reply in progress.
	first, ch, cancel, ok := s.Watch(sent.Thread.ID)
	if !ok {
		t.Fatal("not running")
	}
	defer cancel()
	got := first
	for len(got.Parts) == 0 {
		got = <-ch
	}
	if got.Parts[0].Text != "Working" {
		t.Fatalf("live %+v", got)
	}
	if err := s.Stop(ctx, sent.Thread.ID); err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	waitIdle(t, s, sent.Thread.ID)
	_, msgs, _, _ := s.Thread(ctx, sent.Thread.ID)
	if msgs[1].Error != "Stopped." || msgs[1].Parts[0].Text != "Working" {
		t.Fatalf("reply %+v", msgs[1])
	}
	be.mu.Lock()
	if len(be.execs) != 1 || be.execs[0][1] != "chat-stop" {
		t.Fatalf("execs %v", be.execs)
	}
	be.mu.Unlock()

	// A CLI that fails shows its last error lines.
	sent2, err := s.Send(ctx, sent.Thread.ID, "", "again")
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	waitIdle(t, s, sent2.Thread.ID)
	_, msgs, _, _ = s.Thread(ctx, sent.Thread.ID)
	if last := msgs[len(msgs)-1]; last.Error != "boom: no credentials" {
		t.Fatalf("reply %+v", last)
	}
	if err := s.Delete(ctx, sent.Thread.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.St.ChatThreads(ctx, 10); len(list) != 0 {
		t.Fatalf("threads %+v", list)
	}
}

func TestSendFiles(t *testing.T) {
	var args []string
	run := func(_ context.Context, _ string, a, _ []string, _ io.Reader) (io.ReadCloser, func() (string, error), error) {
		args = a
		return io.NopCloser(strings.NewReader(`{"type":"result","subtype":"success","result":"Hello"}` + "\n")), func() (string, error) { return "", nil }, nil
	}
	s, _ := newService(t, run)
	ctx := context.Background()
	f := session.FilesDir + "/0123abcd/shot.png"
	sent, err := s.Send(ctx, "", "", " ", f)
	if err != nil || sent.Thread.Title != "shot.png" || len(sent.User.Parts) != 1 || sent.User.Parts[0] != (store.ChatPart{Type: "file", Name: "shot.png"}) {
		t.Fatalf("%+v %v", sent, err)
	}
	waitIdle(t, s, sent.Thread.ID)
	if a := strings.Join(args, " "); !strings.HasSuffix(a, "--file "+f) {
		t.Fatalf("args %s", a)
	}
	if _, err := s.Send(ctx, "", "", "x", "/etc/passwd"); !errors.Is(err, session.ErrBadRequest) {
		t.Fatalf("a path that was never attached: %v", err)
	}
	if _, err := s.Send(ctx, "", "", " "); err == nil {
		t.Fatal("nothing to send accepted")
	}
}

// Brine's machine runs a launcher older than the daemon: the reply says what
// to do, and the machine is checked again before the next turn.
func TestOldLauncher(t *testing.T) {
	run := func(context.Context, string, []string, []string, io.Reader) (io.ReadCloser, func() (string, error), error) {
		return io.NopCloser(strings.NewReader("")), func() (string, error) {
			return "  -thread string\n    \tconversation id (UUID)\nbrine-launch: flag provided but not defined: -file\n", errors.New("exit status 2")
		}, nil
	}
	s, _ := newService(t, run)
	ctx := context.Background()
	sent, err := s.Send(ctx, "", "", "look", session.FilesDir+"/0123abcd/shot.png")
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s, sent.Thread.ID)
	_, msgs, _, _ := s.Thread(ctx, sent.Thread.ID)
	if last := msgs[len(msgs)-1]; !strings.Contains(last.Error, "older brine-launch") || strings.Contains(last.Error, "-thread") {
		t.Fatalf("reply %+v", last)
	}
	fm := s.M.(*fakeMachine)
	if len(fm.forgot) != 1 || fm.forgot[0] != "brine-s-1" {
		t.Fatalf("forgot %v", fm.forgot)
	}
}

// Tools picked in the Tools menu: shown on the message, told to the CLI
// before the text (the title stays the text), and web search and effort
// passed to the launcher. Unknown tools are refused.
func TestSendTools(t *testing.T) {
	var args []string
	var stdin string
	run := func(_ context.Context, _ string, a, _ []string, in io.Reader) (io.ReadCloser, func() (string, error), error) {
		b, _ := io.ReadAll(in)
		args, stdin = a, string(b)
		return io.NopCloser(strings.NewReader(`{"type":"result","subtype":"success","result":"Hi"}` + "\n")), func() (string, error) { return "", nil }, nil
	}
	s, _ := newService(t, run)
	ctx := context.Background()
	sent, err := s.SendTools(ctx, "", "", "", "best GPU for local models", []string{ToolResearch, ToolWeb, ToolResearch})
	if err != nil {
		t.Fatal(err)
	}
	if sent.Thread.Title != "best GPU for local models" {
		t.Fatalf("title %q", sent.Thread.Title)
	}
	want := []store.ChatPart{{Type: "text", Text: "best GPU for local models"}, {Type: "mode", Name: ToolWeb}, {Type: "mode", Name: ToolResearch}}
	if !slices.Equal(sent.User.Parts, want) {
		t.Fatalf("parts %+v", sent.User.Parts)
	}
	waitIdle(t, s, sent.Thread.ID)
	if a := strings.Join(args, " "); !strings.HasSuffix(a, "--web --effort xhigh") {
		t.Fatalf("args %s", a)
	}
	if !strings.Contains(stdin, "- Search the web:") || !strings.Contains(stdin, "- Deep research:") ||
		!strings.HasSuffix(stdin, "]\n\nbest GPU for local models\n") {
		t.Fatalf("stdin %q", stdin)
	}
	if _, err := s.SendTools(ctx, sent.Thread.ID, "", "", "and cheaper?", []string{ToolThink}); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, s, sent.Thread.ID)
	if a := strings.Join(args, " "); !strings.HasSuffix(a, " --effort high") || strings.Contains(a, "--web") {
		t.Fatalf("args %s", a)
	}
	if _, err := s.SendTools(ctx, "", "", "", "x", []string{"rm -rf"}); !errors.Is(err, session.ErrBadRequest) {
		t.Fatalf("an unknown tool: %v", err)
	}
	if got := describe(store.ChatMessage{Role: "user", Parts: want}); !strings.Contains(got, "[picked in the Tools menu: Deep research]") {
		t.Fatalf("history %q", got)
	}
}
