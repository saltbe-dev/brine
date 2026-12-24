package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
	"github.com/LucasUltremare/brine/internal/tasks"
)

// doneShown is how long finished tasks stay in the list.
const doneShown = 7 * 24 * time.Hour

// taskView is a task with the names the UI shows and links to.
type taskView struct {
	store.Task
	Project string `json:"project"`
	// Session is the session's name ("" before it starts or once deleted).
	Session string `json:"session,omitempty"`
	// Publish is where approving sends the work: "github" (a pull request or
	// a push), or "local" (the project's origin is not on GitHub, so approving
	// can only merge it in the project's own folder). Only for tasks in review.
	Publish string `json:"publish,omitempty"`
}

func (s *Server) needTasks(w http.ResponseWriter) bool {
	if s.Tasks == nil {
		writeErr(w, errors.Join(session.ErrConflict, errors.New("tasks are not available")))
		return false
	}
	return true
}

// taskViews adds project and session names to tasks.
func (s *Server) taskViews(ctx context.Context, ts []store.Task) []taskView {
	projects := s.M.Store()
	names := map[string]string{}
	if ps, err := projects.Projects(ctx); err == nil {
		for _, p := range ps {
			names[p.ID] = p.Name
		}
	}
	sessions := map[string]string{}
	if xs, err := projects.Sessions(ctx, false); err == nil {
		for _, x := range xs {
			sessions[x.ID] = x.Name
		}
	}
	onGitHub := map[string]bool{}
	out := make([]taskView, 0, len(ts))
	for _, t := range ts {
		v := taskView{Task: t, Project: names[t.ProjectID], Session: sessions[t.SessionID]}
		if (t.Status == store.TaskReview || t.Status == store.TaskApproved) && s.Orch != nil && s.Orch.Publisher != nil {
			gh, seen := onGitHub[t.ProjectID]
			if !seen {
				gh = s.Orch.Publisher.OnGitHub(ctx, t.ProjectID)
				onGitHub[t.ProjectID] = gh
			}
			v.Publish = "github"
			if !gh {
				v.Publish = "local"
			}
		}
		out = append(out, v)
	}
	return out
}

// listTasks: GET /api/v1/tasks lists the tasks still open and those that
// ended in the last 7 days, oldest first, with each project's "push straight
// to the default branch" switch.
func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	if !s.needTasks(w) {
		return
	}
	ctx := r.Context()
	all, err := s.M.Store().Tasks(ctx)
	if err != nil {
		writeErr(w, err)
		return
	}
	cutoff := time.Now().Add(-doneShown)
	shown := all[:0]
	for _, t := range all {
		if store.TaskFinal(t.Status) && t.UpdatedAt.Before(cutoff) {
			continue
		}
		shown = append(shown, t)
	}
	push := map[string]bool{}
	if ps, err := s.M.Projects(ctx); err == nil {
		for _, p := range ps {
			if s.Tasks.PushDefault(ctx, p.ID) {
				push[p.ID] = true
			}
		}
	}
	writeJSON(w, 200, map[string]any{"tasks": s.taskViews(ctx, shown), "push_default": push})
}

// createTask: POST /api/v1/tasks {"project","prompt","cli"?,"timeout_min"?,"title"?}
func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	if !s.needTasks(w) {
		return
	}
	var req tasks.QueueRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	t, err := s.Tasks.Queue(r.Context(), req)
	if err != nil {
		writeErr(w, err)
		return
	}
	if s.Orch != nil {
		s.Orch.Gate.Audit(r.Context(), store.AuditEntry{Actor: who(r), Action: "queue_task", Target: t.ID, Detail: t.Title, Outcome: "ok"})
	}
	writeJSON(w, 201, s.taskViews(r.Context(), []store.Task{t})[0])
}

// getTask: GET /api/v1/tasks/{id}
func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	if !s.needTasks(w) {
		return
	}
	t, err := s.M.Store().Task(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, s.taskViews(r.Context(), []store.Task{t})[0])
}

