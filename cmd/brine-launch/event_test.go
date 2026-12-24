package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStateFor(t *testing.T) {
	t.Setenv("BRINE_CLI", "codex")
	cases := []struct {
		src  string
		in   hookInput
		want string
	}{
		{"claude", hookInput{Event: "UserPromptSubmit"}, stateWorking},
		{"claude", hookInput{Event: "Stop"}, stateDone},
		{"claude", hookInput{Event: "StopFailure"}, stateWaiting},
		{"claude", hookInput{Event: "Notification", NotificationType: "permission_prompt"}, stateWaiting},
		{"claude", hookInput{Event: "Notification", NotificationType: "idle_prompt"}, ""},
		{"gemini", hookInput{Event: "AfterAgent"}, stateDone},
		{"gemini", hookInput{Event: "Notification", NotificationType: "ToolPermission"}, stateWaiting},
		{"gemini", hookInput{Event: "BeforeAgent"}, stateWorking},
		{"codex", hookInput{Type: "agent-turn-complete"}, stateDone},
		{"bell", hookInput{}, stateWaiting},
		{"nope", hookInput{Event: "Stop"}, ""},
	}
	for _, c := range cases {
		if got := stateFor(c.src, c.in); got != c.want {
			t.Errorf("%s %+v = %q, want %q", c.src, c.in, got, c.want)
		}
	}
	t.Setenv("BRINE_CLI", "claude")
	if got := stateFor("bell", hookInput{}); got != "" {
		t.Errorf("bell outside codex = %q", got)
	}
}

func TestEventWritesFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	eventCmd([]string{"claude"}, strings.NewReader(`{"hook_event_name":"Stop"}`))
	b, err := os.ReadFile(filepath.Join(home, ".brine", "attention"))
	if err != nil || !strings.HasPrefix(string(b), "done ") {
		t.Fatalf("got %q, %v", b, err)
	}
	eventCmd([]string{"codex", `{"type":"agent-turn-complete"}`}, strings.NewReader(""))
	eventCmd([]string{"claude"}, strings.NewReader("not json"))
	clearAttention()
	if _, err := os.Stat(filepath.Join(home, ".brine", "attention")); !os.IsNotExist(err) {
		t.Fatal("not cleared")
	}
}

func TestKeyNames(t *testing.T) {
	for _, ok := range []string{"Enter", "Escape", "C-c", "y", "1", "Up"} {
		if !keyRe.MatchString(ok) {
			t.Errorf("rejected %q", ok)
		}
	}
	for _, bad := range []string{"", "Enter;rm", "C-", "-t", "M-x", "ab"} {
		if keyRe.MatchString(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestWithMCP(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"theme":"dark"}`), 0o644)
	a := withMCP("claude", "http://h:1/mcp", []string{"claude"})
	if b, _ := os.ReadFile(filepath.Join(home, ".claude.json")); !strings.Contains(string(b), `"hasTrustDialogAccepted": true`) || !strings.Contains(string(b), `"theme": "dark"`) {
		t.Fatalf("claude.json: %s", b)
	}
	if len(a) != 5 || !strings.Contains(a[2], "${BRINE_MCP_TOKEN}") || strings.Contains(strings.Join(a, " "), "secret") {
		t.Fatalf("claude: %q", a)
	}
	c := withMCP("codex", "http://h:1/mcp", []string{"codex"})
	if len(c) != 11 || c[2] != `mcp_servers.brine.url="http://h:1/mcp"` {
		t.Fatalf("codex: %q", c)
	}
	os.MkdirAll(filepath.Join(home, ".gemini"), 0o700)
	os.WriteFile(filepath.Join(home, ".gemini", "settings.json"), []byte(`{"theme":"x"}`), 0o600)
	if g := withMCP("gemini", "http://h:1/mcp", []string{"gemini"}); len(g) != 1 {
		t.Fatalf("gemini argv: %q", g)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".gemini", "settings.json"))
	if !strings.Contains(string(b), `"theme": "x"`) || !strings.Contains(string(b), "$BRINE_MCP_TOKEN") {
		t.Fatalf("gemini settings: %s", b)
	}
}

func TestActivityFor(t *testing.T) {
	cases := []struct {
		src  string
		in   hookInput
		want string
		set  bool
	}{
		{"claude", hookInput{Event: "PreToolUse", ToolName: "Bash", ToolInput: map[string]any{"command": "npm run migrate\nsecond line"}}, "Bash\tnpm run migrate", true},
		{"claude", hookInput{Event: "PreToolUse", ToolName: "Edit", CWD: "/workspace/app", ToolInput: map[string]any{"file_path": "/workspace/app/src/x.ts"}}, "Edit\tsrc/x.ts", true},
		{"claude", hookInput{Event: "PreToolUse", ToolName: "Read", ToolInput: map[string]any{"file_path": "/workspace/README.md"}}, "Read\tREADME.md", true},
		{"claude", hookInput{Event: "PreToolUse", ToolName: "TodoWrite", ToolInput: map[string]any{"todos": []any{}}}, "TodoWrite\t", true},
		{"gemini", hookInput{Event: "BeforeTool", ToolName: "run_shell_command", ToolInput: map[string]any{"command": "ls\t-la"}}, "run_shell_command\tls -la", true},
		{"claude", hookInput{Event: "UserPromptSubmit"}, "", true},
		{"gemini", hookInput{Event: "BeforeAgent"}, "", true},
		{"claude", hookInput{Event: "PreToolUse"}, "", false},
		{"claude", hookInput{Event: "Stop"}, "", false},
		{"codex", hookInput{Type: "agent-turn-complete"}, "", false},
	}
	for _, c := range cases {
		got, set := activityFor(c.src, c.in)
		if got != c.want || set != c.set {
			t.Errorf("%s %+v = %q %v, want %q %v", c.src, c.in, got, set, c.want, c.set)
		}
	}
	long, _ := activityFor("claude", hookInput{Event: "PreToolUse", ToolName: "Bash",
		ToolInput: map[string]any{"command": strings.Repeat("é", 400) + "\x1b[31m"}})
	if len(long) > maxActivity || !strings.HasSuffix(long, "…") || strings.ContainsRune(long, 0x1b) {
		t.Errorf("not capped or not clean: %d bytes", len(long))
	}
}

func TestEventWritesActivity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	eventCmd([]string{"claude"}, strings.NewReader(`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"make"}}`))
	b, _ := os.ReadFile(filepath.Join(home, ".brine", "activity"))
	a, _ := os.ReadFile(filepath.Join(home, ".brine", "attention"))
	if string(b) != "Bash\tmake\n" || !strings.HasPrefix(string(a), "working ") {
		t.Fatalf("activity %q attention %q", b, a)
	}
	clearAttention()
	if _, err := os.Stat(filepath.Join(home, ".brine", "activity")); !os.IsNotExist(err) {
		t.Fatal("activity not cleared")
	}
}

func TestEventIgnoredInAChatTurn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRINE_CHAT", "1")
	eventCmd([]string{"claude"}, strings.NewReader(`{"hook_event_name":"StopFailure"}`))
	if _, err := os.Stat(filepath.Join(home, ".brine", "attention")); err == nil {
		t.Fatal("a chat turn's failure must not mark the machine as waiting")
	}
}
