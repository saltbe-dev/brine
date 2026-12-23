// Package orch is Brine's orchestrator side: the MCP server other agents (and
// the built-in Brine agent) use to drive sessions, the autonomy policy that
// decides which of their actions need the user's approval, and the audit log.
package orch

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/LucasUltremare/brine/internal/events"
	"github.com/LucasUltremare/brine/internal/store"
)

// Mode is how much the orchestrator may do without asking.
type Mode string

// Autonomy modes.
const (
	ModeAsk       Mode = "ask"       // every action that changes something asks
	ModeAssist    Mode = "assist"    // starting and typing are free; stopping, publishing ask
	ModeAutopilot Mode = "autopilot" // only the hard limits ask
)

// Setting keys.
const (
	SettingMode = "agent.autonomy"
	// SettingDefaultPush + project id: "1" lets publish_branch push to the
	// default branch like any other branch.
	SettingDefaultPush = "agent.default_push."
	// SettingProjectRule + project id: the project's rules, as JSON
	// (ProjectRule). Missing or empty = the default rule.
	SettingProjectRule = "agent.project_rule."
	// SettingAutopilotSince and SettingAutopilotUntil: Autopilot's run
	// window, in Unix milliseconds (until is "" while it runs).
	SettingAutopilotSince = "agent.autopilot_since"
	SettingAutopilotUntil = "agent.autopilot_until"
)

// Risk classes an action.
type Risk int

// Risks, from harmless to always gated.
const (
	RiskRead   Risk = iota // never asks
	RiskAct                // asks in "ask"
	RiskChange             // asks in "ask" and "assist"
	RiskAlways             // hard limit: always asks
)

// Event types.
const (
	EventApprovalRequested = "approval.requested"
	EventApprovalDecided   = "approval.decided"
	EventAudit             = "audit.added"
)

// Errors returned by the gate.
var (
	ErrDenied = errors.New("the user denied this action")
)

// PendingError says an approval is still open.
type PendingError struct{ ID string }

func (e *PendingError) Error() string {
	return "waiting for the user's approval (" + e.ID + "): ask them to approve it in Brine, then call this tool again with the same arguments"
}

// Gate applies the autonomy policy and records every decision.
type Gate struct {
	St  *store.Store
	Pub events.Publisher
	// Wait is how long a call blocks for the user's answer before it
	// returns a PendingError (default 100s, under most MCP client timeouts).
	Wait time.Duration

	mu      sync.Mutex
	waiters map[string][]chan struct{}
}

// Mode reads the autonomy mode (default assist).
func (g *Gate) Mode(ctx context.Context) Mode {
	v, _, _ := g.St.Setting(ctx, SettingMode)
	switch Mode(v) {
	case ModeAsk, ModeAutopilot:
		return Mode(v)
	}
	return ModeAssist
}

// SetMode changes the autonomy mode. Turning Autopilot on opens its run
// window; leaving it closes the window.
func (g *Gate) SetMode(ctx context.Context, m Mode, by string) error {
	switch m {
	case ModeAsk, ModeAssist, ModeAutopilot:
	default:
		return fmt.Errorf("unknown mode %q", m)
	}
	prev := g.Mode(ctx)
	if err := g.St.SetSetting(ctx, SettingMode, string(m)); err != nil {
		return err
	}
	now := strconv.FormatInt(time.Now().UnixMilli(), 10)
	switch {
	case m == ModeAutopilot && prev != ModeAutopilot:
		_ = g.St.SetSetting(ctx, SettingAutopilotSince, now)
		_ = g.St.SetSetting(ctx, SettingAutopilotUntil, "")
	case m != ModeAutopilot && prev == ModeAutopilot:
		_ = g.St.SetSetting(ctx, SettingAutopilotUntil, now)
	}
	g.Audit(ctx, store.AuditEntry{Actor: by, Action: "set_autonomy", Target: string(m), Outcome: "ok"})
	return nil
}

// RunWindow is Autopilot's last run: since when, and until when (zero while
// it runs, or when it never ran).
type RunWindow struct {
	Since time.Time
	Until time.Time
}

// Window reads Autopilot's run window.
func (g *Gate) Window(ctx context.Context) RunWindow {
	at := func(key string) time.Time {
		v, _, _ := g.St.Setting(ctx, key)
		ms, err := strconv.ParseInt(v, 10, 64)
		if err != nil || ms <= 0 {
			return time.Time{}
		}
		return time.UnixMilli(ms)
	}
	return RunWindow{Since: at(SettingAutopilotSince), Until: at(SettingAutopilotUntil)}
}

