package tasks

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/LucasUltremare/brine/internal/store"
)

// SettingPushDefault + project id: "1" makes Approve push straight to the
// project's default branch instead of opening a pull request.
const SettingPushDefault = "tasks.push_default."

// ChangesMax bounds the text of "Ask for changes", in bytes.
const ChangesMax = store.TaskPromptMax

// ChangesNote follows the user's text when they ask for changes, so the
// summary stays current.
const ChangesNote = "(When you are done, commit and update .brine/summary.md.)"

// Publisher publishes an approved task's branch.
type Publisher interface {
	// Publish pushes the session's branch (see PublishOptions) and returns
	// the pull request's link, if it opened one.
	Publish(ctx context.Context, x store.Session, o PublishOptions) (prURL string, err error)
}

// PublishOptions says where an approved task goes.
type PublishOptions struct {
	// Direct pushes to the project's default branch; otherwise the session's
	// own branch is pushed and a pull request opened with Title and Body.
	Direct      bool
	Title, Body string
	// Tag is created with a direct push ("" for none).
	Tag string
	// Local merges the session's branch into the branch checked out in the
	// project's own folder; nothing is pushed (a project not on GitHub).
	Local bool
}

// PushDefault reports whether a project's tasks push straight to its
// default branch (off unless set).
func (s *Scheduler) PushDefault(ctx context.Context, projectID string) bool {
	v, _, _ := s.St.Setting(ctx, SettingPushDefault+projectID)
	return v == "1"
}

// SetPushDefault turns "Push straight to the default branch" on or off.
func (s *Scheduler) SetPushDefault(ctx context.Context, projectID string, on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	return s.St.SetSetting(ctx, SettingPushDefault+projectID, v)
}

func (s *Scheduler) audit(ctx context.Context, by, action string, t store.Task, outcome string) {
	if s.Audit != nil {
		s.Audit(ctx, store.AuditEntry{Actor: by, Action: action, Target: t.ID, Detail: t.Title, Outcome: outcome})
	}
}

