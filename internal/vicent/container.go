package vicent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
)

// binDir is where the container sees Vicent's files (the launcher's appBinDir).
const binDir = "/opt/vicent/bin"

// ErrNotReady: Vicent cannot answer now (Status says why).
var ErrNotReady = errors.New("Vicent is not ready")

// Container is the name of Vicent's container for this Brine.
func (m *Manager) Container() string {
	sum := sha256.Sum256([]byte(m.cfg.Instance + "\x00vicent"))
	return "brine-a-" + hex.EncodeToString(sum[:6])
}

// spec is Vicent's container: a session's hardening and limits; its home,
// its binaries read-only, and the sign-in folders of the CLIs (clis.go):
// always, so an account connected or removed later reaches it at once.
func (m *Manager) spec(ctx context.Context) env.Spec {
	mounts := []env.Mount{
		{Source: m.Home(), Target: env.HomeDir},
		{Source: m.Bin(), Target: binDir + "/vicent", ReadOnly: true},
	}
	for _, f := range []string{"ffmpeg", "ffprobe"} {
		if p := filepath.Join(m.Dir(), f); regular(p) {
			mounts = append(mounts, env.Mount{Source: p, Target: binDir + "/" + f, ReadOnly: true})
		}
	}
	vars := map[string]string{"TERM": "xterm-256color", "BRINE_APP": "vicent"}
	if m.cfg.Creds != nil {
		for _, c := range VicentCLIs {
			mounts = append(mounts, m.cfg.Creds.Mounts(c)...)
		}
		if ce, ok := m.cfg.Creds.(cliEnver); ok {
			maps.Copy(vars, ce.CLIEnv(ctx, "claude"))
		}
	}
	return env.Spec{
		Name:     m.Container(),
		Image:    m.cfg.Image,
		Hostname: "vicent",
		Labels:   map[string]string{env.LabelApp: "vicent", env.LabelInstance: m.cfg.Instance},
		Mounts:   mounts,
		Env:      vars,
		Limits:   m.cfg.Limits,
		Cmd:      []string{"brine-launch", "init"},
	}
}

