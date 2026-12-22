package orch

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/LucasUltremare/brine/internal/store"
)

// Tokens issues and checks MCP bearer tokens. They are derived from a key
// in the data dir, so nothing else is stored: the external token (for
// orchestrators the user connects, from `brine mcp token`) and one token per
// Brine agent session.
type Tokens struct {
	key []byte
	St  *store.Store
	// AgentSession reports whether id is a live Brine agent session.
	AgentSession func(ctx context.Context, id string) (name string, ok bool)
	// MemorySession reports whether id is a live coding session (not
	// Brine's agent), whose CLI may use the memory tools.
	MemorySession func(ctx context.Context, id string) (name string, ok bool)
}

const settingTokenGen = "mcp.token_generation"

// LoadTokens reads (or creates) the key file.
func LoadTokens(path string, st *store.Store) (*Tokens, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		b = make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("%s: bad key length", path)
	}
	return &Tokens{key: b, St: st}, nil
}

func (t *Tokens) mac(s string) string {
	h := hmac.New(sha256.New, t.key)
	h.Write([]byte(s))
	return hex.EncodeToString(h.Sum(nil))[:40]
}

func (t *Tokens) gen(ctx context.Context) string {
	v, _, _ := t.St.Setting(ctx, settingTokenGen)
	return v
}

// External returns the token for orchestrators the user connects.
func (t *Tokens) External(ctx context.Context) string {
	return "brine_mcp_" + t.mac("external:"+t.gen(ctx))
}

// Rotate invalidates the external token.
func (t *Tokens) Rotate(ctx context.Context) (string, error) {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	if err := t.St.SetSetting(ctx, settingTokenGen, hex.EncodeToString(b)); err != nil {
		return "", err
	}
	return t.External(ctx), nil
}

// Agent returns an agent session's token.
func (t *Tokens) Agent(sessionID string) string {
	return "brine_agent_" + sessionID + "_" + t.mac("agent:"+sessionID)
}

// Memory returns a coding session's token for the memory tools only. It has
// its own label, so it never works as an agent's token.
func (t *Tokens) Memory(sessionID string) string {
	return "brine_mem_" + sessionID + "_" + t.mac("mem:"+sessionID)
}

// Gunter returns a coding session's token for the MCP servers Gunter guards
// (internal/gunter, under /gunter/mcp/). Its own label: it never works as an
// MCP or proxy token, and theirs never work for Gunter's servers.
func (t *Tokens) Gunter(sessionID string) string {
	return "brine_gun_" + sessionID + "_" + t.mac("gun:"+sessionID)
}

// CheckGunter returns the session a Gunter token belongs to. Whether that
// session may still use it is the caller's question.
func (t *Tokens) CheckGunter(tok string) (string, bool) {
	rest, ok := strings.CutPrefix(tok, "brine_gun_")
	if !ok {
		return "", false
	}
	i := strings.LastIndexByte(rest, '_')
	if i <= 0 {
		return "", false
	}
	id := rest[:i]
	if !eq(tok, t.Gunter(id)) {
		return "", false
	}
	return id, true
}

// LLM returns a session's token for Brine's /llm/ proxy (local AI, beta).
// It is derived from the session id with its own label, so it never works
// as an MCP token, and an MCP token never works for the proxy.
func (t *Tokens) LLM(sessionID string) string {
	return "brine_llm_" + sessionID + "_" + t.mac("llm:"+sessionID)
}

// CheckLLM returns the session a proxy token belongs to. Whether that
// session may still use it is the caller's question.
func (t *Tokens) CheckLLM(tok string) (string, bool) {
	rest, ok := strings.CutPrefix(tok, "brine_llm_")
	if !ok {
		return "", false
	}
	i := strings.LastIndexByte(rest, '_')
	if i <= 0 {
		return "", false
	}
	id := rest[:i]
	if !eq(tok, t.LLM(id)) {
		return "", false
	}
	return id, true
}

