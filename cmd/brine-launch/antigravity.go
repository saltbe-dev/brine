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
	"sync"
	"time"
)

// The Antigravity CLI (agy) with Brine's MCP server. Unlike the other CLIs it
// does not expand variables in an MCP server's headers, and the token must
// not be written to a file: it starts `brine-launch mcp` instead, which reads
// the token from its environment.

// agyMCP adds Brine's MCP server to agy's own list.
func agyMCP() error {
	return mergeJSON(".gemini/config/mcp_config.json", func(cfg map[string]any) {
		servers, _ := cfg["mcpServers"].(map[string]any)
		if servers == nil {
			servers = map[string]any{}
		}
		servers["brine"] = map[string]any{"command": "brine-launch", "args": []string{"mcp"}}
		cfg["mcpServers"] = servers
	})
}

// agySettings are agy's settings for one run (--settings, never saved): it
// may use Brine's tools without asking, since Brine gates them itself. Run
// unattended, agy refuses whatever else it would have to ask for.
func agySettings(apiKey bool) string {
	cfg := map[string]any{"permissions": map[string]any{"allow": []string{"mcp(brine/*)"}}}
	if apiKey {
		cfg["modelProvider"] = "gemini"
	}
	b, _ := json.Marshal(cfg)
	return string(b)
}

// agyInput is a message as agy reads it on stdin with --input-format
// stream-json.
func agyInput(text string) string {
	b, _ := json.Marshal(map[string]any{"event": "user", "message": map[string]string{"role": "user", "content": text}})
	return string(b) + "\n"
}

// agyKeyring runs one chat turn's argv with the keyring that holds the Google
// sign-in, on a D-Bus of its own that ends with it (Brine's machine outlives
// its turns, so nothing may stay behind).
func agyKeyring(thread string, argv []string) ([]string, string, error) {
	dir := filepath.Join(os.TempDir(), "brine-xdg-"+thread)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", err
	}
	return append([]string{"dbus-run-session", "--", "brine-keyring"}, argv...), dir, nil
}

// agyQuota matches agy's log when the model refused a request for lack of
// quota. agy goes on retrying for many minutes and says nothing of it.
var agyQuota = regexp.MustCompile(`attempt (\d+) failed \(Error 429\b`)

// agyQuotaTries is how many refusals in a row mean the quota is used up, not
// a busy minute (about 40 seconds of agy's own waiting).
const agyQuotaTries = 4

// quotaSpent reads what agy added to its log and reports whether it gave up
// hope for this turn.
func quotaSpent(log []byte) bool {
	for _, m := range agyQuota.FindAllSubmatch(log, -1) {
		if n, _ := strconv.Atoi(string(m[1])); n >= agyQuotaTries {
			return true
		}
	}
	return false
}

// watchAgyQuota calls spent once if agy's log says the quota is used up,
// until done closes.
func watchAgyQuota(log string, every time.Duration, done <-chan struct{}, spent func()) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if b, err := os.ReadFile(log); err == nil && quotaSpent(b) {
				spent()
				return
			}
		}
	}
}

// agyQuotaResult is what the daemon reads as the end of such a turn.
const agyQuotaResult = `{"event":"result","result":{"status":"ERROR","error":"You have used up your Antigravity quota (usage limit)."}}`

// mcpCmd is an MCP server on stdin and stdout that passes every request on to
// Brine's MCP endpoint, with the token from the environment.
func mcpCmd(in io.Reader, out io.Writer) error {
	url, token := os.Getenv("BRINE_MCP_URL"), os.Getenv("BRINE_MCP_TOKEN")
	if url == "" || token == "" {
		return errors.New("no Brine MCP endpoint in this container")
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64<<10), 2<<20)
	for sc.Scan() {
		msg := bytes.Clone(bytes.TrimSpace(sc.Bytes()))
		if len(msg) == 0 {
			continue
		}
		// At the same time: a tool call can wait minutes for a session.
		wg.Go(func() {
			b, err := mcpPost(url, token, msg)
			var m struct {
				ID json.RawMessage `json:"id"`
			}
			_ = json.Unmarshal(msg, &m)
			if len(m.ID) == 0 { // a notification gets no answer
				return
			}
			if err != nil {
				b, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID,
					"error": map[string]any{"code": -32000, "message": err.Error()}})
			}
			mu.Lock()
			defer mu.Unlock()
			_, _ = out.Write(append(bytes.TrimSpace(b), '\n'))
		})
	}
	wg.Wait()
	return sc.Err()
}

func mcpPost(url, token string, msg []byte) ([]byte, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(msg))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, errors.New("Brine cannot be reached from this container")
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Brine answered HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(b))
	}
	return b, nil
}
