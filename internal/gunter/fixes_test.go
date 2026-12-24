package gunter

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/store"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// fakeSessions are sessions whose clones are real git clones.
type fakeSessions struct {
	t         *testing.T
	root      string
	mu        sync.Mutex
	sessions  map[string]store.Session
	sent      map[string][]string
	attention map[string]string
	at        map[string]time.Time
	trashed   []string
	published []string
	refs      []string
	n         int
}

func (s *fakeSessions) Create(_ context.Context, projectID, cli, ref string) (store.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	id := "s-" + strings.Repeat("0", 11) + string(rune('0'+s.n))
	clone := filepath.Join(s.root, id)
	cmd := exec.Command("git", "clone", "-q", s.sessions["source:"+projectID].ClonePath, clone)
	if out, err := cmd.CombinedOutput(); err != nil {
		s.t.Fatalf("clone: %v %s", err, out)
	}
	run(s.t, clone, "checkout", "-q", "-b", "brine/fix-"+id, ref)
	x := store.Session{ID: id, Name: "app-fix", ProjectID: projectID, CLI: cli, Status: store.StatusRunning, ClonePath: clone, Branch: "brine/fix-" + id}
	s.sessions[id] = x
	s.refs = append(s.refs, ref)
	return x, nil
}

func (s *fakeSessions) Send(_ context.Context, id, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent[id] = append(s.sent[id], text)
	return nil
}

func (s *fakeSessions) Attention(id string) (string, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attention[id], s.at[id]
}

func (s *fakeSessions) Session(_ context.Context, id string) (store.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	x, ok := s.sessions[id]
	if !ok {
		return x, store.ErrNotFound
	}
	return x, nil
}

func (s *fakeSessions) Trash(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trashed = append(s.trashed, id)
	delete(s.sessions, id)
	return nil
}

func (s *fakeSessions) Publish(_ context.Context, id, title, _ string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.published = append(s.published, id+" "+title)
	return "https://github.com/o/r/pull/1", nil
}

func (s *fakeSessions) done(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attention[id], s.at[id] = attentionDone, time.Now().Add(time.Second)
}

