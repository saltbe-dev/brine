// Package fakebridge is a fake of Vicent's side of the bridge contract
// (/api/brine, docs/vicent-tab.md), for tests only. Each project is a git
// repository in Dir, edited by the test (Edit) or by an ask.
package fakebridge

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Meta is the "meta" part of POST /api/brine/projects.
type Meta struct {
	Link    string   `json:"link"`
	Name    string   `json:"name"`
	Session string   `json:"session"`
	Base    string   `json:"base"`
	Dir     string   `json:"dir"`
	Paths   []string `json:"paths"`
	Missing []string `json:"missing"`
	Replace bool     `json:"replace"`
}

// Frame is a screen in a project.
type Frame struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Still  bool   `json:"still"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// Project is one copy of a session's site.
type Project struct {
	// Refs are its references: name, commit and bundle, by id.
	Refs   map[string]Ref
	ID     string
	Meta   Meta
	Base   string
	Head   string
	Frames []Frame
	Busy   bool
	Run    *Run
	Opens  int // POSTs for it
	// Env is what Brine gave for the dev server (contract v1.1); Stills the
	// names in the stills part.
	Env map[string]string
	// before is each accepted head's earlier base, for undone.
	before map[string]string
	Stills []string
	repo   string
	tun    *tunnel
}

// Run is an ask.
type Run struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Reply    string `json:"reply,omitempty"`
	CLI      string `json:"cli,omitempty"`
	ResetsAt int64  `json:"resets_at,omitempty"`
}

// SetRun sets a project's run, as Vicent's own work would.
func (s *Server) SetRun(id string, r Run) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.projects[id]; ok {
		p.Run = &r
	}
}

// Server answers /api/brine.
type Server struct {
	Secret string
	Dir    string
	// Old answers 404 everywhere: a Vicent from before the bridge.
	Old bool
	// OnAsk edits the project for an ask (nil: a change to the first
	// screen's file, styles.css). Busy holds the run open.
	OnAsk func(p *Project, text, frame string) (files map[string]string)
	Busy  bool

	mu       sync.Mutex
	projects map[string]*Project
	n        int
	// Calls lists "METHOD path" of every call, for tests.
	Calls []string
	// NoStills answers 404 to PUT …/still: a Vicent from before it.
	NoStills bool
	// StillPuts lists "project frame-path" of each picture put;
	// StillDrops of each DELETE …/still.
	StillPuts, StillDrops []string
	// Bodies are the last JSON Brine sent, as sent: "clis" (the whole
	// body), "open-meta" and "reference-meta" (the multipart "meta" parts).
	Bodies map[string][]byte
	// RefuseCLIs answers 400 to PUT /api/brine/clis.
	RefuseCLIs bool
	// CLIs is the last PUT /api/brine/clis, as sent.
	CLIs json.RawMessage
}

// Ref is a reference as Brine sent it.
type Ref struct {
	Name, Commit string
	Bundle       []byte
}

// CLIList is the last list of CLIs Brine sent.
func (s *Server) CLIList() json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.CLIs
}

func (s *Server) git(dir string, args ...string) (string, error) {
	c := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Vicent", "-c", "user.email=v@v", "-c", "commit.gpgsign=false"}, args...)...)
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := c.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// Project returns a copy of one project.
func (s *Server) Project(id string) (Project, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.projects[id]
	if !ok {
		return Project{}, false
	}
	return *p, true
}

// SizeFrame gives the frames at path a size, as Vicent's canvas would.
func (s *Server) SizeFrame(project, path string, w, h int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.projects[project]; p != nil {
		for i := range p.Frames {
			if p.Frames[i].Path == path {
				p.Frames[i].Width, p.Frames[i].Height = w, h
			}
		}
	}
}

// Only returns the one project there is.
func (s *Server) Only() (Project, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.projects {
		return *p, len(s.projects) == 1
	}
	return Project{}, false
}

// Edit commits files in a project (as a design change would) and returns
// the new head.
func (s *Server) Edit(id string, files map[string]string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.projects[id]
	if !ok {
		return "", fmt.Errorf("no project %s", id)
	}
	return s.edit(p, files)
}

func (s *Server) edit(p *Project, files map[string]string) (string, error) {
	for k, v := range files {
		f := filepath.Join(p.repo, k)
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(f, []byte(v), 0o644); err != nil {
			return "", err
		}
	}
	if _, err := s.git(p.repo, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := s.git(p.repo, "commit", "-q", "-m", "Design change"); err != nil {
		return "", err
	}
	h, err := s.git(p.repo, "rev-parse", "HEAD")
	if err == nil {
		p.Head = h
	}
	return h, err
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.Calls = append(s.Calls, r.Method+" "+r.URL.Path)
	s.mu.Unlock()
	if s.Old || !strings.HasPrefix(r.URL.Path, "/api/brine") {
		http.NotFound(w, r)
		return
	}
	if s.Secret == "" || r.Header.Get("X-Vicent-Embed") != s.Secret {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/brine", func(w http.ResponseWriter, r *http.Request) { reply(w, 200, map[string]int{"api": 1}) })
	mux.HandleFunc("POST /api/brine/projects", s.create)
	mux.HandleFunc("GET /api/brine/projects/{id}", s.with(s.get))
	mux.HandleFunc("GET /api/brine/projects/{id}/bundle", s.with(s.bundle))
	mux.HandleFunc("POST /api/brine/projects/{id}/returned", s.with(s.returned))
	mux.HandleFunc("POST /api/brine/projects/{id}/undone", s.with(s.undone))
	mux.HandleFunc("POST /api/brine/projects/{id}/frames", s.with(s.frames))
	mux.HandleFunc("POST /api/brine/projects/{id}/ask", s.with(s.ask))
	mux.HandleFunc("POST /api/brine/projects/{id}/cancel", s.with(func(w http.ResponseWriter, r *http.Request, p *Project) {
		p.Busy = false
		if p.Run != nil && p.Run.State == "running" {
			p.Run.State = "cancelled"
		}
		reply(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("POST /api/brine/projects/{id}/env", s.with(func(w http.ResponseWriter, r *http.Request, p *Project) {
		var req struct {
			Vars map[string]string `json:"vars"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Vars == nil {
			http.Error(w, "vars", 400)
			return
		}
		p.Env = req.Vars
		reply(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("GET /api/brine/projects/{id}/tunnel", s.tunnel)
	mux.HandleFunc("PUT /api/brine/projects/{id}/references/{ref}", s.with(func(w http.ResponseWriter, r *http.Request, p *Project) {
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, "multipart", 400)
			return
		}
		var ref Ref
		for i := 0; ; i++ {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				http.Error(w, "parts", 400)
				return
			}
			b, _ := io.ReadAll(part)
			switch {
			case i == 0 && part.FormName() == "meta":
				s.keep("reference-meta", b)
				var m struct{ Name, Commit string }
				if json.Unmarshal(b, &m) != nil || m.Name == "" || m.Commit == "" {
					http.Error(w, "meta", 400)
					return
				}
				ref.Name, ref.Commit = m.Name, m.Commit
			case i == 1 && part.FormName() == "bundle":
				ref.Bundle = b
			default:
				http.Error(w, "parts: meta, then bundle", 400)
				return
			}
		}
		if ref.Bundle == nil {
			http.Error(w, "bundle", 400)
			return
		}
		if p.Refs == nil {
			p.Refs = map[string]Ref{}
		}
		p.Refs[r.PathValue("ref")] = ref
		reply(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("DELETE /api/brine/projects/{id}/references/{ref}", s.with(func(w http.ResponseWriter, r *http.Request, p *Project) {
		if _, ok := p.Refs[r.PathValue("ref")]; !ok {
			http.NotFound(w, r)
			return
		}
		delete(p.Refs, r.PathValue("ref"))
		w.WriteHeader(204)
	}))
	mux.HandleFunc("DELETE /api/brine/projects/{id}/frames/{fid}/still", s.with(func(w http.ResponseWriter, r *http.Request, p *Project) {
		if s.NoStills {
			http.NotFound(w, r)
			return
		}
		for i, f := range p.Frames {
			if f.ID == r.PathValue("fid") {
				p.Frames[i].Still = false
				s.StillDrops = append(s.StillDrops, p.ID+" "+f.Path)
			}
		}
		w.WriteHeader(204)
	}))
	mux.HandleFunc("PUT /api/brine/projects/{id}/frames/{fid}/still", s.with(func(w http.ResponseWriter, r *http.Request, p *Project) {
		if s.NoStills {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Type") != "image/png" || !bytes.HasPrefix(b, []byte("\x89PNG")) {
			http.Error(w, "png", 400)
			return
		}
		for i, f := range p.Frames {
			if f.ID == r.PathValue("fid") {
				p.Frames[i].Still = true
				s.StillPuts = append(s.StillPuts, p.ID+" "+f.Path)
				w.WriteHeader(204)
				return
			}
		}
		http.NotFound(w, r)
	}))
	mux.HandleFunc("PUT /api/brine/clis", func(w http.ResponseWriter, r *http.Request) {
		if s.RefuseCLIs {
			http.Error(w, "resets_at", 400)
			return
		}
		var req struct {
			CLIs json.RawMessage `json:"clis"`
		}
		raw, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.keep("clis", raw)
		s.mu.Unlock()
		if json.Unmarshal(raw, &req) != nil || len(req.CLIs) == 0 || req.CLIs[0] != '[' {
			http.Error(w, "clis", 400)
			return
		}
		s.mu.Lock()
		s.CLIs = req.CLIs
		s.mu.Unlock()
		reply(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /api/brine/projects/{id}/frames/{fid}/shot", s.with(func(w http.ResponseWriter, r *http.Request, p *Project) {
		for _, f := range p.Frames {
			if f.ID == r.PathValue("fid") {
				w.Header().Set("Content-Type", "image/png")
				_, _ = w.Write(PNG)
				return
			}
		}
		http.NotFound(w, r)
	}))
	mux.ServeHTTP(w, r)
}

// PNG is the shot of every frame: one pixel.
var PNG = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R', 0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0, 0x1f, 0x15, 0xc4, 0x89,
	0, 0, 0, 13, 'I', 'D', 'A', 'T', 0x78, 0x9c, 0x63, 0x60, 0, 2, 0, 0, 5, 0, 1, 0xe9, 0xfa, 0xdc, 0xd8, 0, 0, 0, 0, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) with(h func(http.ResponseWriter, *http.Request, *Project)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		p, ok := s.projects[r.PathValue("id")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		h(w, r, p)
	}
}