func regular(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// fingerprint changes when the container must be made again: another image,
// other files, other mounts or settings.
func (m *Manager) fingerprint(sp env.Spec) string {
	h := sha256.New()
	fmt.Fprintln(h, sp.Image, sp.Limits)
	for _, mt := range sp.Mounts {
		fmt.Fprintln(h, mt.Source, mt.Target, mt.ReadOnly)
		if mt.ReadOnly && strings.HasPrefix(mt.Target, binDir) {
			if fi, err := os.Stat(mt.Source); err == nil {
				fmt.Fprintln(h, fi.Size(), fi.ModTime().UnixNano())
			}
		}
	}
	keys := make([]string, 0, len(sp.Env))
	for k := range sp.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintln(h, k, sp.Env[k])
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func (m *Manager) markFile() string   { return filepath.Join(m.Dir(), "container.mark") }
func (m *Manager) secretFile() string { return filepath.Join(m.Dir(), "run", "embed.secret") }

func (m *Manager) readMark() string {
	b, _ := os.ReadFile(m.markFile())
	return string(trimSpace(b))
}

// lookup returns the state of Vicent's container ("" when there is none).
func (m *Manager) lookup(ctx context.Context) (string, error) {
	cs, err := m.cfg.Backend.List(ctx)
	if err != nil {
		return "", err
	}
	for _, c := range cs {
		if c.Name == m.Container() {
			return c.State, nil
		}
	}
	return "", nil
}

// Start makes Vicent ready in the background: its container made, started
// or resumed, and Vicent itself running. Status follows it. A start already
// under way is not asked twice.
func (m *Manager) Start() {
	if !m.starting.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer m.starting.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := m.start(ctx); err != nil && !errors.Is(err, ErrNotReady) {
			m.cfg.Log.Warn("vicent: start failed", "err", err)
		}
	}()
}

// Restart starts Vicent again (the person asked: it stopped answering).
func (m *Manager) Restart(ctx context.Context) error {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if st, _ := m.lookup(ctx); st == "running" {
		_, _ = m.cfg.Backend.Exec(ctx, m.Container(), []string{"brine-launch", "app", "stop", "--name", "vicent"}, env.ExecOpts{Timeout: 30 * time.Second})
	}
	m.mu.Lock()
	m.secret = ""
	m.mu.Unlock()
	_ = os.Remove(m.secretFile())
	m.setState(StateResuming, "")
	return m.startLocked(ctx)
}

func (m *Manager) start(ctx context.Context) error {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	return m.startLocked(ctx)
}

func (m *Manager) startLocked(ctx context.Context) error {
	if !m.Installed() {
		m.setState(StateAbsent, "")
		return ErrNotReady
	}
	if !m.anyAccount(ctx) {
		m.setState(StateNoAccount, "")
		return ErrNotReady
	}
	sp := m.spec(ctx)
	mark := m.fingerprint(sp)
	state, err := m.lookup(ctx)
	if err != nil {
		m.setState(StateFailed, err.Error())
		return err
	}
	if state == "paused" {
		m.setState(StateResuming, "")
		if err := m.cfg.Backend.Unpause(ctx, sp.Name); err != nil {
			m.setState(StateFailed, err.Error())
			return err
		}
		state = "running"
	}
	// A container from older files or settings is made again, unless Vicent
	// is at work in it (it is then made again once idle).
	if state != "" && m.readMark() != mark && (state != "running" || !m.busy(ctx)) {
		_ = m.cfg.Backend.Remove(ctx, sp.Name)
		state = ""
	}
	switch state {
	case "running":
	case "":
		if !m.enoughMemory(ctx) {
			return ErrNotReady
		}
		first := !exists(m.Home())
		if first {
			m.setState(StatePreparing, "")
		} else {
			m.setState(StateResuming, "")
		}
		if err := os.MkdirAll(m.Home(), 0o700); err != nil {
			m.setState(StateFailed, err.Error())
			return err
		}
		m.forgetSecret()
		if err := m.cfg.Backend.Create(ctx, sp); err != nil {
			m.setState(StateFailed, err.Error())
			return err
		}
		if err := os.WriteFile(m.markFile(), []byte(mark+"\n"), 0o600); err != nil {
			return err
		}
	default: // stopped: /tmp, and the secret in it, is gone
		if !m.enoughMemory(ctx) {
			return ErrNotReady
		}
		m.setState(StateResuming, "")
		m.forgetSecret()
		if err := m.cfg.Backend.Start(ctx, sp.Name); err != nil {
			_ = m.cfg.Backend.Remove(ctx, sp.Name)
			if err := m.cfg.Backend.Create(ctx, sp); err != nil {
				m.setState(StateFailed, err.Error())
				return err
			}
		}
	}
	// Accounts that changed while it was paused or stopped: started again
	// now, before anyone uses it.
	restart := state == "running" && m.credsStale(ctx) && !m.busy(ctx)
	if err := m.launch(ctx, restart); err != nil {
		return err
	}
	return m.waitHealthy(ctx)
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func (m *Manager) enoughMemory(ctx context.Context) bool {
	if m.cfg.FreeMemory == nil {
		return true
	}
	free, ok := m.cfg.FreeMemory(ctx)
	if ok && free < MinFreeMemory {
		m.setState(StateNoMemory, "")
		return false
	}
	return true
}

func (m *Manager) forgetSecret() {
	m.mu.Lock()
	m.secret = ""
	m.mu.Unlock()
	_ = os.Remove(m.secretFile())
}

// launch runs Vicent in its container. A new run gets a new secret, kept in
// a 0600 file of Brine's own (so that Brine, restarted, still reaches the
// Vicent that kept running) and sent only on the launcher's stdin.
func (m *Manager) launch(ctx context.Context, restart bool) error {
	secret := randomSecret()
	stdin := "VICENT_EMBED_SECRET=" + secret + "\n"
	creds, err := m.creds(ctx)
	if err != nil {
		m.setState(StateFailed, err.Error())
		return err
	}
	for k, v := range creds {
		stdin += k + "=" + v + "\n"
	}
	argv := []string{"brine-launch", "app", "start", "--name", "vicent"}
	old, err := os.ReadFile(m.secretFile())
	if restart || err != nil || len(old) < 32 {
		// Brine does not know the running Vicent's secret: start it again.
		argv = append(argv, "--restart")
	}
	r, err := m.cfg.Backend.Exec(ctx, m.Container(), argv, env.ExecOpts{Stdin: strings.NewReader(stdin), Timeout: time.Minute})
	stdin = ""
	if err != nil {
		m.setState(StateFailed, err.Error())
		return err
	}
	if r.Code != 0 {
		if strings.Contains(string(r.Stderr), "usage") {
			m.setState(StateOldImage, "")
			return ErrNotReady
		}
		msg := strings.TrimSpace(string(r.Stderr))
		m.setState(StateFailed, msg)
		return fmt.Errorf("brine-launch app: %s", msg)
	}
	if strings.TrimSpace(string(r.Stdout)) == "started" {
		if err := os.MkdirAll(filepath.Dir(m.secretFile()), 0o700); err != nil {
			return err
		}
		if err := writeFile0600(m.secretFile(), secret); err != nil {
			return err
		}
		m.launched(creds)
	} else {
		secret = string(trimSpace(old))
	}
	m.mu.Lock()
	m.secret = secret
	m.mu.Unlock()
	return nil
}

func writeFile0600(p, s string) error {
	tmp := p + ".new"
	if err := os.WriteFile(tmp, []byte(s), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func randomSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// waitHealthy waits for GET /healthz to answer.
func (m *Manager) waitHealthy(ctx context.Context) error {
	deadline := time.Now().Add(m.cfg.HealthTimeout)
	for {
		if m.healthy(ctx) {
			m.mu.Lock()
			m.last = time.Now()
			m.mu.Unlock()
			m.setState(StateReady, "")
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			m.setState(StateUnresponsive, "")
			return ErrNotReady
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (m *Manager) healthy(ctx context.Context) bool {
	h, ok := m.health(ctx)
	return ok && h.OK
}

// health is GET /healthz: {"ok":true,"busy":bool}. Busy is nil when Vicent
// does not say (an older Vicent).
type health struct {
	OK   bool  `json:"ok"`
	Busy *bool `json:"busy"`
}

func (m *Manager) health(ctx context.Context) (health, bool) {
	r, err := m.cfg.Backend.Exec(ctx, m.Container(),
		[]string{"curl", "-fsS", "-m", "3", fmt.Sprintf("http://127.0.0.1:%d/healthz", UIPort)}, env.ExecOpts{Timeout: 10 * time.Second})
	if err != nil || r.Code != 0 {
		return health{}, false
	}
	var h health
	if json.Unmarshal(r.Stdout, &h) != nil {
		return health{}, false
	}
	return h, true
}

// Secret is the running Vicent's secret ("" when it does not run).
func (m *Manager) Secret() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.secret
}

// Wake is called before each proxied request: a paused Vicent comes back at
// once; anything else starts in the background and ErrNotReady says to wait.
func (m *Manager) Wake(ctx context.Context) error {
	m.mu.Lock()
	state, secret := m.state, m.secret
	m.mu.Unlock()
	if state == StateReady && secret != "" {
		return nil
	}
	if state == StatePaused {
		m.startMu.Lock()
		defer m.startMu.Unlock()
		if m.getState() == StatePaused {
			if err := m.cfg.Backend.Unpause(ctx, m.Container()); err != nil {
				m.setState(StateOff, "")
				m.Start()
				return ErrNotReady
			}
			m.setState(StateReady, "")
		}
		return nil
	}
	switch state {
	case StatePreparing, StateResuming:
	default:
		m.Start()
	}
	return ErrNotReady
}

// Track counts an open request; the function it returns ends it.
func (m *Manager) Track() func() {
	m.mu.Lock()
	m.open++
	m.last = time.Now()
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		m.open--
		m.last = time.Now()
		m.mu.Unlock()
	}
}

// busy reports whether Vicent is at work, as its /healthz says. A Vicent
// that does not say is judged from outside: Claude or ffmpeg running in its
// container, or its processor in use.
func (m *Manager) busy(ctx context.Context) bool {
	if h, ok := m.health(ctx); ok && h.Busy != nil {
		return *h.Busy
	}
	r, err := m.cfg.Backend.Exec(ctx, m.Container(), []string{"ps", "-eo", "comm="}, env.ExecOpts{Timeout: 10 * time.Second})
	if err != nil || r.Code != 0 {
		return true // cannot tell: leave it be
	}
	for _, l := range strings.Split(string(r.Stdout), "\n") {
		switch strings.TrimSpace(l) {
		case "claude", "codex", "gemini", "agy", "ffmpeg", "ffprobe":
			return true
		}
	}
	st, err := m.cfg.Backend.Stats(ctx, []string{m.Container()})
	if err != nil {
		return true
	}
	return st[m.Container()].CPUPercent >= 5
}

// Run pauses Vicent when nobody has used it for IdleAfter and it is not at
// work; when its files changed meanwhile (an update), its container goes,
// to be made again with them on the next open. While it is in use, it is
// watched every WatchEvery.
func (m *Manager) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	w := time.NewTicker(m.cfg.WatchEvery)
	defer w.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.idleCheck(ctx)
		case <-w.C:
			m.watch(ctx)
		}
	}
}

// watch notices when Vicent falls while in use: its container gone or
// stopped, or Vicent no longer answering. Two misses in a row (a few
// seconds) make it "unresponsive", which the tab shows with Restart.
func (m *Manager) watch(ctx context.Context) {
	m.mu.Lock()
	inUse := m.state == StateReady && (m.open > 0 || time.Since(m.last) < m.cfg.IdleAfter)
	m.mu.Unlock()
	if !inUse || !m.startMu.TryLock() {
		return
	}
	defer m.startMu.Unlock()
	ok := m.healthy(ctx)
	m.mu.Lock()
	if ok || m.state != StateReady {
		m.misses = 0
		m.mu.Unlock()
		return
	}
	m.misses++
	fell := m.misses >= 2
	if fell {
		m.misses = 0
	}
	m.mu.Unlock()
	if fell && ctx.Err() == nil {
		m.cfg.Log.Warn("vicent: stopped answering while in use")
		m.setState(StateUnresponsive, "")
	}
}

func (m *Manager) idleCheck(ctx context.Context) {
	m.applyCreds(ctx)
	if m.getState() == StateReady && m.startMu.TryLock() {
		if m.getState() == StateReady && !m.healthy(ctx) {
			m.setState(StateUnresponsive, "")
		}
		m.startMu.Unlock()
	}
	m.mu.Lock()
	idle := m.state == StateReady && m.open == 0 && time.Since(m.last) >= m.cfg.IdleAfter
	m.mu.Unlock()
	if !idle || !m.startMu.TryLock() {
		return
	}
	defer m.startMu.Unlock()
	if m.busy(ctx) {
		return
	}
	m.mu.Lock()
	still := m.state == StateReady && m.open == 0
	m.mu.Unlock()
	if !still {
		return
	}
	if m.readMark() != m.fingerprint(m.spec(ctx)) {
		_ = m.cfg.Backend.Remove(ctx, m.Container())
		m.forgetSecret()
		m.setState(StateOff, "")
		m.cfg.Log.Info("vicent: its container goes, to be made again with its new files")
		return
	}
	if err := m.cfg.Backend.Pause(ctx, m.Container()); err != nil {
		m.cfg.Log.Warn("vicent: could not pause", "err", err)
		return
	}
	m.setState(StatePaused, "")
}

// Remove removes Vicent: its container and its files and, unless keepData,
// its home with every project in it.
func (m *Manager) Remove(ctx context.Context, keepData bool) error {
	m.Cancel()
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if err := m.cfg.Backend.Remove(ctx, m.Container()); err != nil && !gone(err) {
		return err
	}
	m.forgetSecret()
	_ = os.Remove(m.markFile())
	if m.cfg.EnvBin == "" {
		for _, f := range append(files, "VERSION") {
			if err := os.Remove(filepath.Join(m.Dir(), f)); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	if !keepData {
		if err := removeAll(m.Home()); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.job = nil
	m.mu.Unlock()
	m.sizes.reset()
	if m.Installed() {
		m.setState(StateOff, "")
	} else {
		m.setState(StateAbsent, "")
	}
	m.publish()
	return nil
}

func gone(err error) bool {
	e := strings.ToLower(err.Error())
	return strings.Contains(e, "no such container") || strings.Contains(e, "no container with")
}

// removeAll deletes a home whose files the container user may own and have
// made read-only.
func removeAll(dir string) error {
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// Sync reads the container's state after Brine starts: a Vicent that kept
// running (or paused) stays as it was, ready for the tab.
func (m *Manager) Sync(ctx context.Context) {
	if !m.Installed() {
		return
	}
	state, err := m.lookup(ctx)
	if err != nil {
		return
	}
	switch state {
	case "paused":
		if b, err := os.ReadFile(m.secretFile()); err == nil && len(b) >= 32 {
			m.mu.Lock()
			m.secret = string(trimSpace(b))
			m.mu.Unlock()
		}
		m.setState(StatePaused, "")
	case "running":
		m.Start() // checks Vicent answers, with the secret it runs with
	}
}
