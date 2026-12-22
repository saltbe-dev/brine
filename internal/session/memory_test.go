package session

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/execx"
	"github.com/LucasUltremare/brine/internal/store"
)

// launchStdin is what brine-launch start got on stdin for session x.
func launchStdin(fb *fakeBackend, x store.Session) (string, bool) {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	for i := len(fb.execs) - 1; i >= 0; i-- {
		c := fb.execs[i]
		if slices.Contains(c, "start") && slices.Contains(c, x.CLI) && c[0] == x.ContainerName {
			return fb.stdins[i], true
		}
	}
	return "", false
}

// Every coding CLI gets Brine's endpoint, its own memory token and the
// project's brief while memory is on; a shell, Brine's agent and a launcher
// too old to take them get none.
func TestSessionsGetMemory(t *testing.T) {
	ctx := context.Background()
	m, fb, _ := setup(t, 16)
	m.SetCredentials(&fakeCreds{})
	m.SetAgent(AgentConfig{MCPURL: "http://host.docker.internal:7434/mcp", Token: func(id string) string { return "brine_agent_" + id }})
	var on atomic.Bool
	on.Store(true)
	m.SetMemory(MemoryConfig{
		Token: func(id string) string { return "brine_mem_" + id + "_TOKENCANARY" },
		On:    func(context.Context) bool { return on.Load() },
		Brief: func(_ context.Context, x store.Session) string {
			return "decision: chi for routing\nfix: go 1.27 (" + x.CLI + ")"
		},
	})
	protocol := MemoryLauncherProtocol
	fb.runIn = func(argv []string, _ []byte) *execx.Result {
		if len(argv) == 2 && argv[0] == "brine-launch" && argv[1] == "protocol" {
			return &execx.Result{Stdout: []byte(fmt.Sprintf("%d\n", protocol))}
		}
		return nil
	}
	m.SetLocal(LocalConfig{URL: "http://host.docker.internal:7434/llm", Token: func(id string) string { return "brine_llm_" + id },
		Prepare:   func(_ context.Context, model string) (string, error) { return model, nil },
		Normalize: func(s string) (string, error) { return s, nil }})

	for _, c := range []struct {
		cli, model string
	}{{"claude", ""}, {"codex", ""}, {"gemini", ""}, {"antigravity", ""}, {CLILocal, "qwen3:14b"}} {
		x, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: c.cli, Model: c.model})
		if err != nil {
			t.Fatalf("%s: %v", c.cli, err)
		}
		sp := fb.specs[x.ContainerName]
		if sp.Env["BRINE_MCP_URL"] != "http://host.docker.internal:7434/mcp" || !sp.HostGateway || sp.HostLoopback {
			t.Fatalf("%s: spec %+v", c.cli, sp)
		}
		args, _ := env.CreateArgs(sp, false, false)
		if strings.Contains(strings.Join(args, " "), "TOKENCANARY") {
			t.Fatalf("%s: memory token in the container spec", c.cli)
		}
		in, ok := launchStdin(fb, x)
		if !ok {
			t.Fatalf("%s: not launched", c.cli)
		}
		if !strings.Contains(in, "BRINE_MCP_TOKEN=brine_mem_"+x.ID+"_TOKENCANARY\n") {
			t.Fatalf("%s: stdin %q", c.cli, in)
		}
		want := base64.StdEncoding.EncodeToString([]byte("decision: chi for routing\nfix: go 1.27 (" + x.CLI + ")"))
		if !strings.Contains(in, "BRINE_MEMORY_BRIEF="+want+"\n") || !m.Briefed(x.ID) {
			t.Fatalf("%s: no brief in %q", c.cli, in)
		}
	}

	// A shell has no CLI to give memory to.
	sh, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell"})
	if err != nil {
		t.Fatal(err)
	}
	if sp := fb.specs[sh.ContainerName]; sp.Env["BRINE_MCP_URL"] != "" || sp.HostGateway {
		t.Fatalf("shell: %+v", sp)
	}

	// Memory off: the endpoint is there (it may be turned on later), but no
	// token and no brief.
	on.Store(false)
	x, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if in, _ := launchStdin(fb, x); strings.Contains(in, "BRINE_MCP_TOKEN") || strings.Contains(in, "BRINE_MEMORY_BRIEF") || m.Briefed(x.ID) {
		t.Fatalf("memory off: %q", in)
	}

	// An image whose launcher refuses the new names: the session starts,
	// without memory.
	on.Store(true)
	protocol = MemoryLauncherProtocol - 1
	x, _, err = m.Create(ctx, CreateRequest{Project: "api", CLI: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if in, _ := launchStdin(fb, x); strings.Contains(in, "BRINE_MCP") || strings.Contains(in, "BRINE_MEMORY_BRIEF") {
		t.Fatalf("old launcher: %q", in)
	}
}

// Where Brine's endpoint is on the host's loopback (rootless Podman with
// slirp4netns), a coding session never gets the loopback for it.
func TestSessionMemoryNeverOpensTheLoopback(t *testing.T) {
	ctx := context.Background()
	m, fb, _ := setup(t, 8)
	m.SetCredentials(&fakeCreds{})
	m.SetAgent(AgentConfig{MCPURL: "http://10.0.2.2:7434/mcp", Token: func(string) string { return "t" }, HostLoopback: true})
	m.SetMemory(MemoryConfig{Token: func(string) string { return "m" }, On: func(context.Context) bool { return true }})
	x, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if sp := fb.specs[x.ContainerName]; sp.HostLoopback || sp.HostGateway || sp.Env["BRINE_MCP_URL"] != "" {
		t.Fatalf("spec: %+v", sp)
	}
	if in, _ := launchStdin(fb, x); strings.Contains(in, "BRINE_MCP_TOKEN") {
		t.Fatalf("stdin: %q", in)
	}

	// With the socket instead, the session gets the socket.
	m.SetAgent(AgentConfig{MCPURL: env.SocketURL + "/mcp", Token: func(string) string { return "t" }, HostSocket: "/run/brine-test"})
	y, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "gemini"})
	if err != nil {
		t.Fatal(err)
	}
	if sp := fb.specs[y.ContainerName]; sp.HostSocket != "/run/brine-test" || sp.HostGateway || sp.HostLoopback {
		t.Fatalf("socket spec: %+v", sp)
	}
}
