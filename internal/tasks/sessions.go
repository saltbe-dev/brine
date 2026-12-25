package tasks

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/orch"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

// ManagerSessions runs tasks in real sessions.
type ManagerSessions struct{ M *session.Manager }

// Create starts a session for the task, marked as the task's, and waits
// until its CLI has drawn its first screen.
func (ms ManagerSessions) Create(ctx context.Context, t store.Task) (store.Session, error) {
	x, _, err := ms.M.Create(ctx, session.CreateRequest{Project: t.ProjectID, CLI: t.CLI, CreatedBy: session.CreatedByTask, WaitReady: true})
	return x, err
}

// Prepare keeps .brine/ out of the session's commits.
func (ms ManagerSessions) Prepare(ctx context.Context, id string) error {
	return ms.M.PrepareTask(ctx, id)
}

// Send types text into the CLI and presses Enter (the send_input path).
func (ms ManagerSessions) Send(ctx context.Context, id, text string) error {
	return ms.M.SendInput(ctx, id, text, []string{"Enter"}, false)
}

// Attention is the CLI's state from its hooks.
func (ms ManagerSessions) Attention(id string) (string, time.Time) { return ms.M.Attention(id) }

// Session reads a live session.
func (ms ManagerSessions) Session(ctx context.Context, id string) (store.Session, error) {
	return ms.M.Get(ctx, id)
}

// Slots reports the active sessions and the cap.
func (ms ManagerSessions) Slots(ctx context.Context) (int, int, error) {
	n, err := ms.M.Store().CountActive(ctx, session.AgentProject)
	return n, ms.M.MaxActive(), err
}

// Summary reads .brine/summary.md in the session's container.
func (ms ManagerSessions) Summary(ctx context.Context, id string) (string, error) {
	return ms.M.TaskSummary(ctx, id)
}

// Trash moves the session to the trash, from where it can be restored.
func (ms ManagerSessions) Trash(ctx context.Context, id string) error {
	return ms.M.Delete(ctx, id, session.DeleteTrash)
}

// Stop stops the session's container.
func (ms ManagerSessions) Stop(ctx context.Context, id string) error {
	_, err := ms.M.Do(ctx, id, session.Stop)
	return err
}

// Commit commits leftovers inside the session's container.
func (ms ManagerSessions) Commit(ctx context.Context, id, message string) (bool, error) {
	return ms.M.CommitAll(ctx, id, message)
}

// PRDraft suggests a pull request title and body from the commits.
func (ms ManagerSessions) PRDraft(ctx context.Context, id string) (string, string, error) {
	d, err := ms.M.PRDraft(ctx, id)
	return d.Title, d.Body, err
}

// OrchPublisher publishes through orch.Publisher: a short-lived container
// pushes from a read-only mount of the clone, and gh opens the pull request
// elsewhere (the session's container never gets the GitHub sign-in).
type OrchPublisher struct {
	P *orch.Publisher
	// Remember keeps a pull request's link on its session (nil: not kept).
	Remember func(ctx context.Context, sessionID, url string)
}

// Publish pushes the branch, then opens a pull request unless direct.
func (o OrchPublisher) Publish(ctx context.Context, x store.Session, opt PublishOptions) (string, error) {
	if opt.Local {
		_, err := o.P.MergeLocal(ctx, x, opt.Title)
		return "", err
	}
	plan, err := o.P.Plan(ctx, x, "")
	if err != nil {
		return "", err
	}
	if opt.Direct {
		if plan.Default == "" {
			return "", errors.New("the project's default branch is unknown (no origin/HEAD); open a pull request instead")
		}
		if plan, err = o.P.Plan(ctx, x, plan.Default); err != nil {
			return "", err
		}
		plan.Tag = opt.Tag
		_, err = o.P.Push(ctx, x, plan)
		return "", err
	}
	if _, err := o.P.Push(ctx, x, plan); err != nil {
		return "", err
	}
	url, err := o.P.OpenPR(ctx, x, plan, orch.PROptions{Title: opt.Title, Body: opt.Body})
	if err == nil && o.Remember != nil {
		o.Remember(ctx, x.ID, url)
	}
	return url, err
}

// sourceName is a branch as the task's clone sees it: from/<sourceName>.
func sourceName(branch string) string {
	return strings.TrimPrefix(strings.TrimSpace(branch), "brine/")
}

// OrchImporter imports through orch.Publisher.
type OrchImporter struct {
	P *orch.Publisher
	M *session.Manager
}

// session finds the project's session a branch name means (ok false: none,
// so it is a branch on GitHub).
func (o OrchImporter) session(ctx context.Context, projectID, branch string) (store.Session, bool) {
	x, err := o.M.Store().Session(ctx, sourceName(branch))
	return x, err == nil && x.ProjectID == projectID && x.Status != store.StatusDeleted
}

// Check refuses sessions still at work or with uncommitted work, which a
// merge would leave out without a word.
func (o OrchImporter) Check(ctx context.Context, projectID string, branches []string) error {
	for _, b := range branches {
		x, ok := o.session(ctx, projectID, b)
		if !ok || x.Status != store.StatusRunning {
			continue
		}
		if st, _ := o.M.Attention(x.ID); st == session.AttentionWorking {
			return fmt.Errorf("%w: session %s is still working; wait for it to finish", ErrConflict, x.Name)
		}
		if dirty, err := o.M.Uncommitted(ctx, x.ID); err != nil {
			return err
		} else if dirty {
			return fmt.Errorf("%w: session %s has uncommitted work; ask its CLI to commit it first", ErrConflict, x.Name)
		}
	}
	return nil
}

// Import brings the branches into the session's clone.
func (o OrchImporter) Import(ctx context.Context, x store.Session, branches []string, fresh bool) (orch.Imported, error) {
	var src []orch.ImportSource
	for _, b := range branches {
		s := orch.ImportSource{Name: sourceName(b), Branch: strings.TrimSpace(b)}
		if from, ok := o.session(ctx, x.ProjectID, b); ok {
			s.Clone, s.Branch = from.ClonePath, from.Branch
		}
		src = append(src, s)
	}
	got, err := o.P.Import(ctx, x, src)
	if err != nil {
		return got, err
	}
	return got, o.M.ApplyImport(ctx, x.ID, got.Default, fresh)
}
