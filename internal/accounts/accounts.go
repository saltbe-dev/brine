// Package accounts connects the AI CLIs (and GitHub) to the user's own
// accounts, following rule 5: the official CLI produces the credential, Brine
// keeps it and hands it only to the CLI process inside a session container.
//
// Two kinds of credentials exist:
//
//   - Pasted secrets (Claude's `claude setup-token` token, API keys). They are
//     sealed in the vault and decrypted only to be written to brine-launch's
//     stdin. No API response, event or log line ever carries one.
//   - Device sign-ins (Codex with ChatGPT, GitHub). The official CLI runs its
//     own device-code login in a throwaway container and keeps its login in a
//     folder under <data>/accounts. Brine mounts that folder and never opens
//     its files; it only checks that the expected file exists.
package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/store"
	"github.com/LucasUltremare/brine/internal/vault"
)

// Errors for API callers.
var (
	ErrInput    = errors.New("invalid input")
	ErrBusy     = errors.New("a sign-in is already open for this account; close it, or try again in a minute")
	ErrNotFound = errors.New("unknown account")
)

// How an account is connected.
const (
	MethodToken  = "token"   // Claude subscription token from `claude setup-token`
	MethodAPIKey = "api_key" // a provider API key
	MethodDevice = "device"  // device-code sign-in kept in a mounted folder
)

// EventChanged is published (with the full list) when an account changes.
const EventChanged = "accounts.changed"

// provider describes one account card.
type provider struct {
	id, name string
	methods  []string
	// Device sign-in: the command, where its folder is mounted, and the file
	// that exists once the sign-in finished.
	loginCmd []string
	// loginEnv is added to the sign-in container's environment.
	loginEnv   map[string]string
	mountAt    string
	signedFile string
	// Pasted secrets: the variable each method becomes for the CLI.
	vars map[string]string
	// authMode is what a session records for each method.
	authMode map[string]string
}

// agySignedFile marks a finished Antigravity sign-in in its keyring folder.
const agySignedFile = ".brine-signed-in"

var providers = []provider{
	{
		id: "claude", name: "Claude Code", methods: []string{MethodToken, MethodAPIKey},
		loginCmd: []string{"claude", "setup-token"},
		vars:     map[string]string{MethodToken: "CLAUDE_CODE_OAUTH_TOKEN", MethodAPIKey: "ANTHROPIC_API_KEY"},
		authMode: map[string]string{MethodToken: "subscription", MethodAPIKey: "api_key"},
	},
	{
		id: "codex", name: "Codex", methods: []string{MethodDevice, MethodAPIKey},
		loginCmd: []string{"codex", "login", "--device-auth"},
		mountAt:  env.HomeDir + "/.codex", signedFile: "auth.json",
		vars:     map[string]string{MethodAPIKey: "OPENAI_API_KEY"},
		authMode: map[string]string{MethodDevice: "subscription", MethodAPIKey: "api_key"},
	},
	{
		id: "gemini", name: "Gemini CLI", methods: []string{MethodAPIKey},
		vars:     map[string]string{MethodAPIKey: "GEMINI_API_KEY"},
		authMode: map[string]string{MethodAPIKey: "api_key"},
	},
	{
		// Antigravity CLI (agy) keeps its Google sign-in in the system
		// keyring. The image runs one (brine-keyring) whose files live in this
		// account's folder, so the user signs in once, in the terminal, with
		// agy's own `agy login --no-browser`. The marker file is written only
		// when `agy login --status` then says it is signed in. A Gemini API
		// key also works (brine-launch sets modelProvider "gemini" for it).
		id: "antigravity", name: "Antigravity", methods: []string{MethodDevice, MethodAPIKey},
		loginCmd: []string{"brine-keyring", "sh", "-c",
			"agy login --no-browser && agy login --status && touch ~/.local/share/keyrings/" + agySignedFile},
		mountAt: env.HomeDir + "/.local/share/keyrings", signedFile: agySignedFile,
		vars:     map[string]string{MethodAPIKey: "GEMINI_API_KEY"},
		authMode: map[string]string{MethodDevice: "subscription", MethodAPIKey: "api_key"},
	},
	{
		id: "github", name: "GitHub", methods: []string{MethodDevice},
		// --scopes workflow on top of gh's own (repo, read:org, gist):
		// without it GitHub refuses any push that touches
		// .github/workflows, which most repositories have.
		loginCmd: []string{"gh", "auth", "login", "--hostname", "github.com", "--git-protocol", "https", "--web", "--skip-ssh-key",
			"--scopes", "workflow"},
		// No prompts: gh's questions wait behind a terminal colour query
		// (OSC 11) that the web terminal never answers, so Enter is lost and
		// the sign-in hangs. Without them gh prints the code and the link
		// straight away. Its git setup is not needed: Brine passes
		// `gh auth git-credential` to git itself.
		loginEnv: map[string]string{"GH_PROMPT_DISABLED": "1"},
		mountAt:  env.HomeDir + "/.config/gh", signedFile: "hosts.yml",
		authMode: map[string]string{MethodDevice: "github"},
	},
}

