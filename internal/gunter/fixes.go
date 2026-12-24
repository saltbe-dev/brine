package gunter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/LucasUltremare/brine/internal/execx"
	"github.com/LucasUltremare/brine/internal/store"
)

// Gunter's requests (contract v1, sections 7, 9 and 10): Brine long-polls
// them and answers each once. fix_session opens (or continues) a fix
// session; when it ends its turn with new commits, Brine brings them to
// Gunter's worktree and asks for the re-test. fix_ready waits for the
// person, who merges or pushes only after confirming; fix_help tells them a
// person must look; memory keeps the lesson in the project's memory.
//
// A fix session is a normal Brine session of the project, started at the
// head of Gunter's branch: its clone is /workspace, as for every session,
// and Gunter's worktree stays in Gunter's hands. The session never gets
// Gunter's tokens and never pushes or merges.

// Request kinds.
const (
	KindFixSession = "fix_session"
	KindFixReady   = "fix_ready"
	KindFixHelp    = "fix_help"
	KindMemory     = "memory"
)

// EventFix carries a Fix whenever it changes.
const EventFix = "gunter.fix"

// EventNotice carries what the person is told about a fix: ready for their
// review, or a person must look ({kind, job, project, title}).
const EventNotice = "gunter.notice"

// EventDenied carries a session that started without the servers Gunter
// guards, because Gunter is on but not reachable.
const EventDenied = "gunter.denied"

// Fix statuses (Brine's side of a job).
const (
	StatusFixing     = "fixing"      // the session works on it
	StatusWaiting    = "waiting"     // the session ended its turn without a commit
	StatusRetesting  = "retesting"   // Gunter tests it again
	StatusReady      = "ready"       // passed: waits for the person
	StatusNeedsHuman = "needs_human" // failed every attempt
	StatusApproved   = "approved"    // merged or pushed, closed in Gunter
	StatusCancelled  = "cancelled"
)

// Fix is Brine's state of one fix job.
type Fix struct {
	Job         string    `json:"job"`
	ProjectID   string    `json:"project_id"`
	Project     string    `json:"project"`
	Path        string    `json:"path"`
	Worktree    string    `json:"worktree"`
	Branch      string    `json:"branch"`
	Base        string    `json:"base"`
	Finding     Finding   `json:"finding"`
	Attempt     int       `json:"attempt"`
	MaxAttempts int       `json:"max_attempts"`
	SessionID   string    `json:"session_id,omitempty"`
	SessionName string    `json:"session_name,omitempty"`
	SentAt      time.Time `json:"sent_at,omitempty"`
	StartHead   string    `json:"start_head,omitempty"`
	Status      string    `json:"status"`
	Note        string    `json:"note,omitempty"`
	Ready       *FixReady `json:"ready,omitempty"`
	Help        *FixHelp  `json:"help,omitempty"`
	PR          string    `json:"pr,omitempty"`
	// Target is the branch the project's folder has checked out, where a merge
	// would go (a short commit id on a detached HEAD). Filled in by
	// FixTargets for a fix that is ready, never stored.
	Target string `json:"target,omitempty"`
	// MergedInto is the branch the fix was merged into, once it was.
	MergedInto string    `json:"merged_into,omitempty"`
	Updated    time.Time `json:"updated"`
}

// FixSessions are the sessions fixes run in (the daemon's session manager).
type FixSessions interface {
	// Create starts a session of the project at ref, ready for a prompt.
	Create(ctx context.Context, projectID, cli, ref string) (store.Session, error)
	// Send types text into the session's CLI and presses Enter.
	Send(ctx context.Context, sessionID, text string) error
	// Attention is the CLI's state and when it changed.
	Attention(sessionID string) (string, time.Time)
	// Session reads a session (store.ErrNotFound once deleted).
	Session(ctx context.Context, id string) (store.Session, error)
	// Trash moves the session to the trash.
	Trash(ctx context.Context, id string) error
	// Publish pushes the session's branch and opens a pull request.
	Publish(ctx context.Context, sessionID, title, body string) (url string, err error)
}

// Hooks are what the requests need from the rest of Brine.
type Hooks struct {
	Sessions FixSessions
	// Lesson writes a lesson to the project's memory: Chip's while it is
	// on, else Brine's own; nil error and nothing done when memory is off.
	Lesson func(ctx context.Context, projectID, text string, tags []string) error
	// Git runs git on this computer (nil: execx.OS).
	Git execx.Runner
	// Audit records the person's actions (nil: not recorded).
	Audit func(ctx context.Context, actor, action, target, detail, outcome string)
}