// act holds a task for an action and loads it, checking its status.
func (s *Scheduler) act(ctx context.Context, id string, allowed ...string) (store.Task, func(), error) {
	if !s.hold(id) {
		return store.Task{}, nil, fmt.Errorf("%w: the task is busy; try again in a moment", ErrConflict)
	}
	t, err := s.St.Task(ctx, id)
	if err != nil {
		s.release(id)
		return t, nil, err
	}
	if len(allowed) > 0 && !contains(allowed, t.Status) {
		s.release(id)
		return t, nil, fmt.Errorf("%w: the task is %s", ErrConflict, t.Status)
	}
	return t, func() { s.release(id) }, nil
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// Approve commits what the CLI left uncommitted (message: the task's
// title), pushes the branch and opens a pull request with the summary as its
// body, or pushes straight to the default branch when the project says so.
// The session is then stopped, which frees its slot and keeps its clone. A
// failure leaves the task in review with the error, to try again.
func (s *Scheduler) Approve(ctx context.Context, id, by string) (store.Task, error) {
	return s.ApproveHow(ctx, id, by, false)
}

// ApproveHow is Approve; local merges the branch into the project's own
// folder instead of pushing it (for a project that is not on GitHub).
func (s *Scheduler) ApproveHow(ctx context.Context, id, by string, local bool) (store.Task, error) {
	t, done, err := s.act(ctx, id, store.TaskReview)
	if err != nil {
		return t, err
	}
	defer done()
	if s.Publisher == nil {
		return t, fmt.Errorf("%w: publishing is not available", ErrConflict)
	}
	fail := func(err error) (store.Task, error) {
		s.audit(ctx, by, "approve_task", t, "failed: "+err.Error())
		if nt, uerr := s.update(ctx, id, store.TaskReview, store.TaskChange{Error: store.Str(err.Error())}, store.TaskReview); uerr == nil {
			t = nt
		}
		return t, fmt.Errorf("%w: %v", ErrConflict, err)
	}
	x, err := s.S.Session(ctx, t.SessionID)
	if err != nil {
		return fail(fmt.Errorf("the task's session: %w", err))
	}
	if x.Status != store.StatusRunning {
		return fail(fmt.Errorf("the task's session is %s; start it again first", x.Status))
	}
	if _, err := s.S.Commit(ctx, x.ID, t.Title); err != nil {
		return fail(err)
	}
	title, body := s.prText(ctx, t)
	url, err := s.Publisher.Publish(ctx, x, PublishOptions{
		Direct: t.ToDefault || s.PushDefault(ctx, t.ProjectID), Title: title, Body: body, Tag: t.Release, Local: local})
	if err != nil {
		return fail(err)
	}
	t, err = s.update(ctx, id, store.TaskApproved, store.TaskChange{PRURL: store.Str(url), Error: store.Str("")}, store.TaskReview)
	if err != nil {
		return t, err
	}
	outcome := "ok " + url
	if local {
		outcome = "ok, merged into the project's folder"
	} else if t.ToDefault {
		outcome = strings.TrimSpace("ok, pushed to the default branch " + t.Release)
	}
	s.audit(ctx, by, "approve_task", t, outcome)
	if err := s.S.Stop(ctx, x.ID); err != nil {
		s.warn("tasks: stopping an approved task's session", "task", id, "err", err)
	}
	s.Wake()
	return t, nil
}

// prText is the pull request's title (from the commits, else the task's)
// and body (the summary, else the commits).
func (s *Scheduler) prText(ctx context.Context, t store.Task) (string, string) {
	title, body := t.Title, strings.TrimSpace(t.Summary)
	dt, db, err := s.S.PRDraft(ctx, t.SessionID)
	if err == nil {
		if dt = strings.TrimSpace(dt); dt != "" {
			title = dt
		}
		if body == "" {
			body = db
		}
	}
	if body == "" {
		body = "Brine task: " + t.Title
	}
	return title, body
}

// AskChanges sends the user's text to the task's session and sets it
// running again; it comes back for review when the CLI is done.
func (s *Scheduler) AskChanges(ctx context.Context, id, text, by string) (store.Task, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return store.Task{}, fmt.Errorf("%w: say what to change", ErrBadRequest)
	}
	if len(text) > ChangesMax {
		return store.Task{}, fmt.Errorf("%w: the text is longer than %d bytes", ErrBadRequest, ChangesMax)
	}
	t, done, err := s.act(ctx, id, store.TaskReview, store.TaskNeedsYou)
	if err != nil {
		return t, err
	}
	defer done()
	x, err := s.S.Session(ctx, t.SessionID)
	if err != nil || x.Status != store.StatusRunning {
		return t, fmt.Errorf("%w: the task's session is not running", ErrConflict)
	}
	if imports(t) && s.Importer != nil {
		// The default branch may have moved since: offer the latest.
		if got, err := s.Importer.Import(ctx, x, nil, false); err != nil {
			s.warn("tasks: refreshing the default branch", "task", id, "err", err)
		} else {
			text += fmt.Sprintf("\n\n(github/%s is up to date again: if your branch is behind it, merge it in.)", got.Default)
		}
	}
	prev := t.Status
	// Running first, then the text: only attention after this moment counts.
	nt, err := s.update(ctx, id, store.TaskRunning, store.TaskChange{Error: store.Str("")}, prev)
	if err != nil {
		return t, err
	}
	if err := s.S.Send(ctx, x.ID, text+"\n\n"+ChangesNote); err != nil {
		if back, uerr := s.update(ctx, id, prev, store.TaskChange{Error: store.Str("sending the changes: " + err.Error())}, store.TaskRunning); uerr == nil {
			nt = back
		}
		s.audit(ctx, by, "ask_task_changes", t, "failed: "+err.Error())
		return nt, fmt.Errorf("%w: %v", ErrConflict, err)
	}
	s.audit(ctx, by, "ask_task_changes", t, "ok")
	return nt, nil
}

// Discard trashes the task's session (the existing trash, so it can be
// restored) and ends the task.
func (s *Scheduler) Discard(ctx context.Context, id, by string) (store.Task, error) {
	t, done, err := s.act(ctx, id)
	if err != nil {
		return t, err
	}
	defer done()
	if !store.CanMoveTask(t.Status, store.TaskDiscarded) || t.Status == store.TaskDiscarded {
		return t, fmt.Errorf("%w: the task is %s", ErrConflict, t.Status)
	}
	if t.SessionID != "" {
		if x, err := s.S.Session(ctx, t.SessionID); err == nil && x.Status != store.StatusTrashed {
			if err := s.S.Trash(ctx, x.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
				s.audit(ctx, by, "discard_task", t, "failed: "+err.Error())
				return t, fmt.Errorf("trashing the task's session: %w", err)
			}
		}
	}
	t, err = s.update(ctx, id, store.TaskDiscarded, store.TaskChange{}, t.Status)
	if err != nil {
		return t, err
	}
	s.audit(ctx, by, "discard_task", t, "ok")
	if s.Memory != nil {
		s.Memory.TaskDiscarded(ctx, t)
	}
	s.Wake()
	return t, nil
}
