package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteErrMapsMissingImage(t *testing.T) {
	sessionImage.Store("brine-base:dev")
	for _, raw := range []string{
		"docker: Error response from daemon: pull access denied for brine-base, repository does not exist",
		"Error: No such image: brine-base:dev",
		"Unable to find image 'brine-base:dev' locally",
	} {
		w := httptest.NewRecorder()
		writeErr(w, errors.New(raw))
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("%q: status %d", raw, w.Code)
		}
		body := w.Body.String()
		if !strings.Contains(body, `"code":"image_missing"`) || !strings.Contains(body, "brine-base:dev") || strings.Contains(body, "pull access") {
			t.Errorf("%q: body %s", raw, body)
		}
	}
	w := httptest.NewRecorder()
	writeErr(w, errors.New("disk full"))
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "disk full") {
		t.Errorf("other errors stay as they are: %d %s", w.Code, w.Body.String())
	}
}

func TestSettingsReportsImage(t *testing.T) {
	ts := server(t)
	code, body := call(t, ts, "GET", "/api/v1/settings", "")
	if code != 200 {
		t.Fatalf("settings: %d %v", code, body)
	}
	img, _ := body["image"].(map[string]any)
	if img == nil || img["ready"] != true {
		t.Errorf("image status: %v", body["image"])
	}
}