// Attention states (session package).
const (
	attentionDone    = "done"
	attentionWorking = "working"
)

// commitRe is a full commit id.
var commitRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

var jobRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

// ---------- the store of fixes

const settingFixes = "gunter.fixes"

func (m *Manager) loadFixes(ctx context.Context) map[string]*Fix {
	out := map[string]*Fix{}
	if v := m.setting(ctx, settingFixes); v != "" {
		_ = json.Unmarshal([]byte(v), &out)
	}
	return out
}

func (m *Manager) saveFixes(ctx context.Context, fixes map[string]*Fix) error {
	// Closed jobs are kept a week, for the tab.
	for id, f := range fixes {
		if (f.Status == StatusApproved || f.Status == StatusCancelled) && time.Since(f.Updated) > 7*24*time.Hour {
			delete(fixes, id)
		}
	}
	b, err := json.Marshal(fixes)
	if err != nil {
		return err
	}
	return m.cfg.Settings.SetSetting(ctx, settingFixes, string(b))
}

// update changes one job under the lock and publishes it.
func (m *Manager) update(ctx context.Context, job string, change func(f *Fix) error) (Fix, error) {
	m.fixMu.Lock()
	defer m.fixMu.Unlock()
	fixes := m.loadFixes(ctx)
	f := fixes[job]
	if f == nil {
		f = &Fix{Job: job}
		fixes[job] = f
	}
	if err := change(f); err != nil {
		return *f, err
	}
	f.Updated = time.Now()
	if err := m.saveFixes(ctx, fixes); err != nil {
		return *f, err
	}
	if m.cfg.Publish != nil {
		m.cfg.Publish(EventFix, *f)
	}
	return *f, nil
}

// Fixes lists the jobs Brine knows, newest first.
func (m *Manager) Fixes(ctx context.Context) []Fix {
	m.fixMu.Lock()
	fixes := m.loadFixes(ctx)
	m.fixMu.Unlock()
	out := make([]Fix, 0, len(fixes))
	for _, f := range fixes {
		out = append(out, *f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated.After(out[j].Updated) })
	return out
}

// FixTargets fills in where each ready fix would be merged: the branch the
// project's folder has checked out now.
func (m *Manager) FixTargets(ctx context.Context, h Hooks, fixes []Fix) {
	for i := range fixes {
		if fixes[i].Status == StatusReady && fixes[i].Path != "" {
			fixes[i].Target = m.checkedOut(ctx, h, fixes[i].Path)
		}
	}
}

// checkedOut names what a folder has checked out: its branch, or the short
// commit id on a detached HEAD; empty when git cannot say.
func (m *Manager) checkedOut(ctx context.Context, h Hooks, dir string) string {
	if cur, err := m.git(ctx, h, dir, "symbolic-ref", "--short", "HEAD"); err == nil && cur != "" {
		return cur
	}
	short, _ := m.git(ctx, h, dir, "rev-parse", "--short", "HEAD")
	return short
}

// Fix reads one job.
func (m *Manager) Fix(ctx context.Context, job string) (Fix, error) {
	m.fixMu.Lock()
	defer m.fixMu.Unlock()
	f := m.loadFixes(ctx)[job]
	if f == nil {
		return Fix{}, fmt.Errorf("%w: no fix %q", store.ErrNotFound, job)
	}
	return *f, nil
}

// ---------- the requests loop

// Serve answers Gunter's requests while ctx lasts, and follows the fix
// sessions. It waits while Gunter is off or not ready.
func (m *Manager) Serve(ctx context.Context, h Hooks) {
	if h.Git == nil {
		h.Git = execx.OS{}
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				m.watchFixes(ctx, h)
			}
		}
	}()
	var mu sync.Mutex
	busy := map[string]bool{}
	for ctx.Err() == nil {
		if m.getState() != StateReady {
			sleep(ctx, retryAfter)
			continue
		}
		c, err := m.adminClient(ctx)
		if err != nil {
			sleep(ctx, retryAfter)
			continue
		}
		list, err := c.Requests(ctx, pollWait)
		if err != nil {
			sleep(ctx, retryAfter)
			continue
		}
		fresh := 0
		for _, r := range list {
			mu.Lock()
			if busy[r.ID] || r.ID == "" {
				mu.Unlock()
				continue
			}
			busy[r.ID] = true
			mu.Unlock()
			fresh++
			wg.Add(1)
			go func() {
				defer wg.Done()
				a := m.handle(ctx, h, r)
				actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestTimeout)
				err := c.Answer(actx, r.ID, a)
				cancel()
				if err != nil && StatusOf(err) != 404 {
					m.cfg.Log.Warn("gunter: answering a request", "kind", r.Kind, "err", err)
					mu.Lock()
					delete(busy, r.ID) // asked again on the next poll
					mu.Unlock()
				}
			}()
		}
		if len(list) > 0 && fresh == 0 {
			sleep(ctx, time.Second)
		}
	}
}

