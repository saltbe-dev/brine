package api

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/gitx"
	"github.com/LucasUltremare/brine/internal/paths"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
	"github.com/LucasUltremare/brine/internal/tasks"
)

type okPublisher struct{ direct, local []bool }

func (p *okPublisher) Publish(_ context.Context, _ store.Session, o tasks.PublishOptions) (string, error) {
	p.direct = append(p.direct, o.Direct)
	p.local = append(p.local, o.Local)
	if o.Direct {
		return "", nil
	}
	return "https://github.com/o/r/pull/1", nil
}

type taskEnv struct {
	ts    *httptest.Server
	sched *tasks.Scheduler
	m     *session.Manager
	data  string
	pub   *okPublisher
}

func taskServer(t *testing.T) taskEnv {
	t.Helper()
	data := t.TempDir()
	st, err := store.Open(filepath.Join(data, "brine.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	repo := t.TempDir()
	for _, a := range [][]string{{"init", "-q"}, {"-c", "user.name=T", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "i"}} {
		c := exec.Command("git", a...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	m := session.New(st, &okBackend{names: map[string]string{}}, gitx.New(), session.Config{DataDir: data, Image: "img", MaxActive: 2})
	if _, err := m.AddProject(context.Background(), repo, "demo"); err != nil {
		t.Fatal(err)
	}
	pub := &okPublisher{}
	sched := &tasks.Scheduler{St: st, S: tasks.ManagerSessions{M: m}, Publisher: pub}
	ts := httptest.NewServer((&Server{M: m, Tasks: sched}).Handler())
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go m.WatchAttention(ctx, 10*time.Millisecond)
	return taskEnv{ts: ts, sched: sched, m: m, data: data, pub: pub}
}

func (e taskEnv) tick() {
	e.sched.Tick(context.Background())
	e.sched.Wait()
}

// finish writes the CLI's "done" as its hook would, and waits until the
// manager has read it.
func (e taskEnv) finish(t *testing.T, sessionID string) {
	t.Helper()
	p := filepath.Join(paths.SessionDir(e.data, sessionID), "home", ".brine", "attention")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	at := time.Now().Add(time.Second).UnixMilli()
	if err := os.WriteFile(p, []byte("done "+strconv.FormatInt(at, 10)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if st, _ := e.m.Attention(sessionID); st == session.AttentionDone {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("attention not read")
}

func TestTaskRoutes(t *testing.T) {
	e := taskServer(t)
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/api/v1/tasks", `{"project":"missing","prompt":"x"}`, 400},
		{"POST", "/api/v1/tasks", `{"project":"demo","prompt":"  "}`, 400},
		{"POST", "/api/v1/tasks", `{"project":"demo","prompt":"x","cli":"vim"}`, 400},
		{"POST", "/api/v1/tasks", `{"project":"demo","prompt":"x","timeout_min":-5}`, 400},
		{"POST", "/api/v1/tasks", `{"project":"demo","prompt":"x","extra":1}`, 400},
		{"GET", "/api/v1/tasks/t-nope", "", 404},
		{"GET", "/api/v1/tasks/t-nope/diff", "", 404},
		{"POST", "/api/v1/tasks/t-nope/approve", "", 404},
		{"POST", "/api/v1/tasks/t-nope/discard", "", 404},
		{"PUT", "/api/v1/projects/nope/task-push", `{"on":true}`, 404},
	} {
		if code, out := call(t, e.ts, c.method, c.path, c.body); code != c.want {
			t.Errorf("%s %s %s: %d %v", c.method, c.path, c.body, code, out)
		}
	}

	code, out := call(t, e.ts, "POST", "/api/v1/tasks", `{"project":"demo","prompt":"Add a health check\nat /healthz","timeout_min":30}`)
	if code != 201 || out["status"] != "queued" || out["title"] != "Add a health check" || out["project"] != "demo" {
		t.Fatalf("create: %d %v", code, out)
	}
	id := out["id"].(string)
	base := "/api/v1/tasks/" + id

	// Not started: no diff, nothing to approve or change.
	for _, c := range [][2]string{{"GET", base + "/diff"}, {"POST", base + "/approve"}} {
		if code, out := call(t, e.ts, c[0], c[1], ""); code != 409 {
			t.Errorf("%s %s before start: %d %v", c[0], c[1], code, out)
		}
	}
	if code, _ := call(t, e.ts, "POST", base+"/changes", `{"text":"more"}`); code != 409 {
		t.Errorf("changes while queued: %d", code)
	}

	e.tick()
	code, out = call(t, e.ts, "GET", base, "")
	if code != 200 || out["status"] != "running" || out["session"] == "" {
		t.Fatalf("after start: %d %v", code, out)
	}
	code, out = call(t, e.ts, "GET", base+"/diff", "")
	if code != 200 || out["files"] == nil {
		t.Fatalf("diff: %d %v", code, out)
	}

	tk, _ := e.sched.St.Task(context.Background(), id)
	e.finish(t, tk.SessionID)
	e.tick()
	code, list := call(t, e.ts, "GET", "/api/v1/tasks", "")
	items, _ := list["tasks"].([]any)
	if code != 200 || len(items) != 1 || items[0].(map[string]any)["status"] != "review" {
		t.Fatalf("list: %d %v", code, list)
	}

	if code, out := call(t, e.ts, "POST", base+"/changes", `{"text":""}`); code != 400 {
		t.Errorf("empty changes: %d %v", code, out)
	}
	if code, out := call(t, e.ts, "POST", base+"/changes", `{"text":"Also log it."}`); code != 200 || out["status"] != "running" {
		t.Fatalf("changes: %d %v", code, out)
	}
	e.finish(t, tk.SessionID)
	e.tick()

	code, out = call(t, e.ts, "POST", base+"/approve", "")
	if code != 200 || out["status"] != "approved" || out["pr_url"] != "https://github.com/o/r/pull/1" {
		t.Fatalf("approve: %d %v", code, out)
	}
	if len(e.pub.direct) != 1 || e.pub.direct[0] {
		t.Fatalf("published %v", e.pub.direct)
	}
	if code, _ := call(t, e.ts, "POST", base+"/discard", ""); code != 409 {
		t.Errorf("discard after approve: %d", code)
	}

	// The project switch, then a second task pushed straight to the default branch.
	p, _ := e.m.Store().Project(context.Background(), "demo")
	if code, out := call(t, e.ts, "PUT", "/api/v1/projects/"+p.ID+"/task-push", `{"on":true}`); code != 200 || out["on"] != true {
		t.Fatalf("task-push: %d %v", code, out)
	}
	_, list = call(t, e.ts, "GET", "/api/v1/tasks", "")
	if pd, _ := list["push_default"].(map[string]any); pd[p.ID] != true {
		t.Fatalf("push_default: %v", list["push_default"])
	}
	_, out = call(t, e.ts, "POST", "/api/v1/tasks", `{"project":"demo","prompt":"Second"}`)
	id2 := out["id"].(string)
	if code, out := call(t, e.ts, "POST", "/api/v1/tasks/"+id2+"/discard", ""); code != 200 || out["status"] != "discarded" {
		t.Fatalf("discard queued: %d %v", code, out)
	}
}

func TestTasksUnavailable(t *testing.T) {
	ts := server(t)
	if code, _ := call(t, ts, "GET", "/api/v1/tasks", ""); code != 409 {
		t.Fatalf("no scheduler: %d", code)
	}
}

func TestTaskApproveHow(t *testing.T) {
	e := taskServer(t)
	_, out := call(t, e.ts, "POST", "/api/v1/tasks", `{"project":"demo","prompt":"Do it"}`)
	base := "/api/v1/tasks/" + out["id"].(string)
	e.tick()
	tk, _ := e.sched.St.Task(context.Background(), out["id"].(string))
	e.finish(t, tk.SessionID)
	e.tick()
	if code, out := call(t, e.ts, "POST", base+"/approve", `{"how":"rebase"}`); code != 400 {
		t.Fatalf("unknown how: %d %v", code, out)
	}
	code, out := call(t, e.ts, "POST", base+"/approve", `{"how":"merge"}`)
	if code != 200 || out["status"] != "approved" {
		t.Fatalf("merge: %d %v", code, out)
	}
	if len(e.pub.local) != 1 || !e.pub.local[0] {
		t.Fatalf("publisher saw local=%v", e.pub.local)
	}
}
