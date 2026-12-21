// Package vicent runs Vicent, Saltbe's creative copilot, for the Vicent tab
// of Brine's UI (docs/vicent-tab.md).
//
// Brine installs Vicent only when the person asks (install.go): its Linux
// binary from the repository's GitHub releases, checked against SHA256SUMS,
// into <data>/apps/vicent. BRINE_VICENT_BIN points at a binary of one's own
// instead. Nothing is downloaded, created or started before that.
//
// Vicent runs in one container per Brine (container.go), made the first time
// the tab opens, with the hardening and limits of a session, the Claude
// account connected in Brine and a persistent home (<data>/apps/vicent/home).
// It is no session: it is not listed, and does not count towards the active
// sessions. It pauses when idle (never while it works) and comes back when
// the tab opens; it outlives restarts of Brine and `brine update`.
//
// The browser reaches it through Brine's preview proxy, on two ports of its
// own (internal/preview, app.go).
package vicent

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/update"
)

// Repo is where Vicent's releases come from. Only this repository, only
// over HTTPS.
const Repo = "saltbe-dev/vicent"

// Where Vicent listens in its container (the launcher fixes the same).
const (
	UIPort     = 7633
	FramesPort = 7634
)

// AppID names Vicent to the preview proxy.
const AppID = "a-vicent"

// EventStatus carries Status whenever it changes.
const EventStatus = "vicent.status"

// SettingHidden hides the menu item.
const SettingHidden = "vicent.hidden"

// The states of Status.
const (
	StateAbsent       = "absent"       // not installed
	StateInstalling   = "installing"   // downloading or installing
	StateOff          = "off"          // installed, not running
	StatePreparing    = "preparing"    // first start: its container is being made
	StateResuming     = "resuming"     // coming back after a pause or a stop
	StateReady        = "ready"        // answers
	StatePaused       = "paused"       // idle; comes back when opened
	StateNoAccount    = "no-account"   // no Claude account in Brine
	StateNoMemory     = "no-memory"    // not enough free memory to start
	StateUnresponsive = "unresponsive" // started, but does not answer
	StateOldImage     = "old-image"    // the session image predates the app launcher
	StateFailed       = "failed"       // could not start (Message says why)
)

// Status is what the tab and Settings → Storage show.
type Status struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	// Installed: a Vicent binary is there. External: it is the person's own
	// (BRINE_VICENT_BIN), which Brine neither updates nor removes.
	Installed bool   `json:"installed"`
	External  bool   `json:"external,omitempty"`
	Version   string `json:"version,omitempty"`
	// Release is the latest release this Brine can install: "checking",
	// "available", "none" (none published, or none it may read).
	Release        string `json:"release"`
	ReleaseVersion string `json:"release_version,omitempty"`
	ReleaseSize    int64  `json:"release_size,omitempty"`
	// Update: a release newer than the installed one.
	Update  bool     `json:"update,omitempty"`
	Install *Install `json:"install,omitempty"`
	Hidden  bool     `json:"hidden"`
	// DataBytes is what its home (projects included) takes; AppBytes its files.
	DataBytes int64 `json:"data_bytes"`
	AppBytes  int64 `json:"app_bytes"`
}

// Install is the progress of an install or update.
type Install struct {
	Phase string `json:"phase"` // download, install, done, failed
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
	Error string `json:"error,omitempty"`
}

// Credentials are the CLIs' accounts (internal/accounts).
type Credentials interface {
	Connected(ctx context.Context, cli string) bool
	Launch(ctx context.Context, cli string) (env.Launch, error)
	Mounts(cli string) []env.Mount
}

type cliEnver interface {
	CLIEnv(ctx context.Context, cli string) map[string]string
}

// Settings stores the menu switch.
type Settings interface {
	Setting(ctx context.Context, key string) (string, bool, error)
	SetSetting(ctx context.Context, key, value string) error
}

// Config wires the manager.
type Config struct {
	DataDir  string
	Instance string
	Image    string
	Limits   env.Limits
	Backend  env.Backend
	Creds    Credentials
	Settings Settings
	// Fetcher reads Vicent's releases (Repo).
	Fetcher *update.Fetcher
	// EnvBin is BRINE_VICENT_BIN ("" for none).
	EnvBin string
	// Arch is the containers' CPU (default: this program's).
	Arch string
	// FreeMemory is the memory available on this computer (ok false: unknown).
	FreeMemory func(ctx context.Context) (uint64, bool)
	Publish    func(typ string, data any)
	// ChatLimits are the CLIs at their usage limit, and when it ends (unix
	// ms, 0 unknown), as Brine's chat knows them (store.ChatLimits).
	ChatLimits func(ctx context.Context) (map[string]int64, error)
	Log        *slog.Logger
	// IdleAfter: paused after this long without use (default 15 minutes).
	IdleAfter time.Duration
	// HealthTimeout bounds the wait for a new start to answer (default 90 s).
	HealthTimeout time.Duration
	// WatchEvery: how often a Vicent in use is checked to still answer, so
	// an open tab learns within seconds that it fell (default 3 s).
	WatchEvery time.Duration
}

