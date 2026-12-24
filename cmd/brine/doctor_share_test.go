package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOutsideShared(t *testing.T) {
	home, _ := os.UserHomeDir()
	cases := []struct {
		flavor, goos, dir string
		want              bool
	}{
		{"colima", "darwin", filepath.Join(home, ".brine"), false},
		{"colima", "darwin", "/private/tmp/brine-data", true},
		{"colima", "darwin", "/tmp/x", true},
		{"orbstack", "darwin", "/private/tmp/brine-data", false},
		{"docker-desktop", "darwin", "/private/tmp/brine-data", false},
		{"colima", "linux", "/srv/brine", false},
		{"colima", "darwin", "", false},
	}
	for _, c := range cases {
		if got := outsideShared(c.flavor, c.goos, c.dir); got != c.want {
			t.Errorf("outsideShared(%q, %q, %q) = %v, want %v", c.flavor, c.goos, c.dir, got, c.want)
		}
	}
}
