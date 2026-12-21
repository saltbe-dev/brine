package gitx

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReference(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir}, args...)...)
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(repo, "init", "-q", "-b", "main")
	files := map[string]string{
		"app/page.tsx": "x", "README.md": "r", ".env": "K=1", "app/.env.local": "K=2", ".env.example": "K=",
		"certs/server.pem": "p", "deploy/id_rsa": "k", "deploy/id_rsa.pub": "pub", ".npmrc": "//t", "config/credentials.json": "{}",
	}
	for p, c := range files {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(repo, p)), 0o755)
		if err := os.WriteFile(filepath.Join(repo, p), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(repo, "add", "-A")
	git(repo, "commit", "-q", "-m", "one")
	os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("u"), 0o644)
	os.WriteFile(filepath.Join(repo, "app/page.tsx"), []byte("uncommitted"), 0o644)
	head := git(repo, "rev-parse", "HEAD")
	refsBefore, objBefore := git(repo, "show-ref"), git(repo, "count-objects")

	out := filepath.Join(t.TempDir(), "ref.bundle")
	got, err := New().Reference(ctx, repo, "", out, 10<<20)
	if err != nil || got != head {
		t.Fatalf("%q %v", got, err)
	}
	if git(repo, "show-ref") != refsBefore || git(repo, "count-objects") != objBefore {
		t.Fatal("the repository was written to")
	}
	clone := t.TempDir()
	git(clone, "clone", "-q", out, "c")
	c := filepath.Join(clone, "c")
	list := strings.Split(git(c, "ls-files"), "\n")
	slices.Sort(list)
	if want := []string{"README.md", "app/page.tsx", "deploy/id_rsa.pub"}; !slices.Equal(list, want) {
		t.Fatalf("files %q, want %q", list, want)
	}
	if git(c, "rev-list", "--count", "HEAD") != "1" || git(c, "show", "HEAD:app/page.tsx") != "x" {
		t.Fatal("not one commit of HEAD")
	}

	if _, err := New().Reference(ctx, repo, "", out, 10); !errors.Is(err, ErrReferenceTooLarge) {
		t.Fatalf("cap: %v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("an oversize bundle was left")
	}
	// Another ref than HEAD, and nothing that is not one.
	git(repo, "branch", "-q", "other", "HEAD")
	if got, err := New().Reference(ctx, repo, "refs/heads/other", out, 10<<20); err != nil || got != head {
		t.Fatalf("ref: %q %v", got, err)
	}
	for _, rev := range []string{"--output=/tmp/x", "main~1", "@{-1}"} {
		if _, err := New().Reference(ctx, repo, rev, out, 10<<20); err == nil {
			t.Errorf("%q taken", rev)
		}
	}
	empty := t.TempDir()
	git(empty, "init", "-q")
	if _, err := New().Reference(ctx, empty, "", out, 10<<20); err == nil {
		t.Fatal("a repository without commits")
	}
}