// handle carries out one request and says how it went.
func (m *Manager) handle(ctx context.Context, h Hooks, r Request) Answer {
	fail := func(err error) Answer { return Answer{OK: false, Error: err.Error()} }
	switch r.Kind {
	case KindFixSession:
		var p FixSession
		if err := json.Unmarshal(r.Payload, &p); err != nil {
			return fail(fmt.Errorf("bad payload: %w", err))
		}
		id, err := m.fixSession(ctx, h, p)
		if err != nil {
			return fail(err)
		}
		return Answer{OK: true, Result: map[string]string{"session": id}}
	case KindFixReady:
		var p FixReady
		if err := json.Unmarshal(r.Payload, &p); err != nil {
			return fail(fmt.Errorf("bad payload: %w", err))
		}
		if err := m.fixReady(ctx, p); err != nil {
			return fail(err)
		}
		return Answer{OK: true}
	case KindFixHelp:
		var p FixHelp
		if err := json.Unmarshal(r.Payload, &p); err != nil {
			return fail(fmt.Errorf("bad payload: %w", err))
		}
		if err := m.fixHelp(ctx, p); err != nil {
			return fail(err)
		}
		return Answer{OK: true}
	case KindMemory:
		var p MemoryNote
		if err := json.Unmarshal(r.Payload, &p); err != nil {
			return fail(fmt.Errorf("bad payload: %w", err))
		}
		if err := m.lesson(ctx, h, p); err != nil {
			return fail(err)
		}
		return Answer{OK: true}
	}
	return Answer{OK: false, Error: "unsupported"}
}

// fixProject checks a job's project and paths: a project Gunter is on for,
// a worktree inside its .gunter/fix, a gunter/fix-* branch.
func (m *Manager) fixProject(ctx context.Context, job, project, worktree, branch string) (store.Project, error) {
	if !jobRe.MatchString(job) {
		return store.Project{}, errors.New("bad job id")
	}
	p, err := m.ProjectByPath(ctx, project)
	if err != nil {
		return p, err
	}
	if m.ProjectMode(ctx, p.ID) == ModeOff {
		return p, fmt.Errorf("Gunter is off for %s", p.Name)
	}
	if worktree != "" && path.Clean(worktree) != path.Join(path.Clean(p.HostPath), ".gunter", "fix", job) {
		return p, errors.New("the worktree is not the job's")
	}
	if branch != "" && branch != "gunter/fix-"+job {
		return p, errors.New("the branch is not the job's")
	}
	return p, nil
}

// fixPrompt is what the fix session's CLI reads.
func fixPrompt(p FixSession, x store.Session) string {
	return fmt.Sprintf(`You are fixing a security finding for Gunter, Brine's security checker. Nobody is watching; your work will be tested again and reviewed.
- Your working copy is /workspace, on branch %s, made from Gunter's branch %s. Where Gunter's instructions below name its worktree (%s), work in /workspace instead.
- Fix only this finding. Commit your fix on this branch, with a clear message. Do not push, do not merge and do not change other branches: Brine brings your commits to Gunter, which tests the fix again.
- When you are done, end your turn.

Gunter's instructions (attempt %d of %d):

%s`, x.Branch, p.Branch, p.Worktree, p.Attempt, max(p.MaxAttempts, p.Attempt), strings.TrimSpace(p.Prompt))
}

