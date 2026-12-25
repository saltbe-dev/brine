package orch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/LucasUltremare/brine/internal/memory"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
	"github.com/LucasUltremare/brine/internal/vicent"
)

// Orchestrator runs the MCP tools.
type Orchestrator struct {
	M       *session.Manager
	Gate    *Gate
	Version string
	DataDir string
	// Publish pushes a session's branch (publish.go); nil disables it.
	Publisher *Publisher
	Log       *slog.Logger
	// Tasks queues and lists tasks (internal/tasks); nil hides the tools.
	Tasks TaskQueue
	// Memory is Brine's memory (internal/memory); nil or off hides its tools.
	Memory *memory.Switch
	// Chip, used instead of Memory while it is active (orch/chip.go); nil:
	// never.
	Chip ChipMemory
	// Vicent carries a session's site to Vicent and back (internal/vicent);
	// nil hides its tools.
	Vicent *vicent.Bridge
	// SessionBrief is a coding session's project brief ("" for none), for
	// the CLIs that take it only from the MCP instructions (antigravity).
	// The others get it in their instructions as they start
	// (session.MemoryConfig).
	SessionBrief func(ctx context.Context, sessionID string) string
	// Repos brings a project's folder up to date with its GitHub
	// repository (GitHubRepos.UpdateProject); nil hides update_project.
	Repos ProjectUpdater
	// ProjectUpdated is told when a project's folder caught up (the repo
	// watcher); nil: nobody.
	ProjectUpdated func(projectID string)

	noticeMu sync.Mutex
}

// ProjectUpdater is the part of GitHubRepos that update_project uses.
type ProjectUpdater interface {
	UpdateProject(ctx context.Context, project, dir, how string) (ProjectUpdate, error)
}

// TaskQueue is the part of the task scheduler the MCP tools use.
type TaskQueue interface {
	// QueueTask stores a new task; it starts when a session slot is free.
	QueueTask(ctx context.Context, r TaskRequest) (store.Task, error)
	// ListTasks lists the tasks, oldest first.
	ListTasks(ctx context.Context) ([]store.Task, error)
}

// TaskRequest is what queue_task asks for.
type TaskRequest struct {
	Project    string   `json:"project"`
	Prompt     string   `json:"prompt"`
	CLI        string   `json:"cli"`
	TimeoutMin int      `json:"timeout_min"`
	Branches   []string `json:"branches,omitempty"`
	ToDefault  bool     `json:"to_default,omitempty"`
	Release    string   `json:"release,omitempty"`
}

// Caller is who calls a tool: "mcp" (a token from `brine mcp`) or an agent
// session.
type Caller struct {
	Actor string // for the audit log
	Self  string // the agent's own session id ("" for external callers)
	// MemoryOnly: a coding session's CLI (a memory token, Tokens.Memory),
	// which sees and may call only the memory tools, for its own project.
	MemoryOnly bool
}

// Tool is one MCP tool.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
	run         func(ctx context.Context, c Caller, args json.RawMessage) (string, error)
	// image runs a tool whose answer is a picture (PNG) with a line of text.
	image func(ctx context.Context, c Caller, args json.RawMessage) (string, []byte, error)
}