// Needs reports whether an action of this risk asks in the current mode.
func Needs(m Mode, r Risk) bool {
	switch r {
	case RiskAlways:
		return true
	case RiskChange:
		return m != ModeAutopilot
	case RiskAct:
		return m == ModeAsk
	}
	return false
}

// Audit appends to the log and announces it.
func (g *Gate) Audit(ctx context.Context, e store.AuditEntry) {
	if e.At.IsZero() {
		e.At = time.Now()
	}
	if len(e.Detail) > 2000 {
		e.Detail = e.Detail[:2000] + "…"
	}
	id, err := g.St.AddAudit(context.WithoutCancel(ctx), e)
	if err == nil && g.Pub != nil {
		e.ID = id
		g.Pub.Publish(EventAudit, e)
	}
}

// Request is one action asking to pass the gate.
type Request struct {
	Actor   string
	Action  string
	Target  string
	Summary string // what the user reads before approving
	Risk    Risk
	Args    any // hashed: the approval covers exactly these arguments
	// Scope, when set, applies the project's rules (ProjectRule) first.
	Scope *Scope
	// Kind and Step go on the audit entry of the action (store.Kind*).
	Kind string
	Step int
}

// Scope is the project a request starts a session in.
type Scope struct {
	ProjectID string
	Project   string // name, for messages
	// Running counts the sessions the orchestrator started in the project
	// that are still active.
	Running int
}

func argsHash(action string, args any) string {
	b, _ := json.Marshal(args)
	sum := sha256.Sum256(append([]byte(action+"\x00"), b...))
	return hex.EncodeToString(sum[:])
}

func newApprovalID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "ap-" + hex.EncodeToString(b)
}

// Check lets the action through, or asks the user and waits for the answer.
// It returns how it passed: "auto" or "approved".
func (g *Gate) Check(ctx context.Context, r Request) (string, error) {
	if sc := r.Scope; sc != nil {
		rule, err := g.CheckProject(ctx, sc.ProjectID, sc.Project, sc.Running)
		if err != nil {
			return "", err
		}
		if rule.Sessions == AccessAsk {
			r.Risk = max(r.Risk, RiskAlways)
		}
	}
	if !Needs(g.Mode(ctx), r.Risk) {
		return "auto", nil
	}
	h := argsHash(r.Action, r.Args)
	a, err := g.St.OpenApproval(ctx, h)
	if errors.Is(err, store.ErrNotFound) {
		// A denial stands for a minute: asking again at once is refused.
		if last, err := g.St.LastApproval(ctx, h); err == nil && last.Status == store.ApprovalDenied &&
			last.DecidedAt != nil && time.Since(*last.DecidedAt) < time.Minute {
			return "", ErrDenied
		}
		a = store.Approval{ID: newApprovalID(), Actor: r.Actor, Action: r.Action, Target: r.Target,
			Summary: r.Summary, ArgsHash: h, Status: store.ApprovalPending, CreatedAt: time.Now()}
		if err := g.St.AddApproval(ctx, a); err != nil {
			return "", err
		}
		g.Audit(ctx, store.AuditEntry{Actor: r.Actor, Action: r.Action, Target: r.Target, Detail: r.Summary, Outcome: "approval requested " + a.ID})
		if g.Pub != nil {
			g.Pub.Publish(EventApprovalRequested, a)
		}
	} else if err != nil {
		return "", err
	}
	wait := g.Wait
	if wait <= 0 {
		wait = 100 * time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		cur, err := g.St.Approval(ctx, a.ID)
		if err != nil {
			return "", err
		}
		switch cur.Status {
		case store.ApprovalApproved:
			if err := g.St.UseApproval(ctx, a.ID, time.Now()); err != nil {
				return "", fmt.Errorf("already done: an identical call waiting for the same approval (%s) carried it out", a.ID)
			}
			return "approved", nil
		case store.ApprovalDenied:
			return "", ErrDenied
		case store.ApprovalExpired:
			return "", errors.New("the approval request expired; ask again if it is still needed")
		}
		left := time.Until(deadline)
		if left <= 0 {
			return "", &PendingError{ID: a.ID}
		}
		ch := g.subscribe(a.ID)
		t := time.NewTimer(min(left, 5*time.Second))
		select {
		case <-ctx.Done():
			t.Stop()
			g.unsubscribe(a.ID, ch)
			return "", ctx.Err()
		case <-ch:
		case <-t.C:
		}
		t.Stop()
		g.unsubscribe(a.ID, ch)
	}
}