// fixSession opens a fix session (attempt 1), or sends the new attempt to
// the job's session when it is still there.
func (m *Manager) fixSession(ctx context.Context, h Hooks, p FixSession) (string, error) {
	if h.Sessions == nil {
		return "", errors.New("Brine cannot open sessions here")
	}
	pr, err := m.fixProject(ctx, p.Job, p.Project, p.Worktree, p.Branch)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(p.Prompt) == "" {
		return "", errors.New("no prompt")
	}
	prev, _ := m.Fix(ctx, p.Job)
	if prev.Status == StatusApproved || prev.Status == StatusCancelled {
		return "", errors.New("the job is closed in Brine")
	}
	var x store.Session
	if p.Attempt > 1 && prev.SessionID != "" {
		if cur, err := h.Sessions.Session(ctx, prev.SessionID); err == nil && cur.Status == store.StatusRunning {
			x = cur
		}
	}
	if x.ID == "" {
		ref, err := m.git(ctx, h, pr.HostPath, "rev-parse", "--verify", "refs/heads/"+p.Branch+"^{commit}")
		if err != nil {
			return "", fmt.Errorf("Gunter's branch %s: %w", p.Branch, err)
		}
		if x, err = h.Sessions.Create(ctx, pr.ID, m.FixCLI(ctx), ref); err != nil {
			return "", fmt.Errorf("opening the fix session: %w", err)
		}
	}
	head, _ := m.git(ctx, h, x.ClonePath, "rev-parse", "HEAD")
	_, err = m.update(ctx, p.Job, func(f *Fix) error {
		*f = Fix{Job: p.Job, ProjectID: pr.ID, Project: pr.Name, Path: pr.HostPath, Worktree: p.Worktree, Branch: p.Branch,
			Base: p.Base, Finding: p.Finding, Attempt: max(p.Attempt, 1), MaxAttempts: p.MaxAttempts, SessionID: x.ID,
			SessionName: x.Name, SentAt: time.Now(), StartHead: head, Status: StatusFixing}
		if p.Attempt > 1 {
			f.Note = "Attempt " + fmt.Sprint(p.Attempt) + ": the re-test failed; the session tries again."
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if err := h.Sessions.Send(ctx, x.ID, fixPrompt(p, x)); err != nil {
		return x.ID, fmt.Errorf("sending the prompt: %w", err)
	}
	return x.ID, nil
}

// watchFixes moves the fixes on from their sessions' state: a turn that
// ended with new commits goes to the re-test; one without, to "waiting".
func (m *Manager) watchFixes(ctx context.Context, h Hooks) {
	if h.Sessions == nil || m.getState() != StateReady {
		return
	}
	for _, f := range m.Fixes(ctx) {
		if (f.Status != StatusFixing && f.Status != StatusWaiting) || f.SessionID == "" {
			continue
		}
		x, err := h.Sessions.Session(ctx, f.SessionID)
		if errors.Is(err, store.ErrNotFound) {
			_, _ = m.update(ctx, f.Job, func(f *Fix) error {
				f.Status, f.Note = StatusWaiting, "The fix session is gone. Cancel the fix, or wait for Gunter."
				f.SessionID = ""
				return nil
			})
			continue
		}
		if err != nil || x.Status != store.StatusRunning {
			continue
		}
		state, at := h.Sessions.Attention(x.ID)
		if !at.After(f.SentAt) {
			continue
		}
		switch {
		case state == attentionDone && f.Status == StatusFixing:
			head, err := m.git(ctx, h, x.ClonePath, "rev-parse", "HEAD")
			if err != nil {
				continue
			}
			if head == f.StartHead {
				_, _ = m.update(ctx, f.Job, func(f *Fix) error {
					f.Status, f.Note = StatusWaiting, "The session ended its turn without a commit. Answer it, or ask for the re-test."
					return nil
				})
				continue
			}
			go func() { _ = m.Retest(context.WithoutCancel(ctx), h, f.Job) }()
		case state == attentionWorking && f.Status == StatusWaiting:
			_, _ = m.update(ctx, f.Job, func(f *Fix) error {
				f.Status, f.Note, f.SentAt = StatusFixing, "", time.Now()
				return nil
			})
		}
	}
}

// Retest brings the session's commits into Gunter's worktree and asks
// Gunter to test the finding again. The answer decides: ready (fix_ready
// comes), fixing (a new attempt comes) or needs_human (fix_help comes).
func (m *Manager) Retest(ctx context.Context, h Hooks, job string) error {
	if h.Git == nil {
		h.Git = execx.OS{}
	}
	f, err := m.Fix(ctx, job)
	if err != nil {
		return err
	}
	if f.Status != StatusFixing && f.Status != StatusWaiting {
		return fmt.Errorf("%w: the fix is %s", ErrBadRequest, f.Status)
	}
	if h.Sessions == nil || f.SessionID == "" {
		return fmt.Errorf("%w: the fix has no session", ErrBadRequest)
	}
	x, err := h.Sessions.Session(ctx, f.SessionID)
	if err != nil {
		return err
	}
	if _, err := m.fixProject(ctx, f.Job, f.Path, f.Worktree, f.Branch); err != nil {
		return err
	}
	c, err := m.Admin(ctx)
	if err != nil {
		return err
	}
	if _, err := m.update(ctx, job, func(f *Fix) error {
		if f.Status != StatusFixing && f.Status != StatusWaiting {
			return fmt.Errorf("%w: the fix is %s", ErrBadRequest, f.Status)
		}
		f.Status, f.Note = StatusRetesting, ""
		return nil
	}); err != nil {
		return err
	}
	back := func(note string) error {
		_, _ = m.update(ctx, job, func(f *Fix) error {
			f.Status, f.Note = StatusWaiting, note
			return nil
		})
		return errors.New(note)
	}
	if err := m.bringIn(ctx, h, f, x); err != nil {
		return back("Bringing the session's commits to Gunter failed: " + err.Error())
	}
	note, _ := m.git(ctx, h, f.Worktree, "log", "--format=%s", "-n", "20", f.StartHead+"..HEAD")
	if note == "" {
		note = "Fix session " + x.Name
	}
	j, err := c.FixDone(ctx, job, note)
	switch {
	case StatusOf(err) == 422:
		return back("Gunter could not run the re-test: " + err.Error())
	case err != nil:
		return back(err.Error())
	}
	_, _ = m.update(ctx, job, func(f *Fix) error {
		if f.Status != StatusRetesting {
			return nil // Gunter's request about it came first
		}
		switch j.Status {
		case JobReady:
			f.Status, f.Note = StatusRetesting, "The re-test passed."
		case JobNeedsHuman:
			f.Status, f.Note = StatusNeedsHuman, "The re-test failed every attempt."
		default:
			f.Status, f.Note = StatusFixing, "The re-test failed; Gunter sends another attempt."
			f.SentAt = time.Now()
		}
		return nil
	})
	return nil
}

// gitArgs keep the project's hooks and fsmonitor out of every git Brine
// runs for Gunter.
var gitArgs = []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "protocol.file.allow=always"}

func (m *Manager) git(ctx context.Context, h Hooks, dir string, args ...string) (string, error) {
	run := h.Git
	if run == nil {
		run = execx.OS{}
	}
	all := append(append(append([]string{}, gitArgs...), "-C", dir), args...)
	r, err := run.Run(ctx, "git", all, execx.Opts{Timeout: 2 * time.Minute, Env: append(os.Environ(), "GIT_TERMINAL_PROMPT=0")})
	if err != nil {
		return "", err
	}
	if r.Code != 0 {
		msg := strings.TrimSpace(execx.LastLine(r.Stderr))
		if msg == "" {
			msg = fmt.Sprintf("git %s failed", args[0])
		}
		return "", errors.New(msg)
	}
	return strings.TrimSpace(string(r.Stdout)), nil
}

// bringIn fetches the session's commits into the project and moves Gunter's
// branch to them in its worktree, fast-forward only.
func (m *Manager) bringIn(ctx context.Context, h Hooks, f Fix, x store.Session) error {
	if fi, err := os.Stat(filepath.Join(f.Worktree, ".git")); err != nil || fi.IsDir() {
		return errors.New("Gunter's worktree is missing")
	}
	ref := "refs/brine-gunter/" + f.Job
	if _, err := m.git(ctx, h, f.Path, "fetch", "--no-tags", "--no-write-fetch-head", x.ClonePath, "+HEAD:"+ref); err != nil {
		return err
	}
	defer func() { _, _ = m.git(context.WithoutCancel(ctx), h, f.Path, "update-ref", "-d", ref) }()
	_, err := m.git(ctx, h, f.Worktree, "merge", "--ff-only", "--no-edit", ref)
	return err
}

func (m *Manager) fixReady(ctx context.Context, p FixReady) error {
	pr, err := m.fixProject(ctx, p.Job, p.Project, "", p.Branch)
	if err != nil {
		return err
	}
	f, err := m.update(ctx, p.Job, func(f *Fix) error {
		if f.ProjectID == "" {
			f.ProjectID, f.Project, f.Path, f.Branch, f.Base = pr.ID, pr.Name, pr.HostPath, p.Branch, p.Base
			f.Worktree = path.Join(pr.HostPath, ".gunter", "fix", p.Job)
		}
		f.Status, f.Ready, f.Note = StatusReady, &p, ""
		return nil
	})
	if err == nil && m.cfg.Publish != nil {
		m.cfg.Publish(EventNotice, map[string]any{"kind": "ready", "job": f.Job, "project": f.Project, "title": f.Finding.Title})
	}
	return err
}

func (m *Manager) fixHelp(ctx context.Context, p FixHelp) error {
	pr, err := m.fixProject(ctx, p.Job, p.Project, "", p.Branch)
	if err != nil {
		return err
	}
	f, err := m.update(ctx, p.Job, func(f *Fix) error {
		if f.ProjectID == "" {
			f.ProjectID, f.Project, f.Path, f.Branch = pr.ID, pr.Name, pr.HostPath, p.Branch
			f.Worktree = path.Join(pr.HostPath, ".gunter", "fix", p.Job)
			f.Finding = p.Finding
		}
		f.Status, f.Help, f.Note = StatusNeedsHuman, &p, ""
		return nil
	})
	if err == nil && m.cfg.Publish != nil {
		m.cfg.Publish(EventNotice, map[string]any{"kind": "help", "job": f.Job, "project": f.Project, "title": f.Finding.Title})
	}
	return err
}

// lesson keeps a lesson in the project's memory.
func (m *Manager) lesson(ctx context.Context, h Hooks, p MemoryNote) error {
	pr, err := m.ProjectByPath(ctx, p.Project)
	if err != nil {
		return err
	}
	text := strings.TrimSpace(p.Text)
	if text == "" {
		return errors.New("empty lesson")
	}
	if len(text) > 4000 {
		text = text[:4000]
	}
	if h.Lesson == nil {
		return nil // no memory in this Brine: Gunter keeps the lesson itself
	}
	tags := make([]string, 0, len(p.Tags))
	for _, t := range p.Tags {
		if t = strings.TrimSpace(t); t != "" && len(t) <= 64 && len(tags) < 10 {
			tags = append(tags, t)
		}
	}
	return h.Lesson(ctx, pr.ID, text, tags)
}

// ---------- the person's answer

// Approve carries out a fix the person approved, after they confirmed it:
// how is "merge" (into the base branch, in the project's own folder, which
// must have it checked out and be clean) or "pr" (push the fix session's
// branch and open a pull request). Then Gunter closes the finding.
func (m *Manager) Approve(ctx context.Context, h Hooks, job, how, by string) (Fix, error) {
	f, err := m.Fix(ctx, job)
	if err != nil {
		return f, err
	}
	if f.Status != StatusReady || f.Ready == nil {
		return f, fmt.Errorf("%w: the fix is not ready", ErrBadRequest)
	}
	if _, err := m.fixProject(ctx, f.Job, f.Path, f.Worktree, f.Branch); err != nil {
		return f, err
	}
	c, err := m.Admin(ctx)
	if err != nil {
		return f, err
	}
	url, into := "", ""
	switch how {
	case "merge":
		var err error
		if into, err = m.merge(ctx, h, f); err != nil {
			return f, err
		}
	case "pr":
		if h.Sessions == nil || f.SessionID == "" {
			return f, fmt.Errorf("%w: the fix session is gone: merge it instead", ErrBadRequest)
		}
		// The session's branch must hold what Gunter tested.
		x, err := h.Sessions.Session(ctx, f.SessionID)
		if err != nil {
			return f, err
		}
		head, err := m.git(ctx, h, x.ClonePath, "rev-parse", "HEAD")
		if err != nil {
			return f, err
		}
		if f.Ready.Head != "" && head != f.Ready.Head {
			return f, fmt.Errorf("%w: the session has changed since the re-test; ask for the re-test again", ErrBadRequest)
		}
		if url, err = h.Sessions.Publish(ctx, f.SessionID, f.Ready.Title, f.Ready.Body); err != nil {
			return f, err
		}
	default:
		return f, fmt.Errorf("%w: merge or pr", ErrBadRequest)
	}
	if h.Audit != nil {
		h.Audit(ctx, by, "gunter_fix_"+how, f.Project+" "+f.Branch, f.Finding.Title, url)
	}
	apErr := c.FixApprove(ctx, job, by)
	return m.update(ctx, job, func(f *Fix) error {
		f.Status, f.PR, f.MergedInto = StatusApproved, url, into
		f.Note = ""
		if apErr != nil {
			f.Note = "Done in Brine; Gunter did not close the finding: " + apErr.Error()
		}
		return nil
	})
}

// merge merges Gunter's branch into the base branch in the project's folder.
func (m *Manager) merge(ctx context.Context, h Hooks, f Fix) (string, error) {
	cur, err := m.git(ctx, h, f.Path, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return "", err
	}
	base := f.Ready.Base
	if base == "" {
		base = f.Base
	}
	switch {
	case commitRe.MatchString(base):
		// Gunter names the commit the fix started from: the branch checked
		// out must hold it.
		if _, err := m.git(ctx, h, f.Path, "merge-base", "--is-ancestor", base, "HEAD"); err != nil {
			return "", fmt.Errorf("%w: the project's folder has %s checked out, which does not hold the commit the fix was made from", ErrBadRequest, cur)
		}
	case base == "" || cur != base:
		return "", fmt.Errorf("%w: the project's folder has %s checked out, not %s", ErrBadRequest, cur, base)
	}
	if st, err := m.git(ctx, h, f.Path, "status", "--porcelain", "--untracked-files=no"); err != nil {
		return "", err
	} else if st != "" {
		return "", fmt.Errorf("%w: the project's folder has uncommitted changes", ErrBadRequest)
	}
	if f.Ready.Head != "" {
		if head, err := m.git(ctx, h, f.Path, "rev-parse", "refs/heads/"+f.Branch); err != nil || head != f.Ready.Head {
			return "", fmt.Errorf("%w: Gunter's branch has changed since the re-test", ErrBadRequest)
		}
	}
	msg := "Merge " + f.Branch
	if f.Ready.Title != "" {
		msg += ": " + oneLine(f.Ready.Title)
	}
	if _, err := m.git(ctx, h, f.Path, "merge", "--no-ff", "--no-edit", "-m", msg, "refs/heads/"+f.Branch); err != nil {
		_, _ = m.git(context.WithoutCancel(ctx), h, f.Path, "merge", "--abort")
		return "", fmt.Errorf("the merge failed and was undone: %w", err)
	}
	return cur, nil
}

func oneLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}

// Reject drops a fix: Gunter removes its worktree and branch, Brine trashes
// the session.
func (m *Manager) Reject(ctx context.Context, h Hooks, job, by, note string) (Fix, error) {
	f, err := m.Fix(ctx, job)
	if err != nil {
		return f, err
	}
	if f.Status == StatusApproved || f.Status == StatusCancelled {
		return f, fmt.Errorf("%w: the fix is %s", ErrBadRequest, f.Status)
	}
	c, err := m.Admin(ctx)
	if err != nil {
		return f, err
	}
	if err := c.FixCancel(ctx, job, by, note); err != nil && StatusOf(err) != 404 {
		return f, err
	}
	if h.Sessions != nil && f.SessionID != "" {
		_ = h.Sessions.Trash(ctx, f.SessionID)
	}
	if h.Audit != nil {
		h.Audit(ctx, by, "gunter_fix_reject", f.Project+" "+f.Branch, f.Finding.Title, "")
	}
	return m.update(ctx, job, func(f *Fix) error {
		f.Status, f.Note = StatusCancelled, strings.TrimSpace(note)
		return nil
	})
}

// Diff is the fix's diff as Gunter wrote it (redacted), at most max bytes.
func (m *Manager) Diff(ctx context.Context, h Hooks, job string, max int) (string, error) {
	f, err := m.Fix(ctx, job)
	if err != nil {
		return "", err
	}
	if _, err := m.fixProject(ctx, f.Job, f.Path, "", f.Branch); err != nil {
		return "", err
	}
	p := filepath.Join(f.Path, ".gunter", "fix", f.Job+".diff")
	if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
		b, err := readMax(p, max)
		return string(b), err
	}
	if f.Ready == nil || f.Base == "" {
		return "", fmt.Errorf("%w: no diff yet", store.ErrNotFound)
	}
	out, err := m.git(ctx, h, f.Path, "diff", "--no-ext-diff", "--no-color", f.Base+"..."+"refs/heads/"+f.Branch)
	if len(out) > max {
		out = out[:max]
	}
	return out, err
}

func readMax(p string, max int) ([]byte, error) {
	fh, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	return io.ReadAll(io.LimitReader(fh, int64(max)))
}
