package notify

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/LucasUltremare/brine/internal/events"
	"github.com/LucasUltremare/brine/internal/store"
)

// Service keeps the Web Push subscriptions and turns events (a session that
// needs you, a finished turn, an approval request) into pushes. Payloads are
// minimal: a session name and a link, never terminal output.
type Service struct {
	St    *store.Store
	VAPID *VAPID
	// Send delivers one push (nil: Sender{VAPID}.Send).
	Send func(ctx context.Context, s Subscription, m Message, ttl time.Duration) error
	Log  *slog.Logger
	// Quiet is the shortest gap between two identical pushes (default 30s).
	Quiet time.Duration

	mu   sync.Mutex
	last map[string]time.Time
}

// PublicKey is the VAPID key browsers subscribe with.
func (s *Service) PublicKey() string {
	if s == nil || s.VAPID == nil {
		return ""
	}
	return s.VAPID.PublicKey()
}

// Subscribe stores a browser's subscription for a device.
func (s *Service) Subscribe(ctx context.Context, deviceID string, sub Subscription, mutes []string) error {
	if s == nil {
		return errors.New("push is not available")
	}
	if err := sub.Validate(); err != nil {
		return err
	}
	return s.St.PutPushSub(ctx, store.PushSub{Endpoint: sub.Endpoint, DeviceID: deviceID, P256dh: sub.P256dh, Auth: sub.Auth, Mutes: cleanMutes(mutes)})
}

// SetMutes changes which sessions a subscription stays quiet about.
func (s *Service) SetMutes(ctx context.Context, endpoint string, mutes []string) error {
	if s == nil {
		return store.ErrNotFound
	}
	return s.St.SetPushMutes(ctx, endpoint, cleanMutes(mutes))
}

// Unsubscribe forgets one subscription.
func (s *Service) Unsubscribe(ctx context.Context, endpoint string) error {
	if s == nil {
		return nil
	}
	return s.St.DeletePushSub(ctx, endpoint)
}

// ForgetDevice drops every subscription of a revoked or signed-out device.
func (s *Service) ForgetDevice(ctx context.Context, deviceID string) {
	if s == nil || deviceID == "" {
		return
	}
	_ = s.St.DeletePushSubsOf(ctx, deviceID)
}

func cleanMutes(m []string) []string {
	out := []string{}
	for _, v := range m {
		if v != "" && len(v) <= 64 && !slices.Contains(out, v) {
			out = append(out, v)
		}
		if len(out) >= 500 {
			break
		}
	}
	return out
}

// Run sends pushes for hub events until ctx ends. It resubscribes when the
// hub drops it for being slow.
func (s *Service) Run(ctx context.Context, hub *events.Hub) {
	for ctx.Err() == nil {
		_, _, ch, cancel := hub.Subscribe(hub.Seq())
		for open := true; open; {
			select {
			case <-ctx.Done():
				cancel()
				return
			case e, ok := <-ch:
				if !ok {
					open = false
					break
				}
				if m, session, ok := MessageFor(e); ok {
					s.Notify(ctx, m, session)
				}
			}
		}
		cancel()
	}
}

// attentionData mirrors session.AttentionEvent (kept loose on purpose: the
// notifier only needs a few fields).
type attentionData struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	State     string `json:"state"`
	CreatedBy string `json:"created_by"`
	Activity  *struct {
		Tool string `json:"tool"`
	} `json:"activity"`
}

// taskData mirrors tasks.Event: only the title and a link are pushed,
// never the prompt, the summary or the code.
type taskData struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	From      string `json:"from"`
	SessionID string `json:"session_id"`
	Error     string `json:"error"`
}

// repoData mirrors watch.Update.
type repoData struct {
	ProjectID string `json:"project_id"`
	Project   string `json:"project"`
	Branch    string `json:"branch"`
	Default   bool   `json:"default"`
	Kind      string `json:"kind"`
}

// limitData mirrors chat.LimitEvent.
type limitData struct {
	Thread string `json:"thread"`
	CLI    string `json:"cli"`
}