// Decide approves or denies a pending approval (the user, from the UI or CLI).
func (g *Gate) Decide(ctx context.Context, id string, approve bool, by string) (store.Approval, error) {
	status := store.ApprovalDenied
	if approve {
		status = store.ApprovalApproved
	}
	if err := g.St.DecideApproval(ctx, id, status, by, time.Now()); err != nil {
		return store.Approval{}, err
	}
	a, err := g.St.Approval(ctx, id)
	if err != nil {
		return a, err
	}
	g.Audit(ctx, store.AuditEntry{Actor: by, Action: map[bool]string{true: "approve", false: "deny"}[approve],
		Target: a.Action + " " + a.Target, Detail: a.Summary, Outcome: a.ID})
	if g.Pub != nil {
		g.Pub.Publish(EventApprovalDecided, a)
	}
	g.wake(id)
	return a, nil
}

// Outside is an approval asked from outside Brine (Gunter's held calls): it
// always asks, whatever the autonomy mode, covers one call once, and stops
// waiting at Deadline.
type Outside struct {
	// Key identifies the call (its id where it comes from): one approval per key.
	Key     string
	Actor   string
	Action  string
	Target  string
	Summary string
	// Untrusted is text from outside Brine, shown as plain text only.
	Untrusted string
	Deadline  time.Time
}

// Ask puts an outside request in the approvals and waits for the user until
// its deadline. No answer by then is a denial: the approval is marked
// expired and approved is false with err nil. err is set only when the
// approval could not be asked or ctx ended first.
func (g *Gate) Ask(ctx context.Context, o Outside) (approved bool, by string, err error) {
	if o.Deadline.IsZero() || !time.Now().Before(o.Deadline) {
		return false, "", errors.New("the request has expired")
	}
	h := argsHash("outside:"+o.Actor, o.Key)
	a, err := g.St.OpenApproval(ctx, h)
	if errors.Is(err, store.ErrNotFound) {
		dl := o.Deadline
		if len(o.Untrusted) > 4000 {
			o.Untrusted = o.Untrusted[:4000] + "…"
		}
		a = store.Approval{ID: newApprovalID(), Actor: o.Actor, Action: o.Action, Target: o.Target,
			Summary: o.Summary, ArgsHash: h, Status: store.ApprovalPending, CreatedAt: time.Now(), ExpiresAt: &dl, Untrusted: o.Untrusted}
		if err := g.St.AddApproval(ctx, a); err != nil {
			return false, "", err
		}
		g.Audit(ctx, store.AuditEntry{Actor: o.Actor, Action: o.Action, Target: o.Target, Detail: o.Summary, Outcome: "approval requested " + a.ID})
		if g.Pub != nil {
			g.Pub.Publish(EventApprovalRequested, a)
		}
	} else if err != nil {
		return false, "", err
	}
	for {
		cur, err := g.St.Approval(ctx, a.ID)
		if err != nil {
			return false, "", err
		}
		switch cur.Status {
		case store.ApprovalApproved:
			_ = g.St.UseApproval(ctx, a.ID, time.Now())
			return true, cur.DecidedBy, nil
		case store.ApprovalDenied:
			return false, cur.DecidedBy, nil
		case store.ApprovalExpired:
			return false, "", nil
		}
		left := time.Until(o.Deadline)
		if left <= 0 {
			err := g.St.DecideApproval(context.WithoutCancel(ctx), a.ID, store.ApprovalExpired, "", time.Now())
			switch {
			case err == nil:
				if exp, err := g.St.Approval(context.WithoutCancel(ctx), a.ID); err == nil && g.Pub != nil {
					g.Pub.Publish(EventApprovalDecided, exp)
				}
			case !errors.Is(err, store.ErrNotFound): // ErrNotFound: an answer came first
				return false, "", err
			}
			continue // read what it is now
		}
		ch := g.subscribe(a.ID)
		t := time.NewTimer(min(left, 5*time.Second))
		select {
		case <-ctx.Done():
			t.Stop()
			g.unsubscribe(a.ID, ch)
			return false, "", ctx.Err()
		case <-ch:
		case <-t.C:
		}
		t.Stop()
		g.unsubscribe(a.ID, ch)
	}
}

// Expire closes pending approvals older than maxAge.
func (g *Gate) Expire(ctx context.Context, maxAge time.Duration) {
	_, _ = g.St.ExpireApprovals(ctx, time.Now().Add(-maxAge))
}

