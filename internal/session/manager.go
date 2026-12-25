// Package session ties a project clone, a container and the CLI launcher into
// one Brine session, and keeps the store in step with the runtime.
package session

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/events"
	"github.com/LucasUltremare/brine/internal/gitx"
	"github.com/LucasUltremare/brine/internal/paths"
	"github.com/LucasUltremare/brine/internal/store"
)

// CLIs are the programs a session can run. "shell" is a plain login shell,
// useful for tests and for sessions without an AI CLI. "local" is Claude
// Code with a local model (local AI, beta; see local.go).
var CLIs = map[string]bool{"claude": true, "codex": true, "gemini": true, "antigravity": true, "shell": true, CLILocal: true}

// Errors surfaced to API clients.
var (
	ErrLimit      = errors.New("session limit reached")
	ErrBadRequest = errors.New("bad request")
	ErrConflict   = errors.New("conflict")
)

// Config tunes the manager.
type Config struct {
	DataDir   string
	Image     string
	Limits    env.Limits
	MaxActive int
	// Spares is how many ready clones to keep per project (0 disables).
	Spares int
	// HostHome is the user's home folder on the host, where "Bring my CLI
	// setup into sessions" finds their instructions ("" = the current user's).
	HostHome string
}

// Manager is safe for concurrent use.
type Manager struct {
	st       *store.Store
	be       env.Backend
	git      gitx.Git
	cfg      Config
	instance string
	mu       sync.Mutex // serializes name allocation and the active-session cap

	events events.Publisher

	spareMu  sync.Mutex
	spares   map[string][]string // project id -> ready clone dirs
	refiling map[string]bool
	spareWG  sync.WaitGroup

	usage usageCache

	creds Credentials

	attn    attention
	changes changesCache

	// machineOK is the Brine machine container already checked against the
	// current agent settings (see BrineMachine).
	machineOK sync.Map
	// machineMu: one caller at a time creates or starts it.
	machineMu sync.Mutex

	takeMu sync.Mutex
	taken  map[string]bool

	agent  AgentConfig
	local  LocalConfig
	memory MemoryConfig
	gunter GunterConfig
	// briefed: sessions whose CLI got the brief as it started (memory.go).
	briefed sync.Map

	remote remotes

	projectEnv ProjectEnv
}

// Credentials supplies account sign-ins to sessions (internal/accounts).
type Credentials interface {
	// Launch returns the secrets for a CLI's start, decrypted on demand.
	Launch(ctx context.Context, cli string) (env.Launch, error)
	// Mounts returns sign-in folders a session running cli always gets.
	Mounts(cli string) []env.Mount
}

// cliEnver is implemented by Credentials that also give a CLI plain
// settings through the container's environment (the model).
type cliEnver interface {
	CLIEnv(ctx context.Context, cli string) map[string]string
}

// SetCredentials connects the accounts (nil: sessions start signed out).
func (m *Manager) SetCredentials(c Credentials) { m.creds = c }

// InstanceID derives a stable id for a data dir.
func InstanceID(dataDir string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(dataDir)))
	return "i-" + hex.EncodeToString(sum[:6])
}

// New returns a manager.
func New(st *store.Store, be env.Backend, git gitx.Git, cfg Config) *Manager {
	if cfg.Limits == (env.Limits{}) {
		cfg.Limits = env.DefaultLimits
	}
	if cfg.MaxActive <= 0 {
		cfg.MaxActive = 8
	}
	return &Manager{st: st, be: be, git: git, cfg: cfg, instance: InstanceID(cfg.DataDir),
		spares: map[string][]string{}, refiling: map[string]bool{}}
}

// SetEvents makes the manager publish every session change.
func (m *Manager) SetEvents(p events.Publisher) { m.events = p }

// Event types.
const (
	EventSessionUpdated = "session.updated"
	EventSessionDeleted = "session.deleted"
	EventProjectAdded   = "project.added"
)

// emit publishes a session's current state (with its project name).
func (m *Manager) emit(ctx context.Context, x store.Session) {
	if m.events == nil {
		return
	}
	v := View{Session: x, ContainerState: ""}
	v.setAttention(m)
	if p, err := m.st.Project(ctx, x.ProjectID); err == nil {
		v.Project = p.Name
	}
	m.events.Publish(EventSessionUpdated, v)
}

func (m *Manager) setStatus(ctx context.Context, x *store.Session, status, errText string) error {
	if err := m.st.SetStatus(ctx, x.ID, status, errText); err != nil {
		return err
	}
	x.Status, x.Error, x.UpdatedAt = status, errText, time.Now()
	m.emit(ctx, *x)
	return nil
}

// Store exposes the state database (settings).
func (m *Manager) Store() *store.Store { return m.st }

// MaxActive is the cap on running and paused sessions.
func (m *Manager) MaxActive() int { return m.cfg.MaxActive }

// Backend exposes the runtime (for status output).
func (m *Manager) Backend() env.Backend { return m.be }

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

func newID(prefix string) string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(b)
}

