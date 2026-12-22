package session

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/execx"
)

func TestWorkPath(t *testing.T) {
	for in, want := range map[string]string{"a/b.txt": "a/b.txt", "./a//b/": "a/b", ".env": ".env", "x/.gitignore": "x/.gitignore"} {
		if got, err := WorkPath(in, false); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if got, err := WorkPath("", true); err != nil || got != "" {
		t.Errorf("root: %q %v", got, err)
	}
	for _, bad := range []string{"", "/etc/passwd", "../x", "a/../../x", "a/..", ".git/config", "a/.git", "a\nb", "a\\b", strings.Repeat("a", 2000)} {
		if _, err := WorkPath(bad, false); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%q accepted", bad)
		}
	}
	for p, want := range map[string]bool{".env": true, "a/.env.local": true, ".envrc": false, "x.env": false} {
		if IsEnvFile(p) != want {
			t.Errorf("IsEnvFile(%q)", p)
		}
	}
}

// envClone is a folder standing for the container's /workspace, a git clone
// with a link to a secret folder outside it; the fake backend runs the
// script there for real.
func envClone(t *testing.T, be *fakeBackend) (root, outside string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	base := t.TempDir()
	root, outside = filepath.Join(base, "workspace"), filepath.Join(base, "secret")
	for _, d := range []string{filepath.Join(root, "apps", "web"), outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Symlink(outside, filepath.Join(root, "out"))
	_ = os.Symlink(filepath.Join(outside, ".env"), filepath.Join(root, "apps", ".env"))
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	be.runIn = func(argv []string, in []byte) *execx.Result {
		if len(argv) < 5 || argv[2] != putEnvScript {
			return nil
		}
		a := append([]string{}, argv[1:]...)
		if a[3] != env.Workdir {
			t.Errorf("clone %q", a[3])
		}
		a[3] = root
		c := exec.Command("sh", a...)
		c.Stdin = bytes.NewReader(in)
		var o, e bytes.Buffer
		c.Stdout, c.Stderr = &o, &e
		code := 0
		if err := c.Run(); err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				t.Fatal(err)
			}
			code = ee.ExitCode()
		}
		return &execx.Result{Code: code, Stdout: o.Bytes(), Stderr: e.Bytes()}
	}
	return root, outside
}

func TestNewSessionGetsProjectEnv(t *testing.T) {
	ctx := context.Background()
	m, be, _ := setup(t, 5)
	root, outside := envClone(t, be)
	var asked string
	m.SetProjectEnv(func(_ context.Context, project string) (map[string][]byte, error) {
		asked = project
		return map[string][]byte{".env": []byte("API_KEY=sk-1\n"), "apps/web/.env.local": []byte("A=1\n")}, nil
	})
	x, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell", Name: "w"})
	if err != nil {
		t.Fatal(err)
	}
	if asked != x.ProjectID {
		t.Fatalf("asked for %q", asked)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".env")); string(b) != "API_KEY=sk-1\n" {
		t.Fatalf(".env: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "apps", "web", ".env.local")); string(b) != "A=1\n" {
		t.Fatalf("nested: %q", b)
	}
	// Never committed: the clone's exclude names them.
	ex, _ := os.ReadFile(filepath.Join(root, ".git", "info", "exclude"))
	if !strings.Contains(string(ex), "\n.env\n") && !strings.HasPrefix(string(ex), ".env\n") || !strings.Contains(string(ex), ".env.*") {
		t.Fatalf("exclude: %q", ex)
	}
	out, err := exec.Command("git", "-C", root, "status", "--porcelain", "--untracked-files=all").Output()
	if err != nil || strings.Contains(string(out), ".env") {
		t.Fatalf("git sees them: %q %v", out, err)
	}

	// Into the open session again, over its links: none leads out.
	failed, err := m.PutEnvFiles(ctx, x.ID, map[string][]byte{
		".env": []byte("API_KEY=sk-2\n"), "out/.env": []byte("x"), "apps/.env": []byte("x"),
		"nope/.env": []byte("x"), "config.json": []byte("x"), "../.env": []byte("x"),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"out/.env", "apps/.env", "nope/.env", "config.json", "../.env"} {
		if failed[p] == "" {
			t.Errorf("%s was written", p)
		}
	}
	if _, ok := failed[".env"]; ok {
		t.Errorf(".env: %s", failed[".env"])
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".env")); string(b) != "API_KEY=sk-2\n" {
		t.Fatalf("replaced: %q", b)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("something was written outside: %v", ents)
	}
}
