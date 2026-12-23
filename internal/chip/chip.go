// Package chip lets Brine use Chip, Saltbe's memory for agents, instead of
// its own memory, when the person turned it on and their Saltbe account has
// Chip.
//
// Brine is only a client here: every call is plain HTTP to Chip's server,
// which checks the Saltbe token, the account's product and the key on every
// request. Nothing of Chip runs in Brine.
//
// Brine signs in to Chip with its Saltbe access token (the chip scope) for
// what is about the whole account: registering projects, making keys,
// writing a task's note, the brief. The memory tools of a session's agent go
// through Brine's own MCP server, as with Brine's memory, and Brine calls
// Chip's /mcp for them with that project's Chip key. One key per project,
// made once and kept in Brine's vault: it never enters a session, a log, a
// process argument or a file.
package chip

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// DefaultServer is Chip's service.
const DefaultServer = "https://chip.saltbe.cloud"

// ServerOr is the server for a BRINE_CHIP_URL value: Chip's own service when
// it is empty. "off" stays "off" (Chip is never offered).
func ServerOr(v string) string {
	if v == "" {
		return DefaultServer
	}
	return strings.TrimRight(v, "/")
}

// ValidServer accepts https URLs, and http only on a loopback host (a Chip
// server for development on this computer).
func ValidServer(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("chip: %q is not a server address", s)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		ip := net.ParseIP(u.Hostname())
		if u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
	}
	return fmt.Errorf("chip: %q must use https (plain http only on this computer)", s)
}

// Errors.
var (
	ErrOff = errors.New("chip: not turned on")
	// ErrVaultOffline: the account keeps its notes on the person's computer
	// and chip-vault is not running there.
	ErrVaultOffline = errors.New("your chip-vault is offline: start it on the computer that keeps your notes (chip-vault run)")
	// ErrNoChip: Chip says the account does not have it.
	ErrNoChip = errors.New("this Saltbe account does not have Chip")
	// ErrExportOnly: the account lost Chip and may only export its notes
	// for now (Chip's 30 days): Chip refuses everything else.
	ErrExportOnly = errors.New("the Chip subscription ended: its notes can only be exported now, in the Chip tab")
	// ErrUnreachable: Chip's server cannot be reached.
	ErrUnreachable = errors.New("Chip's server cannot be reached right now")
)

// Secrets keeps the projects' keys (Brine's vault).
type Secrets interface {
	Get(ctx context.Context, name string) ([]byte, error)
	Put(ctx context.Context, name string, plaintext []byte) error
	Delete(ctx context.Context, name string) error
}

const (
	callTimeout = 30 * time.Second
	maxAnswer   = 4 << 20
	keyLabel    = "Brine"
	maxFiles    = 20
)

// keySecret is the vault name of a project's key.
func keySecret(projectID string) string { return "chip.key." + projectID }

// Client calls one Chip server. Safe for concurrent use.
type Client struct {
	// Server is Chip's address (see ServerOr and ValidServer).
	Server string
	// Token gives a Saltbe access token with the chip scope.
	Token   func(ctx context.Context) (string, error)
	Secrets Secrets
	Log     *slog.Logger

	httpOnce sync.Once
	httpc    *http.Client
	// keyMu makes one key per project at a time.
	keyMu sync.Mutex
	// sessions: Chip's MCP session per project and CLI, so notes say which
	// CLI wrote them.
	mu       sync.Mutex
	sessions map[string]string
}

