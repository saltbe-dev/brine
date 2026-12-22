package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/execx"
	"github.com/LucasUltremare/brine/internal/store"
)

// Gunter's servers reach a coding session only while Gunter is on for its
// project and reachable; off, the session is as without Gunter; on and
// down, it starts without them and Brine is told.
func TestSessionsGetGunterServers(t *testing.T) {
	ctx := context.Background()
	m, fb, _ := setup(t, 16)
	m.SetCredentials(&fakeCreds{})
	m.SetAgent(AgentConfig{MCPURL: "http://host.docker.internal:7434/mcp", Token: func(id string) string { return "brine_agent_" + id }})
	m.SetMemory(MemoryConfig{Token: func(id string) string { return "brine_mem_" + id }, On: func(context.Context) bool { return false }})
	var mode atomic.Value
	mode.Store("off")
	var denied atomic.Int32
	m.SetGunter(GunterConfig{
		Token: func(id string) string { return "brine_gun_" + id + "_GUNCANARY" },
		Route: func(context.Context, string) ([]string, error) {
			switch mode.Load() {
			case "on":
				return []string{"github", "files"}, nil
			case "down":
				return nil, errors.New("Gunter is on but not reachable")
			}
			return nil, nil
		},
		Denied: func(context.Context, store.Session, error) { denied.Add(1) },
	})
	protocol := GunterLauncherProtocol
	fb.runIn = func(argv []string, _ []byte) *execx.Result {
		if len(argv) == 2 && argv[0] == "brine-launch" && argv[1] == "protocol" {
			return &execx.Result{Stdout: []byte(fmt.Sprintf("%d\n", protocol))}
		}
		return nil
	}
	start := func() (store.Session, string) {
		t.Helper()
		x, _, err := m.Create(ctx, CreateRequest{Project: "api", CLI: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		in, ok := launchStdin(fb, x)
		if !ok {
			t.Fatal("not launched")
		}
		args, _ := env.CreateArgs(fb.specs[x.ContainerName], false, false)
		if strings.Contains(strings.Join(args, " "), "GUNCANARY") {
			t.Fatal("Gunter token in the container spec")
		}
		return x, in
	}
	if _, in := start(); strings.Contains(in, "BRINE_GUNTER") {
		t.Fatalf("off: %q", in)
	}
	mode.Store("on")
	x, in := start()
	if !strings.Contains(in, "BRINE_GUNTER_TOKEN=brine_gun_"+x.ID+"_GUNCANARY\n") || !strings.Contains(in, "BRINE_GUNTER_MCP=files,github\n") {
		t.Fatalf("on: %q", in)
	}
	mode.Store("down")
	if _, in := start(); strings.Contains(in, "BRINE_GUNTER") || denied.Load() != 1 {
		t.Fatalf("down: %q, denied %d", in, denied.Load())
	}
	// A launcher too old for them: none, and Brine is told.
	mode.Store("on")
	protocol = GunterLauncherProtocol - 1
	if _, in := start(); strings.Contains(in, "BRINE_GUNTER") || denied.Load() != 2 {
		t.Fatalf("old launcher: %q", in)
	}
	if _, ok := m.GunterSession(ctx, x.ID); !ok {
		t.Fatal("a live session refused")
	}
	if _, ok := m.GunterSession(ctx, "s-nope"); ok {
		t.Fatal("an unknown session taken")
	}
}
