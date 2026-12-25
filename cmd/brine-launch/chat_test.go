package main

import (
	"strings"
	"testing"
)

func TestReadChatInput(t *testing.T) {
	sec, msg, err := readChatInput(strings.NewReader("CLAUDE_CODE_OAUTH_TOKEN=x\nBRINE_MCP_TOKEN=y\n---\nhello\n---\nworld\n"))
	if err != nil || sec["CLAUDE_CODE_OAUTH_TOKEN"] != "x" || sec["BRINE_MCP_TOKEN"] != "y" || msg != "hello\n---\nworld" {
		t.Fatalf("%v %q %v", sec, msg, err)
	}
	// Only files: no text.
	if _, msg, err := readChatInput(strings.NewReader("---\n  \n")); err != nil || msg != "" {
		t.Fatalf("no text: %q %v", msg, err)
	}
	if _, _, err := readChatInput(strings.NewReader("hello")); err == nil {
		t.Fatal("missing separator accepted")
	}
	if _, _, err := readChatInput(strings.NewReader("PATH=/x\n---\nhi")); err == nil {
		t.Fatal("unknown secret accepted")
	}
}

func TestChatArgv(t *testing.T) {
	const th = "0b6a5f8e-1c2d-4e3f-8a9b-0c1d2e3f4a5b"
	a, _ := chatArgv("claude", th, "", "http://h:7434/mcp")
	s := strings.Join(a, " ")
	for _, want := range []string{"claude -p --output-format stream-json", "--session-id " + th, "--strict-mcp-config", "--allowedTools mcp__brine", "--append-system-prompt You are Brine"} {
		if !strings.Contains(s, want) {
			t.Fatalf("claude argv lacks %q: %s", want, s)
		}
	}
	if i := indexOf(a, "--tools"); i < 0 || a[i+1] != "" {
		t.Fatalf("claude keeps its own tools: %v", a)
	}
	a, _ = chatArgv("claude", th, "1", "")
	if s := strings.Join(a, " "); !strings.HasSuffix(s, "--resume "+th) || strings.Contains(s, "mcp-config") {
		t.Fatalf("resume: %s", s)
	}
	a, _ = chatArgv("codex", th, "", "http://h/mcp")
	if s := strings.Join(a, " "); !strings.HasPrefix(s, "codex exec --json") || !strings.HasSuffix(s, " -") || !strings.Contains(s, `sandbox_mode="read-only"`) {
		t.Fatalf("codex: %s", s)
	} else if !strings.Contains(s, `mcp_servers.brine.default_tools_approval_mode="approve"`) || !strings.Contains(s, "mcp_servers.brine.tool_timeout_sec=900") {
		// Without it codex exec refuses every one of Brine's tools.
		t.Fatalf("codex may not use Brine's tools: %s", s)
	}
	a, _ = chatArgv("codex", th, "019a-thread", "")
	if s := strings.Join(a, " "); !strings.HasPrefix(s, "codex exec resume") || !strings.HasSuffix(s, "019a-thread -") {
		t.Fatalf("codex resume: %s", s)
	}
	if _, err := chatArgv("codex", th, "x; rm", ""); err == nil {
		t.Fatal("bad codex id accepted")
	}
	a, _ = chatArgv("gemini", th, "1", "http://h/mcp")
	if s := strings.Join(a, " "); !strings.Contains(s, "-o stream-json") || !strings.HasSuffix(s, "--resume latest") || !strings.Contains(s, "--allowed-mcp-server-names brine") {
		t.Fatalf("gemini: %s", s)
	}
	if _, err := chatArgv("shell", th, "", ""); err == nil {
		t.Fatal("shell accepted")
	}
	if !threadRe.MatchString(th) || threadRe.MatchString("../x") {
		t.Fatal("thread id check")
	}
}

func indexOf(a []string, s string) int {
	for i, v := range a {
		if v == s {
			return i
		}
	}
	return -1
}

// The chat's Tools menu: web search gives Claude its web tools (and only
// those), allowed without asking, beside Brine's; effort is passed through.
// Codex gets live search and high reasoning.
func TestChatArgvTools(t *testing.T) {
	th := "0b6a5f8e-1c2d-4e3f-8a9b-0c1d2e3f4a5b"
	a, err := chatArgv("claude", th, "", "http://h:7434/mcp", chatTurn{web: true, effort: "xhigh"})
	if err != nil {
		t.Fatal(err)
	}
	j := strings.Join(a, "\x00")
	for _, want := range []string{"--tools\x00WebSearch,WebFetch\x00", "--effort\x00xhigh\x00", "--allowedTools\x00mcp__brine,WebSearch,WebFetch"} {
		if !strings.Contains(j, want) {
			t.Errorf("claude argv lacks %q: %q", want, a)
		}
	}
	if !strings.Contains(j, "WebFetch). Say where") {
		t.Errorf("the persona does not mention the web: %q", a)
	}
	a, _ = chatArgv("claude", th, "", "")
	j = strings.Join(a, "\x00")
	if !strings.Contains(j, "--tools\x00\x00") || strings.Contains(j, "--effort") || strings.Contains(j, "--allowedTools") {
		t.Errorf("a plain turn has tools or effort: %q", a)
	}
	a, _ = chatArgv("codex", th, "", "", chatTurn{web: true, effort: "max"})
	j = strings.Join(a, " ")
	if !strings.Contains(j, `web_search="live"`) || !strings.Contains(j, `model_reasoning_effort="high"`) {
		t.Errorf("codex argv: %q", a)
	}
	if _, err := parseChat([]string{"--thread", th, "--effort", "huge"}); err == nil {
		t.Error("a bad --effort was taken")
	}
	o, err := parseChat([]string{"--thread", th, "--web", "--effort", "high"})
	if err != nil || !o.web || o.effort != "high" {
		t.Errorf("parseChat: %+v %v", o, err)
	}
}
