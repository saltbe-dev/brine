package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/gitx"
	"github.com/LucasUltremare/brine/internal/paths"
	"github.com/LucasUltremare/brine/internal/store"
)

// AgentProject is the internal project the Brine agent ("Ask Brine") runs
// in: a small git repo in the data dir whose instructions tell the CLI it
// orchestrates Brine.
const AgentProject = "brine-agent"

// AgentConfig connects agent sessions to the daemon's MCP endpoint.
type AgentConfig struct {
	// MCPURL is the endpoint as containers see it ("" disables the agent).
	MCPURL string
	// Token returns the MCP token of one agent session.
	Token func(sessionID string) string
	// HostLoopback: MCPURL is on the host's loopback (see env.Spec).
	HostLoopback bool
	// HostSocket: MCPURL is env.SocketURL, relayed to the socket in this
	// folder (see env.Spec).
	HostSocket string
}

// SetAgent enables agent sessions.
func (m *Manager) SetAgent(c AgentConfig) { m.agent = c }

// AgentEnabled reports whether the MCP endpoint is on.
func (m *Manager) AgentEnabled() bool { return m.agent.MCPURL != "" && m.agent.Token != nil }

// IsAgent reports whether a session is a Brine agent session.
func (m *Manager) IsAgent(ctx context.Context, x store.Session) bool {
	p, err := m.st.Project(ctx, x.ProjectID)
	return err == nil && p.Name == AgentProject
}

// ErrMachine refuses to pause, stop or delete Brine's machine: Ask Brine runs
// in it, and Brine starts it again whenever the chat needs it anyway.
var ErrMachine = fmt.Errorf("%w: this is Brine's own machine, where Ask Brine runs: it is not paused, stopped or deleted. "+
	"Its shell is in Ask Brine's Shell tab", ErrConflict)

// isMachine reports whether x is Brine's machine (see MachineName).
func (m *Manager) isMachine(ctx context.Context, x store.Session) bool {
	return x.CLI == "shell" && x.Name == MachineName && m.IsAgent(ctx, x)
}

const agentInstructions = `# Brine agent

You are the Brine agent. Brine runs AI coding CLIs (Claude Code, Codex,
Gemini CLI) in isolated sessions, one container and one git clone each. The
user talks to you to get work done across those sessions.

Use the tools of the "brine" MCP server:

- list_projects, list_sessions, session_status, summarize_sessions, host_info
- create_session (project + cli), send_input (type a prompt into a session),
  read_output, wait_for_session (until the CLI is done or needs the user)
- stop_session, trash_session, publish_branch (push a session's branch to GitHub)
- host_exec (a command on the user's computer: always needs their approval)
- get_plan, set_plan (replace the whole plan), update_step (mark one step)
- queue_task (a prompt that runs unattended in its own session and comes back
  to the user for review as a summary and a diff), list_tasks
- To put finished work together ("merge these branches, push to main, make a
  release"), queue one task: queue_task with branches (the sessions),
  to_default, and release if they want one. The user approves it once and
  Brine pushes and tags. Do not publish those branches yourself.

Rules:

- Do the coding inside sessions, not in this folder. This folder only holds
  these instructions.
- Some tools need the user's approval, depending on the autonomy mode they
  chose. When a tool says it is waiting for approval, tell the user and call
  it again with the same arguments to keep waiting. Never try to work around
  a denial.
- A session the user has taken over is read-only for you.
- The user may limit, per project, whether you may start sessions there and
  how many may run at once (list_projects shows it). When a tool says a rule
  refuses, tell the user; do not try another project to get around it.
- Keep the user informed: what you started, where, and what is waiting on them.
- Keep the plan current. When the user gives you work with several steps,
  write it with set_plan (in Autopilot that is yours to do; in the other
  modes the user approves it). Mark each step with update_step: doing when
  you start it, done when it is finished, blocked when it waits on the user.
  Pass the step number as step to send_input, create_session and
  publish_branch, so the user sees which step each action was for.
- In Autopilot, Brine saves a session's files before you answer a prompt in
  it, and the user may undo your latest answer there. If a tool result tells
  you an answer was undone, look at the session before going on.
`

