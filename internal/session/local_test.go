package session

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/store"
)

func TestLocalSessions(t *testing.T) {
	ctx := context.Background()
	m, fb, _ := setup(t, 8)
	m.SetCredentials(&fakeCreds{})

	// Off until the daemon connects the proxy.
	if _, err := m.ChatCLI(ctx, CLILocal); !errors.Is(err, ErrConflict) {
		t.Fatalf("local chat while off: %v", err)
	}
	if _, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: CLILocal, Model: "qwen3:14b"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("local while off: %v", err)
	}
	var prepared []string
	m.SetLocal(LocalConfig{
		URL:   "http://host.containers.internal:7434/llm",
		Token: func(id string) string { return "brine_llm_" + id + "_TOKENCANARY" },
		Prepare: func(_ context.Context, model string) (string, error) {
			prepared = append(prepared, model)
			if model == "notools:latest" {
				return "", errors.New("cannot call tools")
			}
			return model + "-brine-32k", nil
		},
		Normalize: func(s string) (string, error) {
			if !strings.Contains(s, ":") {
				s += ":latest"
			}
			return s, nil
		},
	})
	for _, req := range []CreateRequest{
		{Project: "api", CLI: CLILocal},                     // no model
		{Project: "api", CLI: CLILocal, Model: "notools"},   // cannot call tools
		{Project: "api", CLI: "claude", Model: "qwen3:14b"}, // a model for another CLI
	} {
		if _, _, err := m.Create(ctx, req); !errors.Is(err, ErrBadRequest) {
			t.Fatalf("%+v: %v", req, err)
		}
	}

	if c, err := m.ChatCLI(ctx, CLILocal); err != nil || c != CLILocal {
		t.Fatalf("local chat: %q %v", c, err)
	}
	if url, served, err := m.ChatLocal(ctx, "qwen3"); err != nil || served != "qwen3:latest-brine-32k" || url == "" {
		t.Fatalf("chat model: %q %q %v", url, served, err)
	}
	// A local chat turn gets the proxy token, never the Claude account.
	sec, err := m.ChatSecrets(ctx, store.Session{ID: "s-machine"}, CLILocal)
	if err != nil || sec["BRINE_LLM_TOKEN"] != "brine_llm_s-machine_TOKENCANARY" || sec["CLAUDE_CODE_OAUTH_TOKEN"] != "" {
		t.Fatalf("chat secrets: %v %v", sec, err)
	}
	if m.IsChatMachine(ctx, "s-machine") {
		t.Fatal("an unknown session is the chat machine")
	}
	x, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: CLILocal, Model: "qwen3:14b"})
	if err != nil {
		t.Fatal(err)
	}
	if x.Model != "qwen3:14b" || prepared[len(prepared)-1] != "qwen3:14b" {
		t.Fatalf("session %+v, prepared %v", x, prepared)
	}
	spec := fb.specs[x.ContainerName]
	if !spec.HostGateway || spec.Env["BRINE_LLM_URL"] != "http://host.containers.internal:7434/llm" || spec.Env["BRINE_LLM_MODEL"] != "qwen3:14b" {
		t.Fatalf("spec: %+v", spec)
	}
	args, _ := env.CreateArgs(spec, false, false)
	if strings.Contains(strings.Join(args, " "), "TOKENCANARY") {
		t.Fatal("proxy token in the container spec")
	}
	// The token goes on stdin only; no Anthropic credential comes with it.
	i := slices.IndexFunc(fb.execs, func(c []string) bool { return slices.Contains(c, "start") && slices.Contains(c, CLILocal) })
	if i < 0 || fb.stdins[i] != "BRINE_LLM_TOKEN=brine_llm_"+x.ID+"_TOKENCANARY\n" {
		t.Fatalf("launch: %v %q", fb.execs, fb.stdins)
	}
	if got, err := m.LocalModel(ctx, x.ID); err != nil || got != "qwen3:14b" {
		t.Fatalf("running: %q %v", got, err)
	}
	// By name, unknown, another CLI: refused.
	if _, err := m.LocalModel(ctx, x.Name); !errors.Is(err, ErrSessionEnded) {
		t.Fatalf("by name: %v", err)
	}
	if _, err := m.LocalModel(ctx, "s-nope"); !errors.Is(err, ErrSessionEnded) {
		t.Fatalf("unknown: %v", err)
	}
	y, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.LocalModel(ctx, y.ID); !errors.Is(err, ErrSessionEnded) {
		t.Fatalf("shell session: %v", err)
	}
	// Paused or stopped: the token stops working; started again, it works.
	for _, a := range []Action{Pause, Resume, Stop, Start} {
		if _, err := m.Do(ctx, x.ID, a); err != nil {
			t.Fatal(err)
		}
		_, err := m.LocalModel(ctx, x.ID)
		if live := a == Resume || a == Start; live != (err == nil) {
			t.Fatalf("after %s: %v", a, err)
		}
	}
	if err := m.Delete(ctx, x.ID, DeletePurge); err != nil {
		t.Fatal(err)
	}
	if _, err := m.LocalModel(ctx, x.ID); !errors.Is(err, ErrSessionEnded) {
		t.Fatalf("deleted: %v", err)
	}
}

