package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/gitx"
	"github.com/LucasUltremare/brine/internal/paths"
	"github.com/LucasUltremare/brine/internal/store"
)

func TestBrineMachineFollowsAgentSettings(t *testing.T) {
	ctx := context.Background()
	m, fb, data := setup(t, 8)
	tok := func(string) string { return "t" }
	m.SetAgent(AgentConfig{MCPURL: "http://10.0.2.2:7434/mcp", Token: tok, HostLoopback: true})
	x, err := m.BrineMachine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sp := fb.specs[x.ContainerName]
	if !sp.HostLoopback || sp.Env["BRINE_MCP_URL"] != "http://10.0.2.2:7434/mcp" {
		t.Fatalf("machine spec: %+v", sp)
	}
	if y, err := m.BrineMachine(ctx); err != nil || y.ID != x.ID {
		t.Fatalf("second call: %+v %v", y, err)
	}

	// The next daemon run has another MCP address: the same session gets a
	// new container built with it.
	m2 := New(m.st, fb, gitx.New(), Config{DataDir: data, Image: "brine-base:test", MaxActive: 8})
	m2.SetAgent(AgentConfig{MCPURL: "http://host.containers.internal:7434/mcp", Token: tok})
	y, err := m2.BrineMachine(ctx)
	if err != nil || y.ID != x.ID {
		t.Fatalf("after the change: %+v %v", y, err)
	}
	sp = fb.specs[y.ContainerName]
	if sp.HostLoopback || sp.Env["BRINE_MCP_URL"] != "http://host.containers.internal:7434/mcp" {
		t.Fatalf("machine not recreated: %+v", sp)
	}

	// A machine stopped behind Brine's back (a reboot) comes back as a
	// fresh container too.
	if err := fb.Stop(ctx, y.ContainerName); err != nil {
		t.Fatal(err)
	}
	if err := m2.st.SetStatus(ctx, y.ID, store.StatusStopped, ""); err != nil {
		t.Fatal(err)
	}
	z, err := m2.BrineMachine(ctx)
	if err != nil || z.ID != x.ID || fb.state[z.ContainerName].State != "running" {
		t.Fatalf("stopped machine: %+v %v", z, err)
	}
}