func obj(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func num(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }

var readOnly = map[string]any{"readOnlyHint": true}

// Tools lists the tools in a stable order.
func (o *Orchestrator) Tools() []Tool {
	sess := str("Session name or id")
	step := num("The plan step this is for (see get_plan), if any")
	tools := []Tool{
		{Name: "list_projects", Description: "List the git projects sessions can be created in, with the user's rules for each: sessions \"ask\" (starting one always needs the user's approval) or \"never\" (not allowed), and max_running (how many sessions you may have running there at once).",
			InputSchema: obj(map[string]any{}), Annotations: readOnly, run: o.listProjects},
		{Name: "list_sessions", Description: "List sessions with their CLI, status (running, paused, stopped...), attention (working, waiting = needs the user, done = finished its turn) and branch.",
			InputSchema: obj(map[string]any{}), Annotations: readOnly, run: o.listSessions},
		{Name: "session_status", Description: "One session's status, attention, branch and resource use.",
			InputSchema: obj(map[string]any{"session": sess}, "session"), Annotations: readOnly, run: o.sessionStatus},
		{Name: "summarize_sessions", Description: "For every running session: its state and the last lines of its screen.",
			InputSchema: obj(map[string]any{}), Annotations: readOnly, run: o.summarize},
		{Name: "host_info", Description: "The computer running Brine: OS, CPUs, free disk, container runtime, session slots.",
			InputSchema: obj(map[string]any{}), Annotations: readOnly, run: o.hostInfo},
		{Name: "create_session", Description: "Start a new isolated session: a fresh clone of the project on branch brine/<name>, with the CLI running in it. Returns once the CLI has drawn its first screen.",
			InputSchema: obj(map[string]any{
				"project": str("Project name (see list_projects)"),
				"cli":     map[string]any{"type": "string", "enum": []string{"claude", "codex", "gemini", "antigravity", "shell"}},
				"name":    str("Optional session name (lowercase letters, digits, dashes)"),
				"step":    step,
			}, "project", "cli"), run: o.createSession},
		{Name: "read_output", Description: "The session's screen and recent scrollback, as plain text.",
			InputSchema: obj(map[string]any{"session": sess, "lines": num("How many lines from the bottom (default 80, max 200)")}, "session"),
			Annotations: readOnly, run: o.readOutput},
		{Name: "send_input", Description: "Type into a session's CLI: text is pasted as one block, then Enter is pressed (unless enter is false). keys presses extra keys after it, e.g. [\"Escape\"], [\"Down\",\"Enter\"], [\"C-c\"]. Use it to give the CLI a task or answer its questions.",
			InputSchema: obj(map[string]any{
				"session": sess,
				"text":    str("Text to paste (may be empty when only pressing keys)"),
				"enter":   map[string]any{"type": "boolean", "description": "Press Enter after the text (default true)"},
				"keys":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "tmux key names: Enter, Escape, Tab, Up, Down, Left, Right, BSpace, Space, C-c, single letters or digits"},
				"step":    step,
			}, "session"), run: o.sendInput},
		{Name: "give_file", Description: "Copy a file the user attached to this chat into a running session, before you answer (it is removed then). Returns its path there: mention that path in send_input. It stays in the session for an hour, outside the project's files.",
			InputSchema: obj(map[string]any{"session": sess, "file": str("The attached file's path, as given in the message")}, "session", "file"), run: o.giveFile},
		{Name: "wait_for_session", Description: "Wait until the session's CLI is done with its turn or needs the user (or the timeout passes). Returns the state and the last lines of the screen.",
			InputSchema: obj(map[string]any{"session": sess, "timeout_seconds": num("Default 50, max 120. If it is still working, call again")}, "session"),
			Annotations: readOnly, run: o.waitFor},
		{Name: "stop_session", Description: "Stop a session's container. Its clone and branch stay; it can be started again.",
			InputSchema: obj(map[string]any{"session": sess}, "session"), run: o.stopSession},
		{Name: "trash_session", Description: "Move a session to the trash (the user can restore it). Permanent deletion is only for the user.",
			InputSchema: obj(map[string]any{"session": sess}, "session"), run: o.trashSession},
		{Name: "publish_branch", Description: "Push a session's commits to the project's GitHub repository, on the session's branch (or `to`). Needs the GitHub sign-in in Brine. Never force-pushes.",
			InputSchema: obj(map[string]any{"session": sess, "to": str("Target branch (default: the session's own branch)"), "step": step}, "session"), run: o.publishBranch},
		{Name: "update_project", Description: "Bring a project's folder up to date with its GitHub repository, with Brine's GitHub sign-in " +
			"(private repositories too). Use it when the user says they pushed or changed the repository. New sessions and tasks start " +
			"from the new code; running sessions keep their own copies (start a new one to see it). A folder with commits of its own " +
			"is not changed unless diverged says how; uncommitted changes are never touched.",
			InputSchema: obj(map[string]any{
				"project":  str("Project name"),
				"diverged": map[string]any{"type": "string", "enum": []string{"merge", "remote"}, "description": "Only when the folder has commits the remote does not: merge the remote's into them, or move to the remote's (the folder's commits are kept on a backup branch)"},
			}, "project"), run: o.updateProject},
		{Name: "host_exec", Description: "Run a shell command on the computer running Brine (outside any container). Always needs the user's approval. Prefer sessions for coding. " +
			"Not for git with GitHub: this computer's git may have no GitHub credentials; use update_project and publish_branch, which use Brine's GitHub sign-in.",
			InputSchema: obj(map[string]any{
				"command":         str("Shell command (sh -c)"),
				"project":         str("Run in this project's folder (default: the home folder)"),
				"timeout_seconds": num("Default 60, max 600"),
			}, "command"), run: o.hostExec},
		{Name: "get_plan", Description: "The plan you follow: its title and numbered steps, each with its state (todo, doing, blocked, done), session and note. Also the autonomy mode.",
			InputSchema: obj(map[string]any{}), Annotations: readOnly, run: o.getPlan},
		{Name: "set_plan", Description: "Replace the whole plan with a new title and steps (1 to 50, in order). In Autopilot this is yours to do; in the other modes it waits for the user's approval. To mark progress use update_step instead.",
			InputSchema: obj(map[string]any{
				"title": str("Short title, e.g. \"Billing revamp\""),
				"steps": map[string]any{"type": "array", "minItems": 1, "maxItems": store.PlanStepsMax, "description": "The steps, in order", "items": map[string]any{
					"type": "object", "additionalProperties": false, "required": []string{"text"},
					"properties": map[string]any{
						"text":    str("What the step does, in one line"),
						"session": str("The session doing it, if any"),
						"state":   stateSchema,
					},
				}},
			}, "title", "steps"), run: o.setPlan},
		{Name: "update_step", Description: "Mark a plan step: its state (doing when you start it, done when finished, blocked when it waits on the user), the session doing it, and a short note. Never needs approval.",
			InputSchema: obj(map[string]any{
				"step":    num("Step number, from 1"),
				"state":   stateSchema,
				"session": str("The session doing it"),
				"note":    str("A short note, e.g. why it is blocked"),
			}, "step"), run: o.updateStep},
	}
	if o.Repos == nil {
		tools = slices.DeleteFunc(tools, func(t Tool) bool { return t.Name == "update_project" })
	}
	tools = append(tools, o.taskTools()...)
	tools = append(tools, o.vicentTools()...)
	return append(tools, o.memoryTools()...)
}

