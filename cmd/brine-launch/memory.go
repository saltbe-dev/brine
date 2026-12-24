package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// A coding session's memory (session.MemoryConfig): its CLI reaches the
// memory tools of Brine's MCP endpoint with BRINE_MCP_TOKEN (withMCP), and
// the project's brief goes in the CLI's own instructions as it starts, so
// the agent knows what earlier sessions found without reading it all again.

// maxBrief bounds the brief Brine passes (Chip's and Brine's are ~1500
// characters).
const maxBrief = 8 << 10

// briefFile is where Gemini CLI reads the brief, in its home: a context
// file of its own, next to the person's GEMINI.md.
const briefFile = "BRINE-MEMORY.md"

const briefHeading = "# What is remembered about this project\n\nFrom earlier sessions (Brine's memory, or Chip when it is on). Use memory_search for more.\n\n"

// takeBrief removes the brief from the secrets (it never enters the CLI's
// environment) and decodes it.
func takeBrief(secrets map[string]string) string {
	v, ok := secrets["BRINE_MEMORY_BRIEF"]
	if !ok {
		return ""
	}
	delete(secrets, "BRINE_MEMORY_BRIEF")
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(b) == 0 {
		return ""
	}
	if len(b) > maxBrief {
		b = b[:maxBrief]
	}
	return strings.ToValidUTF8(strings.TrimSpace(string(b)), "")
}

// memoryNote is told to Claude Code while Brine's memory is on. Claude Code
// has a memory of its own (files under ~/.claude) and would write a "save a
// note" there, where no other session or CLI reads it.
const memoryNote = "To remember something for later sessions, save it with Brine's memory tool memory_write, not in Claude Code's own memory files (they are turned off here)."

// claudeMemoryOff is the variable that turns Claude Code's own auto-memory
// off; Brine's memory (or Chip) is the one agents use.
const claudeMemoryOff = "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1"

// withBrief puts the brief in cli's instructions: Claude Code's system
// prompt, Codex's developer instructions, a context file for Gemini CLI.
// Antigravity reads it in the MCP server's instructions instead (the daemon
// adds it there). Nothing for an empty brief, except that Claude Code still
// hears memoryNote while memory is on (a memory session).
func withBrief(cli, brief string, memory bool, argv []string) []string {
	if brief == "" && memory && cli == "claude" {
		return append(append([]string{}, argv...), "--append-system-prompt", memoryNote)
	}
	if brief == "" {
		if cli == "gemini" { // a brief from an earlier start
			_ = os.Remove(filepath.Join(homeDir(), ".gemini", briefFile))
		}
		return argv
	}
	text := briefHeading + brief
	switch cli {
	case "claude":
		if memory {
			text = memoryNote + "\n\n" + text
		}
		return append(append([]string{}, argv...), "--append-system-prompt", text)
	case "codex":
		return append(append([]string{}, argv...), "-c", "developer_instructions="+tomlString(text))
	case "gemini":
		if err := os.MkdirAll(filepath.Join(homeDir(), ".gemini"), 0o700); err != nil {
			return argv
		}
		if err := os.WriteFile(filepath.Join(homeDir(), ".gemini", briefFile), []byte(text+"\n"), 0o600); err != nil {
			return argv
		}
		_ = mergeJSON(".gemini/settings.json", func(cfg map[string]any) { addContextFile(cfg, briefFile) })
	}
	return argv
}

// tomlString is s as a TOML basic string (a JSON string is one).
func tomlString(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSpace(b.String())
}

// addContextFile adds name to Gemini CLI's context files (context.fileName),
// keeping the ones set there (GEMINI.md by default).
func addContextFile(cfg map[string]any, name string) {
	c, _ := cfg["context"].(map[string]any)
	if c == nil {
		c = map[string]any{}
	}
	names := []any{}
	switch v := c["fileName"].(type) {
	case string:
		names = append(names, v)
	case []any:
		names = append(names, v...)
	default:
		names = append(names, "GEMINI.md")
	}
	for _, n := range names {
		if n == name {
			return
		}
	}
	c["fileName"] = append(names, name)
	cfg["context"] = c
}
