package vicent

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

// The bridge between a session and Vicent (docs/vicent-tab.md, "The
// bridge"): "Open in Vicent" sends a copy of a session's site to Vicent, and
// "Send to Brine" brings Vicent's commits back through a review the person
// accepts. Brine never touches Vicent's home and never runs git on this
// computer: the session's side runs in its container (internal/session,
// bridge.go), Vicent's behind its /api/brine.

// Sessions is what the bridge needs of sessions (internal/session).
type Sessions interface {
	Get(ctx context.Context, idOrName string) (store.Session, error)
	// Workspace is a running session's clone.
	Workspace(ctx context.Context, idOrName string) (session.Workspace, error)
	// Working reports whether the session's agent is at work.
	Working(id string) bool
	// Tell types a message into the session's CLI.
	Tell(ctx context.Context, id, text string) error
	// Wake resumes a paused session, or starts a stopped one.
	Wake(ctx context.Context, id string) error
}

// Bridge runs the bridge.
type Bridge struct {
	M        *Manager
	Sessions Sessions
	// Dial reaches Vicent's interface port in its container
	// (preview.Service.DialApp).
	Dial func(ctx context.Context) (net.Conn, error)
	// Dir finds the app's folder in a session for a preview port (0: its
	// first web server); "" is the repository's root.
	Dir func(ctx context.Context, x store.Session, port int) string
	// Audit records what was done; Notify pushes to the devices that can
	// act; Publish sends events to the UI.
	Audit   func(ctx context.Context, e store.AuditEntry)
	Notify  func(ctx context.Context, title, body, url string)
	Publish func(typ string, data any)
	Log     *slog.Logger
	// ReadyTimeout bounds the wait for Vicent to start (default 3 minutes).
	ReadyTimeout time.Duration
	// Tunnels reach the session's ports (tunnel.go); TunnelEvery is how
	// often its list and life are checked (default 5 s).
	Tunnels     TunnelHooks
	TunnelEvery time.Duration
	// Cookies are the person's own for a session's port, as their preview
	// last sent them (preview.Service.CookiesFor), for pictures of pages
	// behind a sign-in. They go to the session's container only.
	Cookies func(session string, port int) string
	// Refs reach the repositories sent as references (references.go).
	Refs RefHooks

	mu      sync.Mutex
	reviews map[string]*Pending // by project
	tunnels map[string]*tunnel  // by project
	kick    chan struct{}       // RunCLIs
	stillMu sync.Mutex
	stills  map[string]*stillState // by link (stills.go)
	linkMu  sync.Mutex             // the stored links
}

// Events.
const (
	// EventBridge is a step of an open or a review: {session, op, step, error}.
	EventBridge = "vicent.bridge"
	// EventReview says a review is waiting, or ended: Pending, or {project, state}.
	EventReview = "vicent.review"
)

// settingLinks stores the links (JSON map of link id to Link).
const settingLinks = "vicent.links"

// Link ties a session and one of its apps to a Vicent project.
type Link struct {
	ID      string `json:"id"`
	Session string `json:"session"` // its id
	Dir     string `json:"dir"`
	Project string `json:"project"`
	// Base is the commit both sides share: the snapshot sent, then the last
	// head accepted.
	Base string    `json:"base"`
	At   time.Time `json:"at"`
	// Accepted is the last acceptance, while it can be undone.
	Accepted *Accepted `json:"accepted,omitempty"`
	// Unconfirmed is a head accepted that Vicent was not told of yet;
	// Undone one whose undoing Vicent was not told of yet.
	Unconfirmed string `json:"unconfirmed,omitempty"`
	Undone      string `json:"undone,omitempty"`
	// DevPort is the session's dev server, left out of the tunnel.
	DevPort int `json:"dev_port,omitempty"`
	// Settings is the person's answer to using the app's .env settings in
	// Vicent: "yes", "no", or "" (not asked yet). Never the values.
	Settings string `json:"settings,omitempty"`
}

// Accepted is changes from Vicent that went into the session.
type Accepted struct {
	Base   string    `json:"base"`
	Head   string    `json:"head"`
	Commit string    `json:"commit"`
	Files  int       `json:"files"`
	At     time.Time `json:"at"`
}