// taskTools are the tools for tasks, when the scheduler is connected.
func (o *Orchestrator) taskTools() []Tool {
	if o.Tasks == nil {
		return nil
	}
	return []Tool{
		{Name: "queue_task", Description: "Queue a task: a prompt that runs unattended in its own new session (a fresh clone of the project) and comes back to the user for review as a summary and a diff, which they approve (a pull request), send back with changes, or discard. It starts when a session slot is free. Use it for self-contained work the user will review later; queue several to run them side by side.",
			InputSchema: obj(map[string]any{
				"project":     str("Project name (see list_projects)"),
				"prompt":      str("What to do, as you would tell a developer. The first line becomes the title."),
				"cli":         map[string]any{"type": "string", "enum": []string{"claude", "codex", "gemini", "antigravity"}, "description": "Default claude"},
				"timeout_min": num("Time limit in minutes before it is handed to the user (default 60)"),
				"branches":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Work to merge in this task: names of sessions (done and committed) or of branches on GitHub. They are in the task's clone when it starts, and it is told to merge them."},
				"to_default":  map[string]any{"type": "boolean", "description": "When the user approves, push straight to the default branch (main) instead of opening a pull request. Only when they asked for that."},
				"release":     str("Only when the user asked for a release: the tag to create on approval, v1.2.3, or patch, minor or major to step the latest one. Implies to_default. The repository's own workflow builds the release from the tag."),
			}, "project", "prompt"), run: o.queueTask},
		{Name: "list_tasks", Description: "List tasks with their project, title, status (queued, running, needs_you, review, approved, discarded, failed), pull request link and error.",
			InputSchema: obj(map[string]any{}), Annotations: readOnly, run: o.listTasks},
	}
}

func (o *Orchestrator) queueTask(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a TaskRequest
	if err := decode(args, &a); err != nil {
		return "", err
	}
	title := store.TaskTitle(a.Prompt)
	if len(a.Branches) > 0 {
		title += " (merges " + strings.Join(a.Branches, ", ") + ")"
	}
	if a.Release != "" {
		title += " (approving it pushes to the default branch and releases " + a.Release + ")"
	} else if a.ToDefault {
		title += " (approving it pushes to the default branch)"
	}
	r := Request{Action: "queue_task", Target: a.Project, Risk: RiskAct, Args: a,
		Summary: fmt.Sprintf("Queue a task in %s: %s", a.Project, title)}
	// The project's rules: "never" refuses, "ask" always asks. Tasks are
	// bounded by the session cap, not by max_running.
	if p, err := o.M.Store().Project(ctx, a.Project); err == nil {
		r.Scope = &Scope{ProjectID: p.ID, Project: p.Name}
	}
	return o.gated(ctx, c, r, func(string, *store.AuditEntry) (string, error) {
		t, err := o.Tasks.QueueTask(ctx, a)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Queued task %s (%q) in %s with %s. The user reviews it when it is done; list_tasks shows its status.", t.ID, t.Title, a.Project, t.CLI), nil
	})
}