// Where the proxy needs the host's whole loopback opened to the container,
// nothing runs a local model.
func TestLocalRefusedOnHostLoopback(t *testing.T) {
	ctx := context.Background()
	m, fb, _ := setup(t, 8)
	c := LocalConfig{
		URL: "http://10.0.2.2:7434/llm", Token: func(string) string { return "t" },
		Prepare: func(_ context.Context, model string) (string, error) { return model, nil },
	}
	m.SetLocal(c)
	x, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: CLILocal, Model: "qwen3:14b"})
	if err != nil {
		t.Fatal(err)
	}
	if fb.specs[x.ContainerName].HostLoopback {
		t.Fatal("a local session got the host's loopback")
	}
	made := len(fb.specs)

	c.HostLoopback = true
	m.SetLocal(c)
	if err := m.LocalReady(); !errors.Is(err, ErrLocalLoopback) {
		t.Fatalf("ready: %v", err)
	}
	if _, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: CLILocal, Model: "qwen3:14b"}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "slirp4netns") {
		t.Fatalf("create: %v", err)
	}
	if len(fb.specs) != made {
		t.Fatal("a container was created")
	}
	if _, err := m.ChatCLI(ctx, CLILocal); !errors.Is(err, ErrConflict) {
		t.Fatalf("chat: %v", err)
	}
	if _, _, err := m.ChatLocal(ctx, "qwen3:14b"); !errors.Is(err, ErrConflict) {
		t.Fatalf("chat turn: %v", err)
	}
	if _, err := m.ChatSecrets(ctx, x, CLILocal); !errors.Is(err, ErrConflict) {
		t.Fatalf("chat secrets: %v", err)
	}
	// A session from before: its token stops working, and it cannot start.
	if _, err := m.LocalModel(ctx, x.ID); !errors.Is(err, ErrSessionEnded) {
		t.Fatalf("proxy: %v", err)
	}
	if _, err := m.Do(ctx, x.ID, Stop); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Do(ctx, x.ID, Start); err == nil {
		t.Fatal("an old local session started")
	}
}

// Rootless Podman: the containers that talk to Brine get its socket, and no
// way to the host's network; other sessions get neither.
func TestHostSocket(t *testing.T) {
	ctx := context.Background()
	m, fb, _ := setup(t, 8)
	tok := func(string) string { return "t" }
	m.SetAgent(AgentConfig{MCPURL: env.SocketURL + "/mcp", Token: tok, HostSocket: "/data/run"})
	m.SetLocal(LocalConfig{URL: env.SocketURL + "/llm", Token: tok, HostSocket: "/data/run",
		Prepare: func(_ context.Context, model string) (string, error) { return model, nil }})
	machine, err := m.BrineMachine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	local, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: CLILocal, Model: "qwen3:14b"})
	if err != nil {
		t.Fatal(err)
	}
	shell, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		x    store.Session
		want string
	}{{machine, "/data/run"}, {local, "/data/run"}, {shell, ""}} {
		sp := fb.specs[c.x.ContainerName]
		if sp.HostSocket != c.want || sp.HostLoopback || sp.HostGateway {
			t.Errorf("%s: socket %q, loopback %v, gateway %v", c.x.Name, sp.HostSocket, sp.HostLoopback, sp.HostGateway)
		}
	}
}

func TestIsChatMachine(t *testing.T) {
	ctx := context.Background()
	m, fb, _ := setup(t, 8)
	m.SetLocal(LocalConfig{URL: "http://host.docker.internal:7434/llm", Token: func(string) string { return "t" },
		Prepare: func(_ context.Context, model string) (string, error) { return model, nil }})
	m.SetAgent(AgentConfig{MCPURL: "http://host.docker.internal:7434/mcp", Token: func(id string) string { return "a-" + id }})
	x, err := m.BrineMachine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !m.IsChatMachine(ctx, x.ID) || m.IsChatMachine(ctx, x.Name) {
		t.Fatalf("machine %+v", x)
	}
	// An agent session that is not the machine, or a normal shell, is not.
	y, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "shell", Name: "brine"})
	if err == nil && m.IsChatMachine(ctx, y.ID) {
		t.Fatal("a project's shell named brine counts as the machine")
	}
	// Stopped behind Brine's back (Brine itself does not stop it).
	if err := fb.Stop(ctx, x.ContainerName); err != nil {
		t.Fatal(err)
	}
	if err := m.st.SetStatus(ctx, x.ID, store.StatusStopped, ""); err != nil {
		t.Fatal(err)
	}
	if m.IsChatMachine(ctx, x.ID) {
		t.Fatal("a stopped machine")
	}
}
