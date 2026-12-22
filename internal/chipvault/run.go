package chipvault

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Errors that stop Run.
var (
	// ErrReplaced: a vault on another computer (or a chip-vault) took over
	// the account's notes.
	ErrReplaced = errors.New("another computer took over this account's notes")
	// ErrCloud: the account keeps its notes in Chip's cloud.
	ErrCloud = errors.New("this account keeps its notes in Chip's cloud")
	// ErrOldServer: Chip's server does not speak this vault's protocol
	// yet; it will once it is updated.
	ErrOldServer = errors.New("Chip's server is older than this Brine: it will work after its update")
	// ErrNoProduct: the account no longer has Chip, and its time to export
	// its notes is over (or it never had Chip). The notes stay here, sealed.
	ErrNoProduct = errors.New("this Saltbe account no longer has Chip")
)

// CheckServer accepts https, and http only to this computer.
func CheckServer(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%q is not a server address", s)
	}
	if u.Scheme == "https" {
		return nil
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme == "http" && (u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())) {
		return nil
	}
	return fmt.Errorf("the server must use https (plain http only to this computer): %q", s)
}

// NewID is a random id (the vault's, or a session's).
func NewID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// LoadID reads the vault's id from path, making it on first use.
func LoadID(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		if id := strings.TrimSpace(string(b)); len(id) == 32 {
			return id, nil
		}
		return "", fmt.Errorf("%s is damaged", path)
	}
	id := NewID()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(id + "\n"); err != nil {
		return "", err
	}
	return id, f.Sync()
}

// Runner keeps the vault connected to Chip's server.
type Runner struct {
	Server  string
	Store   *Store
	VaultID string
	// Token returns a valid access token (renewed as it expires).
	Token func(ctx context.Context) (string, error)
	Log   *slog.Logger
	// Client is the HTTP client (nil: one with TLS 1.2+, no redirects).
	Client *http.Client
	// Retry is the first wait after an error (default a second; it doubles
	// up to a minute). Tests shorten it.
	Retry time.Duration

	mu       sync.Mutex
	conn     bool
	lastSync time.Time
	lastErr  string
	mode     string
	until    time.Time
}

// State is what the Chip card shows about the vault: never what it keeps.
type State struct {
	Connected bool      `json:"connected"`
	LastSync  time.Time `json:"last_sync,omitzero"`
	Error     string    `json:"error,omitempty"`
	// Mode is ModeExport while the account may only export its notes,
	// until ExportUntil.
	Mode        string    `json:"mode,omitempty"`
	ExportUntil time.Time `json:"export_until,omitzero"`
}

// State reads the runner's state.
func (r *Runner) State() State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return State{Connected: r.conn, LastSync: r.lastSync, Error: r.lastErr, Mode: r.mode, ExportUntil: r.until}
}

// writes is what the vault refuses while the account may only export.
func writes(op string) bool { return op == OpPut || op == OpCommit || op == OpReset }

func (r *Runner) set(conn bool, err error, synced bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conn = conn
	r.lastErr = ""
	if err != nil {
		r.lastErr = err.Error()
	}
	if synced {
		r.lastSync = time.Now()
	}
}

// errHTTP is an answer that is not a batch.
type errHTTP struct {
	code      int
	kind      string
	message   string
	retryLong bool
}

func (e *errHTTP) Error() string {
	if e.message != "" {
		return fmt.Sprintf("Chip answered %d: %s", e.code, e.message)
	}
	return fmt.Sprintf("Chip answered %d", e.code)
}

func (r *Runner) client() *http.Client {
	if r.Client != nil {
		return r.Client
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:   20 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
			ForceAttemptHTTP2:     true,
			IdleConnTimeout:       90 * time.Second,
		},
		Timeout:       2 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("Chip answered with a redirect") },
	}
}

// Run polls until ctx ends, another vault takes over (ErrReplaced), the
// account keeps its notes in the cloud (ErrCloud) or Chip's server is older
// than this vault's protocol (ErrOldServer). Errors in between are
// retried, waiting longer each time (up to a minute; five after a refusal).
func (r *Runner) Run(ctx context.Context) error {
	if err := CheckServer(r.Server); err != nil {
		return err
	}
	if r.Log == nil {
		r.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	first := r.Retry
	if first <= 0 {
		first = time.Second
	}
	defer r.set(false, nil, false)
	hc := r.client()
	session := NewID()
	var replies []Reply
	backoff := first
	connected := false
	for {
		batch, err := r.poll(ctx, hc, Poll{Vault: r.VaultID, Session: session, Replies: replies, Proto: Version})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			var he *errHTTP
			if errors.As(err, &he) && he.code == http.StatusConflict {
				if he.kind == "cloud" {
					return ErrCloud
				}
				if he.kind == "proto" {
					return ErrOldServer
				}
				return ErrReplaced
			}
			if errors.As(err, &he) && he.code == http.StatusForbidden && he.kind == "no_product" {
				// No Chip, and no time left to export: polling again
				// changes nothing until the account has Chip again.
				return ErrNoProduct
			}
			r.set(false, err, false)
			wait := backoff
			if errors.As(err, &he) && he.retryLong {
				wait = 5 * time.Minute
			}
			if connected || backoff == first {
				r.Log.Warn("chip vault: cannot reach Chip; trying again", "err", err, "in", wait)
			}
			connected = false
			// The replies go again with the next poll: the server ignores
			// the ones it already has.
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			backoff = min(2*backoff, time.Minute)
			continue
		}
		if !connected {
			connected = true
			r.Log.Info("chip vault: connected", "server", r.Server)
		}
		backoff = first
		r.mu.Lock()
		if r.mode != batch.Mode {
			r.mode, r.until = batch.Mode, time.Time{}
			if batch.Mode == ModeExport {
				r.until = time.Unix(batch.ExportUntil, 0)
				r.Log.Warn("chip vault: the Chip subscription ended: Chip only reads these notes now, to export them", "until", r.until)
			}
		}
		mode := r.mode
		r.mu.Unlock()
		replies = replies[:0]
		for _, req := range batch.Requests {
			if mode == ModeExport && writes(req.Op) {
				// Chip never asks it then; the vault refuses it anyway.
				replies = append(replies, Reply{ID: req.ID, Error: "this account may only export its notes now"})
				continue
			}
			replies = append(replies, r.Store.Handle(req))
		}
		r.set(true, nil, len(batch.Requests) > 0)
	}
}

func (r *Runner) poll(ctx context.Context, hc *http.Client, p Poll) (Batch, error) {
	tok, err := r.Token(ctx)
	if err != nil {
		return Batch{}, err
	}
	body, err := json.Marshal(p)
	if err != nil {
		return Batch{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(r.Server, "/")+PollPath, bytes.NewReader(body))
	if err != nil {
		return Batch{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return Batch{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		return Batch{}, err
	}
	if len(raw) > MaxBody {
		return Batch{}, errors.New("Chip's answer is too large")
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		msg := e.Message
		if msg == "" {
			msg = e.Error
		}
		return Batch{}, &errHTTP{code: resp.StatusCode, kind: e.Error, message: msg,
			retryLong: resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized}
	}
	var b Batch
	if err := json.Unmarshal(raw, &b); err != nil {
		return Batch{}, fmt.Errorf("Chip's answer is not readable: %w", err)
	}
	return b, nil
}