type taskOut struct {
	ID      string `json:"id"`
	Project string `json:"project"`
	Title   string `json:"title"`
	CLI     string `json:"cli"`
	Status  string `json:"status"`
	Session string `json:"session,omitempty"`
	PRURL   string `json:"pr_url,omitempty"`
	Error   string `json:"error,omitempty"`
	Release string `json:"release,omitempty"`
}

func (o *Orchestrator) listTasks(ctx context.Context, _ Caller, _ json.RawMessage) (string, error) {
	ts, err := o.Tasks.ListTasks(ctx)
	if err != nil {
		return "", err
	}
	names := map[string]string{}
	if ps, err := o.M.Projects(ctx); err == nil {
		for _, p := range ps {
			names[p.ID] = p.Name
		}
	}
	out := []taskOut{}
	for _, t := range ts {
		v := taskOut{ID: t.ID, Project: names[t.ProjectID], Title: t.Title, CLI: t.CLI, Status: t.Status, PRURL: t.PRURL, Error: t.Error, Release: t.Release}
		if t.SessionID != "" {
			if x, err := o.M.Get(ctx, t.SessionID); err == nil {
				v.Session = x.Name
			}
		}
		out = append(out, v)
	}
	return asJSON(map[string]any{"tasks": out})
}

// Call runs a tool by name.
func (o *Orchestrator) Call(ctx context.Context, c Caller, name string, args json.RawMessage) (string, error) {
	out, _, err := o.CallContent(ctx, c, name, args)
	return out, err
}

// CallContent runs a tool: its text, and a picture for the tools that
// answer with one.
func (o *Orchestrator) CallContent(ctx context.Context, c Caller, name string, args json.RawMessage) (string, []byte, error) {
	if c.MemoryOnly {
		// A coding session: its project's memory, nothing else (and none of
		// the notices meant for Brine's agent).
		for _, t := range o.memoryTools() {
			if t.Name == name {
				if len(args) == 0 || string(args) == "null" {
					args = json.RawMessage("{}")
				}
				out, err := t.run(ctx, c, args)
				return out, nil, err
			}
		}
		return "", nil, fmt.Errorf("unknown tool %q", name)
	}
	for _, t := range o.Tools() {
		if t.Name == name {
			if len(args) == 0 || string(args) == "null" {
				args = json.RawMessage("{}")
			}
			if t.image != nil {
				text, png, err := t.image(ctx, c, args)
				if err == nil {
					text = o.takeNotices(ctx) + text
				}
				return text, png, err
			}
			out, err := t.run(ctx, c, args)
			if err == nil {
				// What the agent must hear about (an answer the user undid).
				out = o.takeNotices(ctx) + out
			}
			return out, nil, err
		}
	}
	return "", nil, fmt.Errorf("unknown tool %q", name)
}

func decode(args json.RawMessage, v any) error {
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("bad arguments: %v", err)
	}
	return nil
}

// asJSON formats a tool's answer. Answers are JSON objects, never bare
// arrays: Gemini CLI reads JSON text as structured content, which MCP
// requires to be an object.
func asJSON(v any) (string, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	return string(b), err
}

// gated runs fn after the gate lets it through ("auto" or "approved"), and
// logs the outcome. fn may add to the audit entry (an answer's checkpoint).
func (o *Orchestrator) gated(ctx context.Context, c Caller, r Request, fn func(how string, e *store.AuditEntry) (string, error)) (string, error) {
	r.Actor = c.Actor
	how, err := o.Gate.Check(ctx, r)
	if err != nil {
		var p *PendingError
		if !errors.As(err, &p) {
			o.Gate.Audit(ctx, store.AuditEntry{Actor: c.Actor, Action: r.Action, Target: r.Target, Detail: r.Summary, Outcome: "refused: " + err.Error()})
		}
		return "", err
	}
	e := store.AuditEntry{Actor: c.Actor, Action: r.Action, Target: r.Target, Detail: r.Summary, Kind: r.Kind, Step: r.Step}
	out, err := fn(how, &e)
	e.Outcome = how
	if err != nil {
		e.Outcome += ", failed: " + err.Error()
	} else {
		e.Outcome += ", ok"
	}
	o.Gate.Audit(ctx, e)
	return out, err
}

