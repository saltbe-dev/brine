package api

import (
	"net/http/httptest"
	"testing"
)

func TestIsUpload(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"POST", "/api/v1/sessions/s1/files", true},
		{"POST", "/api/v1/chat/files", true},
		{"PUT", "/api/v1/projects/p1/files/file", true},
		{"PUT", "/api/v1/projects/p1/env/file", true},
		{"POST", "/api/v1/projects/p1/files/file", false},
		{"PUT", "/api/v1/settings", false},
		{"POST", "/api/v1/projects/p1/files/send", false},
	} {
		if got := isUpload(httptest.NewRequest(c.method, c.path, nil)); got != c.want {
			t.Errorf("%s %s: %v", c.method, c.path, got)
		}
	}
}
