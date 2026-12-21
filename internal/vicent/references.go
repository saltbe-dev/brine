package vicent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// References (docs/vicent-tab.md, "References"): a repository Vicent may
// read while it designs a project, chosen in Brine (Vicent's page asks with
// {vicentPickRepo:{project}}; Vicent never sees the list) or named to
// Brine's agent. One commit, its tracked files only, without .env files,
// keys or submodules, for that project only.

// MaxReference caps a reference's bundle.
const MaxReference = 100 << 20

// MaxReferences per project.
const MaxReferences = 10

const settingRefs = "vicent.references"

// RefSource is a repository to send: one of Brine's projects (Kind
// "project", ID its id) or a GitHub repository (Kind "github", ID
// "owner/name", Account the GitHub account that reads it).
type RefSource struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Account string `json:"account,omitempty"`
}

// Reference is one sent.
type Reference struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Source RefSource `json:"source"`
	Commit string    `json:"commit"`
	At     time.Time `json:"at"`
}

// RefHooks reach the repositories (cmd/brine).
type RefHooks struct {
	// Repo finds a source's repository on this computer, its name and the
	// ref to send ("" for HEAD). A GitHub one that is not a project is
	// cloned once and fetched each time, with its account.
	Repo func(ctx context.Context, s RefSource) (path, name, rev string, err error)
	// Bundle writes the reference's bundle to out (gitx.Reference).
	Bundle func(ctx context.Context, repo, rev, out string, max int64) (commit string, err error)
	// Find is the id of Brine's project with that name or id.
	Find func(ctx context.Context, name string) (id string, ok bool)
}

// ErrNoReference: no such reference in that project.
var ErrNoReference = errors.New("no such reference")

var (
	refPart = regexp.MustCompile(`[^a-z0-9]+`)
	ghPart  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
)

// refID is a source's id among a project's references.
func refID(s RefSource) string {
	k := "p"
	if s.Kind == "github" {
		k = "gh"
	}
	id := strings.Trim(refPart.ReplaceAllString(strings.ToLower(s.ID), "-"), "-")
	if len(id) > 60 {
		id = id[:60]
	}
	return k + "-" + id
}

func validSource(s RefSource) bool {
	switch s.Kind {
	case "project":
		return projectIDRe.MatchString(s.ID)
	case "github":
		o, n, ok := strings.Cut(s.ID, "/")
		return ok && ghPart.MatchString(o) && ghPart.MatchString(n) && n != "." && n != ".."
	}
	return false
}

func (b *Bridge) refs(ctx context.Context) map[string][]Reference {
	out := map[string][]Reference{}
	if b.M.cfg.Settings == nil {
		return out
	}
	v, _, _ := b.M.cfg.Settings.Setting(ctx, settingRefs)
	_ = json.Unmarshal([]byte(v), &out)
	return out
}

func (b *Bridge) saveRefs(ctx context.Context, all map[string][]Reference) error {
	if b.M.cfg.Settings == nil {
		return nil
	}
	v, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return b.M.cfg.Settings.SetSetting(context.WithoutCancel(ctx), settingRefs, string(v))
}

// References lists a project's references.
func (b *Bridge) References(ctx context.Context, project string) []Reference {
	b.linkMu.Lock()
	defer b.linkMu.Unlock()
	out := b.refs(ctx)[project]
	if out == nil {
		out = []Reference{}
	}
	return out
}

// AddReference sends a repository to a project as a reference, or sends
// it again at its current commit (a refresh).
func (b *Bridge) AddReference(ctx context.Context, project string, s RefSource, by string) (r Reference, err error) {
	defer func() { b.audit(ctx, by, "vicent_reference", project, s.Kind+":"+s.ID, err) }()
	if !projectIDRe.MatchString(project) || !validSource(s) {
		return r, errors.New("not a project or a repository")
	}
	if b.Refs.Repo == nil || b.Refs.Bundle == nil {
		return r, errors.New("references are not available")
	}
	if err := b.ready(ctx); err != nil {
		return r, err
	}
	c := b.client()
	if _, err := c.project(ctx, project); err != nil {
		return r, fmt.Errorf("no project %s in Vicent", project)
	}
	b.linkMu.Lock()
	n := len(b.refs(ctx)[project])
	known := slices.ContainsFunc(b.refs(ctx)[project], func(x Reference) bool { return x.ID == refID(s) })
	b.linkMu.Unlock()
	if !known && n >= MaxReferences {
		return r, fmt.Errorf("a project has at most %d references", MaxReferences)
	}
	repo, name, rev, err := b.Refs.Repo(ctx, s)
	if err != nil {
		return r, err
	}
	tmp, err := os.MkdirTemp("", "brine-ref-")
	if err != nil {
		return r, err
	}
	defer os.RemoveAll(tmp)
	out := filepath.Join(tmp, "ref.bundle")
	commit, err := b.Refs.Bundle(ctx, repo, rev, out, MaxReference)
	if err != nil {
		return r, err
	}
	bundle, err := os.ReadFile(out)
	if err != nil {
		return r, err
	}
	r = Reference{ID: refID(s), Name: name, Source: s, Commit: commit, At: time.Now().UTC()}
	if err := c.putReference(ctx, project, r, bundle); err != nil {
		return r, err
	}
	b.linkMu.Lock()
	defer b.linkMu.Unlock()
	all := b.refs(ctx)
	list := slices.DeleteFunc(all[project], func(x Reference) bool { return x.ID == r.ID })
	all[project] = append(list, r)
	return r, b.saveRefs(ctx, all)
}