// target finds a session the caller may act on: not an agent session, not
// itself.
func (o *Orchestrator) target(ctx context.Context, c Caller, name string) (store.Session, error) {
	x, err := o.M.Get(ctx, name)
	if err != nil {
		return x, fmt.Errorf("no session %q", name)
	}
	if x.Status == store.StatusTrashed || x.Status == store.StatusDeleted {
		return x, fmt.Errorf("session %q is %s", name, x.Status)
	}
	if x.ID == c.Self || o.M.IsAgent(ctx, x) {
		return x, errors.New("Brine agent sessions cannot be driven through these tools")
	}
	return x, nil
}

type sessionOut struct {
	Name      string `json:"name"`
	Project   string `json:"project"`
	CLI       string `json:"cli"`
	Status    string `json:"status"`
	Attention string `json:"attention,omitempty"`
	Branch    string `json:"branch"`
	CreatedBy string `json:"created_by"`
	TakenOver bool   `json:"taken_over,omitempty"`
	Error     string `json:"error,omitempty"`
	CPU       string `json:"cpu,omitempty"`
	Memory    string `json:"memory,omitempty"`
}

func viewOut(v session.View) sessionOut {
	s := sessionOut{Name: v.Name, Project: v.Project, CLI: v.CLI, Status: v.Status, Attention: v.Attention,
		Branch: v.Branch, CreatedBy: v.CreatedBy, TakenOver: v.TakenOver, Error: v.Error}
	if v.Stats != nil {
		s.CPU = fmt.Sprintf("%.0f%%", v.Stats.CPUPercent)
		s.Memory = fmt.Sprintf("%d MiB", v.Stats.MemBytes>>20)
	}
	return s
}

func (o *Orchestrator) visible(ctx context.Context, withStats bool) ([]session.View, error) {
	vs, err := o.M.List(ctx, withStats)
	if err != nil {
		return nil, err
	}
	out := vs[:0]
	for _, v := range vs {
		if v.Project != session.AgentProject {
			out = append(out, v)
		}
	}
	return out, nil
}

func (o *Orchestrator) listProjects(ctx context.Context, _ Caller, args json.RawMessage) (string, error) {
	ps, err := o.M.Projects(ctx)
	if err != nil {
		return "", err
	}
	type p struct {
		Name string `json:"name"`
		Path string `json:"path"`
		// The user's rules for this project, when not the default.
		Sessions   Access `json:"sessions,omitempty"`
		MaxRunning int    `json:"max_running,omitempty"`
	}
	out := []p{}
	for _, x := range ps {
		if x.Name != session.AgentProject {
			e := p{Name: x.Name, Path: x.HostPath}
			if rule := o.Gate.ProjectRule(ctx, x.ID); !rule.IsDefault() {
				e.Sessions, e.MaxRunning = rule.Sessions, rule.MaxRunning
			}
			out = append(out, e)
		}
	}
	return asJSON(map[string]any{"projects": out})
}

func (o *Orchestrator) listSessions(ctx context.Context, _ Caller, _ json.RawMessage) (string, error) {
	vs, err := o.visible(ctx, false)
	if err != nil {
		return "", err
	}
	out := make([]sessionOut, 0, len(vs))
	for _, v := range vs {
		out = append(out, viewOut(v))
	}
	return asJSON(map[string]any{"sessions": out})
}