// taskDiff: GET /api/v1/tasks/{id}/diff is what the task's session changed,
// computed in its container. A session that is not running has no diff to
// show here (409); it can be opened and started from the session list.
func (s *Server) taskDiff(w http.ResponseWriter, r *http.Request) {
	if !s.needTasks(w) {
		return
	}
	t, err := s.M.Store().Task(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if t.SessionID == "" {
		writeErr(w, errors.Join(session.ErrConflict, errors.New("the task has not started yet")))
		return
	}
	d, err := s.M.Diff(r.Context(), t.SessionID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, errors.Join(session.ErrConflict, errors.New("the task's session is gone")))
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, d)
}

// approveTask: POST /api/v1/tasks/{id}/approve {"how"?: "merge"|"pr"}
func (s *Server) approveTask(w http.ResponseWriter, r *http.Request) {
	if !s.needTasks(w) {
		return
	}
	// The body is optional: {"how":"merge"} merges the branch in the project's
	// own folder instead of publishing it to GitHub.
	var req struct {
		How string `json:"how"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
	}
	if req.How != "" && req.How != "merge" && req.How != "pr" {
		writeErr(w, errors.Join(session.ErrBadRequest, errors.New("how is merge or pr")))
		return
	}
	s.taskResult(w, r)(s.Tasks.ApproveHow(r.Context(), r.PathValue("id"), who(r), req.How == "merge"))
}

// askTaskChanges: POST /api/v1/tasks/{id}/changes {"text"}
func (s *Server) askTaskChanges(w http.ResponseWriter, r *http.Request) {
	if !s.needTasks(w) {
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	s.taskResult(w, r)(s.Tasks.AskChanges(r.Context(), r.PathValue("id"), req.Text, who(r)))
}

// discardTask: POST /api/v1/tasks/{id}/discard
func (s *Server) discardTask(w http.ResponseWriter, r *http.Request) {
	if !s.needTasks(w) {
		return
	}
	s.taskResult(w, r)(s.Tasks.Discard(r.Context(), r.PathValue("id"), who(r)))
}

// taskResult answers with the task after an action, or the error.
func (s *Server) taskResult(w http.ResponseWriter, r *http.Request) func(store.Task, error) {
	return func(t store.Task, err error) {
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, 200, s.taskViews(r.Context(), []store.Task{t})[0])
	}
}

// getProjectPublish: GET /api/v1/projects/{id}/publish says where approving a
// task of the project sends the work: "github", or "local" when its origin is
// not on GitHub (approving then merges the branch in the project's folder).
func (s *Server) getProjectPublish(w http.ResponseWriter, r *http.Request) {
	p, err := s.M.Store().Project(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	how := "github"
	if s.Orch != nil && s.Orch.Publisher != nil && !s.Orch.Publisher.OnGitHub(r.Context(), p.ID) {
		how = "local"
	}
	writeJSON(w, 200, map[string]string{"publish": how})
}

// putTaskPush: PUT /api/v1/projects/{id}/task-push {"on"} turns "Push
// straight to the default branch" on or off for the project's tasks.
func (s *Server) putTaskPush(w http.ResponseWriter, r *http.Request) {
	if !s.needTasks(w) {
		return
	}
	var req struct {
		On bool `json:"on"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	ctx := r.Context()
	p, err := s.M.Store().Project(ctx, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.Tasks.SetPushDefault(ctx, p.ID, req.On); err != nil {
		writeErr(w, err)
		return
	}
	if s.Orch != nil {
		detail := "pull request"
		if req.On {
			detail = "push to the default branch"
		}
		s.Orch.Gate.Audit(ctx, store.AuditEntry{Actor: who(r), Action: "set_task_push", Target: p.Name, Detail: detail, Outcome: "ok"})
	}
	writeJSON(w, 200, map[string]bool{"on": req.On})
}