func (s *Server) changed(p *Project) []string {
	if p.Head == p.Base {
		return []string{}
	}
	out, _ := s.git(p.repo, "diff", "--name-only", p.Base, p.Head)
	return strings.Fields(out)
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var meta Meta
	var bundle, stills []byte
	for i := 0; ; i++ {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		b, _ := io.ReadAll(part)
		switch {
		case i == 0 && part.FormName() == "meta":
			s.mu.Lock()
			s.keep("open-meta", b)
			s.mu.Unlock()
			if err := json.Unmarshal(b, &meta); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
		case i == 1 && part.FormName() == "bundle":
			bundle = b
		case i == 2 && part.FormName() == "stills":
			stills = b
		default:
			http.Error(w, "parts: meta, then bundle", 400)
			return
		}
	}
	if meta.Link == "" || meta.Base == "" || len(bundle) == 0 || len(meta.Paths) == 0 {
		http.Error(w, "missing meta or bundle", 400)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.projects == nil {
		s.projects = map[string]*Project{}
	}
	var p *Project
	for _, q := range s.projects {
		if q.Meta.Link == meta.Link {
			p = q
		}
	}
	code := 200
	if p == nil {
		s.n++
		p = &Project{ID: "p" + strconv.Itoa(s.n)}
		s.projects[p.ID] = p
		code = 201
	} else if files := s.changed(p); len(files) > 0 && !meta.Replace {
		reply(w, 409, map[string]any{"code": "unsent", "id": p.ID, "path": "/p/" + p.ID, "files": files})
		return
	}
	p.Opens++
	p.repo = filepath.Join(s.Dir, p.ID)
	_ = os.RemoveAll(p.repo)
	if err := os.MkdirAll(p.repo, 0o755); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	f := filepath.Join(s.Dir, p.ID+".bundle")
	_ = os.WriteFile(f, bundle, 0o600)
	defer os.Remove(f)
	for _, args := range [][]string{{"init", "-q", "-b", "work"}, {"fetch", "-q", f, "+refs/*:refs/remotes/brine/*"}, {"checkout", "-q", "-B", "work", meta.Base}} {
		if _, err := s.git(p.repo, args...); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
	}
	// The frames it had stay (as Vicent keeps a project's canvas); the
	// copy's paths are added; those in the stills have a picture.
	p.Meta, p.Base, p.Head, p.Stills = meta, meta.Base, meta.Base, zipNames(stills)
	pictured := stillPaths(stills)
	for _, path := range meta.Paths {
		f := addFrame(p, "", path)
		if pictured[path] {
			for i := range p.Frames {
				if p.Frames[i].ID == f.ID {
					p.Frames[i].Still = true
				}
			}
		}
	}
	reply(w, code, map[string]string{"id": p.ID, "path": "/p/" + p.ID})
}

func addFrame(p *Project, name, path string) Frame {
	for _, f := range p.Frames {
		if f.Path == path {
			return f
		}
	}
	if name == "" {
		name = strings.Trim(path, "/")
		if name == "" {
			name = "Home"
		}
	}
	f := Frame{ID: "f" + strconv.Itoa(len(p.Frames)+1), Name: name, Path: path}
	p.Frames = append(p.Frames, f)
	return f
}

func (s *Server) get(w http.ResponseWriter, r *http.Request, p *Project) {
	files := s.changed(p)
	reply(w, 200, map[string]any{
		"id": p.ID, "link": p.Meta.Link, "session": p.Meta.Session, "base": p.Base, "head": p.Head, "busy": p.Busy,
		"dev":    map[string]string{"state": "ready"},
		"unsent": map[string]int{"files": len(files), "additions": 0, "deletions": 0},
		"frames": p.Frames, "run": p.Run,
	})
}

func (s *Server) bundle(w http.ResponseWriter, r *http.Request, p *Project) {
	if p.Head == p.Base {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	f := filepath.Join(s.Dir, p.ID+".out.bundle")
	defer os.Remove(f)
	if _, err := s.git(p.repo, "bundle", "create", "-q", f, "work", "^"+p.Base); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	b, _ := os.ReadFile(f)
	w.Header().Set("Content-Type", "application/x-git-bundle")
	w.Header().Set("X-Vicent-Head", p.Head)
	_, _ = w.Write(b)
}

func (s *Server) returned(w http.ResponseWriter, r *http.Request, p *Project) {
	var req struct {
		Head string `json:"head"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.Head == "" {
		http.Error(w, "head", 400)
		return
	}
	if _, err := s.git(p.repo, "merge-base", "--is-ancestor", req.Head, p.Head); err != nil {
		http.Error(w, "unknown head", 409)
		return
	}
	if p.before == nil {
		p.before = map[string]string{}
	}
	p.before[req.Head] = p.Base
	p.Base = req.Head
	reply(w, 200, map[string]bool{"ok": true})
}

func (s *Server) undone(w http.ResponseWriter, r *http.Request, p *Project) {
	var req struct {
		Head string `json:"head"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.Head == "" || p.before[req.Head] == "" || p.Base != req.Head {
		http.Error(w, "not the last accepted head", 409)
		return
	}
	p.Base = p.before[req.Head]
	reply(w, 200, map[string]bool{"ok": true})
}

func (s *Server) frames(w http.ResponseWriter, r *http.Request, p *Project) {
	var req struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || !strings.HasPrefix(req.Path, "/") {
		http.Error(w, "path", 400)
		return
	}
	reply(w, 200, addFrame(p, req.Name, req.Path))
}

func (s *Server) ask(w http.ResponseWriter, r *http.Request, p *Project) {
	var req struct {
		Text  string `json:"text"`
		Frame string `json:"frame"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.Text == "" {
		http.Error(w, "text", 400)
		return
	}
	if p.Busy {
		reply(w, 409, map[string]string{"error": "busy"})
		return
	}
	id := "r" + strconv.Itoa(len(s.Calls))
	p.Run = &Run{ID: id, State: "running"}
	if s.Busy {
		p.Busy = true
		reply(w, 202, map[string]string{"run": id})
		return
	}
	files := map[string]string{"styles.css": "body { font-family: system-ui; border-radius: 12px }\n"}
	if s.OnAsk != nil {
		files = s.OnAsk(p, req.Text, req.Frame)
	}
	if _, err := s.edit(p, files); err != nil {
		p.Run.State = "failed"
	} else {
		p.Run.State, p.Run.Reply = "done", "Done: "+req.Text
	}
	reply(w, 202, map[string]string{"run": id})
}

// Multipart builds a POST /api/brine/projects body (for tests of the fake).
func Multipart(meta Meta, bundle []byte) (string, *bytes.Buffer) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	m, _ := json.Marshal(meta)
	pw, _ := mw.CreateFormField("meta")
	_, _ = pw.Write(m)
	bw, _ := mw.CreateFormFile("bundle", "bundle")
	_, _ = bw.Write(bundle)
	_ = mw.Close()
	return mw.FormDataContentType(), &b
}

// stillPaths are the pages the stills part pictures (its paths.json).
func stillPaths(z []byte) map[string]bool {
	out := map[string]bool{}
	zr, err := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if err != nil {
		return out
	}
	for _, f := range zr.File {
		if f.Name != "paths.json" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return out
		}
		var m map[string]string
		_ = json.NewDecoder(rc).Decode(&m)
		rc.Close()
		for _, p := range m {
			out[p] = true
		}
	}
	return out
}

// keep records a body Brine sent (s.mu held).
func (s *Server) keep(name string, b []byte) {
	if s.Bodies == nil {
		s.Bodies = map[string][]byte{}
	}
	s.Bodies[name] = append([]byte(nil), b...)
}

// Body is the last body of that name (Bodies).
func (s *Server) Body(name string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Bodies[name]
}

// Stills is a copy of StillPuts.
func (s *Server) Stills() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.StillPuts)
}

// Drops is a copy of StillDrops.
func (s *Server) Drops() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.StillDrops)
}
