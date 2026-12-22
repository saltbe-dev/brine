package notify

import (
	"strings"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/events"
)

func TestMessageFor(t *testing.T) {
	m, sid, ok := MessageFor(events.Event{Type: "session.attention", Data: map[string]any{"id": "s-1", "name": "api 3", "state": "waiting"}})
	if !ok || sid != "s-1" || m.Title != "api 3 needs you" || m.URL != "/s/api%203" {
		t.Fatalf("waiting: %+v %q %v", m, sid, ok)
	}
	// The tool shows; the command (it could hold a secret) does not.
	m, _, _ = MessageFor(events.Event{Type: "session.attention", Data: map[string]any{"id": "s-1", "name": "api", "state": "waiting",
		"activity": map[string]any{"tool": "Bash", "detail": "curl -H 'Authorization: secret'"}}})
	if m.Body != "Asks permission to use Bash." {
		t.Fatalf("waiting with activity: %+v", m)
	}
	if m, _, ok := MessageFor(events.Event{Type: "session.attention", Data: map[string]any{"id": "s-1", "name": "api", "state": "done"}}); !ok || m.Title != "api is done" {
		t.Fatalf("done: %+v", m)
	}
	if _, _, ok := MessageFor(events.Event{Type: "session.attention", Data: map[string]any{"id": "s-1", "name": "api", "state": "working"}}); ok {
		t.Fatal("working should not push")
	}
	m, sid, ok = MessageFor(events.Event{Type: "approval.requested", Data: map[string]any{"id": "a-1", "action": "host_exec", "target": "/home"}})
	if !ok || sid != "" || m.Body != "The Brine agent asks to run a command on this computer · /home" {
		t.Fatalf("approval: %+v", m)
	}
	// A new plan: the push names the action only, never the steps.
	m, _, _ = MessageFor(events.Event{Type: "approval.requested", Data: map[string]any{"id": "a-2", "action": "set_plan", "target": "plan",
		"summary": "Replace the plan with \"x\":\n1. run the migration"}})
	if m.Body != "The Brine agent asks to replace the plan · plan" || strings.Contains(m.Title+m.Body, "migration") {
		t.Fatalf("set_plan push: %+v", m)
	}
	m, sid, ok = MessageFor(events.Event{Type: "repo.updated", Data: map[string]any{"project_id": "p-1", "project": "api", "branch": "main", "default": true, "kind": "moved"}})
	if !ok || sid != "" || m.Title != "api: main has new commits" || m.Tag != "r:p-1:main" {
		t.Fatalf("repo update: %+v %v", m, ok)
	}
	if _, _, ok := MessageFor(events.Event{Type: "repo.updated", Data: map[string]any{"project_id": "p-1", "project": "api", "branch": "brine/x", "kind": "moved"}}); ok {
		t.Fatal("other branches should not push")
	}
	if _, _, ok := MessageFor(events.Event{Type: "session.updated", Data: map[string]any{}}); ok {
		t.Fatal("other events should not push")
	}
}

func TestFreshCoalesces(t *testing.T) {
	s := &Service{Quiet: 50 * time.Millisecond}
	if !s.fresh("a") || s.fresh("a") || !s.fresh("b") {
		t.Fatal("coalescing")
	}
	time.Sleep(60 * time.Millisecond)
	if !s.fresh("a") {
		t.Fatal("quiet period never ended")
	}
}

func TestGunterMessages(t *testing.T) {
	m, _, ok := MessageFor(events.Event{Type: "approval.requested", Data: map[string]any{"id": "a-9", "actor": "gunter",
		"action": "gunter_call", "target": "github", "untrusted": "tool: delete_repo"}})
	if !ok || !strings.Contains(m.Body, "github") || strings.Contains(m.Body, "delete_repo") || m.URL != "/gunter" {
		t.Fatalf("approval %+v", m)
	}
	m, _, ok = MessageFor(events.Event{Type: "gunter.notice", Data: map[string]any{"kind": "ready", "job": "0123456789ab", "project": "app", "title": "<b>IDOR</b>"}})
	if !ok || strings.Contains(m.Body+m.Title, "IDOR") || !strings.Contains(m.Body, "app") {
		t.Fatalf("ready %+v", m)
	}
	if _, _, ok := MessageFor(events.Event{Type: "gunter.notice", Data: map[string]any{"kind": "help", "job": "0123456789ab", "project": "app"}}); !ok {
		t.Fatal("help")
	}
	m, sid, ok := MessageFor(events.Event{Type: "gunter.denied", Data: map[string]string{"id": "s-1", "name": "app-1"}})
	if !ok || sid != "s-1" || !strings.Contains(m.Title, "not reachable") {
		t.Fatalf("denied %+v", m)
	}
}
