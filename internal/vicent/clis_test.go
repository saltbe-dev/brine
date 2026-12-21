package vicent

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"
)

func (h *harness) launches() (n int, last string, restart bool) {
	h.be.mu.Lock()
	defer h.be.mu.Unlock()
	for i, a := range h.be.execs {
		if len(a) > 3 && a[0] == "brine-launch" && a[2] == "start" {
			n, last, restart = n+1, h.be.stdins[i], strings.Contains(strings.Join(a, " "), "--restart")
		}
	}
	return
}

func connected(list []CLI) map[string]bool {
	out := map[string]bool{}
	for _, c := range list {
		out[c.ID] = c.Connected
	}
	return out
}

// Vicent gets every connected CLI's account; a change reaches it once it
// is idle, never while it works.
func TestVicentAccounts(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, "amd64", nil)
	h.cred.set("codex", map[string]string{}) // signed in: its folder
	h.cred.set("gemini", map[string]string{"GEMINI_API_KEY": "gem-1"})
	h.m.cfg.ChatLimits = func(context.Context) (map[string]int64, error) { return map[string]int64{"codex": 1797880850000}, nil }
	h.rel.release(t, "1.0.0", "amd64")
	h.install(t)
	waitState(t, h.m, StateReady)

	h.be.mu.Lock()
	sp := h.be.specs[0]
	h.be.mu.Unlock()
	mounted := false
	for _, mt := range sp.Mounts {
		mounted = mounted || mt.Target == "/home/brine/.codex"
	}
	if !mounted {
		t.Fatal("no Codex sign-in folder")
	}
	_, in, _ := h.launches()
	if !strings.Contains(in, "GEMINI_API_KEY=gem-1\n") || !strings.Contains(in, "CLAUDE_CODE_OAUTH_TOKEN=tok-123\n") || strings.Contains(in, "not-for-vicent") {
		t.Fatalf("stdin %q", in)
	}
	list := h.m.CLIs(ctx)
	if c := connected(list); !c["claude"] || !c["codex"] || !c["gemini"] || c["antigravity"] {
		t.Fatalf("connected %v", c)
	}
	if list[1].ID != "codex" || !list[1].Limited || list[1].ResetsAt != 1797880850000 || list[0].Limited {
		t.Fatalf("limits %+v", list)
	}
	if len(list[0].Models) < 2 || list[0].Models[0].ID != "default" || len(list[2].Models) != 1 {
		t.Fatalf("models %+v", list)
	}
	for _, c := range list {
		cheap := 0
		for _, m := range c.Models {
			if m.Cheap {
				cheap++
			}
		}
		if cheap > 1 || (c.ID == "claude" && cheap != 1) {
			t.Fatalf("%s: %d cheap models", c.ID, cheap)
		}
	}
	if !strings.Contains(string(mustJSON(list)), `"id":"haiku","name":"Haiku","cheap":true`) {
		t.Fatal("cheap not sent")
	}
	b, _ := json.Marshal(list)
	if strings.Contains(string(b), "gem-1") || strings.Contains(string(b), "tok-123") {
		t.Fatal("a secret in the list")
	}

	// A new key: not in Vicent yet, so not offered there.
	h.cred.set("gemini", map[string]string{"GEMINI_API_KEY": "gem-2"})
	if c := connected(h.m.CLIs(ctx)); c["gemini"] || !c["claude"] {
		t.Fatalf("connected %v", c)
	}
	n0, _, _ := h.launches()
	h.m.applyCreds(ctx) // used a moment ago
	yes, no := true, false
	h.m.mu.Lock()
	h.m.last = time.Now().Add(-time.Hour)
	h.m.mu.Unlock()
	h.be.mu.Lock()
	h.be.busy = &yes
	h.be.mu.Unlock()
	h.m.applyCreds(ctx) // at work
	if n, _, _ := h.launches(); n != n0 {
		t.Fatal("started again while in use or at work")
	}
	h.be.mu.Lock()
	h.be.busy = &no
	h.be.mu.Unlock()
	h.m.applyCreds(ctx)
	n, in, restart := h.launches()
	if n != n0+1 || !restart || !strings.Contains(in, "GEMINI_API_KEY=gem-2\n") || h.m.getState() != StateReady {
		t.Fatalf("not started again: %d %v %s", n-n0, restart, h.m.getState())
	}
	if c := connected(h.m.CLIs(ctx)); !c["gemini"] {
		t.Fatalf("connected %v", c)
	}
	h.m.applyCreds(ctx)
	if n2, _, _ := h.launches(); n2 != n {
		t.Fatal("started again for nothing")
	}

	// Antigravity's key gives way to Gemini CLI's: nothing changes.
	h.cred.set("antigravity", map[string]string{"GEMINI_API_KEY": "agy-1"})
	if h.m.credsStale(ctx) {
		t.Fatal("stale for a key Vicent would not get")
	}

	// Every account gone: Vicent stops and says so.
	h.cred.connected = false
	h.cred.set("codex", nil)
	h.cred.set("gemini", nil)
	h.cred.set("antigravity", nil)
	h.m.mu.Lock()
	h.m.last = time.Now().Add(-time.Hour)
	h.m.mu.Unlock()
	h.m.applyCreds(ctx)
	if h.m.getState() != StateNoAccount {
		t.Fatalf("state %s", h.m.getState())
	}
}

// Brine tells Vicent the CLIs when it is ready and whenever they change.
func TestVicentHearsTheCLIs(t *testing.T) {
	h := newBridgeHarness(t)
	var mu sync.Mutex
	limits := map[string]int64{}
	h.b.M.cfg.ChatLimits = func(context.Context) (map[string]int64, error) {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(limits), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.b.RunCLIs(ctx, time.Hour) // only the start and CLIsChanged
	got := func() []CLI {
		var l []CLI
		_ = json.Unmarshal(h.v.CLIList(), &l)
		return l
	}
	eventually(t, "the list", func() bool { l := got(); return len(l) == 4 && l[0].ID == "claude" && l[0].Connected })
	mu.Lock()
	limits["claude"] = 1797880850000
	mu.Unlock()
	h.b.CLIsChanged()
	eventually(t, "the limit", func() bool { l := got(); return len(l) == 4 && l[0].Limited && l[0].ResetsAt == 1797880850000 })

	puts := func() int {
		n := 0
		for _, c := range h.v.Calls {
			if c == "PUT /api/brine/clis" {
				n++
			}
		}
		return n
	}
	n := puts()
	h.b.CLIsChanged()
	time.Sleep(100 * time.Millisecond)
	if puts() != n {
		t.Fatal("sent again with nothing changed")
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }
