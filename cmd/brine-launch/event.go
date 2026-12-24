package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Attention states, written to $HOME/.brine/attention for the daemon (which
// sees the session's home on the host) as "<state> <unix-ms>\n".
const (
	stateWorking = "working"
	stateWaiting = "waiting" // the CLI asks the user something (a permission)
	stateDone    = "done"    // the CLI finished its turn
)

func attentionPath() string {
	home := os.Getenv("HOME")
	if home == "" {
		home = "/home/brine"
	}
	return filepath.Join(home, ".brine", "attention")
}

// activityPath holds what the CLI does or asks about right now, one line:
// "<tool>\t<detail>" (empty: nothing to show).
func activityPath() string { return filepath.Join(filepath.Dir(attentionPath()), "activity") }

// hookInput is the part of a hook's JSON that matters. Claude Code and Gemini
// CLI pass it on stdin; Codex's notify passes it as the last argument.
type hookInput struct {
	Event            string         `json:"hook_event_name"`
	NotificationType string         `json:"notification_type"`
	Type             string         `json:"type"` // codex notify
	ToolName         string         `json:"tool_name"`
	ToolInput        map[string]any `json:"tool_input"`
	CWD              string         `json:"cwd"`
}

const maxActivity = 240

// activityFor says what a hook shows: the tool about to run (also the one a
// permission prompt is about). set is false when the hook changes nothing;
// an empty line after set clears it (a new turn).
func activityFor(source string, in hookInput) (line string, set bool) {
	switch {
	case source == "claude" && in.Event == "PreToolUse", source == "gemini" && in.Event == "BeforeTool":
	case source == "claude" && (in.Event == "UserPromptSubmit" || in.Event == "StopFailure"), source == "gemini" && in.Event == "BeforeAgent":
		return "", true
	default:
		return "", false
	}
	tool := clean(in.ToolName, 40)
	if tool == "" {
		return "", false
	}
	return tool + "\t" + clean(toolDetail(in), maxActivity-len(tool)-1), true
}

// toolDetail picks the argument that says what a tool call does.
func toolDetail(in hookInput) string {
	str := func(k string) string {
		v, _ := in.ToolInput[k].(string)
		return v
	}
	for _, k := range []string{"command", "file_path", "absolute_path", "notebook_path", "path", "pattern", "url", "query", "description", "prompt"} {
		v := str(k)
		if v == "" {
			continue
		}
		switch k {
		case "command":
			v, _, _ = strings.Cut(strings.TrimSpace(v), "\n")
		case "file_path", "absolute_path", "notebook_path", "path":
			for _, root := range []string{in.CWD, "/workspace"} {
				if root != "" && strings.HasPrefix(v, root+"/") {
					v = strings.TrimPrefix(v, root+"/")
					break
				}
			}
		}
		return v
	}
	return ""
}

// clean keeps text to one printable line of at most n bytes.
func clean(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		cut := n - len("…")
		for cut > 0 && !utf8RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// stateFor maps a hook to an attention state ("" = no change).
func stateFor(source string, in hookInput) string {
	switch source {
	case "claude":
		switch in.Event {
		case "UserPromptSubmit", "PreToolUse", "PostToolUse", "SubagentStart":
			return stateWorking
		case "Stop":
			return stateDone
		case "StopFailure":
			// The turn ended on an API error (signed out, usage limit...), and
			// Stop does not run: the user has to look.
			return stateWaiting
		case "Notification":
			if in.NotificationType == "permission_prompt" {
				return stateWaiting
			}
		case "PermissionRequest":
			return stateWaiting
		}
	case "gemini":
		switch in.Event {
		case "BeforeAgent", "BeforeTool", "AfterTool":
			return stateWorking
		case "AfterAgent":
			return stateDone
		case "Notification":
			if in.NotificationType == "ToolPermission" {
				return stateWaiting
			}
		}
	case "codex":
		if in.Type == "agent-turn-complete" {
			return stateDone
		}
	case "bell":
		// Codex rings the bell when it asks for an approval (see
		// /etc/codex/config.toml); other CLIs report through hooks.
		if os.Getenv("BRINE_CLI") == "codex" {
			return stateWaiting
		}
	}
	return ""
}

func eventCmd(args []string, stdin io.Reader) {
	// A chat turn runs a CLI non-interactively in Brine's machine: nobody
	// answers there, so its hooks (a failed turn is "StopFailure") must not
	// mark the machine as waiting for the user.
	if len(args) == 0 || os.Getenv("BRINE_CHAT") == "1" {
		return
	}
	source := args[0]
	var raw []byte
	if len(args) > 1 {
		raw = []byte(args[len(args)-1])
	} else if source == "claude" || source == "gemini" {
		raw, _ = io.ReadAll(io.LimitReader(stdin, 1<<20))
	}
	var in hookInput
	_ = json.Unmarshal(raw, &in)
	// The activity first: the daemon re-reads it when the attention file changes.
	if line, ok := activityFor(source, in); ok {
		_ = writeAtomic(activityPath(), line+"\n")
	}
	if st := stateFor(source, in); st != "" {
		_ = writeAttention(st)
	}
}

func writeAttention(state string) error {
	return writeAtomic(attentionPath(), state+" "+strconv.FormatInt(time.Now().UnixMilli(), 10)+"\n")
}

func writeAtomic(p, content string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".brine-*")
	if err != nil {
		return err
	}
	_, err = tmp.WriteString(content)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// clearAttention forgets the state of a previous run (a restarted session
// starts idle).
func clearAttention() {
	_ = os.Remove(attentionPath())
	_ = os.Remove(activityPath())
}
