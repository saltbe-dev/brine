package vicent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/gitx"
	"github.com/LucasUltremare/brine/internal/store"
	"github.com/LucasUltremare/brine/internal/vicent/fakebridge"
)

func TestBridgeReferences(t *testing.T) {
	ctx := context.Background()
	h := newBridgeHarness(t)
	h.session("web")
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Paths: []string{"/"}, Settings: "no", By: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	h.b.StopTunnel(o.Project)

	// One of Brine's projects: "site", id proj1.
	repo := t.TempDir()
	h.git(repo, "init", "-q", "-b", "main")
	write(t, repo, "src/theme.css", "body{}\n")
	write(t, repo, ".env", "API_KEY=very-secret\n")
	write(t, repo, "deploy/server.key", "KEY\n")
	h.git(repo, "add", "-A")
	h.git(repo, "commit", "-q", "-m", "one")
	asked := []RefSource{}
	h.b.Refs = RefHooks{
		Repo: func(_ context.Context, s RefSource) (string, string, string, error) {
			asked = append(asked, s)
			if s.Kind == "project" && s.ID == "proj1" {
				return repo, "site", "", nil
			}
			return "", "", "", errors.New("not here")
		},
		Bundle: gitx.New().Reference,
		Find: func(_ context.Context, name string) (string, bool) {
			return "proj1", name == "site" || name == "proj1"
		},
	}

	r, err := h.b.AddReference(ctx, o.Project, RefSource{Kind: "project", ID: "proj1"}, "owner")
	if err != nil || r.ID != "p-proj1" || r.Name != "site" {
		t.Fatalf("%+v %v", r, err)
	}
	p, _ := h.v.Project(o.Project)
	got := p.Refs["p-proj1"]
	if got.Name != "site" || got.Commit != r.Commit {
		t.Fatalf("Vicent got %+v", got)
	}
	b := filepath.Join(t.TempDir(), "r.bundle")
	os.WriteFile(b, got.Bundle, 0o600)
	out, err := exec.Command("git", "bundle", "list-heads", b).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "refs/heads/main") {
		t.Fatalf("bundle: %s %v", out, err)
	}
	dir := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", b, filepath.Join(dir, "c")).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	files, _ := exec.Command("git", "-C", filepath.Join(dir, "c"), "ls-files").Output()
	if strings.TrimSpace(string(files)) != "src/theme.css" {
		t.Fatalf("files %q", files)
	}

	// Again at a newer commit: the same reference, refreshed.
	write(t, repo, "src/theme.css", "body{color:red}\n")
	h.git(repo, "commit", "-qam", "two")
	r2, err := h.b.RefreshReference(ctx, o.Project, "p-proj1", "owner")
	if err != nil || r2.Commit == r.Commit || len(h.b.References(ctx, o.Project)) != 1 {
		t.Fatalf("refresh: %+v %v", r2, err)
	}

	// By conversation: the agent names it.
	if _, err := h.b.ReferenceFor(ctx, "web", "site", "agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.b.ReferenceFor(ctx, "web", "nothing at all", "agent"); err == nil {
		t.Fatal("a name that is neither")
	}

	// Refused: another Vicent project, odd ids; nothing asked of the repos.
	n := len(asked)
	for _, c := range []struct {
		project string
		s       RefSource
	}{
		{"nope", RefSource{Kind: "project", ID: "proj1"}},
		{"../x", RefSource{Kind: "project", ID: "proj1"}},
		{o.Project, RefSource{Kind: "github", ID: "owner/.."}},
		{o.Project, RefSource{Kind: "github", ID: "a/b/c"}},
		{o.Project, RefSource{Kind: "file", ID: "/etc"}},
	} {
		if _, err := h.b.AddReference(ctx, c.project, c.s, "owner"); err == nil {
			t.Errorf("%+v taken", c)
		}
	}
	if len(asked) != n {
		t.Fatalf("the repos were asked for a refused reference: %+v", asked[n:])
	}

	if err := h.b.RemoveReference(ctx, o.Project, "p-proj1", "owner"); err != nil {
		t.Fatal(err)
	}
	if p, _ := h.v.Project(o.Project); len(p.Refs) != 0 || len(h.b.References(ctx, o.Project)) != 0 {
		t.Fatal("not removed")
	}
	if err := h.b.RemoveReference(ctx, o.Project, "p-proj1", "owner"); !errors.Is(err, ErrNoReference) {
		t.Fatal(err)
	}
	for _, e := range h.audit {
		if strings.Contains(e.Detail+e.Outcome, "very-secret") {
			t.Fatal("a value in the audit")
		}
	}
	if !slices.ContainsFunc(h.audit, func(e store.AuditEntry) bool { return e.Action == "vicent_reference" }) {
		t.Fatal("not audited")
	}
}

// Vicent's run stopped at a usage limit: the bridge says so, and when it
// comes back.
func TestBridgeRunAtLimit(t *testing.T) {
	ctx := context.Background()
	h := newBridgeHarness(t)
	h.session("web")
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Paths: []string{"/"}, Settings: "no", By: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	h.b.StopTunnel(o.Project)
	h.v.SetRun(o.Project, fakebridge.Run{ID: "r1", State: "limit", CLI: "codex", ResetsAt: 1797880850000})
	st, err := h.b.State(ctx, "web")
	if err != nil || st.Run == nil || st.Run.Said != "Codex reached its usage limit, so Vicent stopped this work. It works again at 19:20 UTC, Dec 21. Vicent can go on with another connected account, chosen in Vicent." {
		t.Fatalf("%+v %v", st.Run, err)
	}
	if r := h.b.RunOf(ctx, o.Project); r == nil || r.State != "limit" || r.ResetsAt != 1797880850000 {
		t.Fatalf("RunOf %+v", r)
	}
	h.v.SetRun(o.Project, fakebridge.Run{ID: "r2", State: "limit"})
	if st, _ := h.b.State(ctx, "web"); !strings.Contains(st.Run.Said, "The account Vicent uses") || !strings.Contains(st.Run.Said, "not known") {
		t.Fatalf("%q", st.Run.Said)
	}
	h.v.SetRun(o.Project, fakebridge.Run{ID: "r3", State: "done"})
	if st, _ := h.b.State(ctx, "web"); st.Run.Said != "" {
		t.Fatal("said for a run that is not at a limit")
	}
}