func (o *Orchestrator) sessionStatus(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Session string `json:"session"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	x, err := o.M.Get(ctx, a.Session)
	if err != nil {
		return "", fmt.Errorf("no session %q", a.Session)
	}
	vs, err := o.M.List(ctx, true)
	if err != nil {
		return "", err
	}
	for _, v := range vs {
		if v.ID == x.ID {
			return asJSON(viewOut(v))
		}
	}
	return "", fmt.Errorf("session %q is %s", a.Session, x.Status)
}

func lastLines(s string, n int) string {
	s = strings.TrimRight(s, "\n ")
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func (o *Orchestrator) summarize(ctx context.Context, _ Caller, _ json.RawMessage) (string, error) {
	vs, err := o.visible(ctx, false)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, v := range vs {
		fmt.Fprintf(&b, "## %s (%s, %s) — %s", v.Name, v.CLI, v.Project, v.Status)
		if v.Attention != "" {
			fmt.Fprintf(&b, ", %s", v.Attention)
		}
		b.WriteString("\n")
		if v.Status == store.StatusRunning {
			if scr, err := o.M.Screen(ctx, v.ID); err == nil {
				b.WriteString(lastLines(scr, 12) + "\n")
			}
		}
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		return "No sessions.", nil
	}
	return b.String(), nil
}

func (o *Orchestrator) hostInfo(ctx context.Context, _ Caller, _ json.RawMessage) (string, error) {
	info := map[string]any{
		"os": runtime.GOOS, "arch": runtime.GOARCH, "cpus": runtime.NumCPU(),
		"brine_version": o.Version, "runtime": o.M.Backend().Name(), "max_active_sessions": o.M.MaxActive(),
		"autonomy": o.Gate.Mode(ctx),
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(o.DataDir, &fs) == nil {
		info["disk_free_gb"] = float64(fs.Bavail) * float64(fs.Bsize) / 1e9
	}
	if vs, err := o.visible(ctx, false); err == nil {
		n := 0
		for _, v := range vs {
			if v.Status == store.StatusRunning || v.Status == store.StatusPaused {
				n++
			}
		}
		info["active_sessions"] = n
	}
	return asJSON(info)
}

func (o *Orchestrator) createSession(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Project, CLI, Name string
		Step               int `json:"step"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if a.Project == session.AgentProject {
		return "", errors.New("sessions cannot be created in the Brine agent's own project")
	}
	r := Request{Action: "create_session", Target: a.Project, Risk: RiskAct, Args: a, Kind: store.KindStart, Step: a.Step,
		Summary: fmt.Sprintf("Start a %s session in %s", a.CLI, a.Project)}
	// The project's rules (gate.go). An unknown project is left to Create.
	if p, err := o.M.Store().Project(ctx, a.Project); err == nil {
		all, err := o.M.Store().Sessions(ctx, false)
		if err != nil {
			return "", err
		}
		r.Scope = &Scope{ProjectID: p.ID, Project: p.Name, Running: startedByOrch(all, p.ID)}
	}
	// Checked again under the create lock: an approval may take minutes, and
	// calls may race.
	guard := func(ctx context.Context, p store.Project, list []store.Session) error {
		_, err := o.Gate.CheckProject(ctx, p.ID, p.Name, startedByOrch(list, p.ID))
		return err
	}
	return o.gated(ctx, c, r, func(string, *store.AuditEntry) (string, error) {
		x, _, err := o.M.Create(ctx, session.CreateRequest{Project: a.Project, CLI: a.CLI, Name: a.Name, CreatedBy: "orchestrator", WaitReady: true, Guard: guard})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Created session %s (%s) on branch %s. Use send_input to give it a task.", x.Name, x.CLI, x.Branch), nil
	})
}

// startedByOrch counts a project's active sessions the orchestrator started.
func startedByOrch(list []store.Session, projectID string) int {
	n := 0
	for _, x := range list {
		if x.ProjectID == projectID && x.CreatedBy == "orchestrator" {
			switch x.Status {
			case store.StatusCreating, store.StatusRunning, store.StatusPaused:
				n++
			}
		}
	}
	return n
}

func (o *Orchestrator) readOutput(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Session string `json:"session"`
		Lines   int    `json:"lines"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	x, err := o.M.Get(ctx, a.Session)
	if err != nil {
		return "", fmt.Errorf("no session %q", a.Session)
	}
	if a.Lines <= 0 {
		a.Lines = 80
	}
	scr, err := o.M.Screen(ctx, x.ID)
	if err != nil {
		return "", err
	}
	return lastLines(scr, min(a.Lines, 200)), nil
}

// giveFile copies a file attached to Brine's chat into a session.
func (o *Orchestrator) giveFile(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Session string `json:"session"`
		File    string `json:"file"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if c.Self == "" {
		return "", errors.New("only files attached to Brine's own chat can be given")
	}
	x, err := o.target(ctx, c, a.Session)
	if err != nil {
		return "", err
	}
	if o.M.TakenOver(x.ID) {
		return "", session.ErrTakenOver
	}
	r := Request{Action: "give_file", Target: x.Name, Risk: RiskAct, Args: a, Summary: fmt.Sprintf("Give %s the file %s", x.Name, a.File)}
	return o.gated(ctx, c, r, func(string, *store.AuditEntry) (string, error) {
		return o.M.CopyFile(ctx, c.Self, a.File, x.ID)
	})
}

