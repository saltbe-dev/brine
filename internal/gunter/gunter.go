// Package gunter is Brine's side of the bridge to Gunter, Saltbe's MCP
// firewall and security auditor (docs/gunter-tab.md). Gunter is an app of
// its own (saltbe-dev/gunter); Brine installs a pinned release, runs it in a
// container of its own, routes the MCP servers it guards for the sessions
// through it, answers its approvals in Brine's approvals and its requests
// (fix sessions, lessons for the project's memory).
//
// Off (the default) is Brine as without Gunter: nothing is downloaded,
// started or routed. Gunter never gets the container runtime, a Brine
// credential or a session's token: it asks Brine, over its request queue.
package gunter

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/store"
	"github.com/LucasUltremare/brine/internal/update"
)

// Repo is where Gunter's releases come from.
const Repo = "saltbe-dev/gunter"

// EventStatus carries Status whenever it changes.
const EventStatus = "gunter.status"

// Setting keys.
const (
	SettingEnabled = "gunter.enabled"
	// SettingProject + project id: "find" or "fix" (absent: off).
	SettingProject = "gunter.project."
	SettingServers = "gunter.servers"
	SettingFixCLI  = "gunter.fix_cli"
	// SettingFix + job id: Brine's state of a fix job (fixes.go).
	SettingFix = "gunter.fix."
)

// Vault names.
const (
	secretAdmin    = "gunter.admin_token"
	secretHTTP     = "gunter.http_token"
	secretUpstream = "gunter.server."
)

// Project modes.
const (
	ModeOff  = ""
	ModeFind = "find"
	ModeFix  = "fix"
)

// The states of Status.
const (
	StateAbsent      = "absent"      // not installed
	StateInstalling  = "installing"  // downloading or installing
	StateOff         = "off"         // installed, turned off
	StateStarting    = "starting"    // its container is being made or started
	StateReady       = "ready"       // answers, ok
	StateUnreachable = "unreachable" // on, but health fails or says not ok
	StateOldImage    = "old-image"   // the session image predates Gunter's launcher
	StateFailed      = "failed"      // could not start (Message says why)
)

// ErrDenied: Gunter is on for the project but not reachable. The MCP
// servers it guards are not offered, never connected directly instead.
var ErrDenied = errors.New("Gunter is on but not reachable")

// Settings are Brine's settings (store.Store).
type Settings interface {
	Setting(ctx context.Context, key string) (string, bool, error)
	SetSetting(ctx context.Context, key, value string) error
}

// Secrets are Brine's vault.
type Secrets interface {
	Get(ctx context.Context, name string) ([]byte, error)
	Put(ctx context.Context, name string, plaintext []byte) error
	Delete(ctx context.Context, name string) error
}

// Config wires the manager.
type Config struct {
	DataDir  string
	Instance string
	Image    string
	Limits   env.Limits
	Backend  env.Backend
	// Command dials into the container (env.OCI.ExecCommand).
	Command  Commander
	Settings Settings
	Secrets  Secrets
	// Projects lists Brine's projects.
	Projects func(ctx context.Context) ([]store.Project, error)
	Fetcher  *update.Fetcher
	// EnvBin is BRINE_GUNTER_BIN ("" for none).
	EnvBin string
	// Arch is the containers' CPU (default: this program's).
	Arch    string
	Publish func(typ string, data any)
	Log     *slog.Logger
	// HealthTimeout bounds the wait for a start to answer (default 60 s).
	HealthTimeout time.Duration
	// Dial replaces the dial into the container (tests).
	Dial func(ctx context.Context) (net.Conn, error)
}

// Manager installs and runs Gunter. Safe for concurrent use.
type Manager struct {
	cfg    Config
	client *Client
	// stream is the client for MCP traffic (no overall timeout).
	stream *http.Client

	mu      sync.Mutex
	state   string
	message string
	health  *Health
	okAt    time.Time // the last health check that passed
	job     *job

	startMu  sync.Mutex
	starting atomic.Bool

	fixMu sync.Mutex // fixes.go: one change of a job's state at a time
}

