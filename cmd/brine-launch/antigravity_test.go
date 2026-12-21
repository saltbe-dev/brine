package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgyChat(t *testing.T) {
	const th = "0b6a5f8e-1c2d-4e3f-8a9b-0c1d2e3f4a5b"
	a, err := chatArgv("antigravity", th, "", "http://h/mcp")
	if s := strings.Join(a, " "); err != nil || s != "agy --input-format stream-json --output-format stream-json" {
		t.Fatalf("%s %v", s, err)
	}
	a, _ = chatArgv("antigravity", th, "c-1", "")
	if s := strings.Join(a, " "); !strings.HasSuffix(s, "--conversation c-1") {
		t.Fatalf("resume: %s", s)
	}
	if _, err := chatArgv("antigravity", th, "--dangerously-skip-permissions", ""); err == nil {
		t.Fatal("an option taken for a conversation id")
	}
	in, err := buildInput("antigravity", "say \"hi\"\n-x", nil)
	var m struct {
		Event   string
		Message struct{ Role, Content string }
	}
	if err != nil || strings.Count(in.stdin, "\n") != 1 || json.Unmarshal([]byte(in.stdin), &m) != nil ||
		m.Event != "user" || m.Message.Role != "user" || m.Message.Content != "say \"hi\"\n-x" {
		t.Fatalf("stdin %q %v", in.stdin, err)
	}
	if s := agySettings(false); s != `{"permissions":{"allow":["mcp(brine/*)"]}}` {
		t.Fatalf("settings %s", s)
	}
	if s := agySettings(true); !strings.Contains(s, `"modelProvider":"gemini"`) {
		t.Fatalf("settings with a key %s", s)
	}
}

// The token reaches agy's MCP server through the environment only.
func TestAgyMCPHasNoToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRINE_MCP_TOKEN", "brine_agent_secret")
	argv := withMCP("antigravity", "http://h/mcp", []string{"brine-keyring", "agy"})
	b, err := os.ReadFile(filepath.Join(home, ".gemini/config/mcp_config.json"))
	if err != nil || !strings.Contains(string(b), `"brine-launch"`) || strings.Contains(string(b), "secret") {
		t.Fatalf("%s %v", b, err)
	}
	if s := strings.Join(argv, " "); !strings.HasPrefix(s, "brine-keyring agy --settings") || strings.Contains(s, "secret") {
		t.Fatalf("argv %s", s)
	}
}

func TestQuotaSpent(t *testing.T) {
	line := func(n string) string {
		return "I1221 17:22 446 machine_generate.go:597] Run: attempt " + n + " failed (Error 429, Message: You exceeded your current quota, Status: RESOURCE_EXHAUSTED), retrying in 5s\n"
	}
	if quotaSpent([]byte(line("1") + line("2") + line("3"))) {
		t.Fatal("gave up on a busy minute")
	}
	if !quotaSpent([]byte(line("3") + line("4"))) {
		t.Fatal("missed it")
	}
	if quotaSpent([]byte(strings.ReplaceAll(line("9"), "429", "503"))) {
		t.Fatal("another error taken for the quota")
	}
}

func TestMCPBridge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.Header.Get("Authorization") != "Bearer tok":
			http.Error(w, "no", http.StatusUnauthorized)
		case !bytes.Contains(b, []byte(`"id"`)):
			w.WriteHeader(http.StatusAccepted)
		default:
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`+"\n")
		}
	}))
	defer srv.Close()
	t.Setenv("BRINE_MCP_URL", srv.URL)
	t.Setenv("BRINE_MCP_TOKEN", "tok")
	const in = `{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" + `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	var out bytes.Buffer
	if err := mcpCmd(strings.NewReader(in), &out); err != nil || out.String() != `{"jsonrpc":"2.0","id":1,"result":{}}`+"\n" {
		t.Fatalf("%q %v", out.String(), err)
	}
	t.Setenv("BRINE_MCP_TOKEN", "bad")
	out.Reset()
	if err := mcpCmd(strings.NewReader(in), &out); err != nil || !strings.Contains(out.String(), `"error"`) || strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("%q %v", out.String(), err)
	}
	t.Setenv("BRINE_MCP_TOKEN", "")
	if mcpCmd(strings.NewReader(in), &out) == nil {
		t.Fatal("ran without a token")
	}
}
