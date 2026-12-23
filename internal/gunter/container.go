package gunter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
)

// binDir is where the container sees Gunter's binary (brine-launch's apps).
const binDir = "/opt/gunter/bin"

// gunterHome is $GUNTER_HOME in the container (brine-launch sets it).
const gunterHome = env.HomeDir + "/.gunter"

// relaunchEvery is how often a start that does not answer yet makes sure
// Gunter still runs.
const relaunchEvery = 2 * time.Second

// Container is the name of Gunter's container for this Brine.
func (m *Manager) Container() string {
	sum := sha256.Sum256([]byte(m.cfg.Instance + "\x00gunter"))
	return "brine-a-" + hex.EncodeToString(sum[:6])
}

// spec is Gunter's container: a session's hardening and limits, its private
// home, its binary read-only, and each project root it is on for at the
// same path as on this computer (read-write: fixes are made in worktrees
// there). No runtime socket, no credentials, no session's folder.
func (m *Manager) spec(ctx context.Context) env.Spec {
	mounts := []env.Mount{
		{Source: m.Home(), Target: env.HomeDir},
		{Source: m.Bin(), Target: binDir + "/gunter", ReadOnly: true},
	}
	for _, r := range m.roots(ctx) {
		mounts = append(mounts, env.Mount{Source: r, Target: r})
	}
	return env.Spec{
		Name:     m.Container(),
		Image:    m.cfg.Image,
		Hostname: "gunter",
		Labels:   map[string]string{env.LabelApp: "gunter", env.LabelInstance: m.cfg.Instance},
		Mounts:   mounts,
		Env:      map[string]string{"TERM": "xterm-256color", "BRINE_APP": "gunter"},
		Limits:   m.cfg.Limits,
		Cmd:      []string{"brine-launch", "init"},
	}
}

// fingerprint changes when Gunter must be made again: another image, other
// files, mounts, configuration or upstream tokens.
func (m *Manager) fingerprint(sp env.Spec, bridge []byte, secrets map[string]string) string {
	h := sha256.New()
	fmt.Fprintln(h, sp.Image, sp.Limits)
	for _, mt := range sp.Mounts {
		fmt.Fprintln(h, mt.Source, mt.Target, mt.ReadOnly)
	}
	if fi, err := os.Stat(m.Bin()); err == nil {
		fmt.Fprintln(h, fi.Size(), fi.ModTime().UnixNano())
	}
	h.Write(bridge)
	keys := make([]string, 0, len(secrets))
	for k := range secrets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		s := sha256.Sum256([]byte(secrets[k]))
		fmt.Fprintln(h, k, hex.EncodeToString(s[:]))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func (m *Manager) markFile() string { return filepath.Join(m.Dir(), "container.mark") }

func (m *Manager) readMark() string {
	b, _ := os.ReadFile(m.markFile())
	return strings.TrimSpace(string(b))
}

// lookup returns the state of Gunter's container ("" when there is none).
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

// Start makes Gunter ready in the background. A start already under way is
// not asked twice.
func (m *Manager) Start() {
	if !m.starting.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer m.starting.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := m.start(ctx); err != nil {
			m.cfg.Log.Warn("gunter: start failed", "err", err)
		}
	}()
}

func (m *Manager) start(ctx context.Context) error {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	return m.startLocked(ctx)
}

func (m *Manager) startLocked(ctx context.Context) error {
	if !m.Installed() {
		m.setState(StateAbsent, "")
		return ErrNotPresent
	}
	if !m.Enabled(ctx) {
		m.setState(StateOff, "")
		return nil
	}
	if m.cfg.Backend == nil {
		m.setState(StateFailed, "no container runtime")
		return errors.New("no container runtime")
	}
	bridge, err := m.BridgeJSON(ctx)
	if err != nil {
		return err
	}
	secrets, err := m.secrets(ctx)
	if err != nil {
		m.setState(StateFailed, err.Error())
		return err
	}
	sp := m.spec(ctx)
	mark := m.fingerprint(sp, bridge, secrets)
	state, err := m.lookup(ctx)
	if err != nil {
		m.setState(StateFailed, err.Error())
		return err
	}
	if state != "" && m.readMark() != mark {
		// Another configuration: Gunter is made again (its home stays).
		_ = m.cfg.Backend.Remove(ctx, sp.Name)
		state = ""
	}
	if state == "running" && m.checkHealth(ctx) {
		// It outlived a Brine restart: ready, whatever the state was.
		m.setState(StateReady, "")
		return nil
	}
	m.setState(StateStarting, "")
	if err := m.writeBridge(bridge); err != nil {
		m.setState(StateFailed, err.Error())
		return err
	}
	restart := false
	switch state {
	case "running":
		restart = true // running, yet not answering
	case "paused":
		if err := m.cfg.Backend.Unpause(ctx, sp.Name); err != nil {
			m.setState(StateFailed, err.Error())
			return err
		}
		if m.checkHealth(ctx) {
			m.setState(StateReady, "")
			return nil
		}
		restart = true
	case "":
		if err := m.cfg.Backend.Create(ctx, sp); err != nil {
			m.setState(StateFailed, err.Error())
			return err
		}
		if err := os.WriteFile(m.markFile(), []byte(mark+"\n"), 0o600); err != nil {
			return err
		}
	default: // stopped
		if err := m.cfg.Backend.Start(ctx, sp.Name); err != nil {
			_ = m.cfg.Backend.Remove(ctx, sp.Name)
			if err := m.cfg.Backend.Create(ctx, sp); err != nil {
				m.setState(StateFailed, err.Error())
				return err
			}
		}
	}
	if err := m.launch(ctx, secrets, restart); err != nil {
		return err
	}
	return m.waitHealthy(ctx, secrets)
}

