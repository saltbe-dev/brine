package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/gunter"
	"github.com/LucasUltremare/brine/internal/store"
)

func TestGunterAdminRoutes(t *testing.T) {
	ok := map[string][]string{
		http.MethodGet:  {"status", "tools", "projects/p1", "vendors/v1/report", "fix/0123456789ab"},
		http.MethodPost: {"tools/github/delete_repo/approve", "kill", "findings/p1/f1", "fix/0123456789ab/false-positive"},
	}
	bad := map[string][]string{
		// Brine's own: answered, forwarded or confirmed in Brine only.
		http.MethodGet:  {"approvals", "requests", "status/..", "../status", "tools/x/y", ""},
		http.MethodPost: {"approvals/a1", "requests/r1", "fix/0123456789ab/done", "fix/0123456789ab/approve", "fix/0123456789ab/cancel", "fix/mode", "kill/../approvals"},
	}
	for m, ps := range ok {
		for _, p := range ps {
			if !gunterRouteOK(m, p) {
				t.Errorf("%s %s refused", m, p)
			}
		}
	}
	for m, ps := range bad {
		for _, p := range ps {
			if gunterRouteOK(m, p) {
				t.Errorf("%s %s allowed", m, p)
			}
		}
	}
}

func TestGunterViewersSeeNoCode(t *testing.T) {
	for p, want := range map[string]bool{
		"/api/v1/gunter":                    true,
		"/api/v1/gunter/fixes":              true,
		"/api/v1/gunter/fixes/abc/diff":     false,
		"/api/v1/gunter/admin/tools":        false,
		"/api/v1/gunter/admin/audit/report": false,
	} {
		r := httptest.NewRequest(http.MethodGet, p, nil)
		if got := viewerMayCall(r); got != want {
			t.Errorf("%s: %v", p, got)
		}
	}
	if viewerMayCall(httptest.NewRequest(http.MethodPost, "/api/v1/gunter/fixes/abc/approve", nil)) {
		t.Error("a viewer may approve a fix")
	}
}

type memSettings map[string]string

func (m memSettings) Setting(_ context.Context, k string) (string, bool, error) {
	v, ok := m[k]
	return v, ok, nil
}
func (m memSettings) SetSetting(_ context.Context, k, v string) error { m[k] = v; return nil }

// A fix is never merged or pushed without the person's confirmation.
func TestGunterApproveNeedsConfirmation(t *testing.T) {
	gm := gunter.New(gunter.Config{DataDir: t.TempDir(), Settings: memSettings{},
		Projects: func(context.Context) ([]store.Project, error) { return nil, nil },
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil))})
	s := &Server{Gunter: gm}
	h := s.Handler()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/gunter/fixes/0123456789ab/approve", strings.NewReader(`{"how":"merge"}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "confirmation") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/gunter/fixes/0123456789ab/approve", strings.NewReader(`{"how":"merge","confirm":true}`)))
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown fix: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/gunter/admin/approvals", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("approvals through the tab: %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/gunter", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"absent"`) || !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Fatalf("status: %d %s", w.Code, w.Body)
	}
}

func TestGunterAnswersKeepTheirType(t *testing.T) {
	for in, want := range map[string]string{`{"grade":"A"}`: "application/json", "# Vendor report\n<b>x</b>": "text/plain; charset=utf-8"} {
		if got := gunterType([]byte(in)); got != want {
			t.Errorf("%q: %s", in, got)
		}
	}
}