func (c *Client) client() *http.Client {
	c.httpOnce.Do(func() {
		c.httpc = &http.Client{
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: callTimeout,
				ForceAttemptHTTP2:     true,
				MaxIdleConns:          4,
				IdleConnTimeout:       90 * time.Second,
			},
			Timeout: callTimeout,
			// A redirect could take a key or a token elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	})
	return c.httpc
}

// apiError is a refusal from Chip.
type apiError struct {
	Status int
	Code   string
	Msg    string
}

func (e *apiError) Error() string {
	if e.Msg != "" {
		return "chip: " + e.Msg
	}
	return fmt.Sprintf("chip: %d %s", e.Status, e.Code)
}

// send makes one call with a bearer and reads at most maxAnswer bytes.
func (c *Client) send(ctx context.Context, method, path, bearer string, body any, hdr http.Header) (*http.Response, []byte, error) {
	if err := ValidServer(c.Server); err != nil {
		return nil, nil, err
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Server+path, rd)
	if err != nil {
		return nil, nil, err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client().Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, fmt.Errorf("%w (%v)", ErrUnreachable, redactURL(err))
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return nil, nil, fmt.Errorf("%w (%v)", ErrUnreachable, err)
	}
	if len(b) > maxAnswer {
		return nil, nil, errors.New("chip: the answer is too large")
	}
	return resp, b, nil
}

// redactURL keeps errors short and free of query strings.
func redactURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// refusal turns a non-2xx answer into an error: vault offline, no Chip, or
// Chip's own message.
func refusal(resp *http.Response, b []byte) error {
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(b, &e)
	if e.Error == "vault_offline" || strings.Contains(e.Message, "vault_offline") {
		return ErrVaultOffline
	}
	if resp.StatusCode == http.StatusForbidden && strings.Contains(string(b), "does not have Chip") {
		return ErrNoChip
	}
	if resp.StatusCode == http.StatusForbidden && e.Error == "export_only" {
		return ErrExportOnly
	}
	msg := e.Message
	if msg == "" {
		msg = e.Error
	}
	if msg == "" {
		msg = strings.TrimSpace(string(b))
		if len(msg) > 200 {
			msg = msg[:200]
		}
	}
	return &apiError{Status: resp.StatusCode, Code: e.Error, Msg: msg}
}

// api calls /api/v1/… with the Saltbe access token; out gets the JSON answer.
func (c *Client) api(ctx context.Context, method, path string, body, out any) error {
	if c.Token == nil {
		return ErrOff
	}
	tok, err := c.Token(ctx)
	if err != nil {
		return err
	}
	resp, b, err := c.send(ctx, method, path, tok, body, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return refusal(resp, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("chip: unreadable answer: %w", err)
		}
	}
	return nil
}

// Project is a Brine project as Chip knows it: the same id and name.
type Project struct{ ID, Name string }

// EnsureProject registers a project with Chip (nothing when it is there).
func (c *Client) EnsureProject(ctx context.Context, p Project) error {
	return c.api(ctx, http.MethodPost, "/api/v1/projects", map[string]any{"id": p.ID, "name": p.Name, "ensure": true}, nil)
}

// key is a project's Chip key: the one in the vault, or a new one (the
// project is registered first). fresh drops the stored one (Chip refused it).
func (c *Client) key(ctx context.Context, p Project, fresh bool) (string, error) {
	c.keyMu.Lock()
	defer c.keyMu.Unlock()
	if c.Secrets == nil {
		return "", errors.New("chip: no vault to keep keys in")
	}
	if fresh {
		_ = c.Secrets.Delete(ctx, keySecret(p.ID))
	} else if b, err := c.Secrets.Get(ctx, keySecret(p.ID)); err == nil && len(b) > 0 {
		return string(b), nil
	}
	if err := c.EnsureProject(ctx, p); err != nil {
		return "", err
	}
	var out struct {
		Secret string `json:"secret"`
	}
	if err := c.api(ctx, http.MethodPost, "/api/v1/keys", map[string]string{"project": p.ID, "label": keyLabel}, &out); err != nil {
		return "", err
	}
	if !strings.HasPrefix(out.Secret, "chip_k_") {
		return "", errors.New("chip: no key in the answer")
	}
	if err := c.Secrets.Put(ctx, keySecret(p.ID), []byte(out.Secret)); err != nil {
		return "", err
	}
	if c.Log != nil {
		c.Log.Info("chip: made a key for a project", "project", p.ID)
	}
	return out.Secret, nil
}

// ForgetKey drops a project's key from the vault (the project was removed).
func (c *Client) ForgetKey(ctx context.Context, projectID string) {
	if c.Secrets != nil {
		_ = c.Secrets.Delete(ctx, keySecret(projectID))
	}
	c.mu.Lock()
	for k := range c.sessions {
		if strings.HasPrefix(k, projectID+"\x00") {
			delete(c.sessions, k)
		}
	}
	c.mu.Unlock()
}

type rpcResp struct {
	Result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// mcp posts one JSON-RPC request to Chip's /mcp with a key.
func (c *Client) mcp(ctx context.Context, key, session, method string, params any) (rpcResp, string, error) {
	hdr := http.Header{}
	if session != "" {
		hdr.Set("Mcp-Session-Id", session)
	}
	body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
	resp, b, err := c.send(ctx, http.MethodPost, "/mcp", key, body, hdr)
	if err != nil {
		return rpcResp{}, "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return rpcResp{}, "", refusal(resp, b)
	}
	var r rpcResp
	if err := json.Unmarshal(b, &r); err != nil {
		return rpcResp{}, "", fmt.Errorf("chip: unreadable answer: %w", err)
	}
	if r.Error != nil {
		return r, "", fmt.Errorf("chip: %s", r.Error.Message)
	}
	return r, resp.Header.Get("Mcp-Session-Id"), nil
}

// session is Chip's MCP session for a project's CLI (made on first use).
func (c *Client) session(ctx context.Context, key string, p Project, cli string) string {
	id := p.ID + "\x00" + cli
	c.mu.Lock()
	s, ok := c.sessions[id]
	c.mu.Unlock()
	if ok {
		return s
	}
	_, s, err := c.mcp(ctx, key, "", "initialize", map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": cli, "version": "brine"},
	})
	if err != nil || s == "" {
		return ""
	}
	c.mu.Lock()
	if c.sessions == nil {
		c.sessions = map[string]string{}
	}
	c.sessions[id] = s
	c.mu.Unlock()
	return s
}

// Call runs one of Chip's memory tools for a project, as the project's CLI
// cli ("claude", "codex"… or "brine" for Brine's own agent). It returns the
// tool's text; a tool's refusal is an error with Chip's words.
func (c *Client) Call(ctx context.Context, p Project, cli, tool string, args json.RawMessage) (string, error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		key, err := c.key(ctx, p, attempt > 0)
		if err != nil {
			return "", err
		}
		r, _, err := c.mcp(ctx, key, c.session(ctx, key, p, cli), "tools/call", map[string]any{"name": tool, "arguments": args})
		var ae *apiError
		if errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
			// The key was revoked in Chip (or its project removed): make another.
			c.ForgetKey(ctx, p.ID)
			last = err
			continue
		}
		if err != nil {
			return "", err
		}
		var text strings.Builder
		for _, part := range r.Result.Content {
			if part.Type == "text" {
				text.WriteString(part.Text)
			}
		}
		if r.Result.IsError {
			if strings.Contains(text.String(), "vault_offline") {
				return "", ErrVaultOffline
			}
			return "", errors.New(text.String())
		}
		return text.String(), nil
	}
	return "", last
}

