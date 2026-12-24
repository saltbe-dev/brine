package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/LucasUltremare/brine/internal/gunter"
	"github.com/LucasUltremare/brine/internal/session"
)

// The Gunter tab (internal/gunter, docs/gunter-tab.md). Every device reads
// its state and its fixes; view-only devices change nothing (the Auth
// wrapper) and do not read Gunter's findings, logs or diffs, which can hold
// a project's code. Gunter's admin token never leaves the daemon: the tab
// reaches Gunter's API through a fixed list of routes here.

type gunterView struct {
	gunter.Status
	CanManage bool `json:"can_manage"`
}

func (s *Server) gunterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/gunter", s.getGunter)
	mux.HandleFunc("POST /api/v1/gunter/install", s.auditedFunc("install_gunter", nil, s.installGunter))
	mux.HandleFunc("DELETE /api/v1/gunter/install", s.cancelGunterInstall)
	mux.HandleFunc("DELETE /api/v1/gunter", s.auditedFunc("remove_gunter", nil, s.removeGunter, "data"))
	mux.HandleFunc("PUT /api/v1/gunter/enabled", s.auditedFunc("switch_gunter", nil, s.putGunterEnabled))
	mux.HandleFunc("POST /api/v1/gunter/restart", s.auditedFunc("restart_gunter", nil, s.restartGunter))
	mux.HandleFunc("PUT /api/v1/gunter/projects/{id}", s.auditedFunc("gunter_project_mode", pathID, s.putGunterProject))
	mux.HandleFunc("PUT /api/v1/gunter/servers/{name}", s.auditedFunc("gunter_server", gunterServerName, s.putGunterServer))
	mux.HandleFunc("DELETE /api/v1/gunter/servers/{name}", s.auditedFunc("gunter_server_remove", gunterServerName, s.deleteGunterServer))
	mux.HandleFunc("PUT /api/v1/gunter/fix-cli", s.putGunterFixCLI)
	mux.HandleFunc("GET /api/v1/gunter/fixes", s.listGunterFixes)
	mux.HandleFunc("GET /api/v1/gunter/fixes/{job}/diff", s.gunterFixDiff)
	mux.HandleFunc("POST /api/v1/gunter/fixes/{job}/retest", s.retestGunterFix)
	mux.HandleFunc("POST /api/v1/gunter/fixes/{job}/approve", s.approveGunterFix)
	mux.HandleFunc("POST /api/v1/gunter/fixes/{job}/reject", s.rejectGunterFix)
	mux.HandleFunc("GET /api/v1/gunter/admin/{path...}", s.gunterAdmin)
	mux.HandleFunc("POST /api/v1/gunter/admin/{path...}", s.gunterAdmin)
}

func gunterServerName(r *http.Request) string { return r.PathValue("name") }

func (s *Server) needGunter(w http.ResponseWriter) bool {
	if s.Gunter == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Gunter is not available in this Brine"})
		return false
	}
	return true
}

// gunterErr maps the bridge's errors to HTTP.
func gunterErr(w http.ResponseWriter, err error) {
	var ae *gunter.APIError
	switch {
	case errors.Is(err, gunter.ErrBadRequest):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": strings.TrimPrefix(err.Error(), gunter.ErrBadRequest.Error()+": ")})
	case errors.Is(err, gunter.ErrBusy), errors.Is(err, gunter.ErrExternal):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, gunter.ErrNoRelease), errors.Is(err, gunter.ErrNotPresent):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, gunter.ErrUnavailable), errors.Is(err, gunter.ErrDenied):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": gunter.ErrDenied.Error()})
	case errors.As(err, &ae):
		code := ae.Status
		if code < 400 || code > 499 {
			code = http.StatusBadGateway
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
	default:
		writeErr(w, err)
	}
}

func (s *Server) getGunter(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	writeJSON(w, 200, gunterView{Status: s.Gunter.Status(r.Context()), CanManage: !IdentityFrom(r.Context()).ReadOnly})
}

func (s *Server) installGunter(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	if err := s.Gunter.Install(); err != nil {
		gunterErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, s.Gunter.Status(r.Context()))
}

func (s *Server) cancelGunterInstall(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	s.Gunter.Cancel()
	writeJSON(w, 200, s.Gunter.Status(r.Context()))
}

