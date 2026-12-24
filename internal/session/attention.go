package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/paths"
	"github.com/LucasUltremare/brine/internal/store"
)

// Attention says what a running CLI is doing, as reported by its hooks
// (brine-launch event, inside the container).
const (
	AttentionWorking = "working"
	AttentionWaiting = "waiting" // asks the user something
	AttentionDone    = "done"    // finished its turn
)

// EventSessionAttention fires when a session's attention changes, for
// notifications. Data: AttentionEvent.
const EventSessionAttention = "session.attention"

// AttentionEvent is the data of EventSessionAttention.
type AttentionEvent struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Project string    `json:"project"`
	CLI     string    `json:"cli"`
	State   string    `json:"state"`
	At      time.Time `json:"at"`
	// CreatedBy is who started the session ("task": its task sends its own
	// notifications).
	CreatedBy string `json:"created_by,omitempty"`
	// Activity: what it waits on or does (nil when unknown).
	Activity *Activity `json:"activity,omitempty"`
}

type attnEntry struct {
	state    string
	at       time.Time
	mtime    time.Time // of the file this came from
	activity Activity
}

// Activity is what a CLI is doing, or asking permission for: the tool and
// its main argument (a command, a file), from its hooks.
type Activity struct {
	Tool   string `json:"tool"`
	Detail string `json:"detail,omitempty"`
}

type attention struct {
	mu sync.Mutex
	m  map[string]attnEntry
	// waiters are woken on every change (wait_for_session).
	waiters map[chan struct{}]bool
}

func (a *attention) get(id string) (attnEntry, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, ok := a.m[id]
	return e, ok
}

func (a *attention) set(id string, e attnEntry) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.m == nil {
		a.m = map[string]attnEntry{}
	}
	a.m[id] = e
	for ch := range a.waiters {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (a *attention) drop(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.m, id)
}

func (a *attention) subscribe() (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	a.mu.Lock()
	if a.waiters == nil {
		a.waiters = map[chan struct{}]bool{}
	}
	a.waiters[ch] = true
	a.mu.Unlock()
	return ch, func() {
		a.mu.Lock()
		delete(a.waiters, ch)
		a.mu.Unlock()
	}
}

func (m *Manager) attentionFile(id string) string {
	return filepath.Join(paths.SessionDir(m.cfg.DataDir, id), "home", ".brine", "attention")
}

func (m *Manager) activityFile(id string) string {
	return filepath.Join(paths.SessionDir(m.cfg.DataDir, id), "home", ".brine", "activity")
}

// readSmall reads a small regular file the container wrote, without
// following links (the container owns that folder).
func readSmall(p string, max int64) ([]byte, os.FileInfo, bool) {
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > max {
		return nil, nil, false
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, false
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, max))
	return b, fi, true
}

// readActivity reads the activity line ("<tool>\t<detail>"); anything odd
// reads as none.
func readActivity(p string) Activity {
	b, _, ok := readSmall(p, 512)
	if !ok {
		return Activity{}
	}
	line, _, _ := strings.Cut(string(b), "\n")
	tool, detail, _ := strings.Cut(line, "\t")
	return Activity{Tool: printable(tool, 40), Detail: printable(detail, 240)}
}

// printable keeps the printable characters of s, at most n bytes of them.
func printable(s string, n int) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\t' || r == '\n' || r == '\r' {
			r = ' '
		}
		if !unicode.IsPrint(r) {
			continue
		}
		if b.Len()+len(string(r)) > n {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// readAttention reads the state file a container wrote. The container owns
// that folder, so the file is opened without following links and only a
// known word is accepted.
func readAttention(p string) (string, time.Time, time.Time, bool) {
	b, fi, ok := readSmall(p, 64)
	if !ok {
		return "", time.Time{}, time.Time{}, false
	}
	fields := strings.Fields(string(b))
	if len(fields) != 2 {
		return "", time.Time{}, time.Time{}, false
	}
	switch fields[0] {
	case AttentionWorking, AttentionWaiting, AttentionDone:
	default:
		return "", time.Time{}, time.Time{}, false
	}
	at := fi.ModTime()
	if ms, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
		if t := time.UnixMilli(ms); t.Before(time.Now().Add(time.Minute)) {
			at = t
		}
	}
	return fields[0], at, fi.ModTime(), true
}

// Activity returns what a session's CLI is doing or asking about (zero when
// unknown).
func (m *Manager) Activity(id string) Activity {
	e, _ := m.attn.get(id)
	return e.activity
}

// Attention returns a session's current attention ("" when unknown).
func (m *Manager) Attention(id string) (string, time.Time) {
	e, ok := m.attn.get(id)
	if !ok {
		return "", time.Time{}
	}
	return e.state, e.at
}

// MarkInput is called when someone submits input to a session (Enter in a
// terminal, send_input). A CLI that was done or waiting is working again;
// Codex has no hook for this.
func (m *Manager) MarkInput(ctx context.Context, x store.Session) {
	e, ok := m.attn.get(x.ID)
	if !ok || e.state == AttentionWorking {
		return
	}
	m.changeAttention(ctx, x, attnEntry{state: AttentionWorking, at: time.Now(), mtime: e.mtime, activity: e.activity})
}