// Pending is a review waiting for the person.
type Pending struct {
	Project     string       `json:"project"`
	Session     string       `json:"session"`
	SessionName string       `json:"session_name"`
	Base        string       `json:"base"`
	Head        string       `json:"head"`
	Diff        session.Diff `json:"diff"`
	Conflicts   []string     `json:"conflicts"`
	// Uncommitted: Vicent's changes cannot be told apart from the session's
	// own uncommitted edits: accepting leaves everything in the work tree,
	// with no commit.
	Uncommitted bool `json:"uncommitted"`
	// Working: the session's agent is at work; accepting waits for it.
	Working bool `json:"working"`
	// By the agent (a proposal) or the person (Send to Brine).
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// Errors of the bridge.
var (
	ErrNotInstalled  = errors.New("Vicent is not installed")
	ErrNoLink        = errors.New("this session has nothing open in Vicent: open it in Vicent first")
	ErrNothingNew    = errors.New("there is nothing new in Vicent to bring back")
	ErrAgentWorking  = errors.New("the session's agent is working: bring the changes in when it finishes")
	ErrReviewChanged = errors.New("Vicent's changes moved on since this review: review them again")
	ErrNoReview      = errors.New("there is no review waiting for this project")
	ErrNothingToUndo = errors.New("there is nothing to undo")
)

// UnsentError: Vicent has changes not sent to the session; opening again
// would drop them.
type UnsentError struct {
	Project string   `json:"project"`
	Path    string   `json:"path"`
	Files   []string `json:"files"`
}

func (e *UnsentError) Error() string {
	return "Vicent has changes to this site that were not sent to the session: send them, or replace them with the session's code"
}

// SettingsQuestion: the app has .env settings and the person was not asked
// yet whether Vicent may use them. Names only, never values.
type SettingsQuestion struct {
	Files []session.SettingsFile `json:"files"`
}

func (e *SettingsQuestion) Error() string {
	return "use this app's settings in Vicent? They are given to its server while it is open, and are not saved there"
}

// SessionOffError: the session is paused or stopped; Open can start it.
type SessionOffError struct{ State string }

func (e *SessionOffError) Error() string {
	return "the session is " + e.State + ": start it to open its screens in Vicent"
}

// StartError: Vicent cannot start; State says why (no-account, no-memory…).
type StartError struct {
	State   string
	Message string
}

func (e *StartError) Error() string {
	switch e.State {
	case StateNoAccount:
		return "Vicent needs the Claude account connected in Brine"
	case StateNoMemory:
		return "this computer does not have enough free memory to start Vicent"
	case StateOldImage:
		return "the session image is older than this Brine: update Brine"
	}
	if e.Message != "" {
		return "Vicent could not start: " + e.Message
	}
	return "Vicent could not start"
}

var projectIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (b *Bridge) client() *client {
	return &client{dial: b.Dial, secret: b.M.Secret}
}

func (b *Bridge) publish(typ string, data any) {
	if b.Publish != nil {
		b.Publish(typ, data)
	}
}

func (b *Bridge) step(sessionID, op, step string, err error, project ...string) {
	d := map[string]string{"session": sessionID, "op": op, "step": step}
	if len(project) > 0 {
		d["project"] = project[0]
	}
	if err != nil {
		d["error"] = err.Error()
	}
	b.publish(EventBridge, d)
}

func (b *Bridge) audit(ctx context.Context, by, action, target, detail string, err error) {
	if b.Audit == nil {
		return
	}
	out := "ok"
	if err != nil {
		out = "failed: " + err.Error()
	}
	b.Audit(context.WithoutCancel(ctx), store.AuditEntry{Actor: by, Action: action, Target: target, Detail: detail, Outcome: out})
}

// ready wakes Vicent and waits until it answers.
func (b *Bridge) ready(ctx context.Context) error {
	if !b.M.Installed() {
		return ErrNotInstalled
	}
	wait := b.ReadyTimeout
	if wait == 0 {
		wait = 3 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		err := b.M.Wake(ctx)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrNotReady) {
			return err
		}
		st := b.M.Status(ctx)
		switch st.State {
		case StateNoAccount, StateNoMemory, StateOldImage, StateFailed:
			return &StartError{State: st.State, Message: st.Message}
		}
		select {
		case <-ctx.Done():
			return errors.New("Vicent took too long to start: try again")
		case <-time.After(time.Second):
		}
	}
}

// ---------- links

func (b *Bridge) links(ctx context.Context) map[string]*Link {
	out := map[string]*Link{}
	if b.M.cfg.Settings == nil {
		return out
	}
	v, _, _ := b.M.cfg.Settings.Setting(ctx, settingLinks)
	_ = json.Unmarshal([]byte(v), &out)
	return out
}

func (b *Bridge) saveLinks(ctx context.Context, ls map[string]*Link) error {
	if b.M.cfg.Settings == nil {
		return errors.New("no settings")
	}
	v, err := json.Marshal(ls)
	if err != nil {
		return err
	}
	return b.M.cfg.Settings.SetSetting(context.WithoutCancel(ctx), settingLinks, string(v))
}

// updateLink changes one stored link.
func (b *Bridge) updateLink(ctx context.Context, id string, fn func(l *Link)) (Link, error) {
	b.linkMu.Lock()
	defer b.linkMu.Unlock()
	ls := b.links(ctx)
	l := ls[id]
	if l == nil {
		l = &Link{ID: id}
		ls[id] = l
	}
	fn(l)
	return *l, b.saveLinks(ctx, ls)
}

// linkID is the opaque id of a session's app folder, stable across opens.
func (b *Bridge) linkID(sessionID, dir string) string {
	h := sha256.Sum256([]byte("brine-vicent-link\x00" + b.M.cfg.Instance + "\x00" + sessionID + "\x00" + dir))
	return hex.EncodeToString(h[:12])
}

