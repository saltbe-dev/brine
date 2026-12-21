package vicent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
)

// The CLIs Vicent works with (docs/vicent-tab.md, "Accounts and models").
// The person chooses one, and its model, inside Vicent; Brine says which
// are connected (PUT /api/brine/clis) and hands Vicent their credentials as
// it does for a session: the sign-in folders mounted (always, so a sign-in
// or a removal reaches the running Vicent at once), the pasted tokens and
// keys on the launcher's stdin when Vicent starts. A change of those starts
// Vicent again, but only when it is not at work and nobody used it for a
// minute (credsQuiet): nothing is lost, its projects are on its disk.

// VicentCLIs are the CLIs whose accounts Vicent gets, in order.
var VicentCLIs = []string{"claude", "codex", "gemini", "antigravity"}

var cliNames = map[string]string{"claude": "Claude Code", "codex": "Codex", "gemini": "Gemini CLI", "antigravity": "Antigravity"}

// cliSecrets are the variables of each CLI's pasted token or key; they
// must match brine-launch's app secrets. Gemini CLI and Antigravity both
// read GEMINI_API_KEY: Gemini CLI's key wins when both have one.
var cliSecrets = map[string][]string{
	"claude":      {"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"},
	"codex":       {"OPENAI_API_KEY"},
	"antigravity": {"GEMINI_API_KEY"},
	"gemini":      {"GEMINI_API_KEY"},
}

// cliModels are what can be chosen for each CLI: aliases the CLI maps to
// its newest model, as Brine's own settings offer (internal/accounts);
// "default" leaves the choice to the CLI.
var cliModels = map[string][]Model{
	"claude": {{"default", "Default", false}, {"fable", "Fable", false}, {"opus", "Opus", false}, {"sonnet", "Sonnet", false}, {"haiku", "Haiku", true}},
}

// credsQuiet is how long nobody must have used Vicent before it starts
// again for new credentials.
var credsQuiet = time.Minute

// Model is one model of a CLI. Cheap marks the CLI's cheap one, which
// Vicent uses for looks and repairs (at most one per CLI; none when Brine
// knows none).
type Model struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Cheap bool   `json:"cheap,omitempty"`
}

// CLI is one entry of PUT /api/brine/clis.
type CLI struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Connected bool    `json:"connected"`
	Limited   bool    `json:"limited"`
	ResetsAt  int64   `json:"resets_at"`
	Models    []Model `json:"models"`
}

func (m *Manager) anyAccount(ctx context.Context) bool {
	if m.cfg.Creds == nil {
		return true
	}
	return slices.ContainsFunc(VicentCLIs, func(c string) bool { return m.cfg.Creds.Connected(ctx, c) })
}

// credsOf are each connected CLI's pasted secrets.
func (m *Manager) credsOf(ctx context.Context) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	if m.cfg.Creds == nil {
		return out, nil
	}
	for _, c := range VicentCLIs {
		l, err := m.cfg.Creds.Launch(ctx, c)
		if err != nil {
			return nil, err
		}
		kv := map[string]string{}
		for k, v := range l.Secrets {
			if slices.Contains(cliSecrets[c], k) && v != "" {
				kv[k] = v
			}
		}
		out[c] = kv
	}
	return out, nil
}