func (s *Server) removeGunter(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	if err := s.Gunter.Remove(r.Context(), r.URL.Query().Get("data") != "1"); err != nil {
		gunterErr(w, err)
		return
	}
	writeJSON(w, 200, s.Gunter.Status(r.Context()))
}

func (s *Server) putGunterEnabled(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	var req struct {
		On bool `json:"on"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.Gunter.SetEnabled(r.Context(), req.On); err != nil {
		gunterErr(w, err)
		return
	}
	writeJSON(w, 200, s.Gunter.Status(r.Context()))
}

func (s *Server) restartGunter(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	if err := s.Gunter.Restart(r.Context()); err != nil {
		gunterErr(w, err)
		return
	}
	writeJSON(w, 200, s.Gunter.Status(r.Context()))
}

func (s *Server) putGunterProject(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	var req struct {
		Mode string `json:"mode"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if req.Mode == "off" {
		req.Mode = gunter.ModeOff
	}
	if err := s.Gunter.SetProjectMode(r.Context(), r.PathValue("id"), req.Mode); err != nil {
		gunterErr(w, err)
		return
	}
	writeJSON(w, 200, s.Gunter.Status(r.Context()))
}

func (s *Server) putGunterServer(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	var req struct {
		Upstream   string   `json:"upstream"`
		Command    []string `json:"command"`
		Token      string   `json:"token"`
		ClearToken bool     `json:"clear_token"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	err := s.Gunter.PutServer(r.Context(), gunter.Server{Name: r.PathValue("name"), Upstream: req.Upstream, Command: req.Command}, req.Token, req.ClearToken)
	if err != nil {
		gunterErr(w, err)
		return
	}
	writeJSON(w, 200, s.Gunter.Status(r.Context()))
}

func (s *Server) deleteGunterServer(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	if err := s.Gunter.DeleteServer(r.Context(), r.PathValue("name")); err != nil {
		gunterErr(w, err)
		return
	}
	writeJSON(w, 200, s.Gunter.Status(r.Context()))
}

func (s *Server) putGunterFixCLI(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	var req struct {
		CLI string `json:"cli"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.Gunter.SetFixCLI(r.Context(), req.CLI); err != nil {
		gunterErr(w, err)
		return
	}
	writeJSON(w, 200, s.Gunter.Status(r.Context()))
}

func (s *Server) listGunterFixes(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	fixes := s.Gunter.Fixes(r.Context())
	s.Gunter.FixTargets(r.Context(), s.GunterHooks, fixes)
	writeJSON(w, 200, map[string]any{"fixes": fixes})
}

// maxDiff bounds the diff the tab shows.
const maxDiff = 1 << 20

func (s *Server) gunterFixDiff(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	d, err := s.Gunter.Diff(r.Context(), s.GunterHooks, r.PathValue("job"), maxDiff)
	if err != nil {
		gunterErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"diff": d, "truncated": len(d) >= maxDiff})
}

func (s *Server) retestGunterFix(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	if err := s.Gunter.Retest(r.Context(), s.GunterHooks, r.PathValue("job")); err != nil {
		gunterErr(w, err)
		return
	}
	f, _ := s.Gunter.Fix(r.Context(), r.PathValue("job"))
	writeJSON(w, 200, f)
}

// approveGunterFix merges or pushes a fix. Never without the person's
// explicit confirmation: the request must say so.
func (s *Server) approveGunterFix(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	var req struct {
		How     string `json:"how"`
		Confirm bool   `json:"confirm"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if !req.Confirm {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "merging or pushing a fix needs your confirmation"})
		return
	}
	f, err := s.Gunter.Approve(r.Context(), s.GunterHooks, r.PathValue("job"), req.How, who(r))
	if err != nil {
		gunterErr(w, err)
		return
	}
	writeJSON(w, 200, f)
}

func (s *Server) rejectGunterFix(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	var req struct {
		Note string `json:"note"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	f, err := s.Gunter.Reject(r.Context(), s.GunterHooks, r.PathValue("job"), who(r), req.Note)
	if err != nil {
		gunterErr(w, err)
		return
	}
	writeJSON(w, 200, f)
}

// gunterSeg is one segment of an admin path: an id, a server's or a tool's
// name. Never "..", never a slash.
var gunterSeg = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:-]{0,127}$`)

// gunterAdminRoutes are the admin routes the tab may call, by method; "*"
// is one segment. Approvals, requests and a fix's done, approve and cancel
// are Brine's own (forwarded, answered, confirmed): never from the tab.
var gunterAdminRoutes = map[string][]string{
	http.MethodGet: {
		"status", "tools", "log", "metrics", "projects", "projects/*", "knowledge", "knowledge/*",
		"audit/report", "audit/prompt", "vendors", "vendors/*", "vendors/*/report", "vendors/*/prompt",
		"fix", "fix/*", "fix/*/prompt", "texts",
	},
	http.MethodPost: {
		"tools/*/*/approve", "tools/*/*/reject", "kill", "unkill", "audit", "audit/import",
		"findings/*/*", "vendors", "vendors/*/import", "fix", "fix/*/false-positive", "dynamic",
	},
}

func gunterRouteOK(method, p string) bool {
	segs := strings.Split(p, "/")
	for _, s := range segs {
		if s == "" || s == "." || s == ".." || !gunterSeg.MatchString(s) {
			return false
		}
	}
	for _, pat := range gunterAdminRoutes[method] {
		ps := strings.Split(pat, "/")
		if len(ps) != len(segs) {
			continue
		}
		ok := true
		for i := range ps {
			if ps[i] != "*" && ps[i] != segs[i] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// gunterAdmin passes one of the allowed admin calls to Gunter. ?project=ID
// becomes ?path= (the project's folder, while Gunter is on for it);
// server, n, lang and wait pass as they are.
func (s *Server) gunterAdmin(w http.ResponseWriter, r *http.Request) {
	if !s.needGunter(w) {
		return
	}
	p := r.PathValue("path")
	if !gunterRouteOK(r.Method, p) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not a route of the Gunter tab"})
		return
	}
	ctx := r.Context()
	q := url.Values{}
	in := r.URL.Query()
	if id := in.Get("project"); id != "" {
		path, err := s.Gunter.PathOf(ctx, id)
		if err != nil {
			gunterErr(w, err)
			return
		}
		q.Set("path", path)
	}
	for _, k := range []string{"server", "n", "lang"} {
		if v := in.Get(k); v != "" {
			q.Set(k, v)
		}
	}
	var body any
	if r.Method == http.MethodPost {
		var raw json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, errors.Join(session.ErrBadRequest, err))
			return
		}
		if len(raw) > 0 {
			body = raw
		} else {
			body = map[string]any{}
		}
		// Who decided is the person of this device, not what the page says.
		if m, ok := body.(json.RawMessage); ok {
			var obj map[string]any
			if json.Unmarshal(m, &obj) == nil && obj != nil {
				if _, has := obj["by"]; has {
					obj["by"] = who(r)
					body = obj
				}
			}
		}
	}
	c, err := s.Gunter.Admin(ctx)
	if err != nil {
		gunterErr(w, err)
		return
	}
	out, err := c.Raw(ctx, r.Method, "/v1/"+p, q, body)
	if err != nil {
		gunterErr(w, err)
		return
	}
	if r.Method == http.MethodPost {
		s.auditUser(ctx, who(r), "gunter_"+strings.ReplaceAll(gunterAction(p), "/", "_"), in.Get("project"), "", "ok")
	}
	w.Header().Set("Content-Type", gunterType(out))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(200)
	_, _ = w.Write(out)
}

// gunterType: vendor reports and prompts are Markdown, given as text and never
// as a page.
func gunterType(b []byte) string {
	if json.Valid(b) {
		return "application/json"
	}
	return "text/plain; charset=utf-8"
}

// gunterAction names a POST for the audit log, without ids.
func gunterAction(p string) string {
	segs := strings.Split(p, "/")
	switch segs[0] {
	case "tools":
		return "tool_" + segs[len(segs)-1]
	case "findings":
		return "finding"
	case "vendors":
		if len(segs) > 1 {
			return "vendor_import"
		}
		return "vendor_add"
	case "fix":
		if len(segs) > 1 {
			return "false_positive"
		}
		return "fix_open"
	}
	return strings.Join(segs, "_")
}