// LinkFor is the link of a project.
func (b *Bridge) LinkFor(ctx context.Context, project string) (Link, bool) {
	b.linkMu.Lock()
	defer b.linkMu.Unlock()
	for _, l := range b.links(ctx) {
		if l.Project == project && project != "" {
			return *l, true
		}
	}
	return Link{}, false
}

// SessionLink is the latest link of a session.
func (b *Bridge) SessionLink(ctx context.Context, sessionID string) (Link, bool) {
	b.linkMu.Lock()
	defer b.linkMu.Unlock()
	var best *Link
	for _, l := range b.links(ctx) {
		if l.Session == sessionID && l.Project != "" && (best == nil || l.At.After(best.At)) {
			best = l
		}
	}
	if best == nil {
		return Link{}, false
	}
	return *best, true
}

// ---------- open

// OpenRequest opens a session's screens in Vicent.
type OpenRequest struct {
	Session string
	// Port is the preview's port: the app's folder comes from its server.
	Port int
	// Paths are the screens, the current one first.
	Paths []string
	// Replace drops changes Vicent did not send (the person confirmed).
	Replace bool
	// Settings answers the question about the app's .env settings ("yes",
	// "no"); "" keeps the earlier answer, or asks.
	Settings string
	// StartSession resumes or starts the session when it is off.
	StartSession bool
	// WithoutSettings opens without the app's settings when the person was
	// not asked yet, and leaves the question for them (by conversation).
	WithoutSettings bool
	By              string
}

// Opened is a copy open in Vicent.
type Opened struct {
	Project string   `json:"project"`
	Path    string   `json:"path"`
	Missing []string `json:"missing,omitempty"`
	Session string   `json:"session"`
	// Server: the session's own web server answers (else Vicent runs the
	// copy alone, and the session can be asked to start it).
	Server bool `json:"server"`
	// Stills: pictures of the screens sent, shown while Vicent prepares.
	Stills   int    `json:"stills"`
	Settings string `json:"settings,omitempty"`
	// SettingsAsked: the app has settings the person was not asked about;
	// it opened without them.
	SettingsAsked bool `json:"settings_unanswered,omitempty"`
}

// cleanPaths keeps paths on the site: "/…", no scheme or host, at most 20.
func cleanPaths(in []string) []string {
	var out []string
	for _, p := range in {
		p = strings.TrimSpace(p)
		if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "\\\r\n\t") || len(p) > 1000 ||
			strings.HasPrefix(p, "/__brine/") || slices.Contains(out, p) {
			continue
		}
		out = append(out, p)
		if len(out) == 20 {
			break
		}
	}
	if len(out) == 0 {
		out = []string{"/"}
	}
	return out
}