func eq(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// Check maps a bearer token to its caller.
func (t *Tokens) Check(ctx context.Context, tok string) (Caller, bool) {
	if strings.HasPrefix(tok, "brine_mcp_") {
		if eq(tok, t.External(ctx)) {
			return Caller{Actor: "mcp"}, true
		}
		return Caller{}, false
	}
	if rest, ok := strings.CutPrefix(tok, "brine_agent_"); ok {
		i := strings.LastIndexByte(rest, '_')
		if i <= 0 {
			return Caller{}, false
		}
		id := rest[:i]
		if !eq(tok, t.Agent(id)) || t.AgentSession == nil {
			return Caller{}, false
		}
		if name, ok := t.AgentSession(ctx, id); ok {
			return Caller{Actor: "agent:" + name, Self: id}, true
		}
	}
	if rest, ok := strings.CutPrefix(tok, "brine_mem_"); ok {
		i := strings.LastIndexByte(rest, '_')
		if i <= 0 {
			return Caller{}, false
		}
		id := rest[:i]
		if !eq(tok, t.Memory(id)) || t.MemorySession == nil {
			return Caller{}, false
		}
		if name, ok := t.MemorySession(ctx, id); ok {
			return Caller{Actor: "session:" + name, Self: id, MemoryOnly: true}, true
		}
	}
	return Caller{}, false
}

// ---------- MCP over HTTP (streamable HTTP, JSON responses) ----------

var protocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

const serverInstructions = "Brine runs AI coding CLIs in isolated sessions (one container and git clone each). " +
	"Create a session, give it a task with send_input, then wait_for_session and read_output. " +
	"Some actions need the user's approval depending on their autonomy setting: when a tool says it is waiting for approval, " +
	"tell the user and call it again with the same arguments. " +
	"When the work has several steps, keep a plan (get_plan, set_plan, update_step): mark each step as you start and finish it, " +
	"and pass its number as step to send_input, create_session and publish_branch."

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

// MCPHandler serves POST /mcp.
func (o *Orchestrator) MCPHandler(t *Tokens) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		// Browsers must not reach this (DNS rebinding): no foreign Origin.
		if origin := r.Header.Get("Origin"); origin != "" {
			if u, err := url.Parse(origin); err != nil || (u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1") {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		c, valid := Caller{}, false
		if ok {
			c, valid = t.Check(r.Context(), strings.TrimSpace(tok))
		}
		if !valid {
			w.Header().Set("WWW-Authenticate", `Bearer realm="brine"`)
			http.Error(w, "unauthorized: use the token from `brine mcp token`", http.StatusUnauthorized)
			return
		}
		o.ServeMCP(w, r, c)
	})
}

// ServeMCP answers one MCP request (POST JSON-RPC) from an authenticated
// caller. The caller's checks (token, origin) are done by then.
func (o *Orchestrator) ServeMCP(w http.ResponseWriter, r *http.Request, c Caller) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "this server does not stream; POST JSON-RPC requests", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return
	}
	var req rpcReq
	if err := json.Unmarshal(body, &req); err != nil {
		writeRPC(w, rpcResp{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcErr{-32700, "parse error (batches are not supported)"}})
		return
	}
	if len(req.ID) == 0 { // a notification
		w.WriteHeader(http.StatusAccepted)
		return
	}
	res, rerr := o.rpc(r.Context(), c, req)
	writeRPC(w, rpcResp{JSONRPC: "2.0", ID: req.ID, Result: res, Error: rerr})
}

func writeRPC(w http.ResponseWriter, r rpcResp) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(r)
}

func (o *Orchestrator) rpc(ctx context.Context, c Caller, req rpcReq) (any, *rpcErr) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
			ClientInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"clientInfo"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if o.Log != nil {
			o.Log.Info("MCP client connected", "actor", c.Actor, "client", p.ClientInfo.Name, "version", p.ClientInfo.Version)
		}
		v := protocolVersions[0]
		for _, s := range protocolVersions {
			if s == p.ProtocolVersion {
				v = s
			}
		}
		return map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "brine", "title": "Saltbe Brine", "version": o.Version},
			"instructions":    o.callerInstructions(ctx, c),
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		if c.MemoryOnly {
			tools := o.memoryTools()
			if tools == nil {
				tools = []Tool{} // memory is off: nothing to list
			}
			return map[string]any{"tools": tools}, nil
		}
		return map[string]any{"tools": o.Tools()}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcErr{-32602, "invalid params"}
		}
		text, png, err := o.CallContent(ctx, c, p.Name, p.Arguments)
		if err != nil {
			return map[string]any{"content": []map[string]string{{"type": "text", "text": err.Error()}}, "isError": true}, nil
		}
		content := []map[string]any{{"type": "text", "text": text}}
		if png != nil {
			content = append(content, image(png))
		}
		return map[string]any{"content": content}, nil
	}
	return nil, &rpcErr{-32601, "method not found: " + req.Method}
}