// EnsureAgentProject creates the agent's workspace and project once.
func (m *Manager) EnsureAgentProject(ctx context.Context) (store.Project, error) {
	if p, err := m.st.Project(ctx, AgentProject); err == nil {
		return p, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return p, err
	}
	dir := filepath.Join(m.cfg.DataDir, "agent", "workspace")
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return store.Project{}, err
		}
		for _, f := range []string{"AGENTS.md", "CLAUDE.md", "GEMINI.md"} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(agentInstructions), 0o644); err != nil {
				return store.Project{}, err
			}
		}
		git := func(args ...string) error {
			cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "user.name=Brine", "-c", "user.email=brine@localhost", "-c", "commit.gpgsign=false"}, args...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
			}
			return nil
		}
		if err := git("init", "-q", "-b", "main"); err != nil {
			return store.Project{}, err
		}
		if err := git("add", "."); err != nil {
			return store.Project{}, err
		}
		if err := git("commit", "-q", "-m", "Brine agent instructions"); err != nil {
			return store.Project{}, err
		}
	}
	return m.AddProject(ctx, dir, AgentProject)
}

// AskBrine returns the agent session, creating or starting it as needed.
func (m *Manager) AskBrine(ctx context.Context, cli string) (store.Session, error) {
	if !m.AgentEnabled() {
		return store.Session{}, fmt.Errorf("%w: the MCP endpoint is off (brine up --mcp-listen)", ErrConflict)
	}
	ctx, cancel := finish(ctx)
	defer cancel()
	p, err := m.EnsureAgentProject(ctx)
	if err != nil {
		return store.Session{}, err
	}
	all, err := m.st.Sessions(ctx, false)
	if err != nil {
		return store.Session{}, err
	}
	for _, x := range all {
		if x.ProjectID != p.ID || (cli != "" && x.CLI != cli) {
			continue
		}
		switch x.Status {
		case store.StatusRunning, store.StatusCreating:
			return x, nil
		case store.StatusPaused:
			return m.Do(ctx, x.ID, Resume)
		case store.StatusStopped, store.StatusError:
			return m.Do(ctx, x.ID, Start)
		}
	}
	if cli == "" {
		cli = m.agentCLI(ctx)
	}
	name := "ask-brine"
	if cli != "claude" {
		name += "-" + cli
	}
	x, _, err := m.Create(ctx, CreateRequest{Project: p.ID, CLI: cli, Name: name})
	return x, err
}

// agentCLI picks the CLI for a new agent session: the first one with an
// account connected (in the order of chatCLIs) that is not at its usage limit,
// else the first connected, else Claude Code, which then asks you to sign in.
func (m *Manager) agentCLI(ctx context.Context) string {
	if c, ok := m.creds.(interface {
		Connected(ctx context.Context, cli string) bool
	}); ok {
		var limits map[string]int64
		if m.st != nil {
			limits, _ = m.st.ChatLimits(ctx, time.Now())
		}
		first := ""
		for _, id := range chatCLIs {
			if !c.Connected(ctx, id) {
				continue
			}
			if _, spent := limits[id]; !spent {
				return id
			}
			if first == "" {
				first = id
			}
		}
		if first != "" {
			return first
		}
	}
	return "claude"
}

// chatCLIs are the CLIs Brine's chat can talk through, in order of preference.
var chatCLIs = []string{"claude", "codex", "gemini", "antigravity"}

// ChatCLIs returns them.
func ChatCLIs() []string { return slices.Clone(chatCLIs) }

// MachineName is the session Brine's chat runs in. Its terminal is a plain
// shell ("Brine's machine"); each chat turn runs the chosen CLI there,
// non-interactively.
const MachineName = "brine"