// Open sends a copy of a session's site to Vicent. With changes Vicent did
// not send, it returns an *UnsentError unless Replace.
func (b *Bridge) Open(ctx context.Context, r OpenRequest) (o Opened, err error) {
	x, err := b.Sessions.Get(ctx, r.Session)
	if err != nil {
		return o, err
	}
	defer func() {
		b.step(x.ID, "open", map[bool]string{true: "done", false: "failed"}[err == nil], err)
		var ue *UnsentError
		if !errors.As(err, &ue) {
			b.audit(ctx, r.By, "open_in_vicent", x.Name, strings.Join(cleanPaths(r.Paths), " "), err)
		}
	}()
	if x.Status != store.StatusRunning {
		if !r.StartSession {
			return o, &SessionOffError{State: x.Status}
		}
		b.step(x.ID, "open", "session", nil)
		if err := b.Sessions.Wake(ctx, x.ID); err != nil {
			return o, err
		}
	}
	ws, err := b.Sessions.Workspace(ctx, x.ID)
	if err != nil {
		return o, err
	}
	listening := b.tunnelPorts(ctx, x, 0)
	port := r.Port
	if port == 0 {
		port = likelyPort(listening)
	}
	o.Server = port != 0 && slices.Contains(listening, port)
	dir := ""
	if b.Dir != nil {
		dir = b.Dir(ctx, x, port)
	}
	if d, ok := session.CleanDir(dir); ok {
		dir = d
	} else {
		dir = ""
	}
	id := b.linkID(x.ID, dir)
	b.linkMu.Lock()
	prev := b.links(ctx)[id]
	b.linkMu.Unlock()
	// The app's settings: asked once per session and app, names only.
	answer := r.Settings
	if answer != "yes" && answer != "no" {
		answer = ""
		if prev != nil {
			answer = prev.Settings
		}
	}
	if answer == "" {
		if files, _, err := ws.Settings(ctx, dir); err == nil && len(files) > 0 {
			if !r.WithoutSettings {
				return o, &SettingsQuestion{Files: files}
			}
			o.SettingsAsked = true
		}
	}
	b.step(x.ID, "open", "starting", nil)
	if err := b.ready(ctx); err != nil {
		return o, err
	}
	c := b.client()
	if err := c.version(ctx); err != nil {
		return o, err
	}
	if prev != nil && prev.Project != "" && !r.Replace {
		// Ask before copying when Vicent holds unsent changes.
		if st, err := c.project(ctx, prev.Project); err == nil && st.Unsent.Files > 0 {
			return o, &UnsentError{Project: prev.Project, Path: "/p/" + prev.Project}
		}
	}
	b.step(x.ID, "open", "copying", nil)
	snap, err := ws.Snapshot(ctx, id)
	if errors.Is(err, session.ErrTooLarge) {
		return o, fmt.Errorf("this project is too large to open in Vicent: over %d MB without the files git ignores. Large files (videos, data) can go in .gitignore", session.MaxBundle>>20)
	}
	if err != nil {
		return o, err
	}
	meta := projectMeta{Link: id, Name: x.Name, Session: x.Name, Base: snap.Base, Dir: dir,
		Paths: cleanPaths(r.Paths), Missing: snap.Missing, Replace: r.Replace}
	if meta.Missing == nil {
		meta.Missing = []string{}
	}
	// Pictures go with the copy when they are ready at once; else the copy
	// opens first and they follow, frame by frame (fillStills).
	var extra []extraPart
	var pending chan []shot
	sent := map[string]bool{}
	if o.Server {
		b.step(x.ID, "open", "stills", nil)
		pending = make(chan []shot, 1)
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		cookie := b.cookies(x.ID, port)
		go func() {
			defer scancel()
			pending <- takeStills(sctx, ws, port, meta.Paths, cookie)
		}()
		select {
		case sh := <-pending:
			if z, n := zipStills(sh); n > 0 {
				extra = append(extra, extraPart{"stills", "application/zip", z})
				o.Stills = n
			}
			for _, s := range sh {
				sent[s.path] = true
			}
			pending = nil
		case <-time.After(stillWait):
		}
	}
	b.step(x.ID, "open", "sending", nil)
	got, code, err := c.create(ctx, meta, snap.Bundle, extra...)
	if err != nil {
		return o, err
	}
	if !projectIDRe.MatchString(got.ID) {
		return o, errors.New("Vicent answered with an unexpected project id")
	}
	if code == 409 {
		return o, &UnsentError{Project: got.ID, Path: "/p/" + got.ID, Files: cleanFiles(got.Files)}
	}
	l, err := b.updateLink(ctx, id, func(l *Link) {
		*l = Link{ID: id, Session: x.ID, Dir: dir, Project: got.ID, Base: snap.Base, At: time.Now(), DevPort: port, Settings: answer}
	})
	if err != nil {
		return o, err
	}
	b.dropReview(got.ID, "replaced")
	// Before the tunnel, whose ticks would fill the frames on their own.
	b.fillStills(l, &stillOpen{pre: pending, sent: sent})
	b.step(x.ID, "open", "tunnel", nil)
	b.startTunnel(l)
	// The site's API calls go through it: a moment for it, then on anyway.
	if b.Tunnels.Dial != nil {
		b.waitTunnel(ctx, got.ID, tunnelWait)
	}
	o.Project, o.Path, o.Missing, o.Session, o.Settings = got.ID, "/p/"+got.ID, snap.Missing, x.Name, answer
	return o, nil
}

// tunnelWait is how long opening waits for the tunnel; stillWait for the
// pictures, before the copy goes without them.
var (
	tunnelWait = 10 * time.Second
	stillWait  = 3 * time.Second
)

func cleanFiles(in []string) []string {
	out := []string{}
	for _, f := range in {
		f = strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return '�'
			}
			return r
		}, strings.ToValidUTF8(f, "�"))
		if len(f) > 300 {
			f = f[:300]
		}
		out = append(out, f)
		if len(out) == 200 {
			break
		}
	}
	return out
}

// ---------- back to the session

// Review fetches what Vicent changed in a project and compares it with the
// session's work. Nothing enters the session's code before Accept.
func (b *Bridge) Review(ctx context.Context, project, by string, start bool) (p *Pending, err error) {
	l, ok := b.LinkFor(ctx, project)
	if !ok {
		return nil, ErrNoLink
	}
	x, err := b.Sessions.Get(ctx, l.Session)
	if err != nil {
		return nil, err
	}
	defer func() {
		b.step(x.ID, "review", map[bool]string{true: "done", false: "failed"}[err == nil], err, project)
		b.audit(ctx, by, "review_from_vicent", x.Name, "", err)
	}()
	if err := b.sessionOn(ctx, x, start); err != nil {
		return nil, err
	}
	ws, err := b.Sessions.Workspace(ctx, x.ID)
	if err != nil {
		return nil, err
	}
	b.step(x.ID, "review", "starting", nil, project)
	if err := b.ready(ctx); err != nil {
		return nil, err
	}
	c := b.client()
	if err := c.version(ctx); err != nil {
		return nil, err
	}
	b.confirm(ctx, c, l)
	b.step(x.ID, "review", "reading", nil, project)
	bundle, head, err := c.bundle(ctx, project, session.MaxBundle)
	if err != nil {
		return nil, err
	}
	if bundle == nil || head == l.Base {
		return nil, ErrNothingNew
	}
	if !session.ValidObject(head) {
		return nil, errors.New("Vicent sent no valid head")
	}
	b.step(x.ID, "review", "comparing", nil, project)
	if err := ws.Fetch(ctx, l.ID, l.Base, head, bundle); err != nil {
		return nil, err
	}
	rv, err := ws.Review(ctx, l.Base, head)
	if err != nil {
		return nil, err
	}
	p = &Pending{Project: project, Session: x.ID, SessionName: x.Name, Base: l.Base, Head: head, Diff: rv.Diff,
		Conflicts: rv.Conflicts, Uncommitted: rv.Uncommitted, Working: b.Sessions.Working(x.ID), By: by, At: time.Now()}
	b.mu.Lock()
	if b.reviews == nil {
		b.reviews = map[string]*Pending{}
	}
	b.reviews[project] = p
	b.mu.Unlock()
	b.publish(EventReview, reviewEvent(p, "ready"))
	return p, nil
}