func (o *Orchestrator) sendInput(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Session string   `json:"session"`
		Text    string   `json:"text"`
		Enter   *bool    `json:"enter"`
		Keys    []string `json:"keys"`
		Step    int      `json:"step"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	x, err := o.target(ctx, c, a.Session)
	if err != nil {
		return "", err
	}
	if o.M.TakenOver(x.ID) {
		return "", session.ErrTakenOver
	}
	keys := a.Keys
	if a.Text != "" && (a.Enter == nil || *a.Enter) {
		keys = append(keys, "Enter")
	}
	if a.Text == "" && len(keys) == 0 {
		return "", errors.New("nothing to send")
	}
	preview := a.Text
	if len(preview) > 300 {
		preview = preview[:300] + "…"
	}
	r := Request{Action: "send_input", Target: x.Name, Risk: RiskAct, Args: a, Step: a.Step,
		Summary: fmt.Sprintf("Type into %s: %q then %v", x.Name, preview, keys)}
	// Input to a CLI that waits on a prompt is an answer: it is recorded for
	// the digest, with the prompt's first line.
	answer := false
	if st, _ := o.M.Attention(x.ID); st == session.AttentionWaiting {
		answer = true
		r.Kind = store.KindAnswer
	}
	return o.gated(ctx, c, r, func(how string, e *store.AuditEntry) (string, error) {
		if answer {
			e.SessionID = x.ID
			e.Prompt = o.promptLine(ctx, x.ID)
			e.Answer = answerLabel(a.Text, keys)
			// An automatic answer in Autopilot can be undone: checkpoint the
			// files first. A failed checkpoint only means no Undo.
			if how == "auto" && o.Gate.Mode(ctx) == ModeAutopilot {
				if ck, err := o.M.TakeCheckpoint(ctx, x.ID); err == nil {
					e.Checkpoint = ck.String()
				} else if o.Log != nil {
					o.Log.Warn("checkpoint before an answer failed", "session", x.Name, "err", err)
				}
			}
		}
		if err := o.M.SendInput(ctx, x.ID, a.Text, keys, true); err != nil {
			return "", err
		}
		return "Sent. Use wait_for_session to wait for the CLI.", nil
	})
}

// maxWait caps one wait_for_session call, in seconds.
const maxWait = 120

func (o *Orchestrator) waitFor(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Session string `json:"session"`
		Timeout int    `json:"timeout_seconds"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	x, err := o.M.Get(ctx, a.Session)
	if err != nil {
		return "", fmt.Errorf("no session %q", a.Session)
	}
	if a.Timeout <= 0 {
		a.Timeout = 50
	}
	// Kept short: MCP clients give up on a call long before 10 minutes, and
	// a client-side timeout reads as an error. Waiting longer = calling again.
	st, err := o.M.WaitAttention(ctx, x.ID, time.Duration(min(a.Timeout, maxWait))*time.Second)
	if err != nil {
		return "", err
	}
	if st == "" {
		st = "unknown (the CLI has not reported yet)"
	}
	if st == "working" {
		st = "working (still busy: call wait_for_session again to keep waiting)"
	}
	out := "state: " + st + "\n"
	if scr, err := o.M.Screen(ctx, x.ID); err == nil {
		out += "\n" + lastLines(scr, 30)
	}
	return out, nil
}

func (o *Orchestrator) stopSession(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Session string `json:"session"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	x, err := o.target(ctx, c, a.Session)
	if err != nil {
		return "", err
	}
	r := Request{Action: "stop_session", Target: x.Name, Risk: RiskChange, Args: a, Summary: "Stop session " + x.Name, Kind: store.KindStop}
	return o.gated(ctx, c, r, func(string, *store.AuditEntry) (string, error) {
		if _, err := o.M.Do(ctx, x.ID, session.Stop); err != nil {
			return "", err
		}
		return "Stopped " + x.Name + ".", nil
	})
}

func (o *Orchestrator) trashSession(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Session string `json:"session"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	x, err := o.target(ctx, c, a.Session)
	if err != nil {
		return "", err
	}
	r := Request{Action: "trash_session", Target: x.Name, Risk: RiskChange, Args: a, Summary: "Move session " + x.Name + " to the trash", Kind: store.KindStop}
	return o.gated(ctx, c, r, func(string, *store.AuditEntry) (string, error) {
		if err := o.M.Delete(ctx, x.ID, session.DeleteTrash); err != nil {
			return "", err
		}
		return "Moved " + x.Name + " to the trash.", nil
	})
}