// finish gives the making of an agent session its own time: the person
// leaving the page, or stopping the chat's turn, must not leave it half made.
func finish(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
}

// ensureFiles makes an agent session's home and workspace again when they are
// missing: a creation that failed removes them, but the session stays. What is
// there is never touched.
func (m *Manager) ensureFiles(ctx context.Context, x store.Session) error {
	home := filepath.Join(paths.SessionDir(m.cfg.DataDir, x.ID), "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	if err := seedHome(home, x.CLI); err != nil {
		return err
	}
	if _, err := os.Stat(x.ClonePath); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	p, err := m.st.Project(ctx, x.ProjectID)
	if err != nil {
		return err
	}
	if err := m.git.Clone(ctx, gitx.CloneOpts{Source: p.HostPath, Dest: x.ClonePath, Branch: x.Branch}); err != nil {
		_ = removeTree(x.ClonePath) // half a clone, made just now
		return fmt.Errorf("clone: %w", err)
	}
	return nil
}

// startAgent starts an agent session's container, or makes it again when it
// is gone.
func (m *Manager) startAgent(ctx context.Context, x store.Session) error {
	if err := m.ensureFiles(ctx, x); err != nil {
		return err
	}
	err := m.startContainer(ctx, x)
	if err != nil && isGone(err) {
		return m.createContainer(ctx, x)
	}
	return err
}

// BrineMachine returns Brine's machine, creating or starting it as needed.
func (m *Manager) BrineMachine(ctx context.Context) (store.Session, error) {
	if !m.AgentEnabled() {
		return store.Session{}, fmt.Errorf("%w: the MCP endpoint is off (brine up --mcp-listen)", ErrConflict)
	}
	m.machineMu.Lock()
	defer m.machineMu.Unlock()
	ctx, cancel := finish(ctx)
	defer cancel()
	p, err := m.EnsureAgentProject(ctx)
	if err != nil {
		return store.Session{}, err
	}
	all, err := m.st.Sessions(ctx, false)
	if err != nil {
		return store.Session{}, err
	}
	for _, x := range all {
		if x.ProjectID != p.ID || x.CLI != "shell" {
			continue
		}
		switch x.Status {
		case store.StatusCreating:
			return x, nil
		case store.StatusRunning:
			return m.checkMachine(ctx, x)
		case store.StatusPaused:
			x, err := m.Do(ctx, x.ID, Resume)
			if err != nil {
				return x, err
			}
			return m.checkMachine(ctx, x)
		case store.StatusStopped, store.StatusError:
			// Its home and workspace are on the host: a fresh container
			// picks up the current settings and loses nothing.
			return m.recreateMachine(ctx, x)
		}
	}
	x, _, err := m.Create(ctx, CreateRequest{Project: p.ID, CLI: "shell", Name: MachineName})
	return x, err
}

