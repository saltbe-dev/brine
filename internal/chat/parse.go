package chat

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/store"
)

// builder assembles Brine's reply from a CLI's events.
type builder struct {
	parts   []store.ChatPart
	session string // the CLI's own id for this conversation
	err     string
	// limited: the turn ended at the account's usage limit, until resetsAt
	// (unix ms, 0 when unknown).
	limited  bool
	resetsAt int64
	retry    *store.ChatRetry // the CLI is trying again at a rate limit
}

const (
	maxInput  = 600
	maxOutput = 4000
)

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// toolName shows Brine's own tools without the MCP prefixes the CLIs add.
func toolName(n string) string {
	for _, p := range []string{"mcp__brine__", "mcp_brine_", "brine__", "brine."} {
		n = strings.TrimPrefix(n, p)
	}
	return n
}

func compact(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var v any
	if json.Unmarshal(raw, &v) == nil {
		if s, ok := v.(string); ok {
			return clip(s, maxInput)
		}
		if b, err := json.Marshal(v); err == nil {
			return clip(string(b), maxInput)
		}
	}
	return clip(string(raw), maxInput)
}

// text appends streamed text to the last text part (a tool in between starts
// a new one).
func (b *builder) text(delta string) {
	if delta == "" {
		return
	}
	if n := len(b.parts); n > 0 && b.parts[n-1].Type == "text" {
		b.parts[n-1].Text += delta
		return
	}
	b.parts = append(b.parts, store.ChatPart{Type: "text", Text: delta})
}

// block adds a whole text block as its own part.
func (b *builder) block(s string) {
	if strings.TrimSpace(s) == "" {
		return
	}
	b.parts = append(b.parts, store.ChatPart{Type: "text", Text: s})
}

func (b *builder) hasText() bool {
	for _, p := range b.parts {
		if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
			return true
		}
	}
	return false
}

func (b *builder) toolStart(id, name, input string) {
	for i := range b.parts {
		if b.parts[i].Type == "tool" && id != "" && b.parts[i].ID == id {
			if input != "" {
				b.parts[i].Input = input
			}
			return
		}
	}
	b.parts = append(b.parts, store.ChatPart{Type: "tool", ID: id, Name: toolName(name), Input: input, Status: "running"})
}

func (b *builder) toolEnd(id, output string, failed bool) {
	status := "done"
	if failed {
		status = "error"
	}
	for i := len(b.parts) - 1; i >= 0; i-- {
		if b.parts[i].Type == "tool" && b.parts[i].ID == id {
			b.parts[i].Status, b.parts[i].Output = status, clip(output, maxOutput)
			return
		}
	}
}

// finish marks tools that never reported back.
func (b *builder) finish(failed bool) {
	for i := range b.parts {
		if b.parts[i].Type == "tool" && b.parts[i].Status == "running" {
			b.parts[i].Status = map[bool]string{true: "error", false: "done"}[failed]
		}
	}
}

func (b *builder) fail(msg string) {
	if msg = strings.TrimSpace(msg); msg != "" && b.err == "" {
		b.err = clip(msg, 1000)
		if limitText.MatchString(b.err) {
			b.limited = true
			if b.resetsAt == 0 {
				b.resetsAt = resetIn(b.err, time.Now())
			}
		}
	}
}

// parser reads one line of a CLI's machine-readable output.
type parser interface{ feed(line []byte, b *builder) }

// ender is a parser with something to settle when the output ends.
type ender interface{ end(b *builder) }

func parserFor(cli string) parser {
	switch cli { // "local" is Claude Code too
	case "codex":
		return &codexParser{}
	case "gemini":
		return &geminiParser{}
	case "antigravity":
		return &agyParser{step: -1}
	}
	return &claudeParser{}
}

// textOf flattens tool results given as a string or as content blocks.
func textOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var out []string
		for _, b := range blocks {
			if b.Text != "" {
				out = append(out, b.Text)
			}
		}
		return strings.Join(out, "\n")
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil {
		if c, ok := obj["content"]; ok {
			return textOf(c)
		}
		if m, ok := obj["message"]; ok { // an error
			return textOf(m)
		}
	}
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	return string(raw)
}

// claude -p --output-format stream-json --verbose --include-partial-messages
type claudeParser struct{ streamed bool }