func slug(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	for strings.Contains(out, "--") {
		out = strings.ReplaceAll(out, "--", "-")
	}
	if len(out) > 30 {
		out = strings.TrimRight(out[:30], "-")
	}
	if out == "" {
		out = "project"
	}
	return out
}

// AddProject registers a git repository.
func (m *Manager) AddProject(ctx context.Context, path, name string) (store.Project, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return store.Project{}, err
	}
	top, err := m.git.TopLevel(ctx, abs)
	if err != nil {
		return store.Project{}, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	if name == "" {
		name = slug(filepath.Base(top))
	}
	if !nameRe.MatchString(name) {
		return store.Project{}, fmt.Errorf("%w: project name must match %s", ErrBadRequest, nameRe)
	}
	p := store.Project{ID: newID("p-"), Name: name, HostPath: top, CreatedAt: time.Now()}
	if err := m.st.AddProject(ctx, p); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return p, fmt.Errorf("%w: a project with that name or path already exists", ErrConflict)
		}
		return p, err
	}
	m.refill(p)
	if m.events != nil {
		m.events.Publish(EventProjectAdded, p)
	}
	return p, nil
}

// Projects lists projects.
func (m *Manager) Projects(ctx context.Context) ([]store.Project, error) { return m.st.Projects(ctx) }

