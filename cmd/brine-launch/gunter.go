package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// The MCP servers Gunter guards (internal/gunter): while Gunter is on for
// the session's project, the daemon sends their names on stdin
// (BRINE_GUNTER_MCP, not a secret) with a token of the session's own
// (BRINE_GUNTER_TOKEN), and each server is added to the CLI at Brine's MCP
// endpoint, under /gunter/mcp/NAME. The daemon passes each call to Gunter;
// the session never gets Gunter's tokens or the servers' own. Without them
// (Gunter off, or on but not reachable) the CLI gets none, and whatever an
// earlier start added to its files is removed.

const gunterPath = "/gunter/mcp/"

// gunterName is internal/gunter's rule for a server's name.
var gunterName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// gunterAdded lists, in the CLI's home, the servers an earlier start added
// to the CLIs' own files, so they are removed when they go.
const gunterAdded = ".brine-gunter.json"

// takeGunter removes the names from the secrets (they are not for the CLI's
// environment) and keeps the valid ones.
func takeGunter(secrets map[string]string) []string {
	v, ok := secrets["BRINE_GUNTER_MCP"]
	if !ok {
		return nil
	}
	delete(secrets, "BRINE_GUNTER_MCP")
	var out []string
	for _, n := range strings.Split(v, ",") {
		if n = strings.TrimSpace(n); gunterName.MatchString(n) && n != "brine" && n != "browser" {
			out = append(out, n)
		}
	}
	return out
}

// gunterURL is a guarded server's address at Brine's endpoint.
func gunterURL(mcpURL, name string) string {
	return strings.TrimSuffix(mcpURL, "/mcp") + gunterPath + name
}

// withGunter adds the guarded servers to the CLI. Gemini CLI and the
// Antigravity CLI read them from their files; Claude Code and Codex from
// their arguments, so nothing of them outlives the start.
func withGunter(cli, mcpURL string, names []string, argv []string) []string {
	clearGunter()
	if len(names) == 0 || mcpURL == "" {
		return argv
	}
	switch cli {
	case "claude":
		servers := map[string]any{}
		for _, n := range names {
			servers[n] = map[string]any{"type": "http", "url": gunterURL(mcpURL, n),
				"headers": map[string]string{"Authorization": "Bearer ${BRINE_GUNTER_TOKEN}"}}
		}
		b, _ := json.Marshal(map[string]any{"mcpServers": servers})
		return append(append([]string{}, argv...), "--mcp-config", string(b))
	case "codex":
		out := append([]string{}, argv...)
		for _, n := range names {
			out = append(out,
				"-c", "mcp_servers."+n+".url="+strconv.Quote(gunterURL(mcpURL, n)),
				"-c", "mcp_servers."+n+`.bearer_token_env_var="BRINE_GUNTER_TOKEN"`,
				"-c", "mcp_servers."+n+".tool_timeout_sec="+strconv.Itoa(mcpToolTimeout))
		}
		return out
	case "gemini":
		_ = mergeJSON(".gemini/settings.json", func(cfg map[string]any) {
			servers, _ := cfg["mcpServers"].(map[string]any)
			if servers == nil {
				servers = map[string]any{}
			}
			for _, n := range names {
				servers[n] = map[string]any{"httpUrl": gunterURL(mcpURL, n),
					"headers": map[string]string{"Authorization": "Bearer $BRINE_GUNTER_TOKEN"}, "timeout": mcpToolTimeout * 1000}
			}
			cfg["mcpServers"] = servers
		})
		rememberGunter(names)
	case "antigravity":
		_ = mergeJSON(".gemini/config/mcp_config.json", func(cfg map[string]any) {
			servers, _ := cfg["mcpServers"].(map[string]any)
			if servers == nil {
				servers = map[string]any{}
			}
			for _, n := range names {
				servers[n] = map[string]any{"command": "brine-launch", "args": []string{"mcp", "--gunter", n}}
			}
			cfg["mcpServers"] = servers
		})
		rememberGunter(names)
	}
	return argv
}

func rememberGunter(names []string) {
	b, _ := json.Marshal(names)
	_ = os.WriteFile(filepath.Join(homeDir(), gunterAdded), b, 0o600)
}

// clearGunter removes the servers an earlier start added to the files.
func clearGunter() {
	p := filepath.Join(homeDir(), gunterAdded)
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var names []string
	_ = json.Unmarshal(b, &names)
	drop := func(cfg map[string]any) {
		servers, _ := cfg["mcpServers"].(map[string]any)
		for _, n := range names {
			delete(servers, n)
		}
	}
	for _, f := range []string{".gemini/settings.json", ".gemini/config/mcp_config.json"} {
		if _, err := os.Stat(filepath.Join(homeDir(), f)); err == nil {
			_ = mergeJSON(f, drop)
		}
	}
	_ = os.Remove(p)
}

// gunterMCPCmd is a guarded server on stdin and stdout, for the Antigravity
// CLI: each message goes to Brine's endpoint with the session's token and
// the MCP session id Gunter gave; answers may come as JSON or as an event
// stream.
func gunterMCPCmd(name string, in io.Reader, out io.Writer) error {
	base, token := os.Getenv("BRINE_MCP_URL"), os.Getenv("BRINE_GUNTER_TOKEN")
	if base == "" || token == "" || !gunterName.MatchString(name) {
		return errors.New("no server guarded by Gunter in this container")
	}
	url := gunterURL(base, name)
	var wg sync.WaitGroup
	var mu, smu sync.Mutex
	sessionID := ""
	write := func(b []byte) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = out.Write(append(bytes.TrimSpace(b), '\n'))
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64<<10), 2<<20)
	for sc.Scan() {
		msg := bytes.Clone(bytes.TrimSpace(sc.Bytes()))
		if len(msg) == 0 {
			continue
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(msg, &m)
		send := func() {
			smu.Lock()
			sid := sessionID
			smu.Unlock()
			answers, sid2, err := gunterPost(url, token, sid, msg)
			if sid2 != "" {
				smu.Lock()
				sessionID = sid2
				smu.Unlock()
			}
			if err != nil {
				if len(m.ID) > 0 {
					b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID,
						"error": map[string]any{"code": -32000, "message": err.Error()}})
					write(b)
				}
				return
			}
			for _, a := range answers {
				write(a)
			}
		}
		if m.Method == "initialize" {
			send() // the session id comes with its answer: before anything else
			continue
		}
		wg.Go(send)
	}
	wg.Wait()
	return sc.Err()
}

// gunterPost sends one message and returns the messages that answer it.
func gunterPost(url, token, sessionID string, msg []byte) ([][]byte, string, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(msg))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", errors.New("Brine cannot be reached from this container")
	}
	defer resp.Body.Close()
	sid := resp.Header.Get("Mcp-Session-Id")
	if resp.StatusCode == http.StatusAccepted {
		return nil, sid, nil
	}
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, sid, fmt.Errorf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(b))
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		if err != nil || len(bytes.TrimSpace(b)) == 0 {
			return nil, sid, err
		}
		return [][]byte{b}, sid, nil
	}
	var out [][]byte
	var data bytes.Buffer
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "data:"):
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		case line == "":
			if data.Len() > 0 {
				out = append(out, bytes.Clone(data.Bytes()))
				data.Reset()
			}
		}
	}
	if data.Len() > 0 {
		out = append(out, data.Bytes())
	}
	return out, sid, sc.Err()
}
