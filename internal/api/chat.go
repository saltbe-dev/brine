package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

func (s *Server) needChat(w http.ResponseWriter) bool {
	if s.Chat == nil || !s.M.AgentEnabled() {
		writeErr(w, errors.Join(session.ErrConflict, errors.New("Brine's chat needs the MCP endpoint (brine up --mcp-listen)")))
		return false
	}
	return true
}

type chatCLI struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Connected bool   `json:"connected"`
	// Limited: its account is at the usage limit, until ResetsAt (unix ms;
	// 0 when the CLI did not say).
	Limited  bool  `json:"limited,omitempty"`
	ResetsAt int64 `json:"resets_at,omitempty"`
}

type chatOverview struct {
	Enabled bool               `json:"enabled"`
	CLIs    []chatCLI          `json:"clis"`
	Default string             `json:"default"`
	Threads []store.ChatThread `json:"threads"`
	Running []string           `json:"running"`
}

func (s *Server) getChat(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := chatOverview{Enabled: s.Chat != nil && s.M.AgentEnabled(), Threads: []store.ChatThread{}, Running: []string{}}
	names := map[string]string{"claude": "Claude Code", "codex": "Codex", "gemini": "Gemini CLI", "antigravity": "Antigravity"}
	limits, err := s.M.Store().ChatLimits(ctx, time.Now())
	if err != nil {
		writeErr(w, err)
		return
	}
	for _, id := range session.ChatCLIs() {
		c := chatCLI{ID: id, Name: names[id]}
		c.ResetsAt, c.Limited = limits[id]
		if s.Accounts != nil {
			c.Connected = s.Accounts.Connected(ctx, id)
		}
		out.CLIs = append(out.CLIs, c)
	}
	// Local AI (beta): Claude Code with a local model; no account needed.
	if s.LocalAI != nil && s.M.LocalEnabled() {
		out.CLIs = append(out.CLIs, chatCLI{ID: session.CLILocal, Name: "Local (beta)", Connected: true})
	}
	if out.Enabled {
		out.Default, _ = s.M.ChatCLI(ctx, "")
		list, err := s.M.Store().ChatThreads(ctx, 200)
		if err != nil {
			writeErr(w, err)
			return
		}
		out.Threads, out.Running = list, s.Chat.Running()
	}
	writeJSON(w, 200, out)
}

func (s *Server) getChatThread(w http.ResponseWriter, r *http.Request) {
	if !s.needChat(w) {
		return
	}
	t, msgs, running, err := s.Chat.Thread(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"thread": t, "messages": msgs, "running": running})
}

func (s *Server) postChat(w http.ResponseWriter, r *http.Request) {
	if !s.needChat(w) {
		return
	}
	var req struct {
		Thread string `json:"thread"`
		CLI    string `json:"cli"`
		// Model is the local model of a new "local" conversation (beta).
		Model string `json:"model"`
		Text  string `json:"text"`
		// Files are paths POST /api/v1/chat/files answered.
		Files []string `json:"files"`
		// Tools are what the person picked in the Tools menu: web, think,
		// research, session, design.
		Tools []string `json:"tools"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	sent, err := s.Chat.SendTools(r.Context(), req.Thread, req.CLI, req.Model, req.Text, req.Tools, req.Files...)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, sent)
}

// continueChat moves a conversation to another CLI, which carries on with the
// last message.
func (s *Server) continueChat(w http.ResponseWriter, r *http.Request) {
	if !s.needChat(w) {
		return
	}
	var req struct {
		CLI   string   `json:"cli"`
		Model string   `json:"model"`
		Files []string `json:"files"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	sent, err := s.Chat.Continue(r.Context(), r.PathValue("id"), req.CLI, req.Model, req.Files...)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, sent)
}

// chatLive streams the reply in progress as JSON lines, each the whole reply
// so far, then {"done":true}.
func (s *Server) chatLive(w http.ResponseWriter, r *http.Request) {
	if !s.needChat(w) {
		return
	}
	first, ch, cancel, ok := s.Chat.Watch(r.PathValue("id"))
	defer cancel()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	rc := http.NewResponseController(w)
	enc := json.NewEncoder(w)
	send := func(v any) bool {
		if enc.Encode(v) != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if ok && !send(map[string]any{"message": first}) {
		return
	}
	keep := time.NewTicker(20 * time.Second)
	defer keep.Stop()
	for ok {
		select {
		case <-r.Context().Done():
			return
		case <-keep.C:
			if !send(map[string]any{"ping": true}) {
				return
			}
		case m, open := <-ch:
			if !open {
				ok = false
				break
			}
			if !send(map[string]any{"message": m}) {
				return
			}
		}
	}
	send(map[string]any{"done": true})
}

func (s *Server) stopChat(w http.ResponseWriter, r *http.Request) {
	if !s.needChat(w) {
		return
	}
	if err := s.Chat.Stop(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) deleteChat(w http.ResponseWriter, r *http.Request) {
	if !s.needChat(w) {
		return
	}
	if err := s.Chat.Delete(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// chatMachine returns Brine's machine (starting it), for its shell.
func (s *Server) chatMachine(w http.ResponseWriter, r *http.Request) {
	if !s.needChat(w) {
		return
	}
	x, err := s.M.BrineMachine(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, x)
}