// reviewEvent is what the feed says of a review: no diff, only counts.
func reviewEvent(p *Pending, state string) map[string]any {
	return map[string]any{"project": p.Project, "session": p.Session, "session_name": p.SessionName,
		"files": p.Diff.Total, "conflicts": len(p.Conflicts), "by": p.By, "state": state}
}

// PendingReview is the review waiting for a project.
func (b *Bridge) PendingReview(project string) (*Pending, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.reviews[project]
	if ok {
		c := *p
		c.Working = b.Sessions.Working(p.Session)
		return &c, true
	}
	return nil, false
}

// Reviews lists the reviews waiting.
func (b *Bridge) Reviews() []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := []map[string]any{}
	for _, p := range b.reviews {
		out = append(out, reviewEvent(p, "ready"))
	}
	return out
}

func (b *Bridge) dropReview(project, state string) {
	b.mu.Lock()
	p, ok := b.reviews[project]
	delete(b.reviews, project)
	b.mu.Unlock()
	if ok {
		b.publish(EventReview, reviewEvent(p, state))
	}
}

// Dismiss closes a review without bringing anything in ("Not now"): the
// changes stay in Vicent.
func (b *Bridge) Dismiss(project string) { b.dropReview(project, "dismissed") }

// confirm tells Vicent of a head accepted earlier that it did not hear of.
func (b *Bridge) confirm(ctx context.Context, c *client, l Link) {
	if l.Undone != "" {
		if err := c.undone(ctx, l.Project, l.Undone); err == nil {
			_, _ = b.updateLink(ctx, l.ID, func(l *Link) { l.Undone = "" })
		}
	}
	if l.Unconfirmed == "" {
		return
	}
	if err := c.returned(ctx, l.Project, l.Unconfirmed); err == nil {
		_, _ = b.updateLink(ctx, l.ID, func(l *Link) { l.Unconfirmed = "" })
	}
}

// Result is what Accept and Undo did.
type Result struct {
	Session string `json:"session"`
	Commit  string `json:"commit,omitempty"`
	Files   int    `json:"files"`
	CanUndo bool   `json:"can_undo"`
	// Uncommitted: the changes went into the work tree without a commit
	// (they could not be told apart from the session's own edits).
	Uncommitted bool `json:"uncommitted,omitempty"`
}

// Accept brings a reviewed head into the session: one commit on its
// branch. With a conflict nothing changes (a *session.ConflictError).
func (b *Bridge) Accept(ctx context.Context, project, head, by string, start bool) (res Result, err error) {
	p, ok := b.PendingReview(project)
	if !ok {
		return res, ErrNoReview
	}
	if head != p.Head {
		return res, ErrReviewChanged
	}
	l, ok := b.LinkFor(ctx, project)
	if !ok || l.Base != p.Base {
		return res, ErrReviewChanged
	}
	res.Session = p.SessionName
	defer func() {
		b.audit(ctx, by, "accept_from_vicent", p.SessionName, fmt.Sprintf("%d files, %s..%s", p.Diff.Total, short(p.Base), short(head)), err)
	}()
	if x, err := b.Sessions.Get(ctx, p.Session); err != nil {
		return res, err
	} else if err := b.sessionOn(ctx, x, start); err != nil {
		return res, err
	}
	if b.Sessions.Working(p.Session) {
		return res, ErrAgentWorking
	}
	ws, err := b.Sessions.Workspace(ctx, p.Session)
	if err != nil {
		return res, err
	}
	a, err := ws.Apply(ctx, p.Base, head, "Design changes from Vicent")
	var ce *session.ConflictError
	if errors.As(err, &ce) {
		b.mu.Lock()
		if q := b.reviews[project]; q != nil {
			q.Conflicts = ce.Files
		}
		b.mu.Unlock()
		return res, err
	}
	if err != nil && !errors.Is(err, session.ErrNothing) {
		return res, err
	}
	res.Commit, res.Files = a.Commit, p.Diff.Total
	_, err = b.updateLink(ctx, l.ID, func(l *Link) {
		l.Base, l.Unconfirmed = head, head
		if a.Tree != "" {
			l.Accepted = &Accepted{Base: p.Base, Head: head, Commit: a.Commit, Files: p.Diff.Total, At: time.Now()}
		}
	})
	if err != nil {
		return res, err
	}
	res.CanUndo, res.Uncommitted = a.Tree != "", a.Tree != "" && a.Commit == ""
	l.Unconfirmed = head
	b.confirm(ctx, b.client(), l)
	b.dropReview(project, "accepted")
	return res, nil
}