func (p *claudeParser) feed(line []byte, b *builder) {
	var ev struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		SessionID string `json:"session_id"`
		Event     struct {
			Type  string `json:"type"`
			Delta struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
		} `json:"event"`
		Message struct {
			Content []struct {
				Type      string          `json:"type"`
				Text      string          `json:"text"`
				ID        string          `json:"id"`
				Name      string          `json:"name"`
				Input     json.RawMessage `json:"input"`
				ToolUseID string          `json:"tool_use_id"`
				Content   json.RawMessage `json:"content"`
				IsError   bool            `json:"is_error"`
			} `json:"content"`
		} `json:"message"`
		Result    string `json:"result"`
		IsError   bool   `json:"is_error"`
		Error     string `json:"error"`
		APIError  string `json:"api_error"`
		IsAPIErr  bool   `json:"is_api_error_message"`
		RateLimit struct {
			Status   string `json:"status"`
			ResetsAt int64  `json:"resetsAt"` // unix seconds
		} `json:"rate_limit_info"`
		// system api_retry
		Attempt     int `json:"attempt"`
		MaxRetries  int `json:"max_retries"`
		ErrorStatus int `json:"error_status"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	if ev.Type != "system" && ev.Type != "rate_limit_event" {
		b.retry = nil // it got through
	}
	switch ev.Type {
	case "system":
		if ev.Subtype == "init" && ev.SessionID != "" {
			b.session = ev.SessionID
		}
		if ev.Subtype == "api_retry" && (ev.ErrorStatus == 429 || strings.Contains(ev.Error, "rate_limit")) {
			b.retry = &store.ChatRetry{Attempt: ev.Attempt, Max: ev.MaxRetries}
		}
	case "stream_event":
		if ev.Event.Type == "content_block_delta" && ev.Event.Delta.Type == "text_delta" {
			p.streamed = true
			b.text(ev.Event.Delta.Text)
		}
	case "rate_limit_event":
		if ev.RateLimit.Status == "rejected" {
			b.resetsAt = ev.RateLimit.ResetsAt * 1000
		}
	case "assistant":
		if ev.IsAPIErr {
			return // the result says it again
		}
		for _, c := range ev.Message.Content {
			switch c.Type {
			case "text":
				if !p.streamed {
					b.block(c.Text)
				}
			case "tool_use":
				b.toolStart(c.ID, c.Name, compact(c.Input))
			}
		}
	case "user":
		for _, c := range ev.Message.Content {
			if c.Type == "tool_result" {
				b.toolEnd(c.ToolUseID, textOf(c.Content), c.IsError)
			}
		}
	case "result":
		if ev.IsError || (ev.Subtype != "" && ev.Subtype != "success") {
			msg := ev.Result
			if msg == "" {
				msg = ev.Error
			}
			if msg == "" {
				msg = "the CLI stopped: " + ev.Subtype
			}
			b.fail(msg)
			b.limited = b.limited || ev.APIError == "usage_limit_reached" || ev.APIError == "rate_limit"
		} else if !b.hasText() {
			b.block(ev.Result)
		}
	}
}

// codex exec --json. Its "error" events include retries ("Reconnecting...
// 2/5"): one counts only if the turn never completes.
type codexParser struct {
	completed bool
	lastErr   string
}

func (p *codexParser) end(b *builder) {
	if !p.completed && p.lastErr != "" {
		b.fail(p.lastErr)
	}
}

func (p *codexParser) feed(line []byte, b *builder) {
	var ev struct {
		Type     string `json:"type"`
		ThreadID string `json:"thread_id"`
		Message  string `json:"message"`
		Error    struct {
			Message string `json:"message"`
		} `json:"error"`
		Item struct {
			ID        string          `json:"id"`
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			Server    string          `json:"server"`
			Tool      string          `json:"tool"`
			Arguments json.RawMessage `json:"arguments"`
			Result    json.RawMessage `json:"result"`
			Error     json.RawMessage `json:"error"`
			Status    string          `json:"status"`
			Command   string          `json:"command"`
			Output    string          `json:"aggregated_output"`
			ExitCode  *int            `json:"exit_code"`
		} `json:"item"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	it := ev.Item
	switch ev.Type {
	case "thread.started":
		b.session = ev.ThreadID
	case "item.started", "item.updated", "item.completed":
		done := ev.Type == "item.completed"
		switch it.Type {
		case "agent_message":
			if done {
				b.block(it.Text)
			}
		case "mcp_tool_call":
			b.toolStart(it.ID, it.Tool, compact(it.Arguments))
			if done {
				out := textOf(it.Result)
				failed := it.Status == "failed" || (len(it.Error) > 0 && string(it.Error) != "null")
				if failed && out == "" {
					out = textOf(it.Error)
				}
				b.toolEnd(it.ID, out, failed)
			}
		case "command_execution":
			b.toolStart(it.ID, "shell", clip(it.Command, maxInput))
			if done {
				b.toolEnd(it.ID, it.Output, it.Status == "failed" || (it.ExitCode != nil && *it.ExitCode != 0))
			}
		case "error":
			b.fail(it.Text)
		}
	case "turn.completed":
		p.completed = true
	case "turn.failed":
		b.fail(ev.Error.Message)
	case "error":
		p.lastErr = ev.Message
	}
}