var cliNames = map[string]string{"claude": "Claude Code", "codex": "Codex", "gemini": "Gemini CLI", "antigravity": "Antigravity"}

type approvalData struct {
	ID     string `json:"id"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Target string `json:"target"`
	Status string `json:"status"`
}

// MessageFor says what (if anything) to push for an event, and which session
// it is about ("" when none).
func MessageFor(e events.Event) (Message, string, bool) {
	raw, err := json.Marshal(e.Data)
	if err != nil {
		return Message{}, "", false
	}
	switch e.Type {
	case "session.attention":
		var a attentionData
		if json.Unmarshal(raw, &a) != nil || a.Name == "" || a.CreatedBy == "task" {
			// A task's session: the task sends its own push (below).
			return Message{}, "", false
		}
		link := "/s/" + url.PathEscape(a.Name)
		switch a.State {
		case "waiting":
			body := "It is waiting for your answer."
			if a.Activity != nil && a.Activity.Tool != "" {
				// The tool only: a command could hold a secret, and pushes
				// show on the lock screen.
				body = "Asks permission to use " + a.Activity.Tool + "."
			}
			return Message{Title: a.Name + " needs you", Body: body, URL: link, Tag: "s:" + a.ID}, a.ID, true
		case "done":
			return Message{Title: a.Name + " is done", Body: "It finished its turn.", URL: link, Tag: "s:" + a.ID}, a.ID, true
		}
	case "task.changed":
		var t taskData
		if json.Unmarshal(raw, &t) != nil || t.ID == "" || t.Title == "" || t.From == t.Status {
			return Message{}, "", false
		}
		link := "/tasks/" + url.PathEscape(t.ID)
		switch t.Status {
		case "review":
			return Message{Title: t.Title, Body: "Ready for review.", URL: link, Tag: "t:" + t.ID}, t.SessionID, true
		case "needs_you":
			body := "Needs you."
			if t.Error == "timed out" {
				body = "Timed out; it needs you."
			}
			return Message{Title: t.Title, Body: body, URL: link, Tag: "t:" + t.ID}, t.SessionID, true
		}
	case "repo.updated":
		// Only the default branch pushes; the rest shows in the app.
		var u repoData
		if json.Unmarshal(raw, &u) != nil || u.Project == "" || !u.Default || u.Kind != "moved" {
			return Message{}, "", false
		}
		return Message{Title: u.Project + ": " + u.Branch + " has new commits", Body: "New commits on the remote.",
			URL: "/", Tag: "r:" + u.ProjectID + ":" + u.Branch}, "", true
	case "chat.limit":
		var l limitData
		if json.Unmarshal(raw, &l) != nil || l.Thread == "" || cliNames[l.CLI] == "" {
			return Message{}, "", false
		}
		return Message{Title: "Brine stopped: usage limit", Body: cliNames[l.CLI] + " reached its usage limit. Choose what to go on with.",
			URL: "/brine/c/" + url.PathEscape(l.Thread), Tag: "l:" + l.Thread}, "", true
	case "approval.requested":
		var a approvalData
		if json.Unmarshal(raw, &a) != nil || a.ID == "" {
			return Message{}, "", false
		}
		if a.Actor == "gunter" {
			// The server is Brine's own name for it; the tool and its
			// arguments come from the server: never on a lock screen.
			body := "Gunter holds a call until you allow it"
			if a.Target != "" {
				body += " · " + a.Target
			}
			return Message{Title: "Approval needed", Body: body, URL: "/gunter", Tag: "a:" + a.ID}, "", true
		}
		body := "The Brine agent asks to " + actionLabel(a.Action)
		if a.Target != "" {
			body += " · " + a.Target
		}
		return Message{Title: "Approval needed", Body: body, URL: "/", Tag: "a:" + a.ID}, "", true
	case "gunter.notice":
		// The finding's title comes from a project: only the project's name
		// and the kind are pushed.
		var n struct {
			Kind    string `json:"kind"`
			Job     string `json:"job"`
			Project string `json:"project"`
		}
		if json.Unmarshal(raw, &n) != nil || n.Job == "" {
			return Message{}, "", false
		}
		switch n.Kind {
		case "ready":
			return Message{Title: "Gunter: a fix is ready", Body: n.Project + ": tested again and waiting for your review.", URL: "/gunter", Tag: "g:" + n.Job}, "", true
		case "help":
			return Message{Title: "Gunter needs a person", Body: n.Project + ": a fix failed every attempt.", URL: "/gunter", Tag: "g:" + n.Job}, "", true
		}
	case "gunter.denied":
		var d struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if json.Unmarshal(raw, &d) != nil || d.Name == "" {
			return Message{}, "", false
		}
		return Message{Title: "Gunter is on but not reachable", Body: d.Name + " started without the MCP servers Gunter guards.",
			URL: "/gunter", Tag: "gd:" + d.ID}, d.ID, true
	}
	return Message{}, "", false
}

func actionLabel(a string) string {
	switch a {
	case "stop_session":
		return "stop a session"
	case "trash_session":
		return "move a session to the trash"
	case "host_exec":
		return "run a command on this computer"
	case "publish_branch":
		return "publish a branch"
	case "create_session":
		return "start a session"
	case "send_input":
		return "type into a session"
	case "set_plan":
		return "replace the plan"
	case "queue_task":
		return "queue a task"
	}
	if a == "" {
		return "do something"
	}
	return a
}

// Notify pushes m to every subscription that has not muted session.
func (s *Service) Notify(ctx context.Context, m Message, session string) {
	if s == nil || s.St == nil || !s.fresh(m.Tag+"|"+m.Title) {
		return
	}
	subs, err := s.St.PushSubs(ctx)
	if err != nil {
		s.warn("push: listing subscriptions", "err", err)
		return
	}
	send := s.Send
	if send == nil {
		if s.VAPID == nil {
			return
		}
		snd := &Sender{VAPID: s.VAPID}
		send = snd.Send
	}
	for _, p := range subs {
		if session != "" && slices.Contains(p.Mutes, session) {
			continue
		}
		sub := Subscription{Endpoint: p.Endpoint, P256dh: p.P256dh, Auth: p.Auth}
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := send(c, sub, m, 12*time.Hour)
		cancel()
		switch {
		case errors.Is(err, ErrGone):
			_ = s.St.DeletePushSub(ctx, p.Endpoint)
		case err != nil:
			s.warn("push failed", "device", p.DeviceID, "err", err)
		}
	}
}

// fresh reports whether a push with this key was not sent in the last
// Quiet interval, and records it.
func (s *Service) fresh(key string) bool {
	q := s.Quiet
	if q == 0 {
		q = 30 * time.Second
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		s.last = map[string]time.Time{}
	}
	if t, ok := s.last[key]; ok && now.Sub(t) < q {
		return false
	}
	s.last[key] = now
	if len(s.last) > 1000 {
		for k, t := range s.last {
			if now.Sub(t) > q {
				delete(s.last, k)
			}
		}
	}
	return true
}

func (s *Service) warn(msg string, args ...any) {
	if s.Log != nil {
		s.Log.Warn(msg, args...)
	}
}

// Test sends a test push to one subscription.
func (s *Service) Test(ctx context.Context, endpoint string) error {
	subs, err := s.St.PushSubs(ctx)
	if err != nil {
		return err
	}
	for _, p := range subs {
		if p.Endpoint != endpoint {
			continue
		}
		send := s.Send
		if send == nil {
			snd := &Sender{VAPID: s.VAPID}
			send = snd.Send
		}
		err := send(ctx, Subscription{Endpoint: p.Endpoint, P256dh: p.P256dh, Auth: p.Auth},
			Message{Title: "Brine", Body: "Notifications work on this device.", URL: "/", Tag: "test"}, time.Minute)
		if errors.Is(err, ErrGone) {
			_ = s.St.DeletePushSub(ctx, endpoint)
		}
		return err
	}
	return store.ErrNotFound
}