// Undo takes the last accepted changes out of the session again, with a
// new commit; the session's later work stays.
func (b *Bridge) Undo(ctx context.Context, project, by string, start bool) (res Result, err error) {
	l, ok := b.LinkFor(ctx, project)
	if !ok || l.Accepted == nil {
		return res, ErrNothingToUndo
	}
	x, err := b.Sessions.Get(ctx, l.Session)
	if err != nil {
		return res, err
	}
	res.Session = x.Name
	defer func() { b.audit(ctx, by, "undo_from_vicent", x.Name, "", err) }()
	if err := b.sessionOn(ctx, x, start); err != nil {
		return res, err
	}
	if b.Sessions.Working(x.ID) {
		return res, ErrAgentWorking
	}
	ws, err := b.Sessions.Workspace(ctx, x.ID)
	if err != nil {
		return res, err
	}
	a, err := ws.Apply(ctx, l.Accepted.Head, l.Accepted.Base, "Undo design changes from Vicent")
	if err != nil && !errors.Is(err, session.ErrNothing) {
		return res, err
	}
	res.Commit, res.Files, res.Uncommitted = a.Commit, l.Accepted.Files, a.Tree != "" && a.Commit == ""
	// Vicent's base goes back to before the acceptance: its changes count
	// as unsent again, and can be sent again.
	undone := *l.Accepted
	l, err = b.updateLink(ctx, l.ID, func(l *Link) {
		l.Base, l.Unconfirmed, l.Undone, l.Accepted = undone.Base, "", undone.Head, nil
	})
	if err != nil {
		return res, err
	}
	b.confirm(ctx, b.client(), l)
	return res, nil
}

// sessionOn makes sure the session runs: resumed or started when start
// (the person asked), else a *SessionOffError.
func (b *Bridge) sessionOn(ctx context.Context, x store.Session, start bool) error {
	if x.Status == store.StatusRunning {
		return nil
	}
	if !start {
		return &SessionOffError{State: x.Status}
	}
	return b.Sessions.Wake(ctx, x.ID)
}

// HandToAgent gives a review with conflicts to the session's agent: it is
// told where Vicent's changes are and which files conflict, and merges them
// itself. Only names and commit ids reach it, never a file's content.
func (b *Bridge) HandToAgent(ctx context.Context, project, by string) (err error) {
	p, ok := b.PendingReview(project)
	if !ok {
		return ErrNoReview
	}
	defer func() {
		b.audit(ctx, by, "vicent_to_agent", p.SessionName, fmt.Sprintf("%d conflicts", len(p.Conflicts)), err)
	}()
	if b.Sessions.Working(p.Session) {
		return ErrAgentWorking
	}
	files := p.Conflicts
	if len(files) > 30 {
		files = files[:30]
	}
	quoted := make([]string, len(files))
	for i, f := range files {
		quoted[i] = "`" + strings.ReplaceAll(f, "`", "'") + "`"
	}
	msg := fmt.Sprintf("Vicent, the design tool, changed a copy of this project, and some of its changes could not be merged automatically because the same files changed here too. "+
		"Vicent's changes are the difference between two commits in this repository: run `git diff %s %s` to see them (leave out vicent.json and .vicent/ if they appear). "+
		"Bring them into the current work by hand, keeping the newer changes made here. Files that conflict: %s. Do not commit; the user will review the result.",
		p.Base, p.Head, strings.Join(quoted, ", "))
	if err := b.Sessions.Tell(ctx, p.Session, msg); err != nil {
		return err
	}
	// The changes are the session's now: Vicent's copy moves on.
	l, ok := b.LinkFor(ctx, project)
	if ok {
		_, _ = b.updateLink(ctx, l.ID, func(l *Link) { l.Base, l.Unconfirmed, l.Accepted = p.Head, p.Head, nil })
		l.Unconfirmed = p.Head
		b.confirm(ctx, b.client(), l)
	}
	b.dropReview(project, "agent")
	return nil
}

