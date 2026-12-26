package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func taskStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "brine.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.AddProject(context.Background(), Project{ID: "p-1", Name: "api", HostPath: "/src/api", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTaskMigration(t *testing.T) {
	s := taskStore(t)
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != len(migrations) {
		t.Fatalf("user_version = %d, %v; want %d", v, err, len(migrations))
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("tasks table: %d, %v", n, err)
	}
}

func TestTaskCreateAndList(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	a, err := s.AddTask(ctx, Task{ProjectID: "p-1", Prompt: "\n  Fix the login bug  \nand add a test", CLI: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Title != "Fix the login bug" || a.Status != TaskQueued || a.TimeoutMin != TaskTimeoutMin || !strings.HasPrefix(a.ID, "t-") {
		t.Fatalf("got %+v", a)
	}
	b, err := s.AddTask(ctx, Task{ProjectID: "p-1", Prompt: "second", CLI: "codex", TimeoutMin: 5, CreatedAt: a.CreatedAt.Add(time.Millisecond)})
	if err != nil {
		t.Fatal(err)
	}
	all, err := s.Tasks(ctx)
	if err != nil || len(all) != 2 || all[0].ID != a.ID || all[1].ID != b.ID {
		t.Fatalf("list: %+v, %v", all, err)
	}
	got, err := s.Task(ctx, b.ID)
	if err != nil || got.TimeoutMin != 5 || got.CLI != "codex" || got.StartedAt != nil {
		t.Fatalf("get: %+v, %v", got, err)
	}
	if _, err := s.Task(ctx, "t-nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing task: %v", err)
	}
	if _, err := s.UpdateTask(ctx, b.ID, TaskRunning, TaskChange{SessionID: Str("s-1")}); err != nil {
		t.Fatal(err)
	}
	q, _ := s.Tasks(ctx, TaskQueued)
	r, _ := s.Tasks(ctx, TaskRunning, TaskNeedsYou)
	if len(q) != 1 || q[0].ID != a.ID || len(r) != 1 || r[0].SessionID != "s-1" {
		t.Fatalf("filtered: %+v %+v", q, r)
	}
}

func TestTaskBadInput(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	for _, c := range []Task{
		{ProjectID: "p-1", Prompt: "  \n ", CLI: "claude"},
		{ProjectID: "p-1", Prompt: strings.Repeat("x", TaskPromptMax+1), CLI: "claude"},
		{ProjectID: "p-1", Prompt: "ok", CLI: "claude", TimeoutMin: TaskTimeoutMinMax + 1},
	} {
		if _, err := s.AddTask(ctx, c); !errors.Is(err, ErrInvalid) {
			t.Errorf("%.20q accepted: %v", c.Prompt, err)
		}
	}
	if _, err := s.AddTask(ctx, Task{ProjectID: "p-nope", Prompt: "x", CLI: "claude"}); err == nil {
		t.Error("unknown project accepted")
	}
}

func TestTaskTitle(t *testing.T) {
	long := strings.Repeat("é", 100)
	if got := TaskTitle(long); len([]rune(got)) != TaskTitleMax || !strings.HasSuffix(got, "…") {
		t.Errorf("long title %q", got)
	}
	if got := TaskTitle("\n\n  hello\nworld"); got != "hello" {
		t.Errorf("got %q", got)
	}
}

func TestTaskTransitions(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	x, err := s.AddTask(ctx, Task{ProjectID: "p-1", Prompt: "do it", CLI: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	// queued cannot jump to review or approved.
	for _, to := range []string{TaskReview, TaskApproved, TaskNeedsYou} {
		if _, err := s.UpdateTask(ctx, x.ID, to, TaskChange{}); !errors.Is(err, ErrIllegalTransition) {
			t.Fatalf("queued → %s: %v", to, err)
		}
	}
	steps := []struct{ to, from string }{
		{TaskRunning, TaskQueued},
		{TaskNeedsYou, TaskRunning},
		{TaskRunning, TaskNeedsYou},
		{TaskReview, TaskRunning},
		{TaskRunning, TaskReview}, // ask for changes
		{TaskReview, TaskRunning},
		{TaskApproved, TaskReview},
	}
	for _, st := range steps {
		got, err := s.UpdateTask(ctx, x.ID, st.to, TaskChange{}, st.from)
		if err != nil || got.Status != st.to {
			t.Fatalf("%s → %s: %+v, %v", st.from, st.to, got, err)
		}
		if st.to == TaskRunning && (got.StartedAt == nil || got.FinishedAt != nil) {
			t.Fatalf("running times: %+v", got)
		}
		if st.to == TaskReview && got.FinishedAt == nil {
			t.Fatalf("review has no finish time: %+v", got)
		}
	}
	// approved is an end.
	for _, to := range []string{TaskRunning, TaskDiscarded, TaskFailed, TaskQueued} {
		if _, err := s.UpdateTask(ctx, x.ID, to, TaskChange{}); !errors.Is(err, ErrIllegalTransition) {
			t.Fatalf("approved → %s: %v", to, err)
		}
	}
	// Staying put only changes fields.
	got, err := s.UpdateTask(ctx, x.ID, TaskApproved, TaskChange{PRURL: Str("https://github.com/o/r/pull/1")})
	if err != nil || got.PRURL == "" {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestTaskFromGuard(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	x, _ := s.AddTask(ctx, Task{ProjectID: "p-1", Prompt: "do it", CLI: "claude"})
	if _, err := s.UpdateTask(ctx, x.ID, TaskRunning, TaskChange{}, TaskReview); !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("from guard ignored: %v", err)
	}
	if _, err := s.UpdateTask(ctx, "t-nope", TaskRunning, TaskChange{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	got, err := s.UpdateTask(ctx, x.ID, TaskFailed, TaskChange{Error: Str("boom")})
	if err != nil || got.Error != "boom" || got.FinishedAt == nil {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, err := s.UpdateTask(ctx, x.ID, TaskDiscarded, TaskChange{}); err != nil {
		t.Fatalf("failed → discarded: %v", err)
	}
}

func TestDeleteProjectDropsTasks(t *testing.T) {
	ctx := context.Background()
	s := taskStore(t)
	if _, err := s.AddTask(ctx, Task{ProjectID: "p-1", Prompt: "do it", CLI: "claude"}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProject(ctx, "p-1"); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.Tasks(ctx); len(all) != 0 {
		t.Fatalf("tasks left: %+v", all)
	}
}

// A task waiting for review does not hold a session slot.
func TestReviewFreesSlot(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "brine.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	if err := s.AddProject(ctx, Project{ID: "p-9", Name: "slots", HostPath: "/x", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddSession(ctx, Session{ID: "s-9", ProjectID: "p-9", Name: "slots-1", CLI: "claude", Status: StatusRunning, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	x, err := s.AddTask(ctx, Task{ProjectID: "p-9", Prompt: "x", CLI: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		status string
		want   int
	}{{TaskRunning, 1}, {TaskReview, 0}, {TaskRunning, 1}} {
		if _, err := s.UpdateTask(ctx, x.ID, c.status, TaskChange{SessionID: Str("s-9")}); err != nil {
			t.Fatal(err)
		}
		if n, err := s.CountActive(ctx, ""); err != nil || n != c.want {
			t.Fatalf("%s: %d active, %v; want %d", c.status, n, err, c.want)
		}
	}
}
