package api

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/notify"
	"github.com/LucasUltremare/brine/internal/orch"
	"github.com/LucasUltremare/brine/internal/store"
)

// pairAs makes a code with role and redeems it, returning the device cookie.
func (e *pairEnv) pairAs(role, name string) string {
	e.t.Helper()
	w := e.do("POST", "127.0.0.1:7433", "/api/v1/pair/code", e.owner, `{"role":"`+role+`"}`)
	if w.Code != 201 {
		e.t.Fatalf("code: %d %s", w.Code, w.Body)
	}
	var pc struct{ Code string }
	_ = json.Unmarshal(w.Body.Bytes(), &pc)
	w = e.do("POST", "192.168.1.20:7433", "/api/v1/pair", "", `{"code":"`+pc.Code+`","name":"`+name+`"}`)
	if w.Code != 201 {
		e.t.Fatalf("redeem: %d %s", w.Code, w.Body)
	}
	return cookieFrom(w)
}

func TestViewOnlyDevice(t *testing.T) {
	e := newPairEnv(t)
	const lan = "192.168.1.20:7433"
	if w := e.do("POST", "127.0.0.1:7433", "/api/v1/pair/code", e.owner, `{"role":"admin"}`); w.Code != 400 {
		t.Fatalf("unknown role: %d", w.Code)
	}
	dev := e.pairAs("view", "TV")

	w := e.do("GET", lan, "/api/v1/auth/check", dev, "")
	var id Identity
	_ = json.Unmarshal(w.Body.Bytes(), &id)
	if w.Code != 200 || !id.ReadOnly {
		t.Fatalf("whoami: %d %+v", w.Code, id)
	}
	// The repository list runs gh with the GitHub sign-in: not for viewers.
	if w := e.do("GET", lan, "/api/v1/github/repos", dev, ""); w.Code != 403 {
		t.Errorf("viewer listed GitHub repositories: %d", w.Code)
	}
	if w := e.do("POST", lan, "/api/v1/github/repos", dev, `{"name":"x"}`); w.Code != 403 {
		t.Errorf("viewer created a GitHub repository: %d", w.Code)
	}
	ds, _ := e.auth.Store.Devices(context.Background())
	if len(ds) != 1 || ds[0].Role != "view" {
		t.Fatalf("devices: %+v", ds)
	}
	// Reading is fine; anything that changes state is refused.
	if w := e.do("GET", lan, "/api/v1/devices", dev, ""); w.Code != 200 {
		t.Fatalf("view list: %d", w.Code)
	}
	for _, c := range []struct{ m, p string }{
		{"POST", "/api/v1/sessions"},
		{"POST", "/api/v1/sessions/one/shells"},
		{"POST", "/api/v1/sessions/one/files"},
		{"POST", "/api/v1/sessions/one/input"},
		{"POST", "/api/v1/chat/files"},
		{"POST", "/api/v1/chat/x/continue"},
		{"DELETE", "/api/v1/sessions/one/shells/sh-1"},
		{"POST", "/api/v1/pair/code"},
		{"DELETE", "/api/v1/devices/d-x"},
		{"PATCH", "/api/v1/settings"},
		{"POST", "/api/v1/approvals/a-1"},
		{"POST", "/api/v1/sessions/s-1/pr"},
		{"GET", "/api/v1/accounts/claude/sign-in"},
		{"GET", "/api/v1/mcp/token"},
		{"PUT", "/api/v1/projects/p-1/agent-rule"},
		{"PUT", "/api/v1/plan"},
		{"DELETE", "/api/v1/plan"},
		{"PATCH", "/api/v1/plan/steps/1"},
		{"POST", "/api/v1/audit/1/undo"},
	} {
		if w := e.do(c.m, lan, c.p, dev, `{}`); w.Code != 403 {
			t.Errorf("%s %s by a viewer: %d", c.m, c.p, w.Code)
		}
	}
	// It may still sign itself out.
	if w := e.do("POST", lan, "/api/v1/auth/logout", dev, ""); w.Code != 204 {
		t.Fatalf("viewer logout: %d", w.Code)
	}

	// A full device is not read-only.
	full := e.pairAs("", "Laptop")
	w = e.do("GET", lan, "/api/v1/auth/check", full, "")
	id = Identity{}
	_ = json.Unmarshal(w.Body.Bytes(), &id)
	if id.ReadOnly {
		t.Fatal("full device is read-only")
	}
}