func short(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// ---------- for the agent (internal/orch)

// project finds the session's project in Vicent, Vicent awake.
func (b *Bridge) sessionProject(ctx context.Context, sessionName string) (store.Session, Link, *client, error) {
	x, err := b.Sessions.Get(ctx, sessionName)
	if err != nil {
		return x, Link{}, nil, err
	}
	l, ok := b.SessionLink(ctx, x.ID)
	if !ok {
		return x, l, nil, ErrNoLink
	}
	if err := b.ready(ctx); err != nil {
		return x, l, nil, err
	}
	c := b.client()
	return x, l, c, c.version(ctx)
}

// State is the project of a session as Vicent sees it.
func (b *Bridge) State(ctx context.Context, sessionName string) (ProjectState, error) {
	_, l, c, err := b.sessionProject(ctx, sessionName)
	if err != nil {
		return ProjectState{}, err
	}
	return c.project(ctx, l.Project)
}

// RunOf is Vicent's work on a project, when Vicent runs (it is not woken),
// or nil.
func (b *Bridge) RunOf(ctx context.Context, project string) *RunState {
	if b.M.getState() != StateReady || !projectIDRe.MatchString(project) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	st, err := b.client().project(ctx, project)
	if err != nil {
		return nil
	}
	return st.Run
}

// AddScreen adds (or finds) the screen at path in the session's project.
func (b *Bridge) AddScreen(ctx context.Context, sessionName, name, path, by string) (f FrameState, err error) {
	x, l, c, err := b.sessionProject(ctx, sessionName)
	if err != nil {
		return f, err
	}
	p := cleanPaths([]string{path})[0]
	defer func() { b.audit(ctx, by, "vicent_add_screen", x.Name, p, err) }()
	return c.frame(ctx, l.Project, strings.TrimSpace(name), p)
}

// screen finds a screen by id, path or name ("" is the first).
func screen(st ProjectState, want string) (FrameState, bool) {
	for _, f := range st.Frames {
		if want == "" || f.ID == want || f.Path == want || strings.EqualFold(f.Name, want) {
			return f, true
		}
	}
	return FrameState{}, false
}

// Ask asks Vicent for a design change in the session's project.
func (b *Bridge) Ask(ctx context.Context, sessionName, text, screenName, by string) (run string, err error) {
	x, l, c, err := b.sessionProject(ctx, sessionName)
	if err != nil {
		return "", err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", errors.New("say what to change")
	}
	defer func() { b.audit(ctx, by, "vicent_ask", x.Name, text, err) }()
	frame := ""
	if screenName != "" {
		st, err := c.project(ctx, l.Project)
		if err != nil {
			return "", err
		}
		f, ok := screen(st, screenName)
		if !ok && strings.HasPrefix(screenName, "/") {
			f, err = c.frame(ctx, l.Project, "", cleanPaths([]string{screenName})[0])
			ok = err == nil
		}
		if !ok {
			return "", fmt.Errorf("no screen %q in Vicent: add it first", screenName)
		}
		frame = f.ID
	}
	return c.ask(ctx, l.Project, text, frame)
}

// Cancel stops what Vicent is doing in the session's project.
func (b *Bridge) Cancel(ctx context.Context, sessionName, by string) (err error) {
	x, l, c, err := b.sessionProject(ctx, sessionName)
	if err != nil {
		return err
	}
	defer func() { b.audit(ctx, by, "vicent_cancel", x.Name, "", err) }()
	return c.cancel(ctx, l.Project)
}

// Shot is a PNG of a screen as it is now.
func (b *Bridge) Shot(ctx context.Context, sessionName, screenName string) ([]byte, FrameState, error) {
	_, l, c, err := b.sessionProject(ctx, sessionName)
	if err != nil {
		return nil, FrameState{}, err
	}
	st, err := c.project(ctx, l.Project)
	if err != nil {
		return nil, FrameState{}, err
	}
	f, ok := screen(st, screenName)
	if !ok || !projectIDRe.MatchString(f.ID) {
		return nil, f, fmt.Errorf("no screen %q in Vicent", screenName)
	}
	png, err := c.shot(ctx, l.Project, f.ID)
	return png, f, err
}

// Propose prepares Vicent's changes for the person's review and tells
// them: it never applies anything, whatever the autonomy level.
func (b *Bridge) Propose(ctx context.Context, sessionName, by string) (*Pending, error) {
	x, err := b.Sessions.Get(ctx, sessionName)
	if err != nil {
		return nil, err
	}
	l, ok := b.SessionLink(ctx, x.ID)
	if !ok {
		return nil, ErrNoLink
	}
	p, err := b.Review(ctx, l.Project, by, false)
	if err != nil {
		return nil, err
	}
	if b.Notify != nil {
		b.Notify(context.WithoutCancel(ctx), "Review changes from Vicent",
			fmt.Sprintf("%d files for %s. Nothing changes until you accept.", p.Diff.Total, x.Name), "/vicent/p/"+p.Project)
	}
	return p, nil
}

// likely is the order dev servers' ports are tried in, as the preview does.
var likely = []int{5173, 3000, 4321, 8080, 8000, 4200, 5000, 3001, 5174}

func likelyPort(ports []int) int {
	for _, p := range likely {
		if slices.Contains(ports, p) {
			return p
		}
	}
	if len(ports) > 0 {
		return ports[0]
	}
	return 0
}

// MaxStills bounds the stills sent with a copy, all together.
const MaxStills = 20 << 20

// shot is one picture of a page: 1280×800, or 390×844 when phone.
type shot struct {
	path  string
	phone bool
	png   []byte
}

// takeStills takes pictures of each screen (at most 5), at both sizes, as
// the session's own server shows it to the person (cookie: theirs). Any
// that fails is left out.
func takeStills(ctx context.Context, ws session.Workspace, port int, paths []string, cookie string) []shot {
	var out []shot
	total := 0
	for i, p := range paths {
		if i == 5 {
			break
		}
		for _, phone := range []bool{false, true} {
			w, h := 1280, 800
			if phone {
				w, h = 390, 844
			}
			png, err := ws.Still(ctx, port, p, w, h, cookie)
			if err != nil || total+len(png) > MaxStills {
				continue
			}
			out = append(out, shot{p, phone, png})
			total += len(png)
		}
	}
	return out
}

// zipStills is the copy's "stills" part: "<n>.png" (1280×800),
// "<n>-phone.png" (390×844) and "paths.json"
// ({"0.png":"/login","0-phone.png":"/login"}); n counts the pages.
func zipStills(shots []shot) ([]byte, int) {
	if len(shots) == 0 {
		return nil, 0
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := map[string]string{}
	index := map[string]int{}
	for _, s := range shots {
		n, ok := index[s.path]
		if !ok {
			n = len(index)
			index[s.path] = n
		}
		name := strconv.Itoa(n) + map[bool]string{true: "-phone", false: ""}[s.phone] + ".png"
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			continue
		}
		_, _ = w.Write(s.png)
		names[name] = s.path
	}
	m, _ := json.Marshal(names)
	if w, err := zw.Create("paths.json"); err == nil {
		_, _ = w.Write(m)
	}
	if zw.Close() != nil {
		return nil, 0
	}
	return buf.Bytes(), len(index)
}

// sendSettings gives the app's settings to Vicent for the project, when the
// person said yes. The values are read in the session's container each
// time, kept by no one in Brine, and never in a log, an event or an error.
func (b *Bridge) sendSettings(ctx context.Context, l Link) {
	if l.Settings != "yes" {
		return
	}
	ws, err := b.Sessions.Workspace(ctx, l.Session)
	if err != nil {
		return
	}
	_, vars, err := ws.Settings(ctx, l.Dir)
	if err != nil {
		return
	}
	if err := b.client().env(ctx, l.Project, vars); err != nil && b.Log != nil {
		b.Log.Warn("vicent: could not give the app's settings to Vicent", "project", l.Project, "err", err)
	}
}

// SettingsFiles are the app's .env files of a linked project, with the
// names of their settings (never values), to ask the question again.
func (b *Bridge) SettingsFiles(ctx context.Context, project string) ([]session.SettingsFile, error) {
	l, ok := b.LinkFor(ctx, project)
	if !ok {
		return nil, ErrNoLink
	}
	ws, err := b.Sessions.Workspace(ctx, l.Session)
	if err != nil {
		return nil, err
	}
	files, _, err := ws.Settings(ctx, l.Dir)
	if files == nil {
		files = []session.SettingsFile{}
	}
	return files, err
}

// SetSettings changes the answer about the app's settings: yes gives them
// to Vicent now; no takes them back.
func (b *Bridge) SetSettings(ctx context.Context, project string, use bool, by string) (err error) {
	l, ok := b.LinkFor(ctx, project)
	if !ok {
		return ErrNoLink
	}
	answer := map[bool]string{true: "yes", false: "no"}[use]
	defer func() { b.audit(ctx, by, "vicent_settings", project, answer, err) }()
	if l, err = b.updateLink(ctx, l.ID, func(l *Link) { l.Settings = answer }); err != nil {
		return err
	}
	if use {
		b.sendSettings(ctx, l)
		return nil
	}
	if b.M.getState() != StateReady {
		return nil // Vicent is not running: it holds nothing
	}
	return b.client().env(ctx, project, map[string]string{})
}

// StartServer asks the session's agent to start its web server, so the
// copy in Vicent can reach the session's backend (the preview offers the
// same).
func (b *Bridge) StartServer(ctx context.Context, project, by string) (err error) {
	l, ok := b.LinkFor(ctx, project)
	if !ok {
		return ErrNoLink
	}
	x, err := b.Sessions.Get(ctx, l.Session)
	if err != nil {
		return err
	}
	defer func() { b.audit(ctx, by, "vicent_start_server", x.Name, "", err) }()
	if x.Status != store.StatusRunning {
		if err := b.Sessions.Wake(ctx, x.ID); err != nil {
			return err
		}
	}
	if b.Sessions.Working(x.ID) {
		return ErrAgentWorking
	}
	return b.Sessions.Tell(ctx, x.ID, "Start this project's web server for development (for example npm run dev), in the background so it keeps running, and say on which port it listens. Do not change any file.")
}

// ServerUp reports whether the session's own web server, the one the copy
// was opened from, still listens.
func (b *Bridge) ServerUp(ctx context.Context, l Link) bool {
	x, err := b.Sessions.Get(ctx, l.Session)
	if err != nil || x.Status != store.StatusRunning || l.DevPort == 0 {
		return false
	}
	return slices.Contains(b.tunnelPorts(ctx, x, 0), l.DevPort)
}
