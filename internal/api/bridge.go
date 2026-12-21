package api

import (
	"errors"
	"net/http"

	"github.com/LucasUltremare/brine/internal/gitx"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/vicent"
)

// The bridge between a session and Vicent (internal/vicent, bridge.go;
// docs/vicent-tab.md). View-only devices can do none of it, reading
// included: the Auth wrapper refuses them (viewerMayCall), and so does
// every handler here.

func (s *Server) bridgeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/vicent/bridge/open", s.bridgeOpen)
	mux.HandleFunc("GET /api/v1/vicent/bridge", s.bridgeList)
	mux.HandleFunc("GET /api/v1/vicent/bridge/{project}", s.bridgeGet)
	mux.HandleFunc("POST /api/v1/vicent/bridge/{project}/review", s.bridgeReview)
	mux.HandleFunc("POST /api/v1/vicent/bridge/{project}/accept", s.bridgeAccept)
	mux.HandleFunc("POST /api/v1/vicent/bridge/{project}/dismiss", s.bridgeDismiss)
	mux.HandleFunc("POST /api/v1/vicent/bridge/{project}/undo", s.bridgeUndo)
	mux.HandleFunc("POST /api/v1/vicent/bridge/{project}/agent", s.bridgeAgent)
	mux.HandleFunc("POST /api/v1/vicent/bridge/{project}/settings", s.bridgeSettings)
	mux.HandleFunc("GET /api/v1/vicent/bridge/{project}/settings", s.bridgeSettingsFiles)
	mux.HandleFunc("POST /api/v1/vicent/bridge/{project}/start-server", s.bridgeStartServer)
	mux.HandleFunc("GET /api/v1/vicent/bridge/{project}/references", s.bridgeReferences)
	mux.HandleFunc("POST /api/v1/vicent/bridge/{project}/references", s.bridgeAddReference)
	mux.HandleFunc("POST /api/v1/vicent/bridge/{project}/references/{ref}/refresh", s.bridgeRefreshReference)
	mux.HandleFunc("DELETE /api/v1/vicent/bridge/{project}/references/{ref}", s.bridgeRemoveReference)
}

// needBridge refuses when the bridge is off, or for a view-only device.
func (s *Server) needBridge(w http.ResponseWriter, r *http.Request) bool {
	if s.Bridge == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Vicent is not available in this Brine", "code": "absent"})
		return false
	}
	if IdentityFrom(r.Context()).ReadOnly {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "this device can only watch", "code": "view-only"})
		return false
	}
	return true
}

// bridgeErr says what went wrong, with a code the UI acts on.
func bridgeErr(w http.ResponseWriter, err error) {
	var (
		ue *vicent.UnsentError
		sq *vicent.SettingsQuestion
		so *vicent.SessionOffError
		se *vicent.StartError
		ce *session.ConflictError
	)
	switch {
	case errors.As(err, &ue):
		writeJSON(w, http.StatusConflict, map[string]any{"code": "unsent", "error": err.Error(), "project": ue.Project, "path": ue.Path, "files": ue.Files})
	case errors.As(err, &sq):
		writeJSON(w, http.StatusConflict, map[string]any{"code": "settings", "error": err.Error(), "files": sq.Files})
	case errors.As(err, &so):
		writeJSON(w, http.StatusConflict, map[string]any{"code": "session-off", "error": err.Error(), "state": so.State})
	case errors.As(err, &se):
		writeJSON(w, http.StatusConflict, map[string]any{"code": "start", "error": err.Error(), "state": se.State})
	case errors.As(err, &ce):
		writeJSON(w, http.StatusConflict, map[string]any{"code": "conflict", "error": err.Error(), "files": ce.Files})
	case errors.Is(err, vicent.ErrNotInstalled):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "absent", "error": err.Error()})
	case errors.Is(err, vicent.ErrOldVicent):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "old", "error": err.Error()})
	case errors.Is(err, vicent.ErrAgentWorking):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "working", "error": err.Error()})
	case errors.Is(err, vicent.ErrNothingNew):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "nothing", "error": err.Error()})
	case errors.Is(err, vicent.ErrReviewChanged), errors.Is(err, vicent.ErrNoReview):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "changed", "error": err.Error()})
	case errors.Is(err, gitx.ErrReferenceTooLarge):
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "too-large", "error": err.Error()})
	case errors.Is(err, vicent.ErrNoLink), errors.Is(err, vicent.ErrNothingToUndo), errors.Is(err, vicent.ErrNoReference):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "none", "error": err.Error()})
	default:
		writeErr(w, err)
	}
}