// CreateRequest asks for a new session.
type CreateRequest struct {
	Project string `json:"project"`
	CLI     string `json:"cli"`
	// Model is the installed local model a "local" session runs.
	Model     string `json:"model,omitempty"`
	Name      string `json:"name,omitempty"`
	Ref       string `json:"ref,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
	// WaitReady blocks until the CLI has drawn its first screen.
	WaitReady bool `json:"wait_ready,omitempty"`
	// Guard, when set, runs under the create lock just before the session
	// row is inserted, with the project's sessions; an error refuses the
	// create. The orchestrator uses it to hold per-project limits.
	Guard func(ctx context.Context, p store.Project, sessions []store.Session) error `json:"-"`
}

// Timings break a creation down, in milliseconds.
type Timings struct {
	// RemoteMs is the look at the project's remote before the clone.
	RemoteMs    int64 `json:"remote_ms,omitempty"`
	CloneMs     int64 `json:"clone_ms"`
	ContainerMs int64 `json:"container_ms"`
	LaunchMs    int64 `json:"launch_ms"`
	ReadyMs     int64 `json:"ready_ms,omitempty"`
	TotalMs     int64 `json:"total_ms"`
	FromSpare   bool  `json:"from_spare"`
}

func since(t time.Time) int64 { return time.Since(t).Milliseconds() }

// reserve validates the request, picks a name and inserts the session row as
// "creating" under the lock, so concurrent creates respect the cap.
func (m *Manager) reserve(ctx context.Context, req CreateRequest) (store.Session, store.Project, error) {
	var x store.Session
	if !CLIs[req.CLI] {
		return x, store.Project{}, fmt.Errorf("%w: unknown cli %q", ErrBadRequest, req.CLI)
	}
	p, err := m.st.Project(ctx, req.Project)
	if errors.Is(err, store.ErrNotFound) {
		return x, p, fmt.Errorf("%w: unknown project %q", ErrBadRequest, req.Project)
	} else if err != nil {
		return x, p, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.st.CountActive(ctx, AgentProject)
	if err != nil {
		return x, p, err
	}
	if n >= m.cfg.MaxActive {
		return x, p, fmt.Errorf("%w: %d active sessions (max %d)", ErrLimit, n, m.cfg.MaxActive)
	}
	if req.Guard != nil {
		all, err := m.st.Sessions(ctx, false)
		if err != nil {
			return x, p, err
		}
		mine := all[:0]
		for _, s := range all {
			if s.ProjectID == p.ID {
				mine = append(mine, s)
			}
		}
		if err := req.Guard(ctx, p, mine); err != nil {
			return x, p, err
		}
	}
	name := req.Name
	if name == "" {
		all, err := m.st.Sessions(ctx, false)
		if err != nil {
			return x, p, err
		}
		taken := map[string]bool{}
		for _, s := range all {
			taken[s.Name] = true
		}
		for i := 1; ; i++ {
			name = p.Name + "-" + strconv.Itoa(i)
			if !taken[name] {
				break
			}
		}
	}
	if !nameRe.MatchString(name) {
		return x, p, fmt.Errorf("%w: session name must match %s", ErrBadRequest, nameRe)
	}
	id := newID("s-")
	now := time.Now()
	createdBy := req.CreatedBy
	if createdBy != "orchestrator" && createdBy != CreatedByTask && createdBy != CreatedByGunter {
		createdBy = "user"
	}
	x = store.Session{
		ID: id, ProjectID: p.ID, Name: name, CLI: req.CLI, Model: req.Model, AuthMode: "none", Status: store.StatusCreating,
		ContainerName: env.ContainerName(id),
		ClonePath:     filepath.Join(paths.SessionDir(m.cfg.DataDir, id), "workspace"),
		Branch:        "brine/" + name, CreatedBy: createdBy, CreatedAt: now, UpdatedAt: now,
	}
	if err := m.st.AddSession(ctx, x); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return x, p, fmt.Errorf("%w: a session named %q already exists", ErrConflict, name)
		}
		return x, p, err
	}
	return x, p, nil
}

// Create makes a new isolated session and starts its CLI.
func (m *Manager) Create(ctx context.Context, req CreateRequest) (store.Session, Timings, error) {
	var tm Timings
	start := time.Now()
	// Outside the create lock: it asks the model server.
	if err := m.prepareLocal(ctx, &req); err != nil {
		return store.Session{}, tm, err
	}
	x, p, err := m.reserve(ctx, req)
	if err != nil {
		return x, tm, err
	}
	m.emit(ctx, x) // the card appears right away, as "creating"
	fail := func(stage string, err error) (store.Session, Timings, error) {
		// Best effort cleanup: nothing user-made exists yet.
		cctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = m.be.Remove(cctx, x.ContainerName)
		_ = m.removeSessionDir(x.ID)
		msg := stage + ": " + err.Error()
		_ = m.setStatus(cctx, &x, store.StatusError, msg)
		return x, tm, errors.New(msg)
	}

	dir := paths.SessionDir(m.cfg.DataDir, x.ID)
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fail("prepare", err)
	}
	if err := seedHome(home, x.CLI); err != nil {
		return fail("prepare", err)
	}

	t := time.Now()
	begin := gitx.Start{Commit: req.Ref}
	if req.Ref == "" {
		begin = m.startOf(ctx, p)
		tm.RemoteMs = since(t)
		t = time.Now()
	}
	if req.Ref == "" && m.takeSpare(ctx, p, begin, x.ClonePath) {
		if err := m.git.AdoptSpare(ctx, x.ClonePath, x.Branch); err != nil {
			return fail("clone", err)
		}
		tm.FromSpare = true
	} else if err := m.git.Clone(ctx, gitx.CloneOpts{Source: p.HostPath, Dest: x.ClonePath, Branch: x.Branch, Ref: begin.Commit, Fetch: begin.Fetch}); err != nil {
		return fail("clone", err)
	}
	tm.CloneMs = since(t)
	m.refill(p)

	t = time.Now()
	if err := m.createContainer(ctx, x); err != nil {
		return fail("container", err)
	}
	tm.ContainerMs = since(t)
	m.newSessionEnv(ctx, x)

	t = time.Now()
	if err := m.launch(ctx, x); err != nil {
		return fail("launch", err)
	}
	tm.LaunchMs = since(t)

	if req.WaitReady {
		t = time.Now()
		if err := m.waitReady(ctx, x, 30*time.Second); err != nil {
			return fail("ready", err)
		}
		tm.ReadyMs = since(t)
	}

	if err := m.setStatus(ctx, &x, store.StatusRunning, ""); err != nil {
		return fail("store", err)
	}
	tm.TotalMs = since(start)
	return x, tm, nil
}

// spec describes a session's container. Only the session's clone and home
// are mounted, plus account sign-in folders and, when the user opted in,
// their CLI setup read-only (hostsetup.go, which also makes its mount points).
func (m *Manager) spec(x store.Session) env.Spec {
	mounts := []env.Mount{
		{Source: x.ClonePath, Target: env.Workdir},
		{Source: filepath.Join(paths.SessionDir(m.cfg.DataDir, x.ID), "home"), Target: env.HomeDir},
	}
	if m.creds != nil {
		clis := []string{x.CLI}
		if x.CLI == "shell" && m.IsAgent(context.Background(), x) {
			clis = chatCLIs // Brine's machine runs every CLI for the chat
		}
		for _, c := range clis {
			mounts = append(mounts, m.creds.Mounts(c)...)
		}
	}
	cliEnv := map[string]string{}
	if ce, ok := m.creds.(cliEnver); ok {
		clis := []string{x.CLI}
		if x.CLI == "shell" && m.IsAgent(context.Background(), x) {
			clis = chatCLIs
		}
		for _, c := range clis {
			maps.Copy(cliEnv, ce.CLIEnv(context.Background(), c))
		}
	}
	mounts = append(mounts, m.setupMounts(context.Background(), x, mounts)...)
	sp := env.Spec{
		Name:     x.ContainerName,
		Image:    m.cfg.Image,
		Hostname: x.Name,
		Labels:   map[string]string{env.LabelSession: x.ID, env.LabelProject: x.ProjectID, env.LabelInstance: m.instance},
		Mounts:   mounts,
		Env:      map[string]string{"BRINE_SESSION": x.Name, "TERM": "xterm-256color"},
		Limits:   m.cfg.Limits,
		Cmd:      []string{"brine-launch", "init"},
	}
	for k, v := range cliEnv {
		sp.Env[k] = v
	}
	if m.AgentEnabled() && m.IsAgent(context.Background(), x) {
		sp.HostGateway = m.agent.HostSocket == ""
		sp.HostLoopback = m.agent.HostLoopback
		sp.HostSocket = m.agent.HostSocket
		sp.Env["BRINE_MCP_URL"] = m.agent.MCPURL
	}
	if m.memoryReach(context.Background(), x) {
		// Only to reach Brine's MCP endpoint, for the memory tools; the
		// token comes on stdin. Never HostLoopback (memoryReach).
		sp.HostGateway = m.agent.HostSocket == ""
		sp.HostSocket = m.agent.HostSocket
		sp.Env["BRINE_MCP_URL"] = m.agent.MCPURL
	}
	if x.CLI == CLILocal && m.LocalEnabled() {
		// Only to reach Brine's /llm/ proxy; the token comes on stdin. Never
		// HostLoopback: LocalReady refuses local sessions that need it.
		sp.HostGateway = m.local.HostSocket == ""
		sp.HostSocket = m.local.HostSocket
		sp.Env["BRINE_LLM_URL"] = m.local.URL
		sp.Env["BRINE_LLM_MODEL"] = x.Model
	}
	return sp
}

// launch starts the CLI inside the container's tmux. The account's secrets
// are decrypted here and written only to brine-launch's stdin.
func (m *Manager) launch(ctx context.Context, x store.Session) error {
	l := env.Launch{AuthMode: "none"}
	if m.creds != nil {
		var err error
		if l, err = m.creds.Launch(ctx, x.CLI); err != nil {
			return err
		}
	}
	m.attn.drop(x.ID)
	if m.AgentEnabled() && m.IsAgent(ctx, x) {
		if l.Secrets == nil {
			l.Secrets = map[string]string{}
		}
		l.Secrets["BRINE_MCP_TOKEN"] = m.agent.Token(x.ID)
	}
	if !m.IsAgent(ctx, x) {
		if l.Secrets == nil {
			l.Secrets = map[string]string{}
		}
		maps.Copy(l.Secrets, m.memoryLaunch(ctx, x))
		maps.Copy(l.Secrets, m.gunterLaunch(ctx, x))
	}
	if x.CLI == CLILocal {
		if err := m.LocalReady(); err != nil {
			return err
		}
		if l.Secrets == nil {
			l.Secrets = map[string]string{}
		}
		l.Secrets["BRINE_LLM_TOKEN"] = m.local.Token(x.ID)
	}
	var stdin strings.Builder
	for k, v := range l.Secrets {
		stdin.WriteString(k + "=" + v + "\n")
	}
	argv := []string{"brine-launch", "start", "--cli", x.CLI}
	if m.FullAccess(ctx) && !m.IsAgent(ctx, x) {
		argv = append(argv, "--full")
	}
	r, err := m.be.Exec(ctx, x.ContainerName, argv, env.ExecOpts{
		Stdin: strings.NewReader(stdin.String()), Timeout: 30 * time.Second,
	})
	if err == nil && r.Code != 0 && argv[len(argv)-1] == "--full" && strings.Contains(string(r.Stderr), "-full") {
		// A container from an older image: its brine-launch has no --full.
		r, err = m.be.Exec(ctx, x.ContainerName, argv[:len(argv)-1], env.ExecOpts{
			Stdin: strings.NewReader(stdin.String()), Timeout: 30 * time.Second,
		})
	}
	stdin.Reset()
	if err != nil {
		return err
	}
	if x.AuthMode != l.AuthMode {
		_ = m.st.SetAuthMode(ctx, x.ID, l.AuthMode)
	}
	if r.Code != 0 {
		return fmt.Errorf("brine-launch start: %s", strings.TrimSpace(string(r.Stderr)))
	}
	return nil
}

// seedHome prepares a new session's home. Claude Code otherwise opens with
// its first-run theme picker even when a token is set; this file only marks
// that step done (no credentials). Codex and Gemini need nothing. The
// Antigravity CLI asks for a colour scheme and its terms on first start; a
// settings file does not skip those, and the terms are the user's to accept.
func seedHome(home, cli string) error {
	if cli != "claude" && cli != CLILocal { // local sessions run Claude Code
		return nil
	}
	p := filepath.Join(home, ".claude.json")
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	return os.WriteFile(p, []byte(`{"hasCompletedOnboarding":true,"theme":"dark"}`+"\n"), 0o644)
}

func (m *Manager) waitReady(ctx context.Context, x store.Session, timeout time.Duration) error {
	r, err := m.be.Exec(ctx, x.ContainerName, []string{"brine-launch", "wait-output", "--timeout", timeout.String()},
		env.ExecOpts{Timeout: timeout + 10*time.Second})
	if err != nil {
		return err
	}
	if r.Code != 0 {
		return fmt.Errorf("cli did not draw a screen: %s", strings.TrimSpace(string(r.Stderr)))
	}
	return nil
}

// Screen returns the session's rendered screen plus recent scrollback as
// plain text (the same view the orchestrator's read_output will use).
func (m *Manager) Screen(ctx context.Context, idOrName string) (string, error) {
	return m.Output(ctx, idOrName, 200)
}

// MaxOutputLines bounds the scrollback Output returns.
const MaxOutputLines = 20000

// Output is Screen with up to lines of scrollback (the terminal's search
// through everything the CLI printed).
func (m *Manager) Output(ctx context.Context, idOrName string, lines int) (string, error) {
	lines = max(1, min(lines, MaxOutputLines))
	x, err := m.st.Session(ctx, idOrName)
	if err != nil {
		return "", err
	}
	if x.Status != store.StatusRunning {
		return "", fmt.Errorf("%w: session is %s", ErrConflict, x.Status)
	}
	r, err := m.be.Exec(ctx, x.ContainerName, []string{"brine-launch", "capture", "--lines", strconv.Itoa(lines)}, env.ExecOpts{Timeout: 15 * time.Second})
	if err != nil {
		return "", err
	}
	if r.Code != 0 {
		return "", fmt.Errorf("capture: %s", strings.TrimSpace(string(r.Stderr)))
	}
	return string(r.Stdout), nil
}

// History returns up to lines of scrollback above the visible screen, with
// colours, for replay into a terminal before attaching.
func (m *Manager) History(ctx context.Context, x store.Session, lines int) (string, error) {
	r, err := m.be.Exec(ctx, x.ContainerName, []string{"brine-launch", "capture", "--history", "--escapes", "--lines", strconv.Itoa(lines)},
		env.ExecOpts{Timeout: 15 * time.Second})
	if err != nil {
		return "", err
	}
	if r.Code != 0 {
		return "", fmt.Errorf("capture history: %s", strings.TrimSpace(string(r.Stderr)))
	}
	return string(r.Stdout), nil
}

// AttachCommand returns the command that attaches a terminal to a running session.
func (m *Manager) AttachCommand(ctx context.Context, idOrName string) (store.Session, string, []string, []string, error) {
	x, err := m.st.Session(ctx, idOrName)
	if err != nil {
		return x, "", nil, nil, err
	}
	if x.Status != store.StatusRunning {
		return x, "", nil, nil, fmt.Errorf("%w: session is %s", ErrConflict, x.Status)
	}
	bin, args, env, err := m.be.AttachCommand(x.ContainerName)
	return x, bin, args, env, err
}

// Get finds a live session.
func (m *Manager) Get(ctx context.Context, idOrName string) (store.Session, error) {
	return m.st.Session(ctx, idOrName)
}

// View is a session as shown to clients: stored state plus runtime facts.
type View struct {
	store.Session
	Project        string     `json:"project"`
	ContainerState string     `json:"container_state"`
	Stats          *env.Stats `json:"stats,omitempty"`
	// Attention is working, waiting or done (empty: not known yet).
	Attention   string     `json:"attention,omitempty"`
	AttentionAt *time.Time `json:"attention_at,omitempty"`
	// Activity is the tool the CLI runs, or asks permission for, right now.
	Activity *Activity `json:"activity,omitempty"`
	// TakenOver: the user drives this session; the orchestrator may only read it.
	TakenOver bool `json:"taken_over,omitempty"`
}

func (v *View) setAttention(m *Manager) {
	v.TakenOver = m.TakenOver(v.ID)
	if v.Status != store.StatusRunning {
		return
	}
	if st, at := m.Attention(v.ID); st != "" {
		v.Attention, v.AttentionAt = st, &at
		if a := m.Activity(v.ID); a.Tool != "" && st != AttentionDone {
			v.Activity = &a
		}
	}
}

// List returns live sessions with their container state and, if asked,
// CPU/RAM usage.
func (m *Manager) List(ctx context.Context, withStats bool) ([]View, error) {
	sessions, err := m.st.Sessions(ctx, false)
	if err != nil {
		return nil, err
	}
	projects, err := m.st.Projects(ctx)
	if err != nil {
		return nil, err
	}
	pname := map[string]string{}
	for _, p := range projects {
		pname[p.ID] = p.Name
	}
	states := map[string]string{}
	if cs, err := m.be.List(ctx); err == nil {
		for _, c := range cs {
			states[c.Name] = c.State
		}
	}
	var stats map[string]env.Stats
	if withStats {
		var names []string
		for _, s := range sessions {
			if states[s.ContainerName] == "running" {
				names = append(names, s.ContainerName)
			}
		}
		stats, _ = m.be.Stats(ctx, names)
	}
	out := make([]View, 0, len(sessions))
	for _, s := range sessions {
		if s.Status == store.StatusTrashed {
			continue
		}
		v := View{Session: s, Project: pname[s.ProjectID], ContainerState: states[s.ContainerName]}
		v.setAttention(m)
		if v.ContainerState == "" {
			v.ContainerState = "missing"
		}
		if st, ok := stats[s.ContainerName]; ok {
			st := st
			v.Stats = &st
		}
		out = append(out, v)
	}
	return out, nil
}

// Action is a lifecycle verb.
type Action string

// Lifecycle verbs.
const (
	Pause  Action = "pause"
	Resume Action = "resume"
	Stop   Action = "stop"
	Start  Action = "start"
)

// Do applies a lifecycle action.
func (m *Manager) Do(ctx context.Context, idOrName string, a Action) (store.Session, error) {
	x, err := m.st.Session(ctx, idOrName)
	if err != nil {
		return x, err
	}
	if (a == Pause || a == Stop) && m.isMachine(ctx, x) {
		return x, ErrMachine
	}
	var next string
	switch a {
	case Pause:
		if x.Status != store.StatusRunning {
			return x, fmt.Errorf("%w: session is %s", ErrConflict, x.Status)
		}
		err, next = m.be.Pause(ctx, x.ContainerName), store.StatusPaused
	case Resume:
		if x.Status != store.StatusPaused {
			return x, fmt.Errorf("%w: session is %s", ErrConflict, x.Status)
		}
		err, next = m.be.Unpause(ctx, x.ContainerName), store.StatusRunning
	case Stop:
		if x.Status != store.StatusRunning && x.Status != store.StatusPaused {
			return x, fmt.Errorf("%w: session is %s", ErrConflict, x.Status)
		}
		if x.Status == store.StatusPaused {
			if err := m.be.Unpause(ctx, x.ContainerName); err != nil {
				return x, err
			}
		}
		err, next = m.be.Stop(ctx, x.ContainerName), store.StatusStopped
	case Start:
		if x.Status != store.StatusStopped && x.Status != store.StatusError {
			return x, fmt.Errorf("%w: session is %s", ErrConflict, x.Status)
		}
		m.mu.Lock()
		n, cerr := m.st.CountActive(ctx, AgentProject)
		m.mu.Unlock()
		if cerr != nil {
			return x, cerr
		}
		if n >= m.cfg.MaxActive {
			return x, fmt.Errorf("%w: %d active sessions (max %d)", ErrLimit, n, m.cfg.MaxActive)
		}
		start := m.startContainer
		if m.IsAgent(ctx, x) {
			start = m.startAgent
		}
		if err = start(ctx, x); err == nil {
			err = m.launch(ctx, x)
		}
		next = store.StatusRunning
	default:
		return x, fmt.Errorf("%w: unknown action %q", ErrBadRequest, a)
	}
	if err != nil {
		return x, err
	}
	if err := m.setStatus(ctx, &x, next, ""); err != nil {
		return x, err
	}
	return x, nil
}

// DeleteMode says what happens to a deleted session's workspace.
type DeleteMode string

// Delete modes.
const (
	// DeleteTrash removes the container and keeps the workspace in the trash,
	// from where it can be restored until the trash is emptied.
	DeleteTrash DeleteMode = "trash"
	// DeleteKeep removes the session but leaves its files under the data dir.
	DeleteKeep DeleteMode = "keep"
	// DeletePurge deletes the workspace too, uncommitted work included.
	DeletePurge DeleteMode = "purge"
)

// Delete removes a session's container and, depending on mode, moves its
// workspace to the trash, keeps it, or deletes it. A session already in the
// trash can only be purged (or kept on disk).
func (m *Manager) Delete(ctx context.Context, idOrName string, mode DeleteMode) error {
	x, err := m.st.Session(ctx, idOrName)
	if err != nil {
		return err
	}
	switch mode {
	case DeleteTrash, DeleteKeep, DeletePurge:
	default:
		return fmt.Errorf("%w: unknown delete mode %q", ErrBadRequest, mode)
	}
	if x.Status == store.StatusCreating {
		return fmt.Errorf("%w: session is still being created", ErrConflict)
	}
	if x.Status != store.StatusTrashed && m.isMachine(ctx, x) {
		return ErrMachine
	}
	if x.Status == store.StatusTrashed && mode == DeleteTrash {
		return fmt.Errorf("%w: session is already in the trash", ErrConflict)
	}
	if x.Status != store.StatusTrashed {
		if err := m.be.Remove(ctx, x.ContainerName); err != nil && !isGone(err) {
			return err
		}
	}
	if mode == DeleteTrash {
		if err := m.st.MarkTrashed(ctx, x.ID, time.Now()); err != nil {
			return err
		}
		if x, err = m.st.Session(ctx, x.ID); err == nil {
			m.emit(ctx, x)
		}
		return nil
	}
	if mode == DeletePurge {
		if err := m.removeSessionDir(x.ID); err != nil {
			return err
		}
	}
	if err := m.st.SetStatus(ctx, x.ID, store.StatusDeleted, ""); err != nil {
		return err
	}
	if m.events != nil {
		m.events.Publish(EventSessionDeleted, map[string]string{"id": x.ID, "name": x.Name})
	}
	return nil
}

// Restore brings a session back from the trash: a new container on the same
// workspace and branch, with its CLI started again.
func (m *Manager) Restore(ctx context.Context, idOrName string) (store.Session, error) {
	x, err := m.st.Session(ctx, idOrName)
	if err != nil {
		return x, err
	}
	if x.Status != store.StatusTrashed {
		return x, fmt.Errorf("%w: session is not in the trash", ErrConflict)
	}
	if _, err := os.Stat(x.ClonePath); err != nil {
		return x, fmt.Errorf("%w: the workspace is gone: %v", ErrConflict, err)
	}
	m.mu.Lock()
	n, err := m.st.CountActive(ctx, AgentProject)
	if err == nil && n >= m.cfg.MaxActive {
		err = fmt.Errorf("%w: %d active sessions (max %d)", ErrLimit, n, m.cfg.MaxActive)
	}
	if err == nil {
		// Reserve the slot before releasing the lock.
		err = m.st.ClearTrashed(ctx, x.ID, store.StatusCreating)
		if err != nil && strings.Contains(err.Error(), "UNIQUE") {
			err = fmt.Errorf("%w: another session is named %q now; rename or remove it first", ErrConflict, x.Name)
		}
	}
	m.mu.Unlock()
	if err != nil {
		return x, err
	}
	x.Status, x.TrashedAt = store.StatusCreating, nil
	m.emit(ctx, x)
	if err := m.createContainer(ctx, x); err != nil {
		_ = m.be.Remove(ctx, x.ContainerName)
		_ = m.st.MarkTrashed(ctx, x.ID, time.Now())
		return x, fmt.Errorf("restore: %w", err)
	}
	if err := m.launch(ctx, x); err != nil {
		_ = m.setStatus(ctx, &x, store.StatusError, "restore: "+err.Error())
		return x, err
	}
	return x, m.setStatus(ctx, &x, store.StatusRunning, "")
}

// Trash lists the sessions in the trash, most recently trashed first.
func (m *Manager) Trash(ctx context.Context) ([]View, error) {
	sessions, err := m.st.Sessions(ctx, false)
	if err != nil {
		return nil, err
	}
	pname := m.projectNames(ctx)
	out := []View{}
	for _, s := range sessions {
		if s.Status == store.StatusTrashed {
			out = append(out, View{Session: s, Project: pname[s.ProjectID], ContainerState: "none"})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TrashedAt.After(*out[j].TrashedAt) })
	return out, nil
}

// EmptyTrash purges trashed sessions that were trashed before cutoff (all of
// them for a zero cutoff) and returns their names.
func (m *Manager) EmptyTrash(ctx context.Context, cutoff time.Time) ([]string, error) {
	items, err := m.Trash(ctx)
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, v := range items {
		if !cutoff.IsZero() && v.TrashedAt.After(cutoff) {
			continue
		}
		if err := m.Delete(ctx, v.ID, DeletePurge); err != nil {
			return gone, err
		}
		gone = append(gone, v.Name)
	}
	return gone, nil
}

func (m *Manager) projectNames(ctx context.Context) map[string]string {
	out := map[string]string{}
	if ps, err := m.st.Projects(ctx); err == nil {
		for _, p := range ps {
			out[p.ID] = p.Name
		}
	}
	return out
}

func isGone(err error) bool {
	e := strings.ToLower(err.Error())
	return strings.Contains(e, "no such container") || strings.Contains(e, "no container with")
}

func (m *Manager) removeSessionDir(id string) error {
	if !regexp.MustCompile(`^s-[0-9a-f]{12}$`).MatchString(id) {
		return fmt.Errorf("invalid session id %q", id)
	}
	dir := paths.SessionDir(m.cfg.DataDir, id)
	root := filepath.Join(m.cfg.DataDir, "sessions") + string(filepath.Separator)
	if !strings.HasPrefix(dir, root) {
		return fmt.Errorf("refusing to remove %s", dir)
	}
	return removeTree(dir)
}

// ReconcileReport says what Reconcile changed.
type ReconcileReport struct {
	MarkedStopped  []string `json:"marked_stopped"`
	MarkedMissing  []string `json:"marked_missing"`
	RemovedOrphans []string `json:"removed_orphans"`
}

// Reconcile aligns the store with the runtime after a daemon (re)start:
// sessions whose container stopped or vanished are marked, and Brine-labelled
// containers that belong to no live session are removed.
func (m *Manager) Reconcile(ctx context.Context) (ReconcileReport, error) {
	var rep ReconcileReport
	cs, err := m.be.List(ctx)
	if err != nil {
		return rep, err
	}
	var own []env.Container
	for _, c := range cs {
		// An app's container (Vicent) is no session: its own manager
		// keeps it across restarts.
		if c.Instance == m.instance && !env.IsAppName(c.Name) {
			own = append(own, c)
		}
	}
	cs = own
	state := map[string]string{}
	for _, c := range cs {
		state[c.Name] = c.State
	}
	sessions, err := m.st.Sessions(ctx, false)
	if err != nil {
		return rep, err
	}
	live := map[string]bool{}
	for _, s := range sessions {
		if s.Status == store.StatusTrashed {
			continue // no container by design; a leftover one is an orphan
		}
		live[s.ContainerName] = true
		st, ok := state[s.ContainerName]
		switch {
		case !ok && s.Status != store.StatusError:
			_ = m.setStatus(ctx, &s, store.StatusError, "container missing")
			rep.MarkedMissing = append(rep.MarkedMissing, s.Name)
		case ok && (st == "exited" || st == "created" || st == "dead") && (s.Status == store.StatusRunning || s.Status == store.StatusCreating):
			_ = m.setStatus(ctx, &s, store.StatusStopped, "")
			rep.MarkedStopped = append(rep.MarkedStopped, s.Name)
		case ok && s.Status == store.StatusCreating:
			// The daemon died mid-create: the session is unusable.
			_ = m.be.Remove(ctx, s.ContainerName)
			_ = m.setStatus(ctx, &s, store.StatusError, "interrupted during creation")
			rep.MarkedMissing = append(rep.MarkedMissing, s.Name)
		}
	}
	for _, c := range cs {
		if !live[c.Name] {
			if err := m.be.Remove(ctx, c.Name); err == nil {
				rep.RemovedOrphans = append(rep.RemovedOrphans, c.Name)
			}
		}
	}
	return rep, nil
}

// ---------- spare clones ----------

func (m *Manager) sparesRoot() string { return filepath.Join(m.cfg.DataDir, "spares") }

// WarmUp discards spares left by a previous run (they may be stale or
// half-written) and prepares fresh ones for every project.
func (m *Manager) WarmUp(ctx context.Context) error {
	if err := os.RemoveAll(m.sparesRoot()); err != nil {
		return err
	}
	ps, err := m.st.Projects(ctx)
	if err != nil {
		return err
	}
	for _, p := range ps {
		m.refill(p)
	}
	return nil
}

// WaitSpares blocks until background spare preparation and fetches are done
// (tests, shutdown).
func (m *Manager) WaitSpares() { m.spareWG.Wait() }

// refill tops up a project's spares in the background.
func (m *Manager) refill(p store.Project) {
	if m.cfg.Spares <= 0 {
		return
	}
	m.spareMu.Lock()
	if m.refiling[p.ID] || len(m.spares[p.ID]) >= m.cfg.Spares {
		m.spareMu.Unlock()
		return
	}
	m.refiling[p.ID] = true
	m.spareWG.Add(1)
	m.spareMu.Unlock()

	go func() {
		defer m.spareWG.Done()
		defer func() {
			m.spareMu.Lock()
			m.refiling[p.ID] = false
			m.spareMu.Unlock()
		}()
		for {
			m.spareMu.Lock()
			have := len(m.spares[p.ID])
			m.spareMu.Unlock()
			if have >= m.cfg.Spares {
				return
			}
			dir := filepath.Join(m.sparesRoot(), p.ID, newID("c-"))
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			err := os.MkdirAll(filepath.Dir(dir), 0o700)
			if err == nil {
				err = m.git.PrepareSpare(ctx, p.HostPath, dir, m.git.StartOf(ctx, p.HostPath))
			}
			cancel()
			if err != nil {
				_ = os.RemoveAll(dir)
				return
			}
			m.spareMu.Lock()
			m.spares[p.ID] = append(m.spares[p.ID], dir)
			m.spareMu.Unlock()
		}
	}()
}

// takeSpare moves a ready clone to dest if it is where a new session begins:
// at begin's commit, else the project's current HEAD. A stale spare is
// discarded. Reports whether dest now holds a clone.
func (m *Manager) takeSpare(ctx context.Context, p store.Project, begin gitx.Start, dest string) bool {
	m.spareMu.Lock()
	list := m.spares[p.ID]
	if len(list) == 0 {
		m.spareMu.Unlock()
		return false
	}
	dir := list[0]
	m.spares[p.ID] = list[1:]
	m.spareMu.Unlock()

	want, err1 := begin.Commit, error(nil)
	if want == "" {
		want, err1 = m.git.Head(ctx, p.HostPath)
	}
	spareHead, err2 := m.git.Head(ctx, dir)
	if err1 != nil || err2 != nil || want != spareHead {
		_ = os.RemoveAll(dir)
		return false
	}
	if err := os.Rename(dir, dest); err != nil {
		_ = os.RemoveAll(dir)
		return false
	}
	return true
}

// DropSpares deletes the ready spare clones of every project and reports how
// many went. New sessions then clone from scratch, and each project's spares
// come back in the background after its next session starts. Clones still
// being prepared are left alone.
func (m *Manager) DropSpares() int {
	m.spareMu.Lock()
	var dirs []string
	for id, list := range m.spares {
		dirs = append(dirs, list...)
		delete(m.spares, id)
	}
	m.spareMu.Unlock()
	for _, d := range dirs {
		_ = os.RemoveAll(d)
	}
	return len(dirs)
}

// SettingFullAccess is the setting that lets sessions' CLIs act without
// asking first ("false" turns it off; unset means on).
const SettingFullAccess = "sessions.full_access"

// FullAccess reports whether new and restarted sessions run their CLI with
// full permissions. The container is the boundary either way.
func (m *Manager) FullAccess(ctx context.Context) bool {
	v, ok, err := m.st.Setting(ctx, SettingFullAccess)
	return err == nil && (!ok || v != "false")
}