// Note is a note Brine writes itself: a finished task's.
type Note struct {
	Project Project
	Title   string
	Body    string
	Files   []string
}

// WriteTaskNote writes a finished task's note (author task: Chip puts it
// through the person's review when they asked for one).
func (c *Client) WriteTaskNote(ctx context.Context, n Note) error {
	if err := c.EnsureProject(ctx, n.Project); err != nil {
		return err
	}
	text := n.Body
	if len(n.Files) > 0 {
		// Chip's API takes no list of files: they go in the text, where
		// Chip finds paths to link notes by.
		files := n.Files
		if len(files) > maxFiles {
			files = files[:maxFiles]
		}
		text += "\n\nFiles: " + strings.Join(files, ", ")
	}
	return c.api(ctx, http.MethodPost, "/api/v1/memory", map[string]any{"project": n.Project.ID, "kind": "task",
		"title": n.Title, "body": text, "tags": []string{"task"}, "author": "task"}, nil)
}

// WriteLesson writes a lesson Gunter learned fixing a finding (kind fix,
// with Gunter's tags; author task, so Chip's review applies as for tasks).
func (c *Client) WriteLesson(ctx context.Context, p Project, title, body string, tags []string) error {
	if err := c.EnsureProject(ctx, p); err != nil {
		return err
	}
	if len(tags) > 10 {
		tags = tags[:10]
	}
	return c.api(ctx, http.MethodPost, "/api/v1/memory", map[string]any{"project": p.ID, "kind": "fix",
		"title": title, "body": body, "tags": tags, "author": "task"}, nil)
}

// Brief is a project's brief for a new session ("" when Chip's brief is off
// for it).
func (c *Client) Brief(ctx context.Context, p Project) (string, error) {
	var out struct {
		On    bool   `json:"on"`
		Brief string `json:"brief"`
	}
	if err := c.api(ctx, http.MethodGet, "/api/v1/memory/brief?project="+url.QueryEscape(p.ID)+"&tools=true", nil, &out); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && (ae.Status == http.StatusNotFound || ae.Status == http.StatusBadRequest) {
			return "", nil // a project Chip does not know yet: nothing to brief
		}
		return "", err
	}
	if !out.On {
		return "", nil
	}
	return out.Brief, nil
}

