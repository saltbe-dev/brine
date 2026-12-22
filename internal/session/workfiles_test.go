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
	"github.com/LucasUltremare/brine/internal/store"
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
}

// workSetup runs the Files script for real, in a folder standing for the
// container's /workspace, next to a secret outside it.
func workSetup(t *testing.T) (*Manager, string, string, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	m, be, _ := setup(t, 5)
	x, _, err := m.Create(context.Background(), CreateRequest{Project: "api", CLI: "shell", Name: "w"})
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	root, outside := filepath.Join(base, "workspace"), filepath.Join(base, "secret")
	for _, d := range []string{root, outside, filepath.Join(root, "src")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(outside, "key"), "TOP SECRET")
	write(filepath.Join(root, "src", "main.go"), "package main\n")
	write(filepath.Join(root, ".gitignore"), ".env.local\n")
	write(filepath.Join(root, "logo.png"), "\x89PNG\x00\x00")
	write(filepath.Join(root, "big.txt"), strings.Repeat("a", MaxEdit+1))
	_ = os.Symlink(filepath.Join(outside, "key"), filepath.Join(root, "leak"))
	_ = os.Symlink(outside, filepath.Join(root, "out"))
	_ = os.Symlink("src", filepath.Join(root, "lib"))
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	be.runIn = func(argv []string, in []byte) *execx.Result {
		if len(argv) < 7 || argv[2] != workScript {
			return nil
		}
		a := append([]string{}, argv[1:]...)
		a[4] = root
		if argv[5] != env.Workdir {
			t.Errorf("clone %q", argv[5])
		}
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
	return m, x.ID, root, outside
}

func TestWorkFiles(t *testing.T) {
	ctx := context.Background()
	m, id, root, _ := workSetup(t)

	l, more, err := m.ListWork(ctx, id, "")
	if err != nil || more {
		t.Fatalf("list: %v %v", err, more)
	}
	got := map[string]WorkEntry{}
	for _, e := range l {
		got[e.Name] = e
	}
	if _, ok := got[".git"]; ok {
		t.Error(".git listed")
	}
	if !got["src"].Dir || !got["lib"].Dir || !got["lib"].Link || got["main.go"].Name != "" || got["big.txt"].Size != MaxEdit+1 {
		t.Errorf("entries %+v", got)
	}
	if l, _, err := m.ListWork(ctx, id, "lib"); err != nil || len(l) != 1 || l[0].Name != "main.go" {
		t.Errorf("link inside: %+v %v", l, err)
	}

	f, err := m.ReadWork(ctx, id, "src/main.go")
	if err != nil || f.Content != "package main\n" || f.Version != versionOf([]byte("package main\n")) {
		t.Fatalf("read: %+v %v", f, err)
	}
	if f, err := m.ReadWork(ctx, id, "logo.png"); err != nil || !f.Binary || f.Content != "" {
		t.Errorf("binary: %+v %v", f, err)
	}
	if f, err := m.ReadWork(ctx, id, "big.txt"); err != nil || !f.TooLarge || f.Content != "" || f.Size != MaxEdit+1 {
		t.Errorf("big: %v %v", f.TooLarge, err)
	}
	if _, err := m.ReadWork(ctx, id, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing: %v", err)
	}

	// Save over the version read; then a stale save is a conflict.
	v, _, err := m.WriteWork(ctx, id, "src/main.go", f.Version, []byte("package main // 2\n"))
	if err != nil || v != versionOf([]byte("package main // 2\n")) {
		t.Fatalf("write: %q %v", v, err)
	}
	if _, _, err := m.WriteWork(ctx, id, "src/main.go", f.Version, []byte("x")); !errors.Is(err, ErrConflict) {
		t.Errorf("stale save: %v", err)
	}
	if _, _, err := m.WriteWork(ctx, id, "src/main.go", "any", []byte("forced\n")); err != nil {
		t.Errorf("overwrite: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "src", "main.go")); string(b) != "forced\n" {
		t.Errorf("on disk %q", b)
	}
	// A new file: must not exist yet; a parent folder must.
	if _, _, err := m.WriteWork(ctx, id, "src/new.ts", "", []byte("")); err != nil {
		t.Errorf("new: %v", err)
	}
	if _, _, err := m.WriteWork(ctx, id, "src/new.ts", "", []byte("")); !errors.Is(err, ErrConflict) {
		t.Errorf("new over existing: %v", err)
	}
	if _, _, err := m.WriteWork(ctx, id, "no/dir/x", "", []byte("")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("new in missing folder: %v", err)
	}
	if _, _, err := m.WriteWork(ctx, id, "x", "", make([]byte, MaxEdit+1)); !errors.Is(err, ErrBadRequest) {
		t.Errorf("too big: %v", err)
	}

	// .env files: git ignores .env.local, not .env.
	if _, c, err := m.WriteWork(ctx, id, ".env", "", []byte("A=1\n")); err != nil || !c {
		t.Errorf(".env committable: %v %v", c, err)
	}
	if _, c, err := m.WriteWork(ctx, id, ".env.local", "", []byte("A=1\n")); err != nil || c {
		t.Errorf(".env.local committable: %v %v", c, err)
	}
	if f, err := m.ReadWork(ctx, id, ".env"); err != nil || !f.Committable {
		t.Errorf(".env read: %+v %v", f, err)
	}

	if err := m.MakeWorkDir(ctx, id, "docs"); err != nil {
		t.Fatal(err)
	}
	if err := m.MakeWorkDir(ctx, id, "docs"); !errors.Is(err, ErrConflict) {
		t.Errorf("mkdir twice: %v", err)
	}
	if err := m.MoveWork(ctx, id, "src/new.ts", "docs/renamed.ts"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "docs", "renamed.ts")); err != nil {
		t.Error(err)
	}
	if err := m.MoveWork(ctx, id, "docs", "docs/inner"); !errors.Is(err, ErrBadRequest) {
		t.Errorf("into itself: %v", err)
	}
	if err := m.MoveWork(ctx, id, "docs/renamed.ts", ".env"); !errors.Is(err, ErrConflict) {
		t.Errorf("over existing: %v", err)
	}
	if err := m.DeleteWork(ctx, id, "docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "docs")); !os.IsNotExist(err) {
		t.Error("docs still there")
	}
}

func TestWorkFilesStayInside(t *testing.T) {
	ctx := context.Background()
	m, id, root, outside := workSetup(t)
	bad := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err := m.ReadWork(ctx, id, "leak")
	bad("read through a link", err)
	_, _, err = m.ListWork(ctx, id, "out")
	bad("list through a link", err)
	_, _, err = m.WriteWork(ctx, id, "leak", "any", []byte("pwned"))
	bad("write through a link", err)
	_, _, err = m.WriteWork(ctx, id, "out/new", "", []byte("pwned"))
	bad("new file through a linked folder", err)
	bad("mkdir through a link", m.MakeWorkDir(ctx, id, "out/d"))
	bad("move out", m.MoveWork(ctx, id, ".gitignore", "out/x"))
	bad("delete through a link", m.DeleteWork(ctx, id, "out/key"))
	_, err = m.ReadWork(ctx, id, "../secret/key")
	bad("dot-dot", err)
	_, err = m.ReadWork(ctx, id, ".git/config")
	bad(".git", err)

	if b, _ := os.ReadFile(filepath.Join(outside, "key")); string(b) != "TOP SECRET" {
		t.Fatalf("the secret changed: %q", b)
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); !os.IsNotExist(err) {
		t.Fatal("a file appeared outside")
	}
	// Removing the link itself is fine: it is inside, and its target stays.
	if err := m.DeleteWork(ctx, id, "leak"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "leak")); !os.IsNotExist(err) {
		t.Error("link still there")
	}
	if _, err := os.Stat(filepath.Join(outside, "key")); err != nil {
		t.Error("the target went with the link")
	}
}