// Two files attached at once both ask for a machine that is not there yet.
func TestBrineMachineIsCreatedOnce(t *testing.T) {
	m, _, _ := setup(t, 8)
	m.SetAgent(AgentConfig{MCPURL: "http://10.0.2.2:7434/mcp", Token: func(string) string { return "t" }})
	ids, errs := make(chan string, 4), make(chan error, 4)
	for range 4 {
		go func() {
			x, err := m.BrineMachine(context.Background())
			ids <- x.ID
			errs <- err
		}()
	}
	first := <-ids
	for range 3 {
		if id := <-ids; id != first {
			t.Errorf("another machine: %s and %s", id, first)
		}
	}
	for range 4 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

// Brine's machine outlives updates, and brine-launch is part of its image: a
// machine whose launcher cannot take the daemon's calls (chat --file) is
// replaced, and an image still too old is an error that says so.
func TestBrineMachineReplacesAnOldLauncher(t *testing.T) {
	ctx := context.Background()
	m, fb, data := setup(t, 8)
	tok := func(string) string { return "t" }
	agent := AgentConfig{MCPURL: "http://10.0.2.2:7434/mcp", Token: tok}
	fb.oldLauncher = true // created from an image that predates attachments
	m.SetAgent(agent)
	x, err := m.BrineMachine(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// The next daemon run still has that image: the machine is recreated
	// once, then the call fails, naming the image.
	m2 := New(m.st, fb, gitx.New(), Config{DataDir: data, Image: "brine-base:test", MaxActive: 8})
	m2.SetAgent(agent)
	before := fb.creates
	_, err = m2.BrineMachine(ctx)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "brine-base:test") || !strings.Contains(err.Error(), "image") {
		t.Fatalf("an old image: %v", err)
	}
	if fb.creates != before+1 {
		t.Fatalf("recreated %d times", fb.creates-before)
	}

	// The image is rebuilt: the machine, still from the old one, is replaced.
	fb.oldLauncher = false
	before = fb.creates
	y, err := m2.BrineMachine(ctx)
	if err != nil || y.ID != x.ID || fb.creates != before+1 || fb.oldIn[y.ContainerName] {
		t.Fatalf("after the rebuild: %+v %v (%d creates)", y, err, fb.creates-before)
	}
	// Checked once per daemon run...
	if _, err := m2.BrineMachine(ctx); err != nil || fb.creates != before+1 {
		t.Fatalf("checked again: %v", err)
	}
	// ...unless the chat saw the launcher refuse a call.
	m2.ForgetMachine(y.ContainerName)
	n := len(fb.execs)
	if _, err := m2.BrineMachine(ctx); err != nil {
		t.Fatal(err)
	}
	asked := false
	for _, e := range fb.execs[n:] {
		asked = asked || (len(e) == 3 && e[1] == "brine-launch" && e[2] == "protocol")
	}
	if !asked {
		t.Fatal("the launcher was not checked again")
	}
}

// Leaving the page while the machine is being made does not stop it halfway.
func TestBrineMachineOutlivesTheRequest(t *testing.T) {
	m, fb, _ := setup(t, 8)
	m.SetAgent(AgentConfig{MCPURL: "http://10.0.2.2:7434/mcp", Token: func(string) string { return "t" }})
	ctx, cancel := context.WithCancel(context.Background())
	fb.onCreate = cancel
	x, err := m.BrineMachine(ctx)
	if err != nil || x.Status != store.StatusRunning {
		t.Fatalf("%+v %v", x, err)
	}
	if _, err := os.Stat(x.ClonePath); err != nil {
		t.Fatal(err)
	}
}

// A machine whose creation failed has no files and no container: opening it
// again, or Start, makes them. Files that are there stay.
func TestBrineMachineHeals(t *testing.T) {
	ctx := context.Background()
	m, fb, data := setup(t, 8)
	m.SetAgent(AgentConfig{MCPURL: "http://10.0.2.2:7434/mcp", Token: func(string) string { return "t" }})
	x, err := m.BrineMachine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lose := func(files bool) {
		t.Helper()
		if err := fb.Remove(ctx, x.ContainerName); err != nil {
			t.Fatal(err)
		}
		if files {
			if err := os.RemoveAll(paths.SessionDir(data, x.ID)); err != nil {
				t.Fatal(err)
			}
		}
		if err := m.setStatus(ctx, &x, store.StatusError, "container: context canceled"); err != nil {
			t.Fatal(err)
		}
	}
	open := func() (store.Session, error) { return m.BrineMachine(ctx) }
	start := func() (store.Session, error) { return m.Do(ctx, x.ID, Start) }
	for name, again := range map[string]func() (store.Session, error){"open": open, "start": start} {
		lose(true)
		y, err := again()
		if err != nil || y.ID != x.ID || y.Status != store.StatusRunning || y.Error != "" {
			t.Fatalf("%s: %+v %v", name, y, err)
		}
		if _, err := os.Stat(filepath.Join(y.ClonePath, "AGENTS.md")); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		mine := filepath.Join(y.ClonePath, "mine.txt")
		if err := os.WriteFile(mine, []byte("work"), 0o600); err != nil {
			t.Fatal(err)
		}
		lose(false)
		if _, err := again(); err != nil {
			t.Fatalf("%s, files there: %v", name, err)
		}
		if b, _ := os.ReadFile(mine); string(b) != "work" {
			t.Fatalf("%s: the work is gone", name)
		}
	}
}

// Brine's machine is not one of the person's sessions: it does not count
// against the cap, and it is not paused, stopped or deleted.
func TestBrineMachineIsKept(t *testing.T) {
	ctx := context.Background()
	m, _, _ := setup(t, 8)
	m.SetAgent(AgentConfig{MCPURL: "http://10.0.2.2:7434/mcp", Token: func(string) string { return "t" }})
	x, err := m.BrineMachine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := m.st.CountActive(ctx, AgentProject); err != nil || n != 0 {
		t.Fatalf("the machine counts as an active session: %d %v", n, err)
	}
	if n, _ := m.st.CountActive(ctx, ""); n != 1 {
		t.Fatalf("all projects: %d", n)
	}
	for _, a := range []Action{Pause, Stop} {
		if _, err := m.Do(ctx, x.ID, a); !errors.Is(err, ErrMachine) || !errors.Is(err, ErrConflict) {
			t.Errorf("%s: %v", a, err)
		}
	}
	for _, mode := range []DeleteMode{DeleteTrash, DeleteKeep, DeletePurge} {
		if err := m.Delete(ctx, x.ID, mode); !errors.Is(err, ErrMachine) {
			t.Errorf("delete %s: %v", mode, err)
		}
	}
	if y, err := m.Get(ctx, x.ID); err != nil || y.Status != store.StatusRunning {
		t.Fatalf("after: %+v %v", y, err)
	}
}