// creds are the variables Vicent starts with.
func (m *Manager) creds(ctx context.Context) (map[string]string, error) {
	by, err := m.credsOf(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, c := range VicentCLIs {
		for k, v := range by[c] {
			if _, taken := out[k]; !taken || c == "gemini" {
				out[k] = v
			}
		}
	}
	return out, nil
}

// digests stand for the credentials Vicent got, per CLI, without them: a
// keyed hash, the key a 0600 file of Brine's own.
func (m *Manager) digests(creds map[string]string) map[string]string {
	keyFile := filepath.Join(m.Dir(), "run", "creds.key")
	key, err := os.ReadFile(keyFile)
	if err != nil || len(key) < 32 {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
		_ = os.MkdirAll(filepath.Dir(keyFile), 0o700)
		_ = writeFile0600(keyFile, string(key))
	}
	out := map[string]string{}
	for _, c := range VicentCLIs {
		h := sha256.New()
		h.Write(key)
		for _, k := range cliSecrets[c] {
			if v, ok := creds[k]; ok {
				h.Write([]byte(k + "=" + v + "\x00"))
			}
		}
		out[c] = hex.EncodeToString(h.Sum(nil))
	}
	return out
}

func (m *Manager) launchedFile() string { return filepath.Join(m.Dir(), "run", "creds.launched") }

// launched notes the credentials a new Vicent started with.
func (m *Manager) launched(creds map[string]string) {
	b, _ := json.Marshal(m.digests(creds))
	_ = writeFile0600(m.launchedFile(), string(b))
}

// effective says, per CLI, whether the running Vicent has its current
// credentials; stale whether any differ.
func (m *Manager) effective(ctx context.Context) (map[string]bool, bool) {
	out := map[string]bool{}
	creds, err := m.creds(ctx)
	if err != nil {
		return out, false
	}
	var had map[string]string
	b, _ := os.ReadFile(m.launchedFile())
	_ = json.Unmarshal(b, &had)
	stale := false
	for c, d := range m.digests(creds) {
		out[c] = had != nil && had[c] == d
		stale = stale || !out[c]
	}
	return out, stale
}

func (m *Manager) credsStale(ctx context.Context) bool {
	_, stale := m.effective(ctx)
	return stale
}

// applyCreds starts Vicent again with the accounts' new credentials, when
// it runs, is not at work and nobody used it for credsQuiet.
func (m *Manager) applyCreds(ctx context.Context) {
	m.mu.Lock()
	quiet := m.state == StateReady && time.Since(m.last) >= credsQuiet
	m.mu.Unlock()
	if !quiet || !m.credsStale(ctx) || !m.startMu.TryLock() {
		return
	}
	defer m.startMu.Unlock()
	if m.getState() != StateReady || m.busy(ctx) {
		return
	}
	if !m.anyAccount(ctx) {
		_, _ = m.cfg.Backend.Exec(ctx, m.Container(), []string{"brine-launch", "app", "stop", "--name", "vicent"}, env.ExecOpts{Timeout: 30 * time.Second})
		m.forgetSecret()
		m.setState(StateNoAccount, "")
		return
	}
	m.cfg.Log.Info("vicent: starting it again with the accounts' new credentials")
	m.setState(StateResuming, "")
	if err := m.launch(ctx, true); err != nil {
		return
	}
	_ = m.waitHealthy(ctx)
}

// CLIs is the list for Vicent: limits come from Brine's chat (ChatLimits).
func (m *Manager) CLIs(ctx context.Context) []CLI {
	eff, _ := m.effective(ctx)
	var limits map[string]int64
	if m.cfg.ChatLimits != nil {
		limits, _ = m.cfg.ChatLimits(ctx)
	}
	out := make([]CLI, 0, len(VicentCLIs))
	for _, id := range VicentCLIs {
		c := CLI{ID: id, Name: cliNames[id], Models: cliModels[id]}
		if c.Models == nil {
			c.Models = []Model{{"default", "Default", false}}
		}
		// Connected once the running Vicent has its credentials.
		c.Connected = m.cfg.Creds == nil || (m.cfg.Creds.Connected(ctx, id) && eff[id])
		c.ResetsAt, c.Limited = limits[id]
		out = append(out, c)
	}
	return out
}

// putCLIs is PUT /api/brine/clis.
func (c *client) putCLIs(ctx context.Context, list []CLI) error {
	_, err := c.call(ctx, "PUT", "/api/brine/clis", map[string]any{"clis": list}, nil, 200, 204)
	return err
}

// RunCLIs tells Vicent the CLIs, their limits and models when it is ready,
// and again whenever they change or Vicent starts again; checked every
// `every` and on CLIsChanged.
func (b *Bridge) RunCLIs(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	var (
		sent, to string    // the list Vicent has, and the run of Vicent it went to
		refused  string    // the list Vicent refused (4xx), with to
		retryAt  time.Time // a refused or failed list is tried again from then
		logged   string    // the last error logged, once
	)
	for {
		if b.M.getState() == StateReady {
			if secret := b.M.Secret(); secret != "" {
				list, _ := json.Marshal(b.M.CLIs(ctx))
				changed := string(list) != sent || secret != to
				again := string(list)+secret != refused || time.Now().After(retryAt)
				if changed && again {
					var l []CLI
					_ = json.Unmarshal(list, &l)
					err := b.client().putCLIs(ctx, l)
					var ae *apiError
					switch {
					case err == nil || (errors.As(err, &ae) && ae.Code == 404):
						// 404: an older Vicent; not again until it changes.
						sent, to, refused, logged = string(list), secret, "", ""
					default:
						// A refusal, or Vicent not answering: this list again
						// in a few minutes, a new one at once; said once.
						refused, retryAt = string(list)+secret, time.Now().Add(cliRetry)
						if msg := err.Error(); msg != logged && b.Log != nil {
							b.Log.Warn("vicent: telling it the CLIs", "err", err)
							logged = msg
						}
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-b.clisKick():
		}
	}
}

// cliRetry is how long a list Vicent refused waits before it is sent again.
var cliRetry = 3 * time.Minute

// CLIsChanged makes RunCLIs look now (an account connected or removed, a
// usage limit reached).
func (b *Bridge) CLIsChanged() {
	select {
	case b.clisKick() <- struct{}{}:
	default:
	}
}

func (b *Bridge) clisKick() chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.kick == nil {
		b.kick = make(chan struct{}, 1)
	}
	return b.kick
}
