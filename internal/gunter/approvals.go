package gunter

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Gunter's held calls go to Brine's own approvals (contract v1, section 6):
// each one becomes an approval the person answers where they answer the
// agent's, with a countdown to its deadline and the call's details as
// untrusted plain text. One approval covers that call, once. No answer
// before the deadline: Gunter denies on its own, whether Brine is up or not.

// Question is a held call as Brine asks it.
type Question struct {
	ID        string
	Server    string
	Summary   string
	Untrusted string
	Deadline  time.Time
}

// Gate asks the person (orch.Gate.Ask in the daemon). err or ctx done is no
// answer.
type Gate interface {
	Ask(ctx context.Context, q Question) (approved bool, by string, err error)
}

// pollWait is the long poll of both queues.
const pollWait = 25 * time.Second

// retryAfter is the pause after a failed poll.
var retryAfter = 2 * time.Second

// question turns a held call into what the person reads.
func question(a Approval) Question {
	deadline := a.Expires
	if deadline.IsZero() {
		deadline = time.Now().Add(120 * time.Second)
	}
	summary := "Gunter holds a call to " + a.Server + " until you allow it"
	switch {
	case a.Kind == "dynamic-write":
		summary = "Gunter asks before a test that writes data"
	case a.Kind != "" && a.Kind != "call":
		summary = "Gunter holds a request from " + a.Server + " until you allow it"
	}
	var b strings.Builder
	add := func(k, v string) {
		if v = strings.TrimSpace(v); v != "" {
			fmt.Fprintf(&b, "%s: %s\n", k, v)
		}
	}
	add("kind", a.Kind)
	add("server", a.Server)
	add("tool", a.Tool)
	add("reason", a.Reason)
	add("arguments", a.ArgsPreview)
	return Question{ID: a.ID, Server: a.Server, Summary: summary, Untrusted: strings.TrimSpace(b.String()), Deadline: deadline}
}

// Forward passes Gunter's held calls to gate and its answers back, while
// ctx lasts. It waits while Gunter is off or not ready.
func (m *Manager) Forward(ctx context.Context, gate Gate) {
	var mu sync.Mutex
	asked := map[string]time.Time{} // ids being asked, or answered lately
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
		list, err := c.Approvals(ctx, pollWait)
		if err != nil {
			sleep(ctx, retryAfter)
			continue
		}
		mu.Lock()
		for id, at := range asked {
			if time.Since(at) > 10*time.Minute {
				delete(asked, id)
			}
		}
		var fresh []Approval
		for _, a := range list {
			if _, ok := asked[a.ID]; !ok && a.ID != "" {
				asked[a.ID] = time.Now()
				fresh = append(fresh, a)
			}
		}
		mu.Unlock()
		for _, a := range fresh {
			go m.ask(ctx, c, gate, a)
		}
		if len(list) > 0 && len(fresh) == 0 {
			// Only calls being asked already: Gunter answers the long poll at
			// once while they are listed, so do not spin.
			sleep(ctx, time.Second)
		}
	}
}

func (m *Manager) ask(ctx context.Context, c *Client, gate Gate, a Approval) {
	q := question(a)
	qctx, cancel := context.WithDeadline(ctx, q.Deadline.Add(time.Second))
	defer cancel()
	approved, by, err := gate.Ask(qctx, q)
	if err != nil || (!approved && by == "") {
		return // no answer: Gunter denies at the deadline
	}
	if by == "" {
		by = "user"
	}
	dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), requestTimeout)
	defer dcancel()
	if err := c.Decide(dctx, a.ID, approved, by); err != nil {
		m.cfg.Log.Warn("gunter: answering a held call", "id", a.ID, "err", err)
	}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
