package orch

import (
	"context"
	"strings"
	"sync"
	"testing"
)

type fakeRepos struct {
	mu    sync.Mutex
	calls []string
	u     ProjectUpdate
	err   error
}

func (f *fakeRepos) UpdateProject(_ context.Context, project, dir, how string) (ProjectUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, project+" "+how)
	return f.u, f.err
}

// update_project brings a project's folder up to date with Brine's GitHub
// sign-in (not the computer's git), asks as a change does, and is listed
// only when Brine can do it.
func TestUpdateProjectTool(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	ext := r.tok.External(ctx)
	for _, tool := range r.o.Tools() {
		if tool.Name == "update_project" {
			t.Fatal("listed without Repos")
		}
	}
	fr := &fakeRepos{u: ProjectUpdate{Branch: "main", Old: "aaaaaaaaaa", New: "bbbbbbbbbb", Commits: 3}}
	r.o.Repos = fr
	var told []string
	r.o.ProjectUpdated = func(id string) { told = append(told, id) }
	listed := false
	for _, tool := range r.o.Tools() {
		listed = listed || tool.Name == "update_project"
	}
	if !listed {
		t.Fatal("not listed with Repos")
	}

	r.o.Gate.SetMode(ctx, ModeAutopilot, "user")
	text, isErr := callTool(t, r, ext, "update_project", map[string]any{"project": "api"})
	if isErr || !strings.Contains(text, "3 new commits on main") || len(fr.calls) != 1 || !strings.HasSuffix(fr.calls[0], " ") || len(told) != 1 {
		t.Fatalf("update: %q %v %v", text, fr.calls, told)
	}
	if text, isErr := callTool(t, r, ext, "update_project", map[string]any{"project": "nope"}); !isErr || !strings.Contains(text, "no project") {
		t.Fatalf("unknown project: %s", text)
	}
	if text, isErr := callTool(t, r, ext, "update_project", map[string]any{"project": "api", "diverged": "force"}); !isErr {
		t.Fatalf("bad diverged: %s", text)
	}
	// Moving the folder's branch to the remote's always asks, even in Autopilot.
	before := len(fr.calls)
	if text, _ := callTool(t, r, ext, "update_project", map[string]any{"project": "api", "diverged": "remote"}); !strings.Contains(strings.ToLower(text), "approval") || len(fr.calls) != before {
		t.Fatalf("remote without approval: %q %v", text, fr.calls)
	}
	// A folder with commits of its own: the agent is told to ask the user.
	fr.err = &DivergedError{Branch: "main", Own: 1, Remote: 2}
	if text, isErr := callTool(t, r, ext, "update_project", map[string]any{"project": "api"}); !isErr || !strings.Contains(text, "Ask the user") {
		t.Fatalf("diverged: %s", text)
	}
}