// MinFreeMemory is what a start needs free on this computer.
const MinFreeMemory = 1 << 30

// Manager installs and runs Vicent. Safe for concurrent use.
type Manager struct {
	cfg Config

	mu      sync.Mutex
	state   string
	message string
	secret  string
	job     *job
	rel     releaseCache
	open    int
	last    time.Time
	misses  int // health checks failed in a row while in use

	startMu  sync.Mutex  // one start at a time
	starting atomic.Bool // a Start is running in the background
	sizes    sizeCache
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
	if cfg.IdleAfter == 0 {
		cfg.IdleAfter = 15 * time.Minute
	}
	if cfg.HealthTimeout == 0 {
		cfg.HealthTimeout = 90 * time.Second
	}
	if cfg.WatchEvery == 0 {
		cfg.WatchEvery = 3 * time.Second
	}
	m := &Manager{cfg: cfg, state: StateOff, last: time.Now()}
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

// Dir is <data>/apps/vicent.
func (m *Manager) Dir() string { return filepath.Join(m.cfg.DataDir, "apps", "vicent") }

// Home is Vicent's persistent home: its data and projects.
func (m *Manager) Home() string { return filepath.Join(m.Dir(), "home") }

// Bin is the Vicent binary Brine runs.
func (m *Manager) Bin() string {
	if m.cfg.EnvBin != "" {
		return m.cfg.EnvBin
	}
	return filepath.Join(m.Dir(), "vicent")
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
	return string(trimSpace(b))
}

func trimSpace(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == ' ' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}

// Hidden reports whether the menu item is hidden.
func (m *Manager) Hidden(ctx context.Context) bool {
	if m.cfg.Settings == nil {
		return false
	}
	v, _, _ := m.cfg.Settings.Setting(ctx, SettingHidden)
	return v == "true"
}

// SetHidden shows or hides the menu item.
func (m *Manager) SetHidden(ctx context.Context, hidden bool) error {
	if m.cfg.Settings == nil {
		return errors.New("no settings")
	}
	v := "false"
	if hidden {
		v = "true"
	}
	if err := m.cfg.Settings.SetSetting(ctx, SettingHidden, v); err != nil {
		return err
	}
	m.publish()
	return nil
}

// Status says where Vicent is.
func (m *Manager) Status(ctx context.Context) Status {
	m.mu.Lock()
	st := Status{State: m.state, Message: m.message}
	if m.job != nil {
		in := m.job.progress
		st.Install = &in
		if in.Phase != "done" && in.Phase != "failed" {
			st.State = StateInstalling
		}
	}
	rel := m.rel
	m.mu.Unlock()
	st.Installed = m.Installed()
	st.External = m.cfg.EnvBin != ""
	st.Version = m.Version()
	if !st.Installed && st.State != StateInstalling {
		st.State = StateAbsent
	}
	st.Release, st.ReleaseVersion, _ = rel.status()
	st.ReleaseSize = m.releaseSize()
	if st.Installed && !st.External && st.Release == "available" && newer(st.ReleaseVersion, st.Version) {
		st.Update = true
	}
	st.Hidden = m.Hidden(ctx)
	st.AppBytes, st.DataBytes = m.sizes.get(m)
	return st
}

func (m *Manager) setState(state, message string) {
	m.mu.Lock()
	changed := m.state != state || m.message != message
	m.state, m.message = state, message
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

// sizeCache keeps the folder sizes for a minute: walking a large home is slow.
type sizeCache struct {
	mu        sync.Mutex
	at        time.Time
	app, data int64
}

func (c *sizeCache) get(m *Manager) (int64, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.at) < time.Minute {
		return c.app, c.data
	}
	c.app, c.data = 0, dirSize(m.Home())
	for _, f := range []string{"vicent", "ffmpeg", "ffprobe"} {
		if m.cfg.EnvBin != "" && f == "vicent" {
			continue
		}
		if fi, err := os.Stat(filepath.Join(m.Dir(), f)); err == nil {
			c.app += fi.Size()
		}
	}
	c.at = time.Now()
	return c.app, c.data
}

func (c *sizeCache) reset() {
	c.mu.Lock()
	c.at = time.Time{}
	c.mu.Unlock()
}

func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}