// ChatCLI picks the CLI for a new conversation: the one asked for, else the
// first with an account connected.
func (m *Manager) ChatCLI(ctx context.Context, want string) (string, error) {
	if want == "" {
		return m.agentCLI(ctx), nil
	}
	if want == CLILocal { // Claude Code with a local model (beta)
		if err := m.LocalReady(); err != nil {
			return "", fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return CLILocal, nil
	}
	for _, c := range chatCLIs {
		if c == want {
			return c, nil
		}
	}
	return "", fmt.Errorf("%w: the chat runs claude, codex, gemini or antigravity", ErrBadRequest)
}

// ChatSecrets returns what one chat turn on Brine's machine x needs: the
// account of cli and the machine's MCP token. They go only to brine-launch's
// stdin.
func (m *Manager) ChatSecrets(ctx context.Context, x store.Session, cli string) (map[string]string, error) {
	out := map[string]string{}
	if cli == CLILocal {
		// No account: the machine's proxy token instead.
		if err := m.LocalReady(); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		out["BRINE_LLM_TOKEN"] = m.local.Token(x.ID)
	} else if m.creds != nil {
		l, err := m.creds.Launch(ctx, cli)
		if err != nil {
			return nil, err
		}
		for k, v := range l.Secrets {
			out[k] = v
		}
	}
	if m.AgentEnabled() {
		out["BRINE_MCP_TOKEN"] = m.agent.Token(x.ID)
	}
	return out, nil
}

// LauncherProtocol is the protocol of brine-launch the daemon needs in
// Brine's machine (`brine-launch protocol`; older launchers have no such
// command: 0). Must match cmd/brine-launch.
const LauncherProtocol = 5

// launcherProtocol asks the launcher in container name for its protocol.
func (m *Manager) launcherProtocol(ctx context.Context, name string) (int, error) {
	r, err := m.be.Exec(ctx, name, []string{"brine-launch", "protocol"}, env.ExecOpts{Timeout: 10 * time.Second})
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(r.Stdout)))
	if r.Code != 0 || err != nil {
		return 0, nil // a launcher from before the command
	}
	return n, nil
}

// checkMachine makes sure the running Brine machine was created with the
// current MCP address (an upgrade can change it) and from an image whose
// brine-launch speaks this daemon's protocol; if not, it is recreated.
// Checked once per container per daemon run (ForgetMachine: again).
func (m *Manager) checkMachine(ctx context.Context, x store.Session) (store.Session, error) {
	if _, ok := m.machineOK.Load(x.ContainerName); ok {
		return x, nil
	}
	r, err := m.be.Exec(ctx, x.ContainerName, []string{"printenv", "BRINE_MCP_URL"}, env.ExecOpts{Timeout: 10 * time.Second})
	if err == nil && r.Code == 0 && strings.TrimSpace(string(r.Stdout)) == m.agent.MCPURL {
		if p, err := m.launcherProtocol(ctx, x.ContainerName); err == nil && p >= LauncherProtocol {
			m.machineOK.Store(x.ContainerName, true)
			return x, nil
		}
	}
	return m.recreateMachine(ctx, x)
}

// ForgetMachine makes the next BrineMachine check container name again, after
// its launcher refused a call.
func (m *Manager) ForgetMachine(name string) { m.machineOK.Delete(name) }

// recreateMachine replaces the Brine machine's container with one built from
// the current spec. The session, its home and its workspace stay. A machine
// whose launcher is still too old comes from an out-of-date session image:
// that is an error, said plainly, and not a chat that fails on each file.
func (m *Manager) recreateMachine(ctx context.Context, x store.Session) (store.Session, error) {
	_ = m.be.Remove(ctx, x.ContainerName)
	m.machineOK.Delete(x.ContainerName)
	err := m.ensureFiles(ctx, x)
	if err == nil {
		err = m.createContainer(ctx, x)
	}
	if err != nil {
		_ = m.setStatus(ctx, &x, store.StatusError, "recreate: "+err.Error())
		return x, err
	}
	if err := m.launch(ctx, x); err != nil {
		_ = m.setStatus(ctx, &x, store.StatusError, "recreate: "+err.Error())
		return x, err
	}
	if err := m.setStatus(ctx, &x, store.StatusRunning, ""); err != nil {
		return x, err
	}
	p, err := m.launcherProtocol(ctx, x.ContainerName)
	if err != nil {
		return x, err
	}
	if p < LauncherProtocol {
		return x, fmt.Errorf("%w: the session image %s is older than this Brine (its brine-launch speaks protocol %d, Brine needs %d), "+
			"so Brine's chat would not work in full. Update Brine, or rebuild the image from image/Dockerfile (or pull it) and try again",
			ErrConflict, m.cfg.Image, p, LauncherProtocol)
	}
	m.machineOK.Store(x.ContainerName, true)
	return x, nil
}
