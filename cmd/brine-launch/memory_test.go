package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The brief comes base64 on stdin, never reaches the CLI's environment, and
// goes in each CLI's own instructions.
func TestBriefInEachCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	brief := "decision: chi for routing (m-1)\nfix: \"go 1.27\" needs `toolchain` \\ é (m-2)"
	secrets := map[string]string{"BRINE_MCP_TOKEN": "brine_mem_s_x", "BRINE_MEMORY_BRIEF": base64.StdEncoding.EncodeToString([]byte(brief))}
	got := takeBrief(secrets)
	if got != brief {
		t.Fatalf("brief %q", got)
	}
	if _, ok := secrets["BRINE_MEMORY_BRIEF"]; ok || secrets["BRINE_MCP_TOKEN"] == "" {
		t.Fatalf("secrets after: %v", secrets)
	}
	if takeBrief(map[string]string{"BRINE_MEMORY_BRIEF": "%%%"}) != "" {
		t.Fatal("bad base64 taken")
	}

	// Claude Code (and a local session, which is Claude Code): its system prompt.
	argv := withBrief("claude", got, false, []string{"claude"})
	if len(argv) != 3 || argv[1] != "--append-system-prompt" || !strings.HasSuffix(argv[2], brief) {
		t.Fatalf("claude: %q", argv)
	}

	// While memory is on, Claude Code is also told to use Brine's memory, with or without a brief.
	argv = withBrief("claude", got, true, []string{"claude"})
	if len(argv) != 3 || !strings.HasPrefix(argv[2], memoryNote) || !strings.HasSuffix(argv[2], brief) {
		t.Fatalf("claude with memory: %q", argv)
	}
	argv = withBrief("claude", "", true, []string{"claude"})
	if len(argv) != 3 || argv[1] != "--append-system-prompt" || argv[2] != memoryNote {
		t.Fatalf("claude without a brief: %q", argv)
	}
	if argv = withBrief("codex", "", true, []string{"codex"}); len(argv) != 1 {
		t.Fatalf("codex without a brief: %q", argv)
	}

	// Codex: developer instructions, a TOML string Codex reads back as is.
	argv = withBrief("codex", got, false, []string{"codex"})
	if len(argv) != 3 || argv[1] != "-c" || !strings.HasPrefix(argv[2], "developer_instructions=") {
		t.Fatalf("codex: %q", argv)
	}
	// A JSON string with only the escapes TOML's basic strings share
	// (\" \\ \n \uXXXX), and no raw line break.
	v := strings.TrimPrefix(argv[2], "developer_instructions=")
	var back string
	if err := json.Unmarshal([]byte(v), &back); err != nil || !strings.HasSuffix(back, brief) ||
		!strings.Contains(v, `\n`) || strings.ContainsAny(v, "\n\r") || strings.Contains(v, `\x`) {
		t.Fatalf("codex TOML: %v %q", err, v)
	}

	// Gemini CLI: a context file of its own, next to the person's GEMINI.md.
	if err := os.MkdirAll(filepath.Join(home, ".gemini"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(home, ".gemini", "settings.json"), []byte(`{"context":{"fileName":"AGENTS.md"},"ui":{"theme":"x"}}`), 0o600)
	if argv := withBrief("gemini", got, false, []string{"gemini"}); len(argv) != 1 {
		t.Fatalf("gemini argv: %q", argv)
	}
	b, err := os.ReadFile(filepath.Join(home, ".gemini", briefFile))
	if err != nil || !strings.Contains(string(b), brief) {
		t.Fatalf("gemini file: %v %q", err, b)
	}
	var s map[string]any
	b, _ = os.ReadFile(filepath.Join(home, ".gemini", "settings.json"))
	_ = json.Unmarshal(b, &s)
	names, _ := s["context"].(map[string]any)["fileName"].([]any)
	if !slices.Equal(names, []any{"AGENTS.md", briefFile}) || s["ui"] == nil {
		t.Fatalf("gemini settings: %s", b)
	}
	withBrief("gemini", got, false, []string{"gemini"}) // twice: listed once
	b, _ = os.ReadFile(filepath.Join(home, ".gemini", "settings.json"))
	if strings.Count(string(b), briefFile) != 1 {
		t.Fatalf("listed twice: %s", b)
	}
	// No brief at the next start: the old one goes.
	withBrief("gemini", "", false, []string{"gemini"})
	if _, err := os.Stat(filepath.Join(home, ".gemini", briefFile)); !os.IsNotExist(err) {
		t.Fatalf("old brief kept: %v", err)
	}

	// Antigravity reads it in the MCP instructions; no brief, nothing added.
	if argv := withBrief("antigravity", got, false, []string{"agy"}); len(argv) != 1 {
		t.Fatalf("antigravity: %q", argv)
	}
	if argv := withBrief("claude", "", false, []string{"claude"}); len(argv) != 1 {
		t.Fatalf("empty brief: %q", argv)
	}
}

func TestAddContextFileDefault(t *testing.T) {
	cfg := map[string]any{}
	addContextFile(cfg, briefFile)
	names := cfg["context"].(map[string]any)["fileName"].([]any)
	if !slices.Equal(names, []any{"GEMINI.md", briefFile}) {
		t.Fatalf("%v", names)
	}
}
