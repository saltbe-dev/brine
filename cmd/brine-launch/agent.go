package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// The Brine agent is a normal CLI session that also gets Brine's MCP server.
// The daemon sets BRINE_MCP_URL in the container and sends BRINE_MCP_TOKEN
// on stdin; the CLI expands the token from its environment, so it is never
// written to a file or an argv.

// withMCP adds the Brine MCP server to a CLI's argv (or, for Gemini, to its
// settings file).
func withMCP(cli, url string, argv []string) []string {
	switch cli {
	case "claude":
		_ = mergeJSON(".claude.json", func(cfg map[string]any) {
			projects, _ := cfg["projects"].(map[string]any)
			if projects == nil {
				projects = map[string]any{}
			}
			ws, _ := projects[workdir].(map[string]any)
			if ws == nil {
				ws = map[string]any{}
			}
			ws["hasTrustDialogAccepted"] = true
			projects[workdir] = ws
			cfg["projects"] = projects
		})
		cfg := map[string]any{"mcpServers": map[string]any{"brine": map[string]any{
			"type": "http", "url": url,
			"headers": map[string]string{"Authorization": "Bearer ${BRINE_MCP_TOKEN}"},
		}}}
		b, _ := json.Marshal(cfg)
		// Brine gates its own tools (approvals), so Claude need not ask too.
		return append(append([]string{}, argv...), "--mcp-config", string(b), "--allowedTools", "mcp__brine")
	case "codex":
		return append(append(append([]string{}, argv...), codexMCP(url)...),
			"-c", `projects={"/workspace"={trust_level="trusted"}}`)
	case "antigravity":
		_ = agyMCP()
		return append(append([]string{}, argv...), "--settings", agySettings(false))
	case "gemini":
		_ = geminiMCP(url)
		_ = mergeJSON(".gemini/trustedFolders.json", func(cfg map[string]any) { cfg[workdir] = "TRUST_FOLDER" })
	}
	return argv
}

// mcpToolTimeout is how long a CLI waits for one of Brine's tools, in seconds:
// they hold a call open while they wait for a session or for an approval.
const mcpToolTimeout = 900

// codexMCP are Codex's options for Brine's MCP server. Without the approval
// mode Codex asks before each tool, and an unattended run (codex exec)
// refuses them all; Brine gates its own tools (approvals), as with Claude.
func codexMCP(url string) []string {
	return []string{
		"-c", "mcp_servers.brine.url=" + strconv.Quote(url),
		"-c", `mcp_servers.brine.bearer_token_env_var="BRINE_MCP_TOKEN"`,
		"-c", `mcp_servers.brine.default_tools_approval_mode="approve"`,
		"-c", "mcp_servers.brine.tool_timeout_sec=" + strconv.Itoa(mcpToolTimeout),
	}
}

// The agent's workspace holds only Brine's instructions, so the CLIs are told
// to trust it (as every session's workspace is, see access.go).

func geminiMCP(url string) error {
	return mergeJSON(".gemini/settings.json", func(cfg map[string]any) {
		servers, _ := cfg["mcpServers"].(map[string]any)
		if servers == nil {
			servers = map[string]any{}
		}
		servers["brine"] = map[string]any{
			"httpUrl": url,
			"headers": map[string]string{"Authorization": "Bearer $BRINE_MCP_TOKEN"},
			"trust":   true,
		}
		cfg["mcpServers"] = servers
	})
}

// geminiAPIKey makes Gemini CLI use the API key it was given instead of
// asking which sign-in to use.
func geminiAPIKey() error {
	return mergeJSON(".gemini/settings.json", func(cfg map[string]any) {
		sec, _ := cfg["security"].(map[string]any)
		if sec == nil {
			sec = map[string]any{}
		}
		auth, _ := sec["auth"].(map[string]any)
		if auth == nil {
			auth = map[string]any{}
		}
		auth["selectedType"] = "gemini-api-key"
		sec["auth"] = auth
		cfg["security"] = sec
	})
}

// agyAPIKey makes the Antigravity CLI use GEMINI_API_KEY: it reads the key
// only when its settings pick the "gemini" model provider.
func agyAPIKey() error {
	return mergeJSON(".gemini/antigravity-cli/settings.json", func(cfg map[string]any) {
		cfg["modelProvider"] = "gemini"
	})
}

// mergeJSON edits a JSON object file under $HOME (created if missing). A
// file that is not plain JSON (some CLIs accept comments) is left as it is
// rather than replaced.
func mergeJSON(rel string, edit func(map[string]any)) error {
	home := os.Getenv("HOME")
	if home == "" {
		home = "/home/brine"
	}
	p := filepath.Join(home, rel)
	cfg := map[string]any{}
	if b, err := os.ReadFile(p); err == nil && len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &cfg); err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		if cfg == nil { // the file held null
			cfg = map[string]any{}
		}
	}
	edit(cfg)
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o600)
}