func (m *Manager) changeAttention(ctx context.Context, x store.Session, e attnEntry) {
	old, _ := m.attn.get(x.ID)
	m.attn.set(x.ID, e)
	if old.state == e.state {
		if old.activity != e.activity {
			m.emit(ctx, x)
		}
		return
	}
	m.emit(ctx, x)
	if m.events != nil {
		v := AttentionEvent{ID: x.ID, Name: x.Name, CLI: x.CLI, State: e.state, At: e.at, CreatedBy: x.CreatedBy}
		if e.activity.Tool != "" && e.state != AttentionDone {
			a := e.activity
			v.Activity = &a
		}
		if p, err := m.st.Project(ctx, x.ProjectID); err == nil {
			v.Project = p.Name
		}
		m.events.Publish(EventSessionAttention, v)
	}
}

// pollAttention checks every running session's state file once.
func (m *Manager) pollAttention(ctx context.Context) {
	sessions, err := m.st.Sessions(ctx, false)
	if err != nil {
		return
	}
	for _, x := range sessions {
		if x.Status != store.StatusRunning {
			if _, ok := m.attn.get(x.ID); ok {
				m.attn.drop(x.ID)
			}
			continue
		}
		if m.isMachine(ctx, x) {
			// Brine's machine runs the chat's CLI turn by turn, non-interactively,
			// and nobody answers there: a failed turn (signed out, usage limit)
			// must not leave it "waiting for you". The chat shows its own errors.
			if _, ok := m.attn.get(x.ID); ok {
				m.attn.drop(x.ID)
				m.emit(ctx, x)
			}
			continue
		}
		cur, known := m.attn.get(x.ID)
		fi, err := os.Lstat(m.attentionFile(x.ID))
		if err != nil {
			if known && !cur.mtime.IsZero() {
				// The file went away: the CLI was restarted.
				m.attn.drop(x.ID)
				m.emit(ctx, x)
			}
			continue
		}
		if known && fi.ModTime().Equal(cur.mtime) {
			continue
		}
		state, at, mtime, ok := readAttention(m.attentionFile(x.ID))
		if !ok {
			continue
		}
		m.changeAttention(ctx, x, attnEntry{state: state, at: at, mtime: mtime, activity: readActivity(m.activityFile(x.ID))})
	}
}

// WatchAttention polls session state files until ctx ends.
func (m *Manager) WatchAttention(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		m.pollAttention(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// WaitAttention blocks until the session is done or waiting (or stopped),
// or until timeout. It returns the last state seen.
func (m *Manager) WaitAttention(ctx context.Context, id string, timeout time.Duration) (string, error) {
	ch, cancel := m.attn.subscribe()
	defer cancel()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		x, err := m.st.Session(ctx, id)
		if err != nil {
			return "", err
		}
		if x.Status != store.StatusRunning {
			return x.Status, nil
		}
		st, _ := m.Attention(x.ID)
		if st == AttentionDone || st == AttentionWaiting {
			return st, nil
		}
		select {
		case <-ctx.Done():
			return st, ctx.Err()
		case <-deadline.C:
			return st, nil
		case <-ch:
		case <-time.After(2 * time.Second):
		}
	}
}

// ---------- orchestrator input and take-over ----------

// ErrTakenOver is returned to the orchestrator while the user drives a session.
var ErrTakenOver = errors.New("the user has taken over this session; ask them to hand it back")

// SendInput pastes text into a session's CLI and then presses keys (tmux key
// names, e.g. Enter, Escape, C-c). byAgent input is refused while the user has
// taken the session over.
func (m *Manager) SendInput(ctx context.Context, idOrName, text string, keys []string, byAgent bool) error {
	x, err := m.st.Session(ctx, idOrName)
	if err != nil {
		return err
	}
	if x.Status != store.StatusRunning {
		return fmt.Errorf("%w: session is %s", ErrConflict, x.Status)
	}
	if byAgent && m.TakenOver(x.ID) {
		return ErrTakenOver
	}
	argv := []string{"brine-launch", "send"}
	for _, k := range keys {
		argv = append(argv, "--key", k)
	}
	r, err := m.be.Exec(ctx, x.ContainerName, argv, env.ExecOpts{Stdin: strings.NewReader(text), Timeout: 30 * time.Second})
	if err != nil {
		return err
	}
	if r.Code != 0 {
		return fmt.Errorf("%w: %s", ErrBadRequest, strings.TrimSpace(string(r.Stderr)))
	}
	for _, k := range keys {
		if k == "Enter" {
			m.MarkInput(ctx, x)
			break
		}
	}
	return nil
}

// TakenOver reports whether the user has taken a session over from the
// orchestrator.
func (m *Manager) TakenOver(id string) bool {
	m.takeMu.Lock()
	defer m.takeMu.Unlock()
	return m.taken[id]
}

// SetTakenOver takes a session over (on) or hands it back (off).
func (m *Manager) SetTakenOver(ctx context.Context, idOrName string, on bool) (store.Session, error) {
	x, err := m.st.Session(ctx, idOrName)
	if err != nil {
		return x, err
	}
	m.takeMu.Lock()
	if m.taken == nil {
		m.taken = map[string]bool{}
	}
	if on {
		m.taken[x.ID] = true
	} else {
		delete(m.taken, x.ID)
	}
	m.takeMu.Unlock()
	m.emit(ctx, x)
	return x, nil
}