// gemini -p -o stream-json
type geminiParser struct{}

func (p *geminiParser) feed(line []byte, b *builder) {
	var ev struct {
		Type       string          `json:"type"`
		SessionID  string          `json:"session_id"`
		Role       string          `json:"role"`
		Content    string          `json:"content"`
		Delta      bool            `json:"delta"`
		ToolName   string          `json:"tool_name"`
		ToolID     string          `json:"tool_id"`
		Parameters json.RawMessage `json:"parameters"`
		Status     string          `json:"status"`
		Output     string          `json:"output"`
		Severity   string          `json:"severity"`
		Message    string          `json:"message"`
		Error      struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	switch ev.Type {
	case "init":
		if ev.SessionID != "" {
			b.session = ev.SessionID
		}
	case "message":
		if ev.Role == "assistant" {
			if ev.Delta {
				b.text(ev.Content)
			} else {
				b.block(ev.Content)
			}
		}
	case "tool_use":
		b.toolStart(ev.ToolID, ev.ToolName, compact(ev.Parameters))
	case "tool_result":
		out := ev.Output
		if out == "" {
			out = ev.Error.Message
		}
		b.toolEnd(ev.ToolID, out, ev.Status == "error")
	case "error":
		if ev.Severity != "warning" {
			b.fail(ev.Message)
		}
	case "result":
		if ev.Status == "error" {
			b.fail(ev.Error.Message)
		}
	}
}

// agy --output-format stream-json
type agyParser struct{ step int } // the step the last text came from

func (p *agyParser) feed(line []byte, b *builder) {
	var ev struct {
		Event        string `json:"event"`
		Conversation string `json:"conversation_id"`
		Step         struct {
			Index int    `json:"step_index"`
			State string `json:"state"`
			Type  string `json:"step_type"`
			Text  string `json:"text_delta"`
			Tool  struct {
				Name       string          `json:"name"`
				Parameters json.RawMessage `json:"parameters"`
				Output     json.RawMessage `json:"output"`
				Error      json.RawMessage `json:"error"`
			} `json:"tool_info"`
		} `json:"step_update"`
		Result struct {
			Status   string `json:"status"`
			Response string `json:"response"`
			Error    string `json:"error"`
		} `json:"result"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	switch ev.Event {
	case "init":
		b.session = ev.Conversation
	case "step_update":
		st := ev.Step
		switch st.Type {
		case "agent_response":
			if st.Text == "" {
				return
			}
			if p.step != st.Index {
				p.step = st.Index
				b.block(st.Text)
				return
			}
			b.text(st.Text)
		case "tool":
			name, input := st.Tool.Name, st.Tool.Parameters
			if name == "call_mcp_tool" { // Brine's tools, called by name
				var c struct {
					Tool string          `json:"ToolName"`
					Args json.RawMessage `json:"Arguments"`
				}
				if json.Unmarshal(input, &c) == nil && c.Tool != "" {
					name, input = c.Tool, c.Args
				}
			}
			id := "step-" + strconv.Itoa(st.Index)
			b.toolStart(id, name, compact(input))
			switch st.State {
			case "DONE":
				b.toolEnd(id, textOf(st.Tool.Output), false)
			case "ERROR":
				b.toolEnd(id, textOf(st.Tool.Error), true)
			}
		}
	case "result":
		if ev.Result.Status == "ERROR" {
			msg := ev.Result.Error
			if msg == "" {
				msg = "the CLI stopped"
			}
			b.fail(msg)
		} else if !b.hasText() {
			b.block(ev.Result.Response)
		}
	}
}
