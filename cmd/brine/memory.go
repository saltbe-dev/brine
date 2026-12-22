package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/LucasUltremare/brine/internal/chip"
	"github.com/LucasUltremare/brine/internal/memory"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

// taskMemory connects finished tasks to memory (tasks.Memory). With memory
// off every method does nothing. While Chip is active the notes and the
// brief come from Chip instead, and Brine's memory is left as it is.
type taskMemory struct {
	sw   *memory.Switch
	chip *chip.Service
	m    *session.Manager
	log  *slog.Logger
}

// project is a task's project as Chip knows it.
func (tm taskMemory) project(ctx context.Context, id string) chip.Project {
	p := chip.Project{ID: id, Name: id}
	if tm.m == nil {
		return p
	}
	if sp, err := tm.m.Store().Project(ctx, id); err == nil {
		p.Name = sp.Name
	}
	return p
}

// files are the paths a task's session changed.
func (tm taskMemory) files(ctx context.Context, t store.Task) []string {
	var out []string
	if tm.m == nil {
		return nil
	}
	if d, err := tm.m.Diff(ctx, t.SessionID); err == nil {
		for _, f := range d.Files {
			out = append(out, f.Path)
		}
	}
	return out
}

func (tm taskMemory) warn(msg string, err error, t store.Task) {
	if tm.log != nil {
		tm.log.Warn(msg, "task", t.ID, "err", err)
	}
}

// TaskReviewed writes (or, when the task comes back again, updates) a
// task memory from what exists: the title, the CLI's own summary and the
// files it changed. Brine summarizes nothing itself.
func (tm taskMemory) TaskReviewed(ctx context.Context, t store.Task, summary string) {
	if tm.chip.Active(ctx) {
		title := strings.TrimSpace(t.Title)
		err := tm.chip.Client().WriteTaskNote(ctx, chip.Note{Project: tm.project(ctx, t.ProjectID), Title: title,
			Body: strings.TrimSpace(title + "\n\n" + strings.TrimSpace(summary)), Files: tm.files(ctx, t)})
		tm.chip.Note(err)
		if err != nil {
			// Not written to Brine's memory instead: Chip is the memory now.
			tm.warn("chip: remembering a task", err, t)
		}
		return
	}
	st, err := tm.sw.Store(ctx)
	if err != nil || st == nil {
		if err != nil {
			tm.warn("memory: opening", err, t)
		}
		return
	}
	req := memory.WriteRequest{ProjectID: t.ProjectID, Kind: memory.KindTask, Author: memory.AuthorTask,
		SessionID: t.SessionID, TaskID: t.ID, Cut: true}
	if p, err := tm.m.Store().Project(ctx, t.ProjectID); err == nil {
		req.ProjectName = p.Name
	}
	if x, err := tm.m.Get(ctx, t.SessionID); err == nil {
		req.SessionName = x.Name
	}
	req.Files = tm.files(ctx, t)
	title := strings.TrimSpace(t.Title)
	req.Body = title
	if s := strings.TrimSpace(summary); s != "" {
		req.Body = title + "\n\n" + s
	}
	_, err = st.Write(ctx, req)
	if errors.Is(err, memory.ErrSecretDump) {
		// The summary was mostly secrets: keep the title only.
		req.Body = title
		_, err = st.Write(ctx, req)
	}
	if err != nil {
		tm.warn("memory: remembering a task", err, t)
	}
}

// TaskDiscarded forgets the task's memory: the work is not kept.
func (tm taskMemory) TaskDiscarded(ctx context.Context, t store.Task) {
	if tm.chip.Active(ctx) {
		return // Chip keeps a discarded task's note; the person can forget it there
	}
	st, err := tm.sw.Store(ctx)
	if err != nil || st == nil {
		return
	}
	if _, err := st.ForgetTask(ctx, t.ID, memory.AuthorTask); err != nil {
		tm.warn("memory: forgetting a task", err, t)
	}
}

// TaskBrief is the project's brief when the brief is on for it.
func (tm taskMemory) TaskBrief(ctx context.Context, t store.Task, sessionID string) string {
	if tm.m != nil && tm.m.Briefed(sessionID) {
		return "" // its CLI has it in its instructions already
	}
	if tm.chip.Active(ctx) {
		b, err := tm.chip.Client().Brief(ctx, tm.project(ctx, t.ProjectID))
		tm.chip.Note(err)
		if err != nil {
			tm.warn("chip: the brief", err, t)
			return "" // no memory for this session, rather than Brine's
		}
		return b
	}
	if !tm.sw.BriefOn(ctx, t.ProjectID) {
		return ""
	}
	st, err := tm.sw.Store(ctx)
	if err != nil || st == nil {
		return ""
	}
	name := sessionID
	if x, err := tm.m.Get(ctx, sessionID); err == nil {
		name = x.Name
	}
	b, err := st.UseBrief(ctx, t.ProjectID, name)
	if err != nil {
		tm.warn("memory: the brief", err, t)
		return ""
	}
	return b.Text
}

// MemoryOn reports whether coding sessions have memory now: Chip while it
// is active, else Brine's own when it is on.
func (tm taskMemory) MemoryOn(ctx context.Context) bool {
	return tm.chip.Active(ctx) || tm.sw.Enabled(ctx)
}

// SessionBrief is a coding session's project brief as its CLI starts: from
// Chip while it is active (never from Brine's memory then, even when Chip
// cannot be reached), else Brine's own when its brief is on.
func (tm taskMemory) SessionBrief(ctx context.Context, x store.Session) string {
	if tm.chip.Active(ctx) {
		b, err := tm.chip.Client().Brief(ctx, tm.project(ctx, x.ProjectID))
		tm.chip.Note(err)
		if err != nil {
			if tm.log != nil {
				tm.log.Warn("chip: the brief", "session", x.ID, "err", err)
			}
			return ""
		}
		return b
	}
	if !tm.sw.Enabled(ctx) || !tm.sw.BriefOn(ctx, x.ProjectID) {
		return ""
	}
	st, err := tm.sw.Store(ctx)
	if err != nil || st == nil {
		return ""
	}
	b, err := st.UseBrief(ctx, x.ProjectID, x.Name)
	if err != nil {
		if tm.log != nil {
			tm.log.Warn("memory: the brief", "session", x.ID, "err", err)
		}
		return ""
	}
	return b.Text
}