// TestFixFlow: a finding's fix session opens at Gunter's branch, its commit
// reaches Gunter's worktree for the re-test, and the approved fix is merged
// only through Approve.
func TestFixFlow(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
		t.Setenv(k, v)
	}
	proj := t.TempDir()
	run(t, proj, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(proj, "main.go"), []byte("package main // load by id\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, ".gitignore"), []byte(".gunter/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, proj, "add", ".")
	run(t, proj, "commit", "-q", "-m", "first")
	job := "0123456789ab"
	branch := "gunter/fix-" + job
	worktree := filepath.Join(proj, ".gunter", "fix", job)
	run(t, proj, "branch", branch)
	run(t, proj, "worktree", "add", "-q", worktree, branch)

	f.on(t, store.Project{ID: "p1", Name: "app", HostPath: proj}, ModeFix)
	f.m.setState(StateReady, "")
	fs := &fakeSessions{t: t, root: t.TempDir(), sessions: map[string]store.Session{"source:p1": {ClonePath: proj}},
		sent: map[string][]string{}, attention: map[string]string{}, at: map[string]time.Time{}}
	h := Hooks{Sessions: fs}

	payload, _ := json.Marshal(FixSession{Job: job, Project: proj, Worktree: worktree, Branch: branch, Base: "main",
		Attempt: 1, MaxAttempts: 3, Finding: Finding{ID: "f1", Rule: "idor-lookup", Title: "IDOR in main.go", Severity: "high"},
		Prompt: "Add an owner check to the lookup."})
	a := f.m.handle(ctx, h, Request{ID: "r1", Kind: KindFixSession, Payload: payload})
	if !a.OK {
		t.Fatalf("fix_session: %+v", a)
	}
	sid := a.Result.(map[string]string)["session"]
	if fs.refs[0] != run(t, proj, "rev-parse", branch) {
		t.Fatal("the session does not start at Gunter's branch")
	}
	prompt := fs.sent[sid][0]
	if !strings.Contains(prompt, "Add an owner check") || !strings.Contains(prompt, "Do not push") {
		t.Fatalf("prompt: %s", prompt)
	}
	// A worktree path from elsewhere is refused.
	bad, _ := json.Marshal(FixSession{Job: job, Project: proj, Worktree: "/etc", Branch: branch, Attempt: 1, Prompt: "x"})
	if a := f.m.handle(ctx, h, Request{ID: "r2", Kind: KindFixSession, Payload: bad}); a.OK {
		t.Fatal("foreign worktree accepted")
	}

	// The turn ends without a commit: waiting, no re-test.
	fs.done(sid)
	f.m.watchFixes(ctx, h)
	if fx, _ := f.m.Fix(ctx, job); fx.Status != StatusWaiting {
		t.Fatalf("status %s", fx.Status)
	}
	f.g.mu.Lock()
	if f.g.doneJob != "" {
		t.Fatal("re-test without a commit")
	}
	f.g.mu.Unlock()

	// The session commits: the re-test runs with its commit in the worktree.
	clone := fs.sessions[sid].ClonePath
	if err := os.WriteFile(filepath.Join(clone, "main.go"), []byte("package main // load by id and owner\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, clone, "commit", "-q", "-am", "Check the owner on lookup")
	f.g.mu.Lock()
	f.g.doneState = JobReady
	f.g.mu.Unlock()
	if err := f.m.Retest(ctx, h, job); err != nil {
		t.Fatal(err)
	}
	if got := run(t, worktree, "log", "-1", "--format=%s"); got != "Check the owner on lookup" {
		t.Fatalf("worktree head: %s", got)
	}
	f.g.mu.Lock()
	if f.g.doneJob != job || !strings.Contains(f.g.doneNote, "Check the owner") {
		t.Fatalf("done %q %q", f.g.doneJob, f.g.doneNote)
	}
	f.g.mu.Unlock()

	// fix_ready: the fix waits for the person.
	head := run(t, proj, "rev-parse", branch)
	// Gunter names the base by its commit.
	base := run(t, proj, "rev-parse", "main")
	payload, _ = json.Marshal(FixReady{Job: job, Project: proj, Branch: branch, Base: base, Head: head, Title: "Fix IDOR", Body: "<script>x</script>"})
	if a := f.m.handle(ctx, h, Request{ID: "r3", Kind: KindFixReady, Payload: payload}); !a.OK {
		t.Fatalf("fix_ready: %+v", a)
	}
	fx, _ := f.m.Fix(ctx, job)
	if fx.Status != StatusReady || fx.Ready.Body != "<script>x</script>" {
		t.Fatalf("ready: %+v", fx)
	}
	if run(t, proj, "log", "-1", "--format=%s", "main") != "first" {
		t.Fatal("merged before the approval")
	}
	// Merge refuses a dirty folder.
	if err := os.WriteFile(filepath.Join(proj, "main.go"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.Approve(ctx, h, job, "merge", "user"); err == nil {
		t.Fatal("merged into a dirty folder")
	}
	run(t, proj, "checkout", "-q", "--", "main.go")
	// Or into a branch that does not hold the base.
	run(t, proj, "checkout", "-q", "--orphan", "elsewhere")
	run(t, proj, "commit", "-q", "--allow-empty", "-m", "unrelated")
	if _, err := f.m.Approve(ctx, h, job, "merge", "user"); err == nil {
		t.Fatal("merged into an unrelated branch")
	}
	run(t, proj, "checkout", "-q", "main")
	// The dialog names the branch checked out, not Gunter's base commit.
	listed := f.m.Fixes(ctx)
	f.m.FixTargets(ctx, h, listed)
	if len(listed) != 1 || listed[0].Target != "main" {
		t.Fatalf("target: %+v", listed)
	}
	if _, err := f.m.Approve(ctx, h, job, "merge", "user"); err != nil {
		t.Fatal(err)
	}
	if run(t, proj, "log", "-1", "--format=%s", "main^2") != "Check the owner on lookup" {
		t.Fatal("not merged")
	}
	fx, _ = f.m.Fix(ctx, job)
	f.g.mu.Lock()
	defer f.g.mu.Unlock()
	if fx.MergedInto != "main" {
		t.Fatalf("merged into %q", fx.MergedInto)
	}
	if fx.Status != StatusApproved || len(f.g.approved) != 1 || f.g.approved[0] != job {
		t.Fatalf("approved: %+v %v", fx, f.g.approved)
	}
}

func TestRetestCouldNotRun(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	proj := t.TempDir()
	run(t, proj, "init", "-q", "-b", "main")
	run(t, proj, "commit", "-q", "--allow-empty", "-m", "first")
	job := "aaaaaaaaaaaa"
	branch := "gunter/fix-" + job
	worktree := filepath.Join(proj, ".gunter", "fix", job)
	run(t, proj, "branch", branch)
	run(t, proj, "worktree", "add", "-q", worktree, branch)
	f.on(t, store.Project{ID: "p1", Name: "app", HostPath: proj}, ModeFix)
	f.m.setState(StateReady, "")
	fs := &fakeSessions{t: t, root: t.TempDir(), sessions: map[string]store.Session{"source:p1": {ClonePath: proj}},
		sent: map[string][]string{}, attention: map[string]string{}, at: map[string]time.Time{}}
	h := Hooks{Sessions: fs}
	payload, _ := json.Marshal(FixSession{Job: job, Project: proj, Worktree: worktree, Branch: branch, Base: "main", Attempt: 1, Prompt: "fix"})
	a := f.m.handle(ctx, h, Request{ID: "r1", Kind: KindFixSession, Payload: payload})
	sid := a.Result.(map[string]string)["session"]
	run(t, fs.sessions[sid].ClonePath, "commit", "-q", "--allow-empty", "-m", "fix")
	f.g.mu.Lock()
	f.g.doneCode = 422
	f.g.mu.Unlock()
	if err := f.m.Retest(ctx, h, job); err == nil {
		t.Fatal("no error")
	}
	fx, _ := f.m.Fix(ctx, job)
	if fx.Status != StatusWaiting || !strings.Contains(fx.Note, "could not run") {
		t.Fatalf("fix %+v", fx)
	}
	// Rejected: Gunter cancels, the session goes to the trash.
	if _, err := f.m.Reject(ctx, h, job, "user", "not now"); err != nil {
		t.Fatal(err)
	}
	if len(fs.trashed) != 1 || len(f.g.cancelled) != 1 {
		t.Fatalf("trashed %v cancelled %v", fs.trashed, f.g.cancelled)
	}
}