func TestPushRoutes(t *testing.T) {
	e := newPairEnv(t)
	const lan = "192.168.1.20:7433"
	var sent []string
	srv := e.srv
	srv.Push = &notify.Service{St: e.auth.Store, Send: func(_ context.Context, s notify.Subscription, m notify.Message, _ time.Duration) error {
		sent = append(sent, s.Endpoint+" "+m.Title)
		return nil
	}}
	phone := e.pairAs("view", "Phone")
	other := e.pairAs("full", "Laptop")

	// A real-looking subscription (keys from RFC 8291's example).
	const ep = "https://fcm.googleapis.com/fcm/send/abc"
	body := `{"endpoint":"` + ep + `","p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg","mutes":["s-1"]}` // gitleaks:allow (RFC 8291 test vector)
	if w := e.do("POST", lan, "/api/v1/push/subscribe", phone, body); w.Code != 204 {
		t.Fatalf("subscribe: %d %s", w.Code, w.Body)
	}
	bad := strings.Replace(body, "fcm.googleapis.com", "169.254.169.254", 1)
	if w := e.do("POST", lan, "/api/v1/push/subscribe", phone, bad); w.Code != 400 {
		t.Fatalf("subscribe to a foreign host: %d", w.Code)
	}
	// Another device cannot change or drop this subscription.
	if w := e.do("PUT", lan, "/api/v1/push/mutes", other, `{"endpoint":"`+ep+`","mutes":[]}`); w.Code != 404 {
		t.Fatalf("foreign mutes: %d", w.Code)
	}
	if w := e.do("PUT", lan, "/api/v1/push/mutes", phone, `{"endpoint":"`+ep+`","mutes":["s-2"]}`); w.Code != 204 {
		t.Fatalf("mutes: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", lan, "/api/v1/push/test", phone, `{"endpoint":"`+ep+`"}`); w.Code != 204 || len(sent) != 1 {
		t.Fatalf("test push: %d %v", w.Code, sent)
	}
	// Muted sessions stay quiet; others are pushed.
	srv.Push.Notify(context.Background(), notify.Message{Title: "api-2 needs you", Tag: "s:s-2"}, "s-2")
	srv.Push.Notify(context.Background(), notify.Message{Title: "api-1 needs you", Tag: "s:s-1"}, "s-1")
	if len(sent) != 2 || !strings.HasSuffix(sent[1], "api-1 needs you") {
		t.Fatalf("sent: %v", sent)
	}
	// Revoking the device drops its subscriptions.
	ds, _ := e.auth.Store.Devices(context.Background())
	for _, d := range ds {
		if d.Name == "Phone" {
			if w := e.do("DELETE", "127.0.0.1:7433", "/api/v1/devices/"+d.ID, e.owner, ""); w.Code != 204 {
				t.Fatalf("revoke: %d", w.Code)
			}
		}
	}
	if subs, _ := e.auth.Store.PushSubs(context.Background()); len(subs) != 0 {
		t.Fatalf("subscriptions left: %+v", subs)
	}
}

func TestSetDeviceRole(t *testing.T) {
	e := newPairEnv(t)
	const lan = "192.168.1.20:7433"
	const local = "127.0.0.1:7433"
	a := e.pairAs("full", "Laptop")
	b := e.pairAs("full", "Phone")
	ds, _ := e.auth.Store.Devices(context.Background())
	ids := map[string]string{}
	for _, d := range ds {
		ids[d.Name] = d.ID
	}
	role := func(name string) string {
		r, err := e.auth.Store.DeviceRole(context.Background(), ids[name])
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	patch := func(host, cookie, id, body string) int {
		return e.do("PATCH", host, "/api/v1/devices/"+id, cookie, body).Code
	}

	if c := patch(lan, a, ids["Phone"], `{"role":"admin"}`); c != 400 {
		t.Errorf("bad role: %d", c)
	}
	if c := patch(lan, a, "d-nope", `{"role":"view"}`); c != 404 {
		t.Errorf("unknown device: %d", c)
	}
	// A full device may demote another one; it takes effect on the next request.
	if c := patch(lan, a, ids["Phone"], `{"role":"view"}`); c != 204 || role("Phone") != "view" {
		t.Fatalf("demote other: %d %s", c, role("Phone"))
	}
	if w := e.do("POST", lan, "/api/v1/pair/code", b, ""); w.Code != 403 {
		t.Errorf("demoted device still changes things: %d", w.Code)
	}
	// A viewer cannot promote itself or anyone else.
	if c := patch(lan, b, ids["Phone"], `{"role":"full"}`); c != 403 || role("Phone") != "view" {
		t.Errorf("viewer promoted itself: %d", c)
	}
	// The last full device cannot demote itself...
	if c := patch(lan, a, ids["Laptop"], `{"role":"view"}`); c != 409 || role("Laptop") != "full" {
		t.Errorf("last full demoted itself: %d", c)
	}
	// ...but with another full device it can.
	if c := patch(lan, a, ids["Phone"], `{"role":"full"}`); c != 204 {
		t.Fatalf("promote: %d", c)
	}
	if c := patch(lan, a, ids["Laptop"], `{"role":"view"}`); c != 204 || role("Laptop") != "view" {
		t.Errorf("self-demote with another full: %d", c)
	}
	// The owner is not a device, so it may demote the only full device.
	if c := patch(local, e.owner, ids["Phone"], `{"role":"view"}`); c != 204 || role("Phone") != "view" {
		t.Errorf("owner demote: %d", c)
	}
}

func TestSetDeviceRoleStore(t *testing.T) {
	e := newPairEnv(t)
	e.pairAs("full", "Only")
	ds, _ := e.auth.Store.Devices(context.Background())
	if _, err := e.auth.Store.SetDeviceRole(context.Background(), ds[0].ID, "view", true); err != store.ErrLastFull {
		t.Fatalf("want ErrLastFull, got %v", err)
	}
	if prev, err := e.auth.Store.SetDeviceRole(context.Background(), ds[0].ID, "view", false); err != nil || prev != "full" {
		t.Fatalf("unguarded: %q %v", prev, err)
	}
}

func TestSetDeviceRoleAudit(t *testing.T) {
	e := newPairEnv(t)
	e.srv.Orch = &orch.Orchestrator{Gate: &orch.Gate{St: e.auth.Store}}
	a := e.pairAs("full", "Laptop")
	e.pairAs("full", "Phone")
	ds, _ := e.auth.Store.Devices(context.Background())
	var phone string
	for _, d := range ds {
		if d.Name == "Phone" {
			phone = d.ID
		}
	}
	const lan = "192.168.1.20:7433"
	audit := func() []store.AuditEntry {
		l, err := e.auth.Store.Audit(context.Background(), 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	if c := e.do("PATCH", lan, "/api/v1/devices/"+phone, a, `{"role":"view"}`).Code; c != 204 {
		t.Fatalf("demote: %d", c)
	}
	l := audit()
	if len(l) != 1 || l[0].Action != "set_device_role" || l[0].Target != phone ||
		l[0].Detail != "full → view" || l[0].Outcome != "ok" || l[0].Actor != "user (Laptop)" {
		t.Fatalf("audit: %+v", l)
	}
	// Setting the role it already has changes nothing, so nothing is logged.
	e.do("PATCH", lan, "/api/v1/devices/"+phone, a, `{"role":"view"}`)
	// Refused changes are not logged as changes either.
	e.do("PATCH", lan, "/api/v1/devices/"+phone, a, `{"role":"bogus"}`)
	if n := len(audit()); n != 1 {
		t.Fatalf("audit entries: %d", n)
	}
}

type roleTerm struct {
	bytes.Buffer
	resizes int
}

func (f *roleTerm) Resize(int, int) error { f.resizes++; return nil }
func (f *roleTerm) Done() <-chan struct{} { return nil }
func (f *roleTerm) ExitCode() int         { return 0 }
func (f *roleTerm) Close()                {}

// A terminal opened by a full device stops taking input once the device is
// switched to view only.
func TestOpenTerminalCutOffOnDemotion(t *testing.T) {
	old := roleRecheck
	roleRecheck = 0
	t.Cleanup(func() { roleRecheck = old })

	e := newPairEnv(t)
	e.pairAs("full", "Laptop")
	ds, _ := e.auth.Store.Devices(context.Background())
	id := ds[0].ID
	ctx := context.WithValue(context.Background(), identityKey{}, Identity{DeviceID: id, Name: "Laptop"})

	ft := &roleTerm{}
	w := &inputWatch{Terminal: ft, onEnter: func() {}, readOnly: e.srv.readOnlyCheck(ctx)}
	_, _ = w.Write([]byte("ls\n"))
	_ = w.Resize(100, 30)
	if ft.String() != "ls\n" || ft.resizes != 1 {
		t.Fatalf("full device input dropped: %q %d", ft.String(), ft.resizes)
	}

	if _, err := e.auth.Store.SetDeviceRole(context.Background(), id, "view", false); err != nil {
		t.Fatal(err)
	}
	n, _ := w.Write([]byte("rm -rf x\n"))
	_ = w.Resize(120, 40)
	if n != 9 || ft.String() != "ls\n" || ft.resizes != 1 {
		t.Fatalf("demoted device still reaches the terminal: %q %d", ft.String(), ft.resizes)
	}

	// Revoked devices are cut off too.
	if _, err := e.auth.Store.SetDeviceRole(context.Background(), id, "full", false); err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("a"))
	if err := e.auth.Revoke(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("b"))
	if ft.String() != "ls\na" {
		t.Fatalf("revoked device typed: %q", ft.String())
	}
}

// The bridge to Vicent shows a session's code and changes it: a view-only
// device can neither open, read nor accept anything there.
func TestViewOnlyBridge(t *testing.T) {
	e := newPairEnv(t)
	const lan = "192.168.1.20:7433"
	dev := e.pairAs("view", "TV")
	for _, c := range [][2]string{
		{"GET", "/api/v1/vicent/bridge"}, {"GET", "/api/v1/vicent/bridge/p1"},
		{"POST", "/api/v1/vicent/bridge/open"}, {"POST", "/api/v1/vicent/bridge/p1/review"},
		{"POST", "/api/v1/vicent/bridge/p1/accept"}, {"POST", "/api/v1/vicent/bridge/p1/undo"},
		{"POST", "/api/v1/vicent/bridge/p1/settings"},
		{"GET", "/api/v1/vicent/bridge/p1/references"}, {"GET", "/api/v1/vicent/bridge/p1/settings"}, {"POST", "/api/v1/vicent/bridge/p1/references"},
		{"POST", "/api/v1/vicent/bridge/p1/references/p-x/refresh"}, {"DELETE", "/api/v1/vicent/bridge/p1/references/p-x"},
	} {
		if w := e.do(c[0], lan, c[1], dev, `{}`); w.Code != 403 {
			t.Errorf("%s %s: %d", c[0], c[1], w.Code)
		}
	}
}

// The project's Files screen: a viewer changes nothing and never sees the
// project's .env files, not even their names.
func TestViewOnlyProjectFiles(t *testing.T) {
	e := newPairEnv(t)
	const lan = "192.168.1.20:7433"
	dev := e.pairAs("view", "TV")
	for _, c := range []struct{ method, path string }{
		{"PUT", "/api/v1/projects/p1/files/file?path=a.txt"},
		{"DELETE", "/api/v1/projects/p1/files/file?path=a.txt"},
		{"POST", "/api/v1/projects/p1/files/dir?path=d"},
		{"POST", "/api/v1/projects/p1/files/move?path=a&to=b"},
		{"POST", "/api/v1/projects/p1/files/send"},
		{"POST", "/api/v1/projects/p1/files/bring-in"},
		{"POST", "/api/v1/projects/p1/files/discard"},
		{"GET", "/api/v1/projects/p1/env"},
		{"GET", "/api/v1/projects/p1/env/file?path=.env"},
		{"PUT", "/api/v1/projects/p1/env/file?path=.env"},
		{"POST", "/api/v1/projects/p1/env/apply"},
		{"POST", "/api/v1/sessions/s1/main-news/bring"},
	} {
		if w := e.do(c.method, lan, c.path, dev, "x"); w.Code != 403 {
			t.Errorf("viewer %s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
}
