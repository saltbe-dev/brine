package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTakeGunter(t *testing.T) {
	s := map[string]string{"BRINE_GUNTER_MCP": "github, files,brine,bad name,a.b,-x", "BRINE_GUNTER_TOKEN": "t"}
	got := takeGunter(s)
	if strings.Join(got, ",") != "github,files" {
		t.Fatalf("names %v", got)
	}
	if _, ok := s["BRINE_GUNTER_MCP"]; ok {
		t.Fatal("the names stay in the CLI's environment")
	}
	if s["BRINE_GUNTER_TOKEN"] != "t" {
		t.Fatal("the token is needed in the environment")
	}
	if takeGunter(map[string]string{}) != nil {
		t.Fatal("names from nowhere")
	}
}

func TestWithGunterClaudeAndCodex(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	url := "http://host.docker.internal:7435/mcp"
	argv := withGunter("claude", url, []string{"github"}, []string{"claude"})
	if len(argv) != 3 || argv[1] != "--mcp-config" {
		t.Fatalf("argv %v", argv)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(argv[2]), &cfg); err != nil {
		t.Fatal(err)
	}
	s := cfg.MCPServers["github"]
	if s.URL != "http://host.docker.internal:7435/gunter/mcp/github" || s.Headers["Authorization"] != "Bearer ${BRINE_GUNTER_TOKEN}" {
		t.Fatalf("server %+v", s)
	}
	codex := strings.Join(withGunter("codex", url, []string{"github"}, []string{"codex"}), " ")
	if !strings.Contains(codex, `mcp_servers.github.url="http://host.docker.internal:7435/gunter/mcp/github"`) ||
		!strings.Contains(codex, `mcp_servers.github.bearer_token_env_var="BRINE_GUNTER_TOKEN"`) {
		t.Fatalf("codex %s", codex)
	}
	// Nothing to add: the argv as it was.
	if got := withGunter("claude", url, nil, []string{"claude"}); len(got) != 1 {
		t.Fatalf("argv %v", got)
	}
}

func TestWithGunterFilesAreCleared(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	url := "http://h:1/mcp"
	// The person's own server in the file stays.
	if err := os.MkdirAll(filepath.Join(home, ".gemini"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gemini", "settings.json"), []byte(`{"mcpServers":{"mine":{"command":"x"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	withGunter("gemini", url, []string{"github", "files"}, []string{"gemini"})
	read := func(f string) map[string]any {
		b, _ := os.ReadFile(filepath.Join(home, f))
		var cfg map[string]any
		_ = json.Unmarshal(b, &cfg)
		s, _ := cfg["mcpServers"].(map[string]any)
		return s
	}
	s := read(".gemini/settings.json")
	if len(s) != 3 || s["github"].(map[string]any)["httpUrl"] != "http://h:1/gunter/mcp/github" {
		t.Fatalf("servers %v", s)
	}
	// Gunter off at the next start: Brine's servers go, the person's stay.
	withGunter("gemini", url, nil, []string{"gemini"})
	if s := read(".gemini/settings.json"); len(s) != 1 || s["mine"] == nil {
		t.Fatalf("after: %v", s)
	}
	withGunter("antigravity", url, []string{"files"}, []string{"agy"})
	s = read(".gemini/config/mcp_config.json")
	args, _ := s["files"].(map[string]any)["args"].([]any)
	if len(args) != 3 || args[1] != "--gunter" || args[2] != "files" {
		t.Fatalf("antigravity %v", s)
	}
}

func TestGunterMCPCmdStreams(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path+" "+r.Header.Get("Authorization")+" "+r.Header.Get("Mcp-Session-Id"))
		if r.URL.Path != "/gunter/mcp/files" {
			http.NotFound(w, r)
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		if m.Method == "initialize" {
			w.Header().Set("Mcp-Session-Id", "sess-1")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
			return
		}
		if len(m.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"tools\":[]}}\n\n"))
	}))
	defer srv.Close()
	t.Setenv("BRINE_MCP_URL", srv.URL+"/mcp")
	t.Setenv("BRINE_GUNTER_TOKEN", "tok")
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
`)
	var out bytes.Buffer
	if err := gunterMCPCmd("files", in, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(out.String(), `"tools":[]`) {
		t.Fatalf("out %q", out.String())
	}
	if seen[0] != "/gunter/mcp/files Bearer tok " || !strings.HasSuffix(seen[len(seen)-1], " sess-1") {
		t.Fatalf("seen %v", seen)
	}
	if err := gunterMCPCmd("../x", strings.NewReader(""), &out); err == nil {
		t.Fatal("a bad name was taken")
	}
}
