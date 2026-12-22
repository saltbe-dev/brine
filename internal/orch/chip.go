package orch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/LucasUltremare/brine/internal/chip"
)

// ChipMemory is Chip (internal/chip), used instead of Brine's memory while
// it is active. The memory tools keep their names: a session's agent calls
// Brine as before, and Brine calls Chip with the project's key; Brine's
// own agent, which sees every project, goes through Chip's API.
type ChipMemory interface {
	Active(ctx context.Context) bool
	Call(ctx context.Context, p chip.Project, cli, tool string, args json.RawMessage) (string, error)
	Raw(ctx context.Context, method, path string, body any) (string, error)
	// Ensure registers a project with Chip (nothing when it is there).
	Ensure(ctx context.Context, p chip.Project) error
}

func (o *Orchestrator) chipOn(ctx context.Context) bool { return o.Chip != nil && o.Chip.Active(ctx) }

// viaChip runs a memory tool on Chip while Chip is active, else on Brine's
// memory. Brine's memory is never written while Chip is on, even when Chip
// cannot be reached: the tool fails with Chip's reason.
func (o *Orchestrator) viaChip(name string, local func(context.Context, Caller, json.RawMessage) (string, error)) func(context.Context, Caller, json.RawMessage) (string, error) {
	return func(ctx context.Context, c Caller, args json.RawMessage) (string, error) {
		if !o.chipOn(ctx) {
			return local(ctx, c, args)
		}
		out, err := o.chipTool(ctx, c, name, args)
		if errors.Is(err, chip.ErrVaultOffline) {
			return "", fmt.Errorf("Chip keeps this account's notes on the person's computer, and %w. Memory is unavailable until it is back; carry on without it", err)
		}
		return out, err
	}
}

func (o *Orchestrator) chipTool(ctx context.Context, c Caller, name string, args json.RawMessage) (string, error) {
	mc, err := o.memoryCaller(ctx, c)
	if err != nil {
		return "", err
	}
	a := map[string]json.RawMessage{}
	if len(args) > 0 && string(args) != "null" {
		if err := json.Unmarshal(args, &a); err != nil {
			return "", fmt.Errorf("bad arguments: %v", err)
		}
	}
	delete(a, "pin") // only the user pins, in Chip too
	text := func(k string) string {
		var s string
		_ = json.Unmarshal(a[k], &s)
		return s
	}
	if mc.projectID != "" {
		// A session: its own project only, through its project's key.
		if _, err := o.memProject(ctx, mc, text("project")); err != nil {
			return "", err
		}
		if name == "memory_forget" && (text("project") != "" || a["all"] != nil) {
			return "", errors.New("forgetting a whole project's memories is the user's to do, in Chip")
		}
		delete(a, "project") // Chip binds the key to the project
		b, _ := json.Marshal(a)
		cli := "agent"
		if x, err := o.M.Get(ctx, c.Self); err == nil {
			cli = x.CLI
		}
		return o.Chip.Call(ctx, chip.Project{ID: mc.projectID, Name: mc.projectName}, cli, name, b)
	}
	// Brine's own agent (or a CLI connected to Brine): every project, through
	// Chip's API with the account.
	pid := ""
	if n := text("project"); n != "" {
		p, err := o.memProject(ctx, mc, n)
		if err != nil {
			return "", err
		}
		// Chip learns a project when something first uses it there: a
		// session's key does it, and so must Brine's own agent.
		if err := o.Chip.Ensure(ctx, chip.Project{ID: p.ID, Name: p.Name}); err != nil {
			return "", err
		}
		pid = p.ID
	}
	q := url.Values{}
	if pid != "" {
		q.Set("project", pid)
	}
	limit := 0
	_ = json.Unmarshal(a["limit"], &limit)
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	switch name {
	case "memory_search":
		q.Set("q", text("query"))
		if k := text("kind"); k != "" {
			q.Set("kind", k)
		}
		return o.Chip.Raw(ctx, http.MethodGet, "/api/v1/memory?"+q.Encode(), nil)
	case "memory_related":
		return o.Chip.Raw(ctx, http.MethodGet, "/api/v1/memory/"+url.PathEscape(text("id")), nil)
	case "memory_timeline":
		if pid == "" {
			return "", errors.New("name a project")
		}
		if s := text("since"); s != "" {
			q.Set("from", s)
		}
		return o.Chip.Raw(ctx, http.MethodGet, "/api/v1/memory/timeline?"+q.Encode(), nil)
	case "memory_write":
		var links []string
		_ = json.Unmarshal(a["links"], &links)
		body := text("note")
		if e := text("error"); e != "" {
			body += "\n\nError: " + e
		}
		kind := text("kind")
		if kind == "" {
			kind = "note"
		}
		return o.Chip.Raw(ctx, http.MethodPost, "/api/v1/memory", map[string]any{"project": pid, "kind": kind, "body": body,
			"links": links, "author": "orchestrator"})
	case "memory_forget":
		if text("id") == "" {
			return "", errors.New("forgetting a whole project's memories, or all, is the user's to do, in Chip")
		}
		if _, err := o.Chip.Raw(ctx, http.MethodDelete, "/api/v1/memory/"+url.PathEscape(text("id")), nil); err != nil {
			return "", err
		}
		return "Forgot " + text("id") + ".", nil
	}
	return "", fmt.Errorf("no tool %q", name)
}
