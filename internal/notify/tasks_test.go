package notify

import (
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/chat"
	"github.com/LucasUltremare/brine/internal/events"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
	"github.com/LucasUltremare/brine/internal/tasks"
)

func taskEvent(status, from, errText string) events.Event {
	t := store.Task{ID: "t-1", Title: "Fix the login bug", Prompt: "Fix the login bug with token sk-secret", Status: status,
		SessionID: "s-9", Summary: "Changed auth.go", Error: errText}
	return events.Event{Type: tasks.EventTaskChanged, Data: tasks.Event{Task: t, From: from}}
}

func TestTaskPushes(t *testing.T) {
	m, sid, ok := MessageFor(taskEvent(store.TaskReview, store.TaskRunning, ""))
	if !ok || sid != "s-9" || m.Title != "Fix the login bug" || m.Body != "Ready for review." || m.URL != "/tasks/t-1" {
		t.Fatalf("review: %+v %q %v", m, sid, ok)
	}
	// Title and link only: never the prompt, the summary or the code.
	if s := m.Title + m.Body + m.URL; strings.Contains(s, "sk-secret") || strings.Contains(s, "auth.go") {
		t.Fatalf("leaked: %+v", m)
	}
	if m, _, ok := MessageFor(taskEvent(store.TaskNeedsYou, store.TaskRunning, "")); !ok || m.Body != "Needs you." {
		t.Fatalf("needs you: %+v", m)
	}
	if m, _, ok := MessageFor(taskEvent(store.TaskNeedsYou, store.TaskRunning, tasks.TimedOut)); !ok || m.Body != "Timed out; it needs you." {
		t.Fatalf("timed out: %+v", m)
	}
	// No push without a change of status, nor for other statuses.
	for _, e := range []events.Event{
		taskEvent(store.TaskReview, store.TaskReview, "push failed"),
		taskEvent(store.TaskRunning, store.TaskQueued, ""),
		taskEvent(store.TaskApproved, store.TaskReview, ""),
		taskEvent(store.TaskQueued, "", ""),
	} {
		if m, _, ok := MessageFor(e); ok {
			t.Errorf("pushed %+v", m)
		}
	}
}

func TestTaskSessionAttentionIsQuiet(t *testing.T) {
	e := events.Event{Type: session.EventSessionAttention, Data: session.AttentionEvent{ID: "s-9", Name: "api-3", State: "done", CreatedBy: session.CreatedByTask}}
	if m, _, ok := MessageFor(e); ok {
		t.Fatalf("task session pushed: %+v", m)
	}
	e.Data = session.AttentionEvent{ID: "s-9", Name: "api-3", State: "done", CreatedBy: "user"}
	if _, _, ok := MessageFor(e); !ok {
		t.Fatal("a user's session stopped pushing")
	}
}

func TestUsageLimitPush(t *testing.T) {
	m, _, ok := MessageFor(events.Event{Type: chat.EventLimit, Data: chat.LimitEvent{Thread: "th-1", CLI: "claude"}})
	if !ok || m.URL != "/brine/c/th-1" || !strings.Contains(m.Body, "Claude Code reached its usage limit") {
		t.Fatalf("%+v %v", m, ok)
	}
}