// Health is what Brine shows about Chip.
type Health struct {
	// Reachable: Chip's server answered.
	Reachable bool `json:"reachable"`
	// Vault: "online", "offline" (chip-vault is not running) or "unknown".
	Vault string `json:"vault"`
	// Error is a short reason when something is wrong.
	Error string `json:"error,omitempty"`
}

// Check asks Chip whether it answers and whether the notes can be reached.
func (c *Client) Check(ctx context.Context) Health {
	err := c.api(ctx, http.MethodGet, "/api/v1/memory/status", nil, nil)
	var ae *apiError
	switch {
	case err == nil:
		return Health{Reachable: true, Vault: "online"}
	case errors.Is(err, ErrVaultOffline):
		return Health{Reachable: true, Vault: "offline", Error: err.Error()}
	case errors.Is(err, ErrUnreachable), errors.Is(err, context.DeadlineExceeded):
		return Health{Reachable: false, Vault: "unknown", Error: ErrUnreachable.Error()}
	case errors.As(err, &ae):
		return Health{Reachable: true, Vault: "unknown", Error: err.Error()}
	default:
		return Health{Reachable: false, Vault: "unknown", Error: err.Error()}
	}
}

// Raw calls /api/v1/… with the Saltbe access token and returns Chip's JSON
// answer as text (for Brine's own agent, which sees every project).
func (c *Client) Raw(ctx context.Context, method, path string, body any) (string, error) {
	var out json.RawMessage
	if err := c.api(ctx, method, path, body, &out); err != nil {
		return "", err
	}
	return string(out), nil
}

// Embed is a frame of Chip's own screens for Brine's page: Chip's /embed
// page with a ticket that works once, for a minute (docs/chip.md). Brine's
// page never sees the Saltbe token; the frame trades the ticket for a token
// of its own, and asks the page for another ticket when it needs one.
type Embed struct {
	URL       string `json:"url"`
	Ticket    string `json:"ticket"`
	Origin    string `json:"origin"`
	ExpiresIn int    `json:"expires_in"`
}

// Origin is the server's origin (scheme://host[:port]), "" when invalid.
func Origin(server string) string {
	if ValidServer(server) != nil {
		return ""
	}
	u, _ := url.Parse(server)
	return u.Scheme + "://" + u.Host
}

// EmbedTicket asks Chip for a frame of its screens. The answer must be
// Chip's own /embed page with the ticket in the fragment: anything else is
// refused, so the frame never shows another site.
func (c *Client) EmbedTicket(ctx context.Context) (Embed, error) {
	var out struct {
		URL       string `json:"url"`
		Ticket    string `json:"ticket"`
		ExpiresIn int    `json:"expires_in"`
	}
	if err := c.api(ctx, http.MethodPost, "/api/v1/embed/ticket", map[string]any{}, &out); err != nil {
		return Embed{}, err
	}
	origin := Origin(c.Server)
	u, err := url.Parse(out.URL)
	if err != nil || origin == "" || u.Scheme+"://"+u.Host != origin || u.Path != "/embed" || u.RawQuery != "" || u.User != nil ||
		out.Ticket == "" || u.Fragment != "ticket="+out.Ticket {
		return Embed{}, errors.New("chip: the frame's address is not Chip's")
	}
	return Embed{URL: out.URL, Ticket: out.Ticket, Origin: origin, ExpiresIn: out.ExpiresIn}, nil
}

// Plan is the account's plan as Chip serves it (GET /api/me): "active", or
// "export" once it lost Chip, until Until, while its notes can still be
// exported. Notes is where they are: "vault" (Brine keeps them) or "cloud".
type Plan struct {
	State string
	Until time.Time
	Notes string
}

// Plan asks Chip for the account's plan. An account without Chip and past
// its time to export is ErrNoChip.
func (c *Client) Plan(ctx context.Context) (Plan, error) {
	var out struct {
		PlanState   string `json:"plan_state"`
		ExportUntil int64  `json:"export_until"`
		Notes       string `json:"notes"`
	}
	if err := c.api(ctx, http.MethodGet, "/api/me", nil, &out); err != nil {
		return Plan{}, err
	}
	p := Plan{State: out.PlanState, Notes: out.Notes}
	if p.State == "" {
		p.State = "active" // a Chip without plans: it answered, so the account has it
	}
	if out.ExportUntil > 0 {
		p.Until = time.Unix(out.ExportUntil, 0)
	}
	return p, nil
}

// IsSignIn reports whether err is Chip refusing Brine's Saltbe token
// (expired, another client, or without the chip scope).
func IsSignIn(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusUnauthorized
}
