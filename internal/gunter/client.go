package gunter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The admin API of Gunter (contract v1, sections 5, 8 and 9). Brine is its
// only caller: the admin token never leaves the daemon.

// ErrUnavailable: Gunter could not be reached (not running, not answering).
var ErrUnavailable = errors.New("Gunter is not reachable")

// APIError is an answer of Gunter's other than 2xx.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("Gunter answered %d", e.Status)
	}
	return fmt.Sprintf("Gunter: %s (%d)", e.Message, e.Status)
}

// StatusOf is the HTTP status of a Gunter error (0 when it is not one).
func StatusOf(err error) int {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

// Health is GET /v1/health.
type Health struct {
	OK           bool   `json:"ok"`
	Version      string `json:"version"`
	Killed       bool   `json:"killed"`
	PolicyError  string `json:"policy_error"`
	IntelVersion int    `json:"intel_version"`
	IntelError   string `json:"intel_error"`
}

// Approval is one call Gunter holds for the user (GET /v1/approvals).
// Every string in it but the id and the times comes from an MCP server or a
// session: untrusted.
type Approval struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"`
	Server      string    `json:"server"`
	Tool        string    `json:"tool"`
	ArgsPreview string    `json:"args_preview"`
	Reason      string    `json:"reason"`
	Created     time.Time `json:"created"`
	Expires     time.Time `json:"expires"`
}

// Request is one thing Gunter asks Brine to do (GET /v1/requests).
type Request struct {
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
	Created time.Time       `json:"created"`
}

// Answer is Brine's answer to a request.
type Answer struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
	Result any    `json:"result,omitempty"`
}

// Finding is a finding as fix requests carry it (untrusted text).
type Finding struct {
	ID        string `json:"id"`
	Rule      string `json:"rule"`
	Checklist string `json:"checklist"`
	Title     string `json:"title"`
	Severity  string `json:"severity"`
	Source    string `json:"source"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	Target    string `json:"target"`
	What      string `json:"what"`
	Why       string `json:"why"`
	Evidence  string `json:"evidence"`
	Fix       string `json:"fix"`
}

// FixSession is the payload of a fix_session request.
type FixSession struct {
	Job         string          `json:"job"`
	Project     string          `json:"project"`
	Worktree    string          `json:"worktree"`
	WorktreeRel string          `json:"worktree_rel"`
	Branch      string          `json:"branch"`
	Base        string          `json:"base"`
	Attempt     int             `json:"attempt"`
	MaxAttempts int             `json:"max_attempts"`
	Finding     Finding         `json:"finding"`
	Snippet     string          `json:"snippet"`
	LastResult  json.RawMessage `json:"last_result,omitempty"`
	Prompt      string          `json:"prompt"`
}

// FixReady is the payload of a fix_ready request.
type FixReady struct {
	Job      string `json:"job"`
	Project  string `json:"project"`
	Branch   string `json:"branch"`
	Base     string `json:"base"`
	Head     string `json:"head"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	Diffstat string `json:"diffstat"`
}

// FixHelp is the payload of a fix_help request.
type FixHelp struct {
	Job      string   `json:"job"`
	Project  string   `json:"project"`
	Branch   string   `json:"branch"`
	Finding  Finding  `json:"finding"`
	Title    string   `json:"title"`
	Attempts []string `json:"attempts"`
}

// MemoryNote is the payload of a memory request: a lesson, redacted by
// Gunter already.
type MemoryNote struct {
	Project string   `json:"project"`
	Text    string   `json:"text"`
	Tags    []string `json:"tags"`
}

// Job is a fix job (GET /v1/fix/{id}); only the fields Brine reads.
type Job struct {
	ID       string `json:"id"`
	Project  string `json:"project"`
	Worktree string `json:"worktree"`
	Branch   string `json:"branch"`
	Base     string `json:"base"`
	Status   string `json:"status"`
	Head     string `json:"head"`
	DiffPath string `json:"diff_path"`
}

