package orch

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/store"
)

// A project with no GitHub origin: approving merges the session's branch in
// the project's own folder.
func TestMergeLocal(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	folder := filepath.Join(root, "shop")
	testGit(t, root, "init", "-q", "-b", "main", folder)
	write(t, filepath.Join(folder, "a.txt"), "one")
	testGit(t, folder, "add", ".")
	testGit(t, folder, "commit", "-qm", "first")
	clone := filepath.Join(root, "clone")
	testGit(t, root, "clone", "-q", folder, clone)
	testGit(t, clone, "checkout", "-q", "-b", "brine/shop-1")
	write(t, filepath.Join(clone, "b.txt"), "two")
	testGit(t, clone, "add", ".")
	testGit(t, clone, "commit", "-qm", "add b")

	st, err := store.Open(filepath.Join(root, "brine.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now()
	if err := st.AddProject(ctx, store.Project{ID: "p1", Name: "shop", HostPath: folder, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	x := store.Session{ID: "s1", ProjectID: "p1", Name: "shop-1", CLI: "claude", Status: store.StatusRunning,
		ContainerName: "c", ClonePath: clone, Branch: "brine/shop-1", CreatedBy: "task", CreatedAt: now, UpdatedAt: now}
	p := &Publisher{St: st}

	if p.OnGitHub(ctx, "p1") {
		t.Error("a folder with no origin is not on GitHub")
	}
	testGit(t, folder, "remote", "add", "origin", "https://github.com/o/r.git")
	if !p.OnGitHub(ctx, "p1") {
		t.Error("a GitHub origin is on GitHub")
	}
	testGit(t, folder, "remote", "remove", "origin")

	// A dirty folder is refused and left alone.
	write(t, filepath.Join(folder, "a.txt"), "changed")
	if _, err := p.MergeLocal(ctx, x, "Add b"); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("dirty folder: %v", err)
	}
	testGit(t, folder, "checkout", "--", "a.txt")

	into, err := p.MergeLocal(ctx, x, "Add b")
	if err != nil || into != "main" {
		t.Fatalf("merge: %q %v", into, err)
	}
	if read(t, filepath.Join(folder, "b.txt")) != "two" {
		t.Error("the file did not arrive")
	}
	if subj := testGit(t, folder, "log", "-1", "--format=%s"); subj != "Merge brine/shop-1: Add b" {
		t.Errorf("merge commit: %q", subj)
	}
	if refs := testGit(t, folder, "for-each-ref", "refs/brine-merge"); refs != "" {
		t.Errorf("left behind: %s", refs)
	}
	if s := testGit(t, folder, "status", "--porcelain"); s != "" {
		t.Errorf("status: %s", s)
	}
}
