package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/gunter"
	"github.com/LucasUltremare/brine/internal/memory"
	"github.com/LucasUltremare/brine/internal/orch"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
	"github.com/LucasUltremare/brine/internal/tasks"
)

// The daemon's side of Gunter's bridge (internal/gunter): its held calls in
// Brine's approvals, its fix sessions as Brine sessions, its lessons in the
// project's memory.

// gunterGate asks Gunter's held calls in Brine's approvals (orch.Gate).
type gunterGate struct{ g *orch.Gate }

func (gg gunterGate) Ask(ctx context.Context, q gunter.Question) (bool, string, error) {
	return gg.g.Ask(ctx, orch.Outside{Key: q.ID, Actor: "gunter", Action: "gunter_call", Target: q.Server,
		Summary: q.Summary, Untrusted: q.Untrusted, Deadline: q.Deadline})
}

// gunterSessions runs fix sessions as Brine sessions of the project.
type gunterSessions struct {
	m   *session.Manager
	pub tasks.OrchPublisher
}

func (s gunterSessions) Create(ctx context.Context, projectID, cli, ref string) (store.Session, error) {
	x, _, err := s.m.Create(ctx, session.CreateRequest{Project: projectID, CLI: cli, Ref: ref,
		CreatedBy: session.CreatedByGunter, WaitReady: true})
	if err != nil {
		return x, err
	}
	// .brine/ stays out of its commits, as for a task.
	if err := s.m.PrepareTask(ctx, x.ID); err != nil {
		return x, err
	}
	return x, nil
}

func (s gunterSessions) Send(ctx context.Context, id, text string) error {
	return s.m.SendInput(ctx, id, text, []string{"Enter"}, false)
}

func (s gunterSessions) Attention(id string) (string, time.Time) { return s.m.Attention(id) }

func (s gunterSessions) Session(ctx context.Context, id string) (store.Session, error) {
	return s.m.Get(ctx, id)
}

func (s gunterSessions) Trash(ctx context.Context, id string) error {
	return s.m.Delete(ctx, id, session.DeleteTrash)
}

func (s gunterSessions) Publish(ctx context.Context, id, title, body string) (string, error) {
	x, err := s.m.Get(ctx, id)
	if err != nil {
		return "", err
	}
	if s.pub.P == nil {
		return "", errors.New("publishing is not available")
	}
	return s.pub.Publish(ctx, x, tasks.PublishOptions{Title: title, Body: body})
}

// GunterLesson keeps a lesson Gunter learned in the project's memory:
// Chip's while it is active (a note with Gunter's tags), else Brine's own
// (a fix memory). Memory off: nothing, and no error (Gunter keeps its
// lessons itself).
func (tm taskMemory) GunterLesson(ctx context.Context, projectID, text string, tags []string) error {
	title := "Gunter: a security lesson"
	if tm.chip.Active(ctx) {
		err := tm.chip.Client().WriteLesson(ctx, tm.project(ctx, projectID), title, text, tags)
		tm.chip.Note(err)
		return err
	}
	st, err := tm.sw.Store(ctx)
	if err != nil {
		return err
	}
	if st == nil {
		return nil
	}
	body := text
	if len(tags) > 0 {
		body += "\n\nTags: " + strings.Join(tags, ", ")
	}
	req := memory.WriteRequest{ProjectID: projectID, Kind: memory.KindFix, Author: "agent:gunter", Body: body, Cut: true}
	if p, err := tm.m.Store().Project(ctx, projectID); err == nil {
		req.ProjectName = p.Name
	}
	_, err = st.Write(ctx, req)
	return err
}