// Job statuses.
const (
	JobFixing      = "fixing"
	JobReady       = "ready"
	JobNeedsHuman  = "needs_human"
	JobApproved    = "approved"
	JobCancelled   = "cancelled"
	requestTimeout = 30 * time.Second
)

// Client calls Gunter's admin API. HTTP carries the transport (Brine's dial
// into Gunter's container); Base is the address Gunter sees as its own.
type Client struct {
	Base  string
	Token string
	HTTP  *http.Client
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	u := strings.TrimRight(c.Base, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if len(b) > maxAnswer {
		return errors.New("Gunter's answer is too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		return &APIError{Status: resp.StatusCode, Message: e.Error}
	}
	switch o := out.(type) {
	case nil:
		return nil
	case *json.RawMessage:
		*o = append((*o)[:0], b...)
		return nil
	}
	return json.Unmarshal(b, out)
}

// maxAnswer bounds what Brine reads of one answer.
const maxAnswer = 8 << 20

// Health is GET /v1/health.
func (c *Client) Health(ctx context.Context) (Health, error) {
	var h Health
	err := c.do(ctx, http.MethodGet, "/v1/health", nil, nil, &h)
	return h, err
}

func waitQuery(wait time.Duration) url.Values {
	return url.Values{"wait": {fmt.Sprintf("%ds", int(wait.Seconds()))}}
}

// Approvals long-polls the held calls.
func (c *Client) Approvals(ctx context.Context, wait time.Duration) ([]Approval, error) {
	var out []Approval
	err := c.do(ctx, http.MethodGet, "/v1/approvals", waitQuery(wait), nil, &out)
	return out, err
}

// Decide answers a held call.
func (c *Client) Decide(ctx context.Context, id string, approved bool, by string) error {
	return c.do(ctx, http.MethodPost, "/v1/approvals/"+url.PathEscape(id), nil, map[string]any{"approved": approved, "by": by}, nil)
}

// Requests long-polls Gunter's requests.
func (c *Client) Requests(ctx context.Context, wait time.Duration) ([]Request, error) {
	var out []Request
	err := c.do(ctx, http.MethodGet, "/v1/requests", waitQuery(wait), nil, &out)
	return out, err
}

// Answer answers a request, once.
func (c *Client) Answer(ctx context.Context, id string, a Answer) error {
	return c.do(ctx, http.MethodPost, "/v1/requests/"+url.PathEscape(id), nil, a, nil)
}

// FixDone tells Gunter a fix session finished: it re-tests the finding.
func (c *Client) FixDone(ctx context.Context, id, note string) (Job, error) {
	var j Job
	err := c.do(ctx, http.MethodPost, "/v1/fix/"+url.PathEscape(id)+"/done", nil, map[string]any{"note": note}, &j)
	return j, err
}

// FixApprove closes a fix the user approved (merged or pushed).
func (c *Client) FixApprove(ctx context.Context, id, by string) error {
	return c.do(ctx, http.MethodPost, "/v1/fix/"+url.PathEscape(id)+"/approve", nil, map[string]any{"by": by}, nil)
}

// FixCancel drops a fix (its worktree and branch).
func (c *Client) FixCancel(ctx context.Context, id, by, note string) error {
	return c.do(ctx, http.MethodPost, "/v1/fix/"+url.PathEscape(id)+"/cancel", nil, map[string]any{"by": by, "note": note}, nil)
}

// FixJob reads a fix job.
func (c *Client) FixJob(ctx context.Context, id string) (Job, error) {
	var j Job
	err := c.do(ctx, http.MethodGet, "/v1/fix/"+url.PathEscape(id), nil, nil, &j)
	return j, err
}

// SetFixMode sets a project's mode: "find" or "fix".
func (c *Client) SetFixMode(ctx context.Context, path, mode string) error {
	return c.do(ctx, http.MethodPost, "/v1/fix/mode", url.Values{"path": {path}}, map[string]any{"mode": mode}, nil)
}

// Raw calls any admin route and returns Gunter's JSON as it is.
func (c *Client) Raw(ctx context.Context, method, path string, q url.Values, body any) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.do(ctx, method, path, q, body, &out)
	return out, err
}