// RefreshReference sends a reference again at its repository's current
// commit.
func (b *Bridge) RefreshReference(ctx context.Context, project, ref, by string) (Reference, error) {
	for _, x := range b.References(ctx, project) {
		if x.ID == ref {
			return b.AddReference(ctx, project, x.Source, by)
		}
	}
	return Reference{}, ErrNoReference
}

// RemoveReference takes a reference away from a project.
func (b *Bridge) RemoveReference(ctx context.Context, project, ref, by string) (err error) {
	defer func() { b.audit(ctx, by, "vicent_reference_removed", project, ref, err) }()
	known := slices.ContainsFunc(b.References(ctx, project), func(x Reference) bool { return x.ID == ref })
	if !known {
		return ErrNoReference
	}
	if err := b.ready(ctx); err != nil {
		return err
	}
	if _, err := b.client().call(ctx, "DELETE", "/api/brine/projects/"+project+"/references/"+url.PathEscape(ref), nil, nil, 200, 204, 404); err != nil {
		return err
	}
	b.linkMu.Lock()
	defer b.linkMu.Unlock()
	all := b.refs(ctx)
	all[project] = slices.DeleteFunc(all[project], func(x Reference) bool { return x.ID == ref })
	if len(all[project]) == 0 {
		delete(all, project)
	}
	return b.saveRefs(ctx, all)
}

// putReference is PUT /api/brine/projects/{id}/references/{ref}: "meta"
// {name, commit} and "bundle".
func (c *client) putReference(ctx context.Context, project string, r Reference, bundle []byte) error {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	meta, _ := json.Marshal(map[string]string{"name": r.Name, "commit": r.Commit})
	for _, p := range []extraPart{{"meta", "application/json", meta}, {"bundle", "application/x-git-bundle", bundle}} {
		h := map[string][]string{"Content-Type": {p.ctype}}
		if p.name == "meta" {
			h["Content-Disposition"] = []string{`form-data; name="meta"`}
		} else {
			h["Content-Disposition"] = []string{`form-data; name="bundle"; filename="bundle"`}
		}
		w, err := mw.CreatePart(h)
		if err != nil {
			return err
		}
		if _, err := w.Write(p.body); err != nil {
			return err
		}
	}
	if err := mw.Close(); err != nil {
		return err
	}
	resp, b, err := c.do(ctx, "PUT", "/api/brine/projects/"+project+"/references/"+url.PathEscape(r.ID), &body, mw.FormDataContentType(), jsonMax)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return &apiError{Code: resp.StatusCode, Body: b}
	}
	return nil
}

// ReferenceFor is the agent's way: name is one of Brine's projects (its
// name) or a GitHub repository ("owner/name"); the project is the one
// sessionName has open in Vicent.
func (b *Bridge) ReferenceFor(ctx context.Context, sessionName, name, by string) (Reference, error) {
	_, l, _, err := b.sessionProject(ctx, sessionName)
	if err != nil {
		return Reference{}, err
	}
	s := RefSource{Kind: "github", ID: name}
	if b.Refs.Find != nil {
		if id, ok := b.Refs.Find(ctx, name); ok {
			s = RefSource{Kind: "project", ID: id}
		}
	}
	if !validSource(s) {
		return Reference{}, fmt.Errorf("no project %q in Brine, and not a GitHub repository (owner/name)", name)
	}
	return b.AddReference(ctx, l.Project, s, by)
}
