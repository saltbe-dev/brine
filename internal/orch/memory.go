package orch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/memory"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

// memoryInstructions is added to the MCP instructions when memory is on.
const memoryInstructions = " Brine remembers what sessions did, decided and fixed: before you debug an error or decide something " +
	"that affects a whole project, call memory_search; when you learn something worth keeping, call memory_write."

// memoryOn reports whether memory is on (docs/memory-design.md: off lists
// no tool and changes nothing): Brine's own, or Chip while it is active.
func (o *Orchestrator) memoryOn(ctx context.Context) bool {
	return o.chipOn(ctx) || o.Memory.Enabled(ctx)
}

func (o *Orchestrator) instructions(ctx context.Context) string {
	if o.chipOn(ctx) {
		return serverInstructions + memoryInstructions + chipNote
	}
	if o.memoryOn(ctx) {
		return serverInstructions + memoryInstructions
	}
	return serverInstructions
}

// sessionMemoryInstructions are a coding session's MCP instructions: only
// the memory tools are there.
const sessionMemoryInstructions = "Brine's memory for this project: notes earlier sessions (of every CLI) wrote about what was done, decided and fixed. " +
	"Before you debug an error or explore the code to answer a question, call memory_search first: it is cheaper than reading files again. " +
	"When you learn something worth keeping for later sessions, call memory_write."

// callerInstructions are the MCP instructions for c: a coding session sees
// only its memory.
func (o *Orchestrator) callerInstructions(ctx context.Context, c Caller) string {
	if !c.MemoryOnly {
		return o.instructions(ctx)
	}
	if !o.memoryOn(ctx) {
		return "Brine's memory is off: this server has no tools now."
	}
	out := sessionMemoryInstructions
	if o.chipOn(ctx) {
		out += chipNote
	}
	if o.SessionBrief != nil {
		if x, err := o.M.Get(ctx, c.Self); err == nil && x.CLI == "antigravity" {
			if b := o.SessionBrief(ctx, c.Self); b != "" {
				out += "\n\nWhat is remembered about this project, from earlier sessions:\n" + b
			}
		}
	}
	return out
}

// memoryTools are listed only when memory is on.
func (o *Orchestrator) memoryTools() []Tool {
	if !o.memoryOn(context.Background()) {
		return nil
	}
	kinds := map[string]any{"type": "string", "enum": memory.Kinds}
	tools := []Tool{
		{Name: "memory_search", Description: "Search what Brine remembers: notes about what was done, decided and fixed, written by every CLI and the user. " +
			"Use it before you debug an error (pass the error text: the same error from any project is found, with the fix and the session that made it) " +
			"and before you decide something that affects a whole project (look for an earlier decision). Results say why they matched.",
			InputSchema: obj(map[string]any{
				"query":   str("Words, or an error message as printed"),
				"project": str("Limit to one project (default: your session's project; for the orchestrator, all projects)"),
				"kind":    kinds,
				"limit":   num("How many results (default 8, max 20)"),
			}, "query"), Annotations: readOnly, run: o.viaChip("memory_search", o.memorySearch)},
		{Name: "memory_related", Description: "One memory in full, with up to 10 connected ones (same error, same file, linked, written at the same time) and why each is connected. Use it to follow a search result.",
			InputSchema: obj(map[string]any{"id": str("Memory id, from memory_search")}, "id"), Annotations: readOnly, run: o.viaChip("memory_related", o.memoryRelated)},
		{Name: "memory_write", Description: "Remember something worth keeping for later sessions, in a few sentences: a decision and its reason, a problem and what fixed it, " +
			"a non-obvious fact about the project. Do not paste logs, diffs, passwords or keys (secrets are removed before storing). " +
			"For a fix, pass the error text as error so the same error is found again from any project. At most 2000 characters.",
			InputSchema: obj(map[string]any{
				"note":    str("What to remember, in your own words"),
				"kind":    map[string]any{"type": "string", "enum": memory.Kinds, "description": "decision, fix, fact, task or note (default note)"},
				"project": str("Project name (a session writes to its own project; the orchestrator names one, or none for a global note)"),
				"links":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Ids of memories this one is about"},
				"files":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Project-relative paths it concerns"},
				"error":   str("The error text this fix is for, as printed"),
				"pin":     map[string]any{"type": "boolean", "description": "Ignored: only the user pins memories"},
			}, "note"), run: o.viaChip("memory_write", o.memoryWrite)},
		{Name: "memory_timeline", Description: "What was remembered for a project, newest first, in a compact form: what happened there lately.",
			InputSchema: obj(map[string]any{
				"project": str("Project name"),
				"limit":   num("How many (default and max 50)"),
				"since":   str("Only since this date or time (2026-01-31 or RFC 3339)"),
			}, "project"), Annotations: readOnly, run: o.viaChip("memory_timeline", o.memoryTimeline)},
		{Name: "memory_forget", Description: "Forget a memory by id (to remove your own wrong note). Forgetting a whole project's memories, or all, always needs the user's approval. Give exactly one of id, project, all.",
			InputSchema: obj(map[string]any{
				"id":      str("Memory id"),
				"project": str("Project name: forget all its memories"),
				"all":     map[string]any{"type": "boolean", "description": "Forget everything Brine remembers"},
			}), run: o.viaChip("memory_forget", o.memoryForget)},
	}
	if o.chipOn(context.Background()) {
		for i := range tools {
			tools[i].Description += chipNote
		}
	}
	return tools
}