// bridgeOpen: POST /api/v1/vicent/bridge/open {session, port, paths,
// replace, settings, start} → Opened, or 409 with a code: unsent,
// settings, session-off, start, old; 404 absent.
func (s *Server) bridgeOpen(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	var req struct {
		Session  string   `json:"session"`
		Port     int      `json:"port"`
		Paths    []string `json:"paths"`
		Replace  bool     `json:"replace"`
		Settings string   `json:"settings"`
		Start    bool     `json:"start"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if b := s.vicentBlocked(r); b != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"code": "blocked", "state": b, "error": "Vicent cannot open here"})
		return
	}
	o, err := s.Bridge.Open(r.Context(), vicent.OpenRequest{Session: req.Session, Port: req.Port, Paths: req.Paths,
		Replace: req.Replace, Settings: req.Settings, StartSession: req.Start, By: who(r)})
	if err != nil {
		bridgeErr(w, err)
		return
	}
	writeJSON(w, 200, o)
}

// bridgeList: GET /api/v1/vicent/bridge → the reviews waiting.
func (s *Server) bridgeList(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	writeJSON(w, 200, map[string]any{"reviews": s.Bridge.Reviews()})
}

// bridgeGet: GET /api/v1/vicent/bridge/{project} → the project's session,
// what can be undone, the review waiting, the settings answer, the tunnel.
func (s *Server) bridgeGet(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	p := r.PathValue("project")
	l, ok := s.Bridge.LinkFor(r.Context(), p)
	if !ok {
		bridgeErr(w, vicent.ErrNoLink)
		return
	}
	s.Bridge.KeepTunnel(r.Context(), l) // back after Vicent restored the project
	out := map[string]any{"project": p, "session": l.Session, "settings": l.Settings, "accepted": l.Accepted,
		"tunnel": s.Bridge.Tunnel(p), "review": nil, "server": s.Bridge.ServerUp(r.Context(), l), "run": s.Bridge.RunOf(r.Context(), p)}
	if x, err := s.M.Get(r.Context(), l.Session); err == nil {
		out["session_name"], out["session_status"] = x.Name, x.Status
	}
	if rv, ok := s.Bridge.PendingReview(p); ok {
		out["review"] = rv
	}
	writeJSON(w, 200, out)
}

// bridgeReview: POST …/review ("Send to Brine"): fetches and compares;
// nothing enters the session. Review, accept and undo take ?start=1 to
// resume a session that is off (else 409 session-off).
func (s *Server) bridgeReview(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	p, err := s.Bridge.Review(r.Context(), r.PathValue("project"), who(r), r.URL.Query().Get("start") == "1")
	if err != nil {
		bridgeErr(w, err)
		return
	}
	writeJSON(w, 200, p)
}

// bridgeAccept: POST …/accept {head} ("Bring into session").
func (s *Server) bridgeAccept(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	var req struct {
		Head string `json:"head"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	res, err := s.Bridge.Accept(r.Context(), r.PathValue("project"), req.Head, who(r), r.URL.Query().Get("start") == "1")
	if err != nil {
		bridgeErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

// bridgeDismiss: POST …/dismiss ("Not now"): the changes stay in Vicent.
func (s *Server) bridgeDismiss(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	s.Bridge.Dismiss(r.PathValue("project"))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// bridgeUndo: POST …/undo
func (s *Server) bridgeUndo(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	res, err := s.Bridge.Undo(r.Context(), r.PathValue("project"), who(r), r.URL.Query().Get("start") == "1")
	if err != nil {
		bridgeErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

// bridgeAgent: POST …/agent ("Ask the agent to merge").
func (s *Server) bridgeAgent(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	if err := s.Bridge.HandToAgent(r.Context(), r.PathValue("project"), who(r)); err != nil {
		bridgeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// bridgeSettings: POST …/settings {use}: the app's .env settings in Vicent,
// or taken back.
func (s *Server) bridgeSettings(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	var req struct {
		Use bool `json:"use"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.Bridge.SetSettings(r.Context(), r.PathValue("project"), req.Use, who(r)); err != nil {
		bridgeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// bridgeSettingsFiles: GET …/settings → {files}: names, never values (to
// ask about them again, when Vicent's page asks).
func (s *Server) bridgeSettingsFiles(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	files, err := s.Bridge.SettingsFiles(r.Context(), r.PathValue("project"))
	if err != nil {
		bridgeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"files": files})
}

// bridgeStartServer: POST …/start-server: the session's agent starts its
// web server.
func (s *Server) bridgeStartServer(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	if err := s.Bridge.StartServer(r.Context(), r.PathValue("project"), who(r)); err != nil {
		bridgeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// References: repositories Vicent may read for a project, chosen in Brine's
// picker (Vicent never sees the list).

// bridgeReferences: GET …/references → {references}.
func (s *Server) bridgeReferences(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	writeJSON(w, 200, map[string]any{"references": s.Bridge.References(r.Context(), r.PathValue("project"))})
}

// bridgeAddReference: POST …/references {kind: project|github, id,
// account} → the reference, sent to Vicent.
func (s *Server) bridgeAddReference(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	var req vicent.RefSource
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	ref, err := s.Bridge.AddReference(r.Context(), r.PathValue("project"), req, who(r))
	if err != nil {
		bridgeErr(w, err)
		return
	}
	writeJSON(w, 200, ref)
}

// bridgeRefreshReference: POST …/references/{ref}/refresh: sent again at
// the repository's current commit.
func (s *Server) bridgeRefreshReference(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	ref, err := s.Bridge.RefreshReference(r.Context(), r.PathValue("project"), r.PathValue("ref"), who(r))
	if err != nil {
		bridgeErr(w, err)
		return
	}
	writeJSON(w, 200, ref)
}

// bridgeRemoveReference: DELETE …/references/{ref}.
func (s *Server) bridgeRemoveReference(w http.ResponseWriter, r *http.Request) {
	if !s.needBridge(w, r) {
		return
	}
	if err := s.Bridge.RemoveReference(r.Context(), r.PathValue("project"), r.PathValue("ref"), who(r)); err != nil {
		bridgeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