func (g *Gate) subscribe(id string) chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.waiters == nil {
		g.waiters = map[string][]chan struct{}{}
	}
	ch := make(chan struct{}, 1)
	g.waiters[id] = append(g.waiters[id], ch)
	return ch
}

func (g *Gate) unsubscribe(id string, ch chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	list := g.waiters[id]
	for i, c := range list {
		if c == ch {
			g.waiters[id] = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(g.waiters[id]) == 0 {
		delete(g.waiters, id)
	}
}

func (g *Gate) wake(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, ch := range g.waiters[id] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Access says whether the orchestrator may start sessions in a project.
type Access string

// Project access levels.
const (
	AccessAllow Access = "allow" // default: the autonomy mode decides
	AccessAsk   Access = "ask"   // always asks, even on Autopilot
	AccessNever Access = "never" // refused
)

// MaxRunningLimit bounds ProjectRule.MaxRunning.
const MaxRunningLimit = 50

// ProjectRule is what the orchestrator may do in one project on its own.
// The zero value (and a missing setting) is the default: no extra limit.
type ProjectRule struct {
	Sessions   Access `json:"sessions"`
	MaxRunning int    `json:"max_running"` // sessions it started, active at once; 0 = no cap
}

// IsDefault reports whether the rule changes nothing.
func (r ProjectRule) IsDefault() bool {
	return (r.Sessions == "" || r.Sessions == AccessAllow) && r.MaxRunning == 0
}

// Validate checks the rule and fills in the default access.
func (r *ProjectRule) Validate() error {
	switch r.Sessions {
	case "":
		r.Sessions = AccessAllow
	case AccessAllow, AccessAsk, AccessNever:
	default:
		return fmt.Errorf("sessions must be allow, ask or never, not %q", r.Sessions)
	}
	if r.MaxRunning < 0 || r.MaxRunning > MaxRunningLimit {
		return fmt.Errorf("max_running must be 0 (no cap) to %d", MaxRunningLimit)
	}
	return nil
}

// ProjectRule reads a project's rule. An unreadable rule asks: it fails
// closed rather than open.
func (g *Gate) ProjectRule(ctx context.Context, projectID string) ProjectRule {
	def := ProjectRule{Sessions: AccessAllow}
	v, ok, err := g.St.Setting(ctx, SettingProjectRule+projectID)
	if err != nil {
		return ProjectRule{Sessions: AccessAsk}
	}
	if !ok || v == "" {
		return def
	}
	var r ProjectRule
	if json.Unmarshal([]byte(v), &r) != nil || r.Validate() != nil {
		return ProjectRule{Sessions: AccessAsk}
	}
	return r
}

// SetProjectRule stores a project's rule and audits the change.
func (g *Gate) SetProjectRule(ctx context.Context, projectID, project string, r ProjectRule, by string) error {
	if err := r.Validate(); err != nil {
		return err
	}
	v := ""
	if !r.IsDefault() {
		b, _ := json.Marshal(r)
		v = string(b)
	}
	if err := g.St.SetSetting(ctx, SettingProjectRule+projectID, v); err != nil {
		return err
	}
	g.Audit(ctx, store.AuditEntry{Actor: by, Action: "set_project_rule", Target: project, Detail: r.String(), Outcome: "ok"})
	return nil
}

func (r ProjectRule) String() string {
	s := "sessions: " + string(r.Sessions) + ", max running: "
	if r.MaxRunning == 0 {
		return s + "no cap"
	}
	return s + strconv.Itoa(r.MaxRunning)
}

// RuleError is a request a project's rule refuses outright.
type RuleError struct{ Msg string }

func (e *RuleError) Error() string { return e.Msg }

// CheckProject applies a project's rule to starting one more session there,
// with running sessions already started by the orchestrator. It returns the
// rule, or a *RuleError when the rule refuses.
func (g *Gate) CheckProject(ctx context.Context, projectID, project string, running int) (ProjectRule, error) {
	r := g.ProjectRule(ctx, projectID)
	if r.Sessions == AccessNever {
		return r, &RuleError{fmt.Sprintf("Brine may not start sessions in project %q: the user set it to Never in Settings → Brine agent. Ask the user to start it themselves or to change the rule.", project)}
	}
	if r.MaxRunning > 0 && running >= r.MaxRunning {
		return r, &RuleError{fmt.Sprintf("project %q allows at most %d session(s) started by Brine at once, and %d are running. Stop or trash one first (or ask the user to raise the limit in Settings → Brine agent).", project, r.MaxRunning, running)}
	}
	return r, nil
}
