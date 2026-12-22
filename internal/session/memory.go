package session

import (
	"context"
	"encoding/base64"
	"slices"

	"github.com/LucasUltremare/brine/internal/store"
)

// MemoryConfig gives coding sessions memory: the memory tools of Brine's MCP
// endpoint (only those, with a token of their own) and the project's brief
// in the CLI's instructions as it starts. While Chip is on, both are Chip's
// (cmd/brine/memory.go); with memory off, a session gets neither.
type MemoryConfig struct {
	// Token returns a session's memory token (orch.Tokens.Memory).
	Token func(sessionID string) string
	// On reports whether memory is on now (Brine's own or Chip).
	On func(ctx context.Context) bool
	// Brief is a session's project brief ("" for none).
	Brief func(ctx context.Context, x store.Session) string
}

// SetMemory enables memory in coding sessions.
func (m *Manager) SetMemory(c MemoryConfig) { m.memory = c }

// memoryCLIs are the CLIs brine-launch connects to Brine's MCP endpoint.
var memoryCLIs = []string{"claude", "codex", "gemini", "antigravity", CLILocal}

// memoryReach reports whether a coding session's container can be given
// Brine's MCP endpoint. Not where the endpoint is on the host's loopback
// (rootless Podman with slirp4netns): a session's container never gets all
// of it.
func (m *Manager) memoryReach(ctx context.Context, x store.Session) bool {
	return m.AgentEnabled() && m.memory.Token != nil && !m.agent.HostLoopback &&
		slices.Contains(memoryCLIs, x.CLI) && !m.IsAgent(ctx, x)
}

// MemoryLauncherProtocol is the launcher's protocol that takes a session's
// memory on stdin; an older one refuses names it does not know, so its
// sessions start without memory (a session's container, unlike Brine's
// machine, is not replaced for it).
const MemoryLauncherProtocol = 3

// memoryLaunch is what a coding session's CLI gets on stdin as it starts
// while memory is on: its memory token, and the brief (base64: it has
// several lines; brine-launch puts it in the CLI's instructions).
func (m *Manager) memoryLaunch(ctx context.Context, x store.Session) map[string]string {
	if !m.memoryReach(ctx, x) || m.memory.On == nil || !m.memory.On(ctx) {
		return nil
	}
	if p, err := m.launcherProtocol(ctx, x.ContainerName); err != nil || p < MemoryLauncherProtocol {
		return nil
	}
	out := map[string]string{"BRINE_MCP_TOKEN": m.memory.Token(x.ID)}
	if m.memory.Brief != nil {
		if b := m.memory.Brief(ctx, x); b != "" {
			out["BRINE_MEMORY_BRIEF"] = base64.StdEncoding.EncodeToString([]byte(b))
			m.briefed.Store(x.ID, true)
		}
	}
	return out
}

// Briefed reports whether session id's CLI got the project's brief as it
// started, so a task does not send it again in its prompt.
func (m *Manager) Briefed(id string) bool {
	_, ok := m.briefed.Load(id)
	return ok
}