// chipNote says where the notes are while Chip is active, so an agent asked
// about its memory says Chip and not Brine.
const chipNote = " The notes are in Chip, Saltbe's memory for agents (turned on in Brine's Settings), not in Brine's own memory."

// memCaller is who calls a memory tool, as memory sees it.
type memCaller struct {
	author       string
	sessionID    string
	sessionName  string
	projectID    string // a session's own project ("" for the orchestrator)
	projectName  string
	orchestrator bool
}

func (o *Orchestrator) memoryCaller(ctx context.Context, c Caller) (memCaller, error) {
	if c.Self == "" {
		return memCaller{author: memory.AuthorOrchestrator, orchestrator: true}, nil
	}
	x, err := o.M.Get(ctx, c.Self)
	if err != nil {
		return memCaller{}, fmt.Errorf("unknown session %q", c.Self)
	}
	if o.M.IsAgent(ctx, x) {
		return memCaller{author: memory.AuthorOrchestrator, orchestrator: true, sessionID: x.ID}, nil
	}
	p, err := o.M.Store().Project(ctx, x.ProjectID)
	if err != nil {
		return memCaller{}, err
	}
	return memCaller{author: "agent:" + x.CLI, sessionID: x.ID, sessionName: x.Name, projectID: p.ID, projectName: p.Name}, nil
}

func (o *Orchestrator) memStore(ctx context.Context) (*memory.Store, error) {
	st, err := o.Memory.Store(ctx)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, errors.New("memory is off")
	}
	return st, nil
}

// project resolves a project name for a memory tool. A session may only
// name its own.
func (o *Orchestrator) memProject(ctx context.Context, mc memCaller, name string) (store.Project, error) {
	if name == "" {
		if mc.projectID != "" {
			return store.Project{ID: mc.projectID, Name: mc.projectName}, nil
		}
		return store.Project{}, nil
	}
	p, err := o.M.Store().Project(ctx, name)
	if err != nil || p.Name == session.AgentProject {
		return p, fmt.Errorf("no project %q", name)
	}
	if mc.projectID != "" && p.ID != mc.projectID {
		return p, fmt.Errorf("a session can only use its own project's memory (%s)", mc.projectName)
	}
	return p, nil
}

type memOut struct {
	ID           string     `json:"id"`
	Kind         string     `json:"kind"`
	Project      string     `json:"project,omitempty"`
	Text         string     `json:"text"`
	Session      *memSource `json:"session,omitempty"`
	Task         string     `json:"task,omitempty"`
	Author       string     `json:"author"`
	Written      string     `json:"written"`
	Pinned       bool       `json:"pinned,omitempty"`
	Why          any        `json:"why,omitempty"`
	OtherProject bool       `json:"other_project,omitempty"`
}

type memSource struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func toOut(m memory.Memory) memOut {
	v := memOut{ID: m.ID, Kind: m.Kind, Project: m.ProjectName, Text: m.Body, Task: m.TaskID, Author: m.Author,
		Written: m.CreatedAt.UTC().Format(time.RFC3339), Pinned: m.Pinned}
	if m.SessionID != "" {
		v.Session = &memSource{ID: m.SessionID, Name: m.SessionName}
	}
	return v
}

