package api

import (
	"encoding/json"
	"testing"

	"github.com/LucasUltremare/brine/internal/vicent"
)

func TestVicentRoutes(t *testing.T) {
	e := newPairEnv(t)
	const lan = "192.168.1.20:7433"
	if w := e.do("GET", lan, "/api/v1/vicent", e.pairAs("full", "Laptop"), ""); w.Code != 404 {
		t.Fatalf("without Vicent: %d", w.Code)
	}
	e.srv.Vicent = vicent.New(vicent.Config{DataDir: t.TempDir(), Instance: "i-test"})
	viewer, full := e.pairAs("view", "TV"), e.pairAs("full", "Phone")

	var v vicentView
	w := e.do("GET", lan, "/api/v1/vicent", viewer, "")
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	if w.Code != 200 || v.State != vicent.StateAbsent || v.CanManage || v.Blocked != "view-only" {
		t.Fatalf("viewer reads: %d %+v", w.Code, v)
	}
	// A view-only device sees the page, and nothing more.
	for _, c := range []struct{ m, p string }{
		{"POST", "/api/v1/vicent/install"},
		{"DELETE", "/api/v1/vicent/install"},
		{"POST", "/api/v1/vicent/start"},
		{"POST", "/api/v1/vicent/restart"},
		{"POST", "/api/v1/vicent/link"},
		{"DELETE", "/api/v1/vicent?data=keep"},
		{"DELETE", "/api/v1/vicent?data=delete"},
		{"PUT", "/api/v1/vicent/menu"},
	} {
		if w := e.do(c.m, lan, c.p, viewer, `{}`); w.Code != 403 {
			t.Errorf("%s %s by a viewer: %d", c.m, c.p, w.Code)
		}
	}
	v = vicentView{}
	w = e.do("GET", lan, "/api/v1/vicent", full, "")
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	if !v.CanManage || v.Blocked == "view-only" {
		t.Fatalf("full device: %+v", v)
	}
	if w := e.do("DELETE", lan, "/api/v1/vicent?data=everything", full, ""); w.Code != 400 {
		t.Errorf("remove without saying what: %d", w.Code)
	}
	// Not installed: no link.
	if w := e.do("POST", lan, "/api/v1/vicent/link", full, `{"path":"/"}`); w.Code != 409 {
		t.Errorf("link to nothing: %d %s", w.Code, w.Body)
	}
}