// writeBridge writes bridge.json (0600) into Gunter's home.
func (m *Manager) writeBridge(b []byte) error {
	dir := filepath.Join(m.Home(), ".gunter")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(m.Home(), 0o700)
	tmp := filepath.Join(dir, "bridge.json.new")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "bridge.json"))
}

// launch runs Gunter in its container: its tokens and the upstream servers'
// tokens go on the launcher's stdin only, never in the container's
// configuration, an argument or a file of Brine's.
func (m *Manager) launch(ctx context.Context, secrets map[string]string, restart bool) error {
	var stdin strings.Builder
	keys := make([]string, 0, len(secrets))
	for k := range secrets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		stdin.WriteString(k + "=" + secrets[k] + "\n")
	}
	argv := []string{"brine-launch", "app", "start", "--name", "gunter"}
	if restart {
		argv = append(argv, "--restart")
	}
	r, err := m.cfg.Backend.Exec(ctx, m.Container(), argv, env.ExecOpts{Stdin: strings.NewReader(stdin.String()), Timeout: time.Minute})
	stdin.Reset()
	if err != nil {
		m.setState(StateFailed, err.Error())
		return err
	}
	if r.Code != 0 {
		msg := strings.TrimSpace(string(r.Stderr))
		if strings.Contains(msg, "usage") || strings.Contains(msg, "unknown app") {
			m.setState(StateOldImage, "")
			return errors.New("the session image has no launcher for Gunter")
		}
		m.setState(StateFailed, msg)
		return fmt.Errorf("brine-launch app: %s", msg)
	}
	return nil
}

// waitHealthy waits for Gunter to answer.
//
// A Gunter that died as it started is run again: on macOS a container can
// see bridge.json cut short for a moment after it is replaced, and Gunter
// rightly refuses it.
func (m *Manager) waitHealthy(ctx context.Context, secrets map[string]string) error {
	deadline := time.Now().Add(m.cfg.HealthTimeout)
	relaunch := time.Now().Add(relaunchEvery)
	for {
		if m.checkHealth(ctx) {
			m.setState(StateReady, "")
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			msg := ""
			m.mu.Lock()
			if m.health != nil && m.health.PolicyError != "" {
				msg = m.health.PolicyError
			}
			m.mu.Unlock()
			m.setState(StateUnreachable, msg)
			return ErrDenied
		}
		if time.Now().After(relaunch) {
			// Nothing happens when it is still running.
			if err := m.launch(ctx, secrets, false); err != nil {
				return err
			}
			relaunch = time.Now().Add(relaunchEvery)
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// stop stops Gunter's container (turned off). Its home stays.
func (m *Manager) stop(ctx context.Context) {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if m.cfg.Backend != nil {
		if st, _ := m.lookup(ctx); st != "" {
			_ = m.cfg.Backend.Remove(ctx, m.Container())
		}
	}
	_ = os.Remove(m.markFile())
	if m.Installed() {
		m.setState(StateOff, "")
	} else {
		m.setState(StateAbsent, "")
	}
}

// Restart makes Gunter again (the person asked).
func (m *Manager) Restart(ctx context.Context) error {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if m.cfg.Backend != nil {
		_ = m.cfg.Backend.Remove(ctx, m.Container())
	}
	_ = os.Remove(m.markFile())
	return m.startLocked(ctx)
}

// Remove removes Gunter: its container, its binary and, unless keepData,
// its home (policy, pins, log, findings).
func (m *Manager) Remove(ctx context.Context, keepData bool) error {
	m.Cancel()
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if m.cfg.Backend != nil {
		if err := m.cfg.Backend.Remove(ctx, m.Container()); err != nil && !gone(err) {
			return err
		}
	}
	_ = os.Remove(m.markFile())
	if m.cfg.EnvBin == "" {
		for _, f := range []string{"gunter", "VERSION"} {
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
	_ = m.cfg.Settings.SetSetting(ctx, SettingEnabled, "false")
	m.mu.Lock()
	m.job = nil
	m.mu.Unlock()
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

// removeAll deletes a home whose files the container user may have made
// read-only.
func removeAll(dir string) error {
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// Run keeps Gunter as it should be while Brine runs: started when it is on
// (after Brine starts, or when its container fell), its health watched.
// The approvals and requests loops run beside it (Forward, Serve).
func (m *Manager) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	m.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.tick(ctx)
		}
	}
}

func (m *Manager) tick(ctx context.Context) {
	if !m.Enabled(ctx) || !m.Installed() || m.starting.Load() {
		return
	}
	switch m.getState() {
	case StateOldImage:
		return
	case StateReady:
		if m.checkHealth(ctx) {
			return
		}
	}
	m.Start()
}