// New returns a manager. It removes what an interrupted install left.
func New(cfg Config) *Manager {
	if cfg.Arch == "" {
		cfg.Arch = runtime.GOARCH
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Limits == (env.Limits{}) {
		cfg.Limits = env.DefaultLimits
	}
	if cfg.HealthTimeout == 0 {
		cfg.HealthTimeout = 60 * time.Second
	}
	m := &Manager{cfg: cfg, state: StateOff}
	dial := cfg.Dial
	if dial == nil {
		dial = func(ctx context.Context) (net.Conn, error) {
			if cfg.Command == nil {
				return nil, ErrUnavailable
			}
			return dialExec(ctx, cfg.Command, m.Container())
		}
	}
	tr := transport(dial)
	m.stream = &http.Client{Transport: tr}
	m.client = &Client{Base: "http://" + Address, HTTP: m.stream}
	if leftovers, _ := filepath.Glob(filepath.Join(m.Dir(), ".install-*")); len(leftovers) > 0 {
		for _, p := range leftovers {
			_ = os.RemoveAll(p)
		}
	}
	if !m.Installed() {
		m.state = StateAbsent
	}
	return m
}

// Dir is <data>/apps/gunter.
func (m *Manager) Dir() string { return filepath.Join(m.cfg.DataDir, "apps", "gunter") }

// Home is Gunter's private home: $GUNTER_HOME is .gunter in it. Nothing but
// Gunter's container mounts it.
func (m *Manager) Home() string { return filepath.Join(m.Dir(), "home") }

// Bin is the binary Brine runs.
func (m *Manager) Bin() string {
	if m.cfg.EnvBin != "" {
		return m.cfg.EnvBin
	}
	return filepath.Join(m.Dir(), "gunter")
}

// Installed reports whether there is a binary to run.
func (m *Manager) Installed() bool {
	fi, err := os.Stat(m.Bin())
	return err == nil && fi.Mode().IsRegular()
}

// Version is the installed release ("" when unknown or external).
func (m *Manager) Version() string {
	if m.cfg.EnvBin != "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(m.Dir(), "VERSION"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ---------- settings

func (m *Manager) setting(ctx context.Context, key string) string {
	if m.cfg.Settings == nil {
		return ""
	}
	v, _, _ := m.cfg.Settings.Setting(ctx, key)
	return v
}

// Enabled reports whether Gunter is turned on (off by default).
func (m *Manager) Enabled(ctx context.Context) bool { return m.setting(ctx, SettingEnabled) == "true" }

// SetEnabled turns Gunter on or off. Off stops its container: the sessions
// started after that are as without Gunter.
func (m *Manager) SetEnabled(ctx context.Context, on bool) error {
	if on && !m.Installed() {
		return ErrNotPresent
	}
	v := "false"
	if on {
		v = "true"
	}
	if err := m.cfg.Settings.SetSetting(ctx, SettingEnabled, v); err != nil {
		return err
	}
	if on {
		m.Start()
	} else {
		m.stop(ctx)
	}
	m.publish()
	return nil
}

// ProjectMode is a project's mode: ModeOff, ModeFind or ModeFix.
func (m *Manager) ProjectMode(ctx context.Context, projectID string) string {
	switch v := m.setting(ctx, SettingProject+projectID); v {
	case ModeFind, ModeFix:
		return v
	}
	return ModeOff
}

// SetProjectMode turns Gunter on or off for a project. Gunter is made again
// with the project's folder (or without it); sessions started after this
// follow the new mode.
func (m *Manager) SetProjectMode(ctx context.Context, projectID, mode string) error {
	if mode != ModeOff && mode != ModeFind && mode != ModeFix {
		return fmt.Errorf("%w: mode must be off, find or fix", ErrBadRequest)
	}
	p, err := m.project(ctx, projectID)
	if err != nil {
		return err
	}
	if mode != ModeOff {
		if err := RootOK(p.HostPath); err != nil {
			return fmt.Errorf("%w: %v", ErrBadRequest, err)
		}
	}
	if err := m.cfg.Settings.SetSetting(ctx, SettingProject+p.ID, mode); err != nil {
		return err
	}
	m.publish()
	if !m.Enabled(ctx) || !m.Installed() {
		return nil
	}
	// The folder is mounted or unmounted: Gunter is made again; the mode is
	// set once it answers.
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := m.start(bg); err != nil {
			return
		}
		if mode != ModeOff {
			c, err := m.adminClient(bg)
			if err == nil {
				err = c.SetFixMode(bg, p.HostPath, mode)
			}
			if err != nil {
				m.cfg.Log.Warn("gunter: setting the project's mode", "project", p.Name, "err", err)
			}
		}
	}()
	return nil
}

// ErrBadRequest marks a refused request (the API maps it to 400).
var ErrBadRequest = errors.New("bad request")

func (m *Manager) project(ctx context.Context, idOrPath string) (store.Project, error) {
	if m.cfg.Projects == nil {
		return store.Project{}, store.ErrNotFound
	}
	ps, err := m.cfg.Projects(ctx)
	if err != nil {
		return store.Project{}, err
	}
	for _, p := range ps {
		if p.ID == idOrPath || (strings.HasPrefix(idOrPath, "/") && path.Clean(p.HostPath) == path.Clean(idOrPath)) {
			return p, nil
		}
	}
	return store.Project{}, fmt.Errorf("%w: unknown project %q", store.ErrNotFound, idOrPath)
}

// ProjectByPath is the Brine project at a path as Gunter names it (the
// same absolute path as on this computer).
func (m *Manager) ProjectByPath(ctx context.Context, p string) (store.Project, error) {
	if !strings.HasPrefix(p, "/") {
		return store.Project{}, fmt.Errorf("%w: not an absolute path", ErrBadRequest)
	}
	return m.project(ctx, p)
}

// PathOf is the path Gunter knows a project by, when Gunter is on for it.
func (m *Manager) PathOf(ctx context.Context, projectID string) (string, error) {
	p, err := m.project(ctx, projectID)
	if err != nil {
		return "", err
	}
	if m.ProjectMode(ctx, p.ID) == ModeOff {
		return "", fmt.Errorf("%w: Gunter is off for %s", ErrBadRequest, p.Name)
	}
	return p.HostPath, nil
}

// reserved are the folders a project root may not be, nor be inside of, nor
// hold: Gunter's container mounts each root at its own path. A root may be
// inside the container's home (a folder of the person's own home when they
// are "brine" too), but not be it or hold it.
var reserved = []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib64", "/opt", "/proc", "/run", "/sbin", "/sys", "/tmp", "/usr", "/var"}

// mustHold are folders a root may be inside of, but not be or hold.
var mustHold = []string{env.HomeDir}

// RootOK says whether a project's folder can be mounted in Gunter's
// container at its own path.
func RootOK(p string) error {
	c := path.Clean(p)
	if !strings.HasPrefix(c, "/") || c == "/" || strings.ContainsAny(c, ",\n\x00:") {
		return fmt.Errorf("the project's folder %q cannot be given to Gunter", p)
	}
	for _, r := range reserved {
		if c == r || strings.HasPrefix(c, r+"/") || strings.HasPrefix(r, c+"/") {
			return fmt.Errorf("the project's folder %q is a system folder, or inside one, for Gunter's container", p)
		}
	}
	for _, r := range mustHold {
		if c == r || strings.HasPrefix(r, c+"/") {
			return fmt.Errorf("the project's folder %q holds the home of Gunter's container", p)
		}
	}
	return nil
}

// roots are the folders of the projects Gunter is on for.
func (m *Manager) roots(ctx context.Context) []string {
	if m.cfg.Projects == nil {
		return nil
	}
	ps, err := m.cfg.Projects(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, p := range ps {
		if m.ProjectMode(ctx, p.ID) != ModeOff && RootOK(p.HostPath) == nil {
			out = append(out, path.Clean(p.HostPath))
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// FixCLI is the CLI fix sessions run (default claude).
func (m *Manager) FixCLI(ctx context.Context) string {
	switch v := m.setting(ctx, SettingFixCLI); v {
	case "claude", "codex", "gemini", "antigravity":
		return v
	}
	return "claude"
}

// SetFixCLI chooses the CLI of fix sessions.
func (m *Manager) SetFixCLI(ctx context.Context, cli string) error {
	switch cli {
	case "claude", "codex", "gemini", "antigravity":
	default:
		return fmt.Errorf("%w: unknown CLI %q", ErrBadRequest, cli)
	}
	err := m.cfg.Settings.SetSetting(ctx, SettingFixCLI, cli)
	m.publish()
	return err
}

// ---------- the guarded MCP servers

// Server is an MCP server the sessions reach only through Gunter: exactly
// one of Upstream (streamable HTTP) or Command (stdio, run in Gunter's
// container). Its bearer token, if any, is in Brine's vault.
type Server struct {
	Name     string   `json:"name"`
	Upstream string   `json:"upstream,omitempty"`
	Command  []string `json:"command,omitempty"`
	HasToken bool     `json:"has_token,omitempty"`
}

// serverNameRe is Gunter's rule without '.': Codex reads a server's name
// in a dotted key.
var serverNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// reservedNames are the sessions' own servers.
var reservedNames = map[string]bool{"brine": true, "browser": true}

// MaxServers bounds the list.
const MaxServers = 32

func (s Server) validate() error {
	if !serverNameRe.MatchString(s.Name) {
		return fmt.Errorf("%w: a server's name is letters, digits, '_' and '-' (at most 64)", ErrBadRequest)
	}
	if reservedNames[strings.ToLower(s.Name)] {
		return fmt.Errorf("%w: %q is the name of a server every session has", ErrBadRequest, s.Name)
	}
	if (s.Upstream == "") == (len(s.Command) == 0) {
		return fmt.Errorf("%w: give either an address or a command", ErrBadRequest)
	}
	if s.Upstream != "" {
		u, err := url.Parse(s.Upstream)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" {
			return fmt.Errorf("%w: the address must be an http(s) URL without credentials", ErrBadRequest)
		}
	}
	if len(s.Command) > 32 {
		return fmt.Errorf("%w: the command has too many arguments", ErrBadRequest)
	}
	for _, a := range s.Command {
		if a == "" && len(s.Command) == 1 || strings.ContainsAny(a, "\x00\n") || len(a) > 1024 {
			return fmt.Errorf("%w: the command has an empty or invalid argument", ErrBadRequest)
		}
	}
	return nil
}

// upstreamEnv is the variable that carries a server's token into Gunter.
func upstreamEnv(name string) string {
	var b strings.Builder
	b.WriteString("GUNTER_UP_")
	for _, r := range strings.ToUpper(name) {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// Servers lists the guarded servers.
func (m *Manager) Servers(ctx context.Context) []Server {
	var out []Server
	if v := m.setting(ctx, SettingServers); v != "" {
		_ = json.Unmarshal([]byte(v), &out)
	}
	for i := range out {
		out[i].HasToken = false
		if m.cfg.Secrets != nil {
			if b, err := m.cfg.Secrets.Get(ctx, secretUpstream+out[i].Name); err == nil && len(b) > 0 {
				out[i].HasToken = true
			}
		}
	}
	return out
}

// PutServer adds or changes a guarded server. token "" keeps the one it has
// (clearToken drops it). Gunter is made again with the new list.
func (m *Manager) PutServer(ctx context.Context, s Server, token string, clearToken bool) error {
	s.HasToken = false
	if err := s.validate(); err != nil {
		return err
	}
	if strings.ContainsAny(token, "\n\r\x00") || len(token) > 8192 {
		return fmt.Errorf("%w: invalid token", ErrBadRequest)
	}
	list := m.Servers(ctx)
	found := false
	for i, o := range list {
		if o.Name == s.Name {
			list[i], found = s, true
		} else if upstreamEnv(o.Name) == upstreamEnv(s.Name) {
			return fmt.Errorf("%w: %q is too close to the name of %q", ErrBadRequest, s.Name, o.Name)
		}
	}
	if !found {
		if len(list) >= MaxServers {
			return fmt.Errorf("%w: at most %d servers", ErrBadRequest, MaxServers)
		}
		list = append(list, s)
	}
	if token != "" && s.Upstream == "" {
		return fmt.Errorf("%w: a token is for a server reached by its address", ErrBadRequest)
	}
	if err := m.saveServers(ctx, list); err != nil {
		return err
	}
	switch {
	case token != "":
		if err := m.cfg.Secrets.Put(ctx, secretUpstream+s.Name, []byte(token)); err != nil {
			return err
		}
	case clearToken || s.Upstream == "":
		_ = m.cfg.Secrets.Delete(ctx, secretUpstream+s.Name)
	}
	m.changed()
	return nil
}

// DeleteServer removes a guarded server and its token.
func (m *Manager) DeleteServer(ctx context.Context, name string) error {
	list := m.Servers(ctx)
	out := list[:0]
	for _, s := range list {
		if s.Name != name {
			out = append(out, s)
		}
	}
	if len(out) == len(list) {
		return fmt.Errorf("%w: no server named %q", store.ErrNotFound, name)
	}
	if err := m.saveServers(ctx, out); err != nil {
		return err
	}
	if m.cfg.Secrets != nil {
		_ = m.cfg.Secrets.Delete(ctx, secretUpstream+name)
	}
	m.changed()
	return nil
}

func (m *Manager) saveServers(ctx context.Context, list []Server) error {
	for i := range list {
		list[i].HasToken = false
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return m.cfg.Settings.SetSetting(ctx, SettingServers, string(b))
}

// changed makes Gunter again with the new configuration, when it runs.
func (m *Manager) changed() {
	m.publish()
	if m.Enabled(context.Background()) && m.Installed() {
		m.Start()
	}
}

// ---------- tokens

func (m *Manager) token(ctx context.Context, name string) (string, error) {
	if m.cfg.Secrets == nil {
		return "", errors.New("no vault")
	}
	if b, err := m.cfg.Secrets.Get(ctx, name); err == nil && len(b) >= 32 {
		return string(b), nil
	}
	t := randomToken()
	if err := m.cfg.Secrets.Put(ctx, name, []byte(t)); err != nil {
		return "", err
	}
	return t, nil
}

func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// adminClient is the client with the admin token.
func (m *Manager) adminClient(ctx context.Context) (*Client, error) {
	tok, err := m.token(ctx, secretAdmin)
	if err != nil {
		return nil, err
	}
	c := *m.client
	c.Token = tok
	return &c, nil
}

// HTTPToken is the token for Gunter's /mcp/ half. It stays in Brine: the
// sessions reach Gunter through Brine's endpoint with tokens of their own.
func (m *Manager) HTTPToken(ctx context.Context) (string, error) { return m.token(ctx, secretHTTP) }

// ---------- bridge.json

// bridgeConfig is $GUNTER_HOME/bridge.json (contract v1, section 1).
type bridgeConfig struct {
	Listen       string                  `json:"listen"`
	Servers      map[string]bridgeServer `json:"servers"`
	ProjectRoots []string                `json:"project_roots"`
}

type bridgeServer struct {
	Upstream          string   `json:"upstream,omitempty"`
	UpstreamBearerEnv string   `json:"upstream_bearer_env,omitempty"`
	Command           []string `json:"command,omitempty"`
}

// BridgeJSON is the configuration Brine writes for Gunter: it listens on its
// container's loopback only (Brine dials in), guards the servers of the
// list, and sees the folders of the projects it is on for.
func (m *Manager) BridgeJSON(ctx context.Context) ([]byte, error) {
	cfg := bridgeConfig{Listen: Address, Servers: map[string]bridgeServer{}, ProjectRoots: m.roots(ctx)}
	if cfg.ProjectRoots == nil {
		cfg.ProjectRoots = []string{}
	}
	for _, s := range m.Servers(ctx) {
		bs := bridgeServer{Upstream: s.Upstream, Command: s.Command}
		if s.HasToken {
			bs.UpstreamBearerEnv = upstreamEnv(s.Name)
		}
		cfg.Servers[s.Name] = bs
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// secrets are what Gunter gets on the launcher's stdin: both tokens and the
// upstream servers' tokens.
func (m *Manager) secrets(ctx context.Context) (map[string]string, error) {
	admin, err := m.token(ctx, secretAdmin)
	if err != nil {
		return nil, err
	}
	httpTok, err := m.token(ctx, secretHTTP)
	if err != nil {
		return nil, err
	}
	out := map[string]string{"GUNTER_ADMIN_TOKEN": admin, "GUNTER_HTTP_TOKEN": httpTok}
	for _, s := range m.Servers(ctx) {
		if !s.HasToken {
			continue
		}
		b, err := m.cfg.Secrets.Get(ctx, secretUpstream+s.Name)
		if err == nil && len(b) > 0 {
			out[upstreamEnv(s.Name)] = string(b)
		}
	}
	return out, nil
}

// ---------- status

// ProjectView is a project as the Gunter tab shows it.
type ProjectView struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Path    string `json:"path"`
	Mode    string `json:"mode"`
	Problem string `json:"problem,omitempty"`
}

// Status is what the Gunter tab shows.
type Status struct {
	State     string        `json:"state"`
	Message   string        `json:"message,omitempty"`
	Enabled   bool          `json:"enabled"`
	Installed bool          `json:"installed"`
	External  bool          `json:"external,omitempty"`
	Version   string        `json:"version,omitempty"`
	Pinned    string        `json:"pinned,omitempty"`
	Update    bool          `json:"update,omitempty"`
	Install   *Progress     `json:"install,omitempty"`
	Health    *Health       `json:"health,omitempty"`
	Projects  []ProjectView `json:"projects"`
	Servers   []Server      `json:"servers"`
	FixCLI    string        `json:"fix_cli"`
}

// Status says where Gunter is.
func (m *Manager) Status(ctx context.Context) Status {
	m.mu.Lock()
	st := Status{State: m.state, Message: m.message, Health: m.health}
	if m.job != nil {
		in := m.job.progress
		st.Install = &in
		if in.Phase != "done" && in.Phase != "failed" {
			st.State = StateInstalling
		}
	}
	m.mu.Unlock()
	st.Installed = m.Installed()
	st.External = m.cfg.EnvBin != ""
	st.Version = m.Version()
	st.Pinned, _ = m.pinned()
	st.Enabled = m.Enabled(ctx)
	if !st.Installed && st.State != StateInstalling {
		st.State = StateAbsent
	} else if st.Installed && !st.Enabled && st.State != StateInstalling {
		st.State = StateOff
	}
	st.Update = st.Installed && !st.External && st.Pinned != "" && newer(st.Pinned, st.Version)
	st.Projects = []ProjectView{}
	if m.cfg.Projects != nil {
		if ps, err := m.cfg.Projects(ctx); err == nil {
			for _, p := range ps {
				v := ProjectView{ID: p.ID, Name: p.Name, Path: p.HostPath, Mode: m.ProjectMode(ctx, p.ID)}
				if err := RootOK(p.HostPath); err != nil {
					v.Problem = err.Error()
				}
				st.Projects = append(st.Projects, v)
			}
		}
	}
	st.Servers = m.Servers(ctx)
	if st.Servers == nil {
		st.Servers = []Server{}
	}
	st.FixCLI = m.FixCLI(ctx)
	return st
}

func (m *Manager) setState(state, message string) {
	m.mu.Lock()
	changed := m.state != state || m.message != message
	m.state, m.message = state, message
	if state != StateReady {
		m.okAt = time.Time{}
	}
	m.mu.Unlock()
	if changed {
		m.publish()
	}
}

func (m *Manager) getState() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *Manager) publish() {
	if m.cfg.Publish != nil {
		m.cfg.Publish(EventStatus, m.Status(context.Background()))
	}
}

// ---------- the on/off rule

// Route is the rule of the contract (section 4) for a session of a project:
// off (Gunter off, or off for the project) gives no servers and no error:
// the session is as without Gunter. On and healthy gives the names of the
// guarded servers, reached only through Gunter. On and not reachable gives
// ErrDenied: the servers are not offered, never connected directly.
func (m *Manager) Route(ctx context.Context, projectID string) ([]string, error) {
	if !m.Enabled(ctx) || m.ProjectMode(ctx, projectID) == ModeOff {
		return nil, nil
	}
	servers := m.Servers(ctx)
	if len(servers) == 0 {
		return nil, nil
	}
	if !m.Healthy(ctx) {
		return nil, ErrDenied
	}
	names := make([]string, 0, len(servers))
	for _, s := range servers {
		names = append(names, s.Name)
	}
	return names, nil
}

// healthFresh is how long a passed health check stands for the MCP proxy.
const healthFresh = 2 * time.Second

// Healthy checks Gunter's health now: it answers and says ok. A check that
// passed less than healthFresh ago stands; a failed one never does.
func (m *Manager) Healthy(ctx context.Context) bool {
	if !m.Enabled(ctx) || !m.Installed() {
		return false
	}
	m.mu.Lock()
	fresh := m.state == StateReady && time.Since(m.okAt) < healthFresh
	m.mu.Unlock()
	if fresh {
		return true
	}
	return m.checkHealth(ctx)
}

func (m *Manager) checkHealth(ctx context.Context) bool {
	c, err := m.adminClient(ctx)
	if err != nil {
		return false
	}
	hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	h, err := c.Health(hctx)
	if err != nil || !h.OK {
		m.mu.Lock()
		if err == nil {
			m.health = &h
		}
		m.mu.Unlock()
		if st := m.getState(); st == StateReady {
			msg := ""
			if err == nil && h.PolicyError != "" {
				msg = h.PolicyError
			}
			m.setState(StateUnreachable, msg)
		}
		return false
	}
	m.mu.Lock()
	m.health, m.okAt = &h, time.Now()
	m.mu.Unlock()
	if st := m.getState(); st == StateUnreachable || st == StateStarting {
		m.setState(StateReady, "")
	}
	return true
}

// Admin is the admin client while Gunter answers, for the tab.
func (m *Manager) Admin(ctx context.Context) (*Client, error) {
	if !m.Enabled(ctx) || !m.Installed() {
		return nil, ErrUnavailable
	}
	return m.adminClient(ctx)
}