func (o *Orchestrator) publishBranch(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Session string `json:"session"`
		To      string `json:"to"`
		Step    int    `json:"step"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if o.Publisher == nil {
		return "", errors.New("publishing is not available")
	}
	x, err := o.target(ctx, c, a.Session)
	if err != nil {
		return "", err
	}
	plan, err := o.Publisher.Plan(ctx, x, a.To)
	if err != nil {
		return "", err
	}
	risk := RiskChange
	summary := fmt.Sprintf("Push %s to %s on %s", x.Branch, plan.To, plan.Repo)
	if plan.ToDefault {
		if v, _, _ := o.Gate.St.Setting(ctx, SettingDefaultPush+x.ProjectID); v != "1" {
			risk = RiskAlways
		}
		summary += " (the default branch)"
	}
	r := Request{Action: "publish_branch", Target: x.Name, Risk: risk, Args: a, Summary: summary, Kind: store.KindPublish, Step: a.Step}
	return o.gated(ctx, c, r, func(string, *store.AuditEntry) (string, error) {
		res, err := o.Publisher.Push(ctx, x, plan)
		if err != nil {
			return "", err
		}
		return res, nil
	})
}

func (o *Orchestrator) updateProject(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Project  string `json:"project"`
		Diverged string `json:"diverged"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if o.Repos == nil {
		return "", errors.New("updating projects is not available")
	}
	if a.Diverged != DivergedAsk && a.Diverged != DivergedMerge && a.Diverged != DivergedRemote {
		return "", errors.New(`diverged is "merge" or "remote"`)
	}
	p, err := o.M.Store().Project(ctx, a.Project)
	if err != nil {
		return "", fmt.Errorf("no project %q", a.Project)
	}
	risk, summary := RiskChange, "Update "+p.Name+" from its GitHub repository"
	if a.Diverged == DivergedRemote {
		// The folder's own commits leave its branch (kept on a backup).
		risk, summary = RiskAlways, summary+", moving its branch to the remote's (its own commits go to a backup branch)"
	} else if a.Diverged == DivergedMerge {
		summary += ", merging the remote's commits into its own"
	}
	r := Request{Action: "update_project", Target: p.Name, Risk: risk, Args: a, Summary: summary}
	return o.gated(ctx, c, r, func(string, *store.AuditEntry) (string, error) {
		// Not stopped halfway by the caller going away.
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 16*time.Minute)
		defer cancel()
		u, err := o.Repos.UpdateProject(uctx, p.ID, p.HostPath, a.Diverged)
		var d *DivergedError
		if errors.As(err, &d) && len(d.Conflicts) == 0 {
			return "", fmt.Errorf("%w. Ask the user whether to merge the remote's commits into the folder's or to move to the remote's, then call again with diverged", err)
		}
		if err != nil {
			return "", err
		}
		if o.ProjectUpdated != nil {
			o.ProjectUpdated(p.ID)
		}
		if u.Commits == 0 {
			return fmt.Sprintf("%s is up to date with GitHub (%s).", p.Name, u.Branch), nil
		}
		out := fmt.Sprintf("Updated %s: %d new commits on %s (%.7s → %.7s). New sessions start from it; running ones keep their copies.",
			p.Name, u.Commits, u.Branch, u.Old, u.New)
		if u.Backup != "" {
			out += " The folder's own commits are kept on " + u.Backup + "."
		}
		return out, nil
	})
}

func (o *Orchestrator) hostExec(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Command string `json:"command"`
		Project string `json:"project"`
		Timeout int    `json:"timeout_seconds"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Command) == "" {
		return "", errors.New("empty command")
	}
	dir, _ := os.UserHomeDir()
	if a.Project != "" {
		p, err := o.M.Store().Project(ctx, a.Project)
		if err != nil {
			return "", fmt.Errorf("no project %q", a.Project)
		}
		dir = p.HostPath
	}
	if a.Timeout <= 0 {
		a.Timeout = 60
	}
	r := Request{Action: "host_exec", Target: dir, Risk: RiskAlways, Args: a,
		Summary: fmt.Sprintf("Run on this computer, in %s:\n%s", dir, a.Command)}
	return o.gated(ctx, c, r, func(string, *store.AuditEntry) (string, error) {
		cctx, cancel := context.WithTimeout(ctx, time.Duration(min(a.Timeout, 600))*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, "/bin/sh", "-c", a.Command)
		cmd.Dir = dir
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		text := out.String()
		if len(text) > 32<<10 {
			text = text[len(text)-32<<10:]
		}
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			return "", err
		}
		return fmt.Sprintf("exit code %d\n%s", code, text), nil
	})
}
