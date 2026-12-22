package orch

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/store"
)

func outsideGate(t *testing.T) *Gate {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "brine.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &Gate{St: st}
}

func waitPending(t *testing.T, g *Gate) store.Approval {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if list, _ := g.St.Approvals(context.Background(), store.ApprovalPending, 10); len(list) == 1 {
			return list[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no pending approval")
	return store.Approval{}
}

// An outside request asks even in Autopilot, carries its deadline and its
// untrusted text, and gets the person's answer.
func TestAskOutsideApproved(t *testing.T) {
	g := outsideGate(t)
	ctx := context.Background()
	if err := g.SetMode(ctx, ModeAutopilot, "user"); err != nil {
		t.Fatal(err)
	}
	type res struct {
		ok bool
		by string
		e  error
	}
	out := make(chan res, 1)
	dl := time.Now().Add(time.Minute)
	go func() {
		ok, by, err := g.Ask(ctx, Outside{Key: "a1", Actor: "gunter", Action: "gunter_call", Target: "github",
			Summary: "Gunter holds a call", Untrusted: "tool: <b>x</b>", Deadline: dl})
		out <- res{ok, by, err}
	}()
	a := waitPending(t, g)
	if a.Untrusted != "tool: <b>x</b>" || a.ExpiresAt == nil || a.ExpiresAt.UnixMilli() != dl.UnixMilli() {
		t.Fatalf("approval %+v", a)
	}
	if _, err := g.Decide(ctx, a.ID, true, "phone"); err != nil {
		t.Fatal(err)
	}
	r := <-out
	if !r.ok || r.by != "phone" || r.e != nil {
		t.Fatalf("answer %+v", r)
	}
}

// No answer by the deadline: a denial, and the approval is marked expired.
func TestAskOutsideExpires(t *testing.T) {
	g := outsideGate(t)
	ctx := context.Background()
	ok, by, err := g.Ask(ctx, Outside{Key: "a2", Actor: "gunter", Action: "gunter_call", Summary: "x", Deadline: time.Now().Add(300 * time.Millisecond)})
	if ok || by != "" || err != nil {
		t.Fatalf("got %v %q %v", ok, by, err)
	}
	list, _ := g.St.Approvals(ctx, "", 10)
	if len(list) != 1 || list[0].Status != store.ApprovalExpired {
		t.Fatalf("approvals %+v", list)
	}
	if _, _, err := g.Ask(ctx, Outside{Key: "a3", Deadline: time.Now().Add(-time.Second)}); err == nil {
		t.Fatal("an expired request was asked")
	}
}

func TestGunterTokens(t *testing.T) {
	tok, err := LoadTokens(filepath.Join(t.TempDir(), "key"), nil)
	if err != nil {
		t.Fatal(err)
	}
	g := tok.Gunter("s-abc")
	if id, ok := tok.CheckGunter(g); !ok || id != "s-abc" {
		t.Fatalf("check %q %v", id, ok)
	}
	for _, bad := range []string{tok.Memory("s-abc"), tok.LLM("s-abc"), g + "x", "brine_gun_s-abc_00", ""} {
		if _, ok := tok.CheckGunter(bad); ok {
			t.Fatalf("took %q", bad)
		}
	}
	if _, ok := tok.Check(context.Background(), g); ok {
		t.Fatal("a Gunter token opens Brine's MCP")
	}
}