func (o *Orchestrator) memorySearch(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Query   string `json:"query"`
		Project string `json:"project"`
		Kind    string `json:"kind"`
		Limit   int    `json:"limit"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	st, err := o.memStore(ctx)
	if err != nil {
		return "", err
	}
	mc, err := o.memoryCaller(ctx, c)
	if err != nil {
		return "", err
	}
	p, err := o.memProject(ctx, mc, a.Project)
	if err != nil {
		return "", err
	}
	hits, err := st.Search(ctx, memory.Query{Text: a.Query, ProjectID: p.ID, CallerProject: mc.projectID, Kind: a.Kind, Limit: a.Limit})
	if err != nil {
		return "", err
	}
	out := []memOut{}
	for _, h := range hits {
		v := toOut(h.Memory)
		v.Why, v.OtherProject = h.Why, h.OtherProject
		out = append(out, v)
	}
	res := map[string]any{"results": out}
	if len(out) == 0 {
		res["note"] = "Nothing remembered matches. If you solve this, remember it with memory_write."
	}
	return asJSON(res)
}

func (o *Orchestrator) memoryRelated(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	st, err := o.memStore(ctx)
	if err != nil {
		return "", err
	}
	mc, err := o.memoryCaller(ctx, c)
	if err != nil {
		return "", err
	}
	d, err := st.Related(ctx, a.ID, mc.projectID, true)
	if err != nil {
		if errors.Is(err, memory.ErrNotFound) {
			return "", fmt.Errorf("no memory %q", a.ID)
		}
		return "", err
	}
	conn := []memOut{}
	for _, x := range d.Connected {
		v := toOut(x.Memory)
		v.Why, v.OtherProject = x.Why, x.OtherProject
		conn = append(conn, v)
	}
	return asJSON(map[string]any{"memory": toOut(d.Memory), "connected": conn})
}

func (o *Orchestrator) memoryWrite(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Note    string   `json:"note"`
		Kind    string   `json:"kind"`
		Project string   `json:"project"`
		Links   []string `json:"links"`
		Files   []string `json:"files"`
		Error   string   `json:"error"`
		Pin     bool     `json:"pin"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	st, err := o.memStore(ctx)
	if err != nil {
		return "", err
	}
	mc, err := o.memoryCaller(ctx, c)
	if err != nil {
		return "", err
	}
	p, err := o.memProject(ctx, mc, a.Project)
	if err != nil {
		return "", err
	}
	// Only the user pins: an agent's pin is ignored.
	res, err := st.Write(ctx, memory.WriteRequest{ProjectID: p.ID, ProjectName: p.Name, Kind: a.Kind, Body: a.Note, Author: mc.author,
		SessionID: mc.sessionID, SessionName: mc.sessionName, Error: a.Error, Files: a.Files, Links: a.Links})
	if err != nil {
		return "", err
	}
	msg := "Remembered as " + res.Memory.ID + "."
	if res.Duplicate {
		msg = "The same note was already remembered, as " + res.Memory.ID + "."
	}
	if res.Redacted > 0 {
		msg += fmt.Sprintf(" %d secret(s) were removed before storing.", res.Redacted)
	}
	if a.Pin {
		msg += " Pinning is for the user; the memory is not pinned."
	}
	return msg, nil
}

func (o *Orchestrator) memoryTimeline(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		Project string `json:"project"`
		Limit   int    `json:"limit"`
		Since   string `json:"since"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	st, err := o.memStore(ctx)
	if err != nil {
		return "", err
	}
	mc, err := o.memoryCaller(ctx, c)
	if err != nil {
		return "", err
	}
	p, err := o.memProject(ctx, mc, a.Project)
	if err != nil {
		return "", err
	}
	var since time.Time
	if a.Since != "" {
		if since, err = parseSince(a.Since); err != nil {
			return "", err
		}
	}
	ms, err := st.Timeline(ctx, p.ID, a.Limit, since)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, m := range ms {
		line := strings.Join(strings.Fields(m.Body), " ")
		if r := []rune(line); len(r) > 200 {
			line = string(r[:199]) + "…"
		}
		fmt.Fprintf(&b, "%s %s: %s (%s", m.CreatedAt.UTC().Format("2006-01-02 15:04"), m.Kind, line, m.ID)
		if m.SessionName != "" {
			fmt.Fprintf(&b, ", session %s", m.SessionName)
		}
		b.WriteString(")\n")
	}
	if b.Len() == 0 {
		return "Nothing remembered for " + p.Name + " yet.", nil
	}
	return b.String(), nil
}

func parseSince(s string) (time.Time, error) {
	for _, f := range []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.Parse(f, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("bad since %q: use 2026-01-31 or RFC 3339", s)
}

func (o *Orchestrator) memoryForget(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
	var a struct {
		ID      string `json:"id"`
		Project string `json:"project"`
		All     bool   `json:"all"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	n := 0
	for _, set := range []bool{a.ID != "", a.Project != "", a.All} {
		if set {
			n++
		}
	}
	if n != 1 {
		return "", errors.New("give exactly one of id, project or all")
	}
	st, err := o.memStore(ctx)
	if err != nil {
		return "", err
	}
	mc, err := o.memoryCaller(ctx, c)
	if err != nil {
		return "", err
	}
	if a.ID != "" {
		m, err := st.Get(ctx, a.ID)
		if err != nil || mc.projectID != "" && m.ProjectID != mc.projectID {
			return "", fmt.Errorf("no memory %q", a.ID)
		}
		if err := st.ForgetID(ctx, a.ID, c.Actor); err != nil {
			return "", err
		}
		return "Forgot " + a.ID + ".", nil
	}
	// A project's memories, or all: always the user's decision.
	r := Request{Action: "memory_forget", Risk: RiskAlways, Args: a}
	if a.All {
		r.Target, r.Summary = "all", "Forget everything Brine remembers (every project). This cannot be undone."
	} else {
		p, err := o.memProject(ctx, mc, a.Project)
		if err != nil {
			return "", err
		}
		r.Target, r.Summary = p.Name, "Forget everything Brine remembers about project "+p.Name+". This cannot be undone."
		a.Project = p.ID
	}
	return o.gated(ctx, c, r, func(string, *store.AuditEntry) (string, error) {
		if a.All {
			n, err := st.ForgetAll(ctx, c.Actor)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Forgot everything (%d memories).", n), nil
		}
		n, err := st.ForgetProject(ctx, a.Project, c.Actor)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Forgot %d memories of %s.", n, r.Target), nil
	})
}