func find(id string) (provider, bool) {
	want := id
	if IsGitHub(id) { // one more GitHub sign-in, in a folder of its own
		want = GitHubID
	}
	for _, p := range providers {
		if p.id == want {
			p.id = id
			return p, true
		}
	}
	return provider{}, false
}

// Info is one account card. It never contains a secret.
type Info struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Methods     []string   `json:"methods"`
	Connected   bool       `json:"connected"`
	Method      string     `json:"method,omitempty"`
	Fingerprint string     `json:"fingerprint,omitempty"` // first 8 hex of SHA-256, never part of the secret
	ConnectedAt *time.Time `json:"connected_at,omitempty"`
	SignInOpen  bool       `json:"sign_in_open"`
	// Model is the model sessions start the CLI with ("" = the CLI's own
	// choice), and Models what can be chosen. Only Claude Code has them.
	Model  string   `json:"model,omitempty"`
	Models []string `json:"models,omitempty"`
	// GitHub only: the connected accounts, and the projects (by id) that
	// use one of them by choice.
	GitHub   []GitHubAccount   `json:"github,omitempty"`
	Projects map[string]string `json:"projects,omitempty"`
}

// Config wires the manager.
type Config struct {
	Store    *store.Store
	Vault    *vault.Vault
	DataDir  string
	Image    string
	Instance string // container label of this Brine instance
}

// Manager is safe for concurrent use.
type Manager struct {
	cfg    Config
	mu     sync.Mutex
	logins map[string]openLogin // account id -> its sign-in container
}

type openLogin struct {
	container string
	at        time.Time
}

// New returns a manager.
func New(cfg Config) *Manager { return &Manager{cfg: cfg, logins: map[string]openLogin{}} }

// OpenSignIn returns the container of an open sign-in and when it started.
func (m *Manager) OpenSignIn(id string) (container string, since time.Time, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.logins[id]
	return l.container, l.at, ok
}

func key(id, field string) string         { return "account." + id + "." + field }
func secretName(id, method string) string { return "account." + id + "." + method }

// Dir is the folder a device sign-in keeps its login in.
func (m *Manager) Dir(id string) string { return filepath.Join(m.cfg.DataDir, "accounts", id) }

func (m *Manager) setting(ctx context.Context, k string) string {
	v, _, _ := m.cfg.Store.Setting(ctx, k)
	return v
}

// signedIn reports whether the device sign-in's file exists (it is never opened).
func (m *Manager) signedIn(p provider) (time.Time, bool) {
	if p.signedFile == "" {
		return time.Time{}, false
	}
	fi, err := os.Stat(filepath.Join(m.Dir(p.id), p.signedFile))
	if err != nil || !fi.Mode().IsRegular() {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

func (m *Manager) info(ctx context.Context, p provider) Info {
	in := Info{ID: p.id, Name: p.name, Methods: p.methods}
	m.mu.Lock()
	_, in.SignInOpen = m.logins[p.id]
	m.mu.Unlock()
	if IsGitHub(p.id) {
		if at, ok := m.signedIn(p); ok {
			in.Connected, in.Method, in.ConnectedAt = true, MethodDevice, &at
		}
		return in
	}
	method := m.setting(ctx, key(p.id, "method"))
	switch method {
	case MethodDevice:
		if at, ok := m.signedIn(p); ok {
			in.Connected, in.Method, in.ConnectedAt = true, method, &at
		}
	case MethodToken, MethodAPIKey:
		if m.cfg.Vault != nil && m.cfg.Vault.Has(ctx, secretName(p.id, method)) {
			in.Connected, in.Method = true, method
			in.Fingerprint = m.setting(ctx, key(p.id, "fingerprint"))
			if ms := m.setting(ctx, key(p.id, "at")); ms != "" {
				if t, err := time.Parse(time.RFC3339, ms); err == nil {
					in.ConnectedAt = &t
				}
			}
		}
	}
	in.Model, in.Models = m.model(ctx, p.id, in.Method), modelChoices[p.id]
	return in
}

// List returns every account card, in a fixed order.
func (m *Manager) List(ctx context.Context) []Info {
	out := make([]Info, 0, len(providers))
	for _, p := range providers {
		in, _ := m.Get(ctx, p.id)
		out = append(out, in)
	}
	return out
}

// Get returns one account card.
func (m *Manager) Get(ctx context.Context, id string) (Info, error) {
	p, ok := find(id)
	if !ok {
		return Info{}, ErrNotFound
	}
	in := m.info(ctx, p)
	if id == GitHubID {
		// The card stands for every GitHub account.
		in.GitHub, in.Projects = m.GitHubAccounts(ctx), m.githubProjects(ctx)
		if !in.Connected && len(in.GitHub) > 0 {
			in.Connected, in.Method, in.ConnectedAt = true, MethodDevice, &in.GitHub[0].ConnectedAt
		}
	}
	return in, nil
}

// secretRe accepts what tokens and API keys are made of. Anything else
// (spaces inside, quotes, line breaks) is a paste mistake.
var secretRe = regexp.MustCompile(`^[A-Za-z0-9_\-.:+/=]+$`)

// SetSecret stores a pasted token or API key and makes it the account's method.
func (m *Manager) SetSecret(ctx context.Context, id, method, value string) (Info, error) {
	p, ok := find(id)
	if !ok {
		return Info{}, ErrNotFound
	}
	if _, ok := p.vars[method]; !ok {
		return Info{}, fmt.Errorf("%w: %s cannot be connected with %q", ErrInput, p.name, method)
	}
	value = strings.TrimSpace(value)
	if len(value) < 16 || len(value) > 4096 || !secretRe.MatchString(value) {
		// Never echo the value, not even its length.
		return Info{}, fmt.Errorf("%w: that does not look like a token or key; copy it again without spaces or line breaks", ErrInput)
	}
	if m.cfg.Vault == nil {
		return Info{}, errors.New("the vault is not available")
	}
	if err := m.cfg.Vault.Put(ctx, secretName(id, method), []byte(value)); err != nil {
		return Info{}, err
	}
	sum := sha256.Sum256([]byte(value))
	st := m.cfg.Store
	_ = st.SetSetting(ctx, key(id, "fingerprint"), hex.EncodeToString(sum[:4]))
	_ = st.SetSetting(ctx, key(id, "at"), time.Now().UTC().Format(time.RFC3339))
	_ = st.SetSetting(ctx, key(id, "method"), method)
	m.dropOthers(ctx, p, method)
	return m.info(ctx, p), nil
}

// dropOthers removes the credentials of every method but keep.
func (m *Manager) dropOthers(ctx context.Context, p provider, keep string) {
	for _, meth := range p.methods {
		if meth == keep {
			continue
		}
		if _, ok := p.vars[meth]; ok && m.cfg.Vault != nil {
			_ = m.cfg.Vault.Delete(ctx, secretName(p.id, meth))
		}
		if meth == MethodDevice {
			_ = m.clearDir(p.id)
		}
	}
}

// clearDir deletes a device sign-in folder's contents without reading them.
func (m *Manager) clearDir(id string) error {
	dir := m.Dir(id)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// Remove disconnects an account: secrets leave the vault and a device
// sign-in folder is emptied.
func (m *Manager) Remove(ctx context.Context, id string) error {
	p, ok := find(id)
	if !ok {
		return ErrNotFound
	}
	m.dropOthers(ctx, p, "")
	st := m.cfg.Store
	for _, f := range []string{"method", "fingerprint", "at"} {
		_ = st.SetSetting(ctx, key(id, f), "")
	}
	if IsGitHub(id) {
		_ = st.SetSetting(ctx, key(id, "login"), "")
		if m.setting(ctx, settingGitHubDefault) == id {
			_ = st.SetSetting(ctx, settingGitHubDefault, "")
		}
		if id != GitHubID {
			_ = os.RemoveAll(m.Dir(id))
		}
	}
	return nil
}

// Mounts returns the sign-in folder a session running cli always gets
// (Codex), so connecting the account later works without a new session.
func (m *Manager) Mounts(cli string) []env.Mount {
	p, ok := find(cli)
	if !ok || IsGitHub(cli) || p.mountAt == "" {
		return nil
	}
	if err := os.MkdirAll(m.Dir(p.id), 0o700); err != nil {
		return nil
	}
	return []env.Mount{{Source: m.Dir(p.id), Target: p.mountAt}}
}

// Connected reports whether cli has an account connected.
func (m *Manager) Connected(ctx context.Context, cli string) bool {
	i, err := m.Get(ctx, cli)
	return err == nil && i.Connected
}

// Launch returns what a session running cli needs when its CLI starts:
// secrets for brine-launch's stdin and the auth mode to record.
func (m *Manager) Launch(ctx context.Context, cli string) (env.Launch, error) {
	l := env.Launch{AuthMode: "none"}
	p, ok := find(cli)
	if !ok || IsGitHub(cli) {
		return l, nil
	}
	in := m.info(ctx, p)
	if !in.Connected {
		return l, nil
	}
	l.AuthMode = p.authMode[in.Method]
	if in.Method == MethodDevice {
		return l, nil // the sign-in folder is mounted (see Mounts)
	}
	v, err := m.cfg.Vault.Get(ctx, secretName(p.id, in.Method))
	if err != nil {
		return env.Launch{AuthMode: "none"}, fmt.Errorf("reading the %s credential from the vault: %w", p.name, err)
	}
	l.Secrets = map[string]string{p.vars[in.Method]: string(v)}
	return l, nil
}

// LoginSpec describes the throwaway container for a device sign-in (Codex,
// GitHub) or for running `claude setup-token`. Call LoginDone when it ends.
func (m *Manager) LoginSpec(id string) (env.Spec, error) {
	p, ok := find(id)
	if !ok {
		return env.Spec{}, ErrNotFound
	}
	if len(p.loginCmd) == 0 {
		return env.Spec{}, fmt.Errorf("%w: %s connects with an API key only", ErrInput, p.name)
	}
	if IsGitHub(id) {
		list := m.GitHubAccounts(context.Background())
		if len(list) >= maxGitHub && !slices.ContainsFunc(list, func(a GitHubAccount) bool { return a.ID == id }) {
			return env.Spec{}, fmt.Errorf("%w: %d GitHub accounts are connected already; disconnect one first", ErrInput, len(list))
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, busy := m.logins[id]; busy {
		return env.Spec{}, ErrBusy
	}
	s := env.Spec{
		Name:      "brine-l-" + randomHex(6),
		Image:     m.cfg.Image,
		Hostname:  "brine-sign-in",
		Labels:    map[string]string{env.LabelLogin: id, env.LabelInstance: m.cfg.Instance},
		Env:       map[string]string{"TERM": "xterm-256color"},
		Limits:    env.Limits{CPUs: 1, MemoryMB: 1024, PIDs: 256},
		Cmd:       p.loginCmd,
		HomeTmpfs: true,
	}
	for k, v := range p.loginEnv {
		s.Env[k] = v
	}
	if p.mountAt != "" {
		if err := os.MkdirAll(m.Dir(id), 0o700); err != nil {
			return env.Spec{}, err
		}
		s.Mounts = []env.Mount{{Source: m.Dir(id), Target: p.mountAt}}
	}
	m.logins[id] = openLogin{container: s.Name, at: time.Now()}
	return s, nil
}

// LoginDone records the end of a sign-in. A device sign-in that left its
// file behind becomes the account's method.
func (m *Manager) LoginDone(ctx context.Context, id string) Info {
	m.mu.Lock()
	delete(m.logins, id)
	m.mu.Unlock()
	p, ok := find(id)
	if !ok {
		return Info{}
	}
	if _, signed := m.signedIn(p); signed {
		_ = m.cfg.Store.SetSetting(ctx, key(id, "method"), MethodDevice)
		_ = m.cfg.Store.SetSetting(ctx, key(id, "fingerprint"), "")
		m.dropOthers(ctx, p, MethodDevice)
	}
	if IsGitHub(id) {
		m.githubEnded(ctx, p)
	}
	return m.info(ctx, p)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// modelChoices are the models a CLI can be set to start with. "default"
// leaves the choice to the CLI. Aliases, not versions: the CLI maps them to
// its newest model.
var modelChoices = map[string][]string{
	"claude": {ModelDefault, "fable", "opus", "sonnet", "haiku"},
}

// ModelDefault leaves the model to the CLI.
const ModelDefault = "default"

// model is the model cli starts with ("" = the CLI's choice). With no choice
// made, Claude Code on a subscription starts on Opus: with a setup-token it
// cannot see the plan and would fall back to its default. With an API key
// the CLI decides, since Opus costs more per token.
func (m *Manager) model(ctx context.Context, id, method string) string {
	if modelChoices[id] == nil {
		return ""
	}
	v := m.setting(ctx, key(id, "model"))
	switch {
	case v == ModelDefault:
		return ""
	case v != "":
		return v
	case id == "claude" && method == MethodToken:
		return "opus"
	}
	return ""
}

// SetModel chooses the model cli starts with in new sessions.
func (m *Manager) SetModel(ctx context.Context, id, model string) (Info, error) {
	p, ok := find(id)
	if !ok {
		return Info{}, ErrNotFound
	}
	if !slices.Contains(modelChoices[id], model) {
		return Info{}, fmt.Errorf("%w: %s can start with %s", ErrInput, p.name, strings.Join(modelChoices[id], ", "))
	}
	if err := m.cfg.Store.SetSetting(ctx, key(id, "model"), model); err != nil {
		return Info{}, err
	}
	return m.info(ctx, p), nil
}

// CLIEnv is the plain (not secret) environment a container running cli
// gets: the chosen model. A change reaches sessions created afterwards.
func (m *Manager) CLIEnv(ctx context.Context, cli string) map[string]string {
	p, ok := find(cli)
	if !ok {
		return nil
	}
	in := m.info(ctx, p)
	if !in.Connected || in.Model == "" {
		return nil
	}
	return map[string]string{"ANTHROPIC_MODEL": in.Model}
}
