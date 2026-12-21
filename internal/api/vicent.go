package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/LucasUltremare/brine/internal/preview"
	"github.com/LucasUltremare/brine/internal/vicent"
)

// The Vicent tab (internal/vicent, docs/vicent-tab.md). Reading its state is
// for every device; view-only devices get "view-only" instead of a way in,
// and the Auth wrapper refuses them every change (install, open, remove).

// vicentView is Status as this device sees it.
type vicentView struct {
	vicent.Status
	// Blocked says why this address or device cannot open Vicent
	// ("view-only", "cloudflare", "unavailable"); "" when it can.
	Blocked string `json:"blocked,omitempty"`
	// CanManage: this device may install, update and remove it.
	CanManage bool `json:"can_manage"`
}

func (s *Server) vicentRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/vicent", s.getVicent)
	mux.HandleFunc("POST /api/v1/vicent/install", s.auditedFunc("install_vicent", nil, s.installVicent))
	mux.HandleFunc("DELETE /api/v1/vicent/install", s.cancelVicentInstall)
	mux.HandleFunc("POST /api/v1/vicent/start", s.startVicent)
	mux.HandleFunc("POST /api/v1/vicent/restart", s.auditedFunc("restart_vicent", nil, s.restartVicent))
	mux.HandleFunc("POST /api/v1/vicent/link", s.vicentLink)
	mux.HandleFunc("DELETE /api/v1/vicent", s.auditedFunc("remove_vicent", nil, s.removeVicent, "data"))
	mux.HandleFunc("PUT /api/v1/vicent/menu", s.vicentMenu)
}

func (s *Server) needVicent(w http.ResponseWriter) bool {
	if s.Vicent == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Vicent is not available in this Brine"})
		return false
	}
	return true
}

// vicentBlocked says why this request cannot open Vicent.
func (s *Server) vicentBlocked(r *http.Request) string {
	if IdentityFrom(r.Context()).ReadOnly {
		return preview.StateViewOnly
	}
	if b := s.previewBlocked(r); b != nil {
		return b.State
	}
	return ""
}

func (s *Server) vicentView(r *http.Request) vicentView {
	st := s.Vicent.Status(r.Context())
	return vicentView{Status: st, Blocked: s.vicentBlocked(r), CanManage: !IdentityFrom(r.Context()).ReadOnly}
}

// getVicent: GET /api/v1/vicent. It also looks for a new release, at most
// every few minutes (a look at GitHub, nothing downloaded).
func (s *Server) getVicent(w http.ResponseWriter, r *http.Request) {
	if !s.needVicent(w) {
		return
	}
	if st := s.Vicent.Status(r.Context()); !st.External {
		s.Vicent.CheckRelease(r.URL.Query().Get("check") == "1")
	}
	writeJSON(w, 200, s.vicentView(r))
}

// installVicent: POST /api/v1/vicent/install, also to update it.
func (s *Server) installVicent(w http.ResponseWriter, r *http.Request) {
	if !s.needVicent(w) {
		return
	}
	if err := s.Vicent.Install(); err != nil {
		code := http.StatusConflict
		if !errors.Is(err, vicent.ErrBusy) && !errors.Is(err, vicent.ErrExternal) {
			code = http.StatusInternalServerError
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, s.vicentView(r))
}

// cancelVicentInstall: DELETE /api/v1/vicent/install
func (s *Server) cancelVicentInstall(w http.ResponseWriter, r *http.Request) {
	if !s.needVicent(w) {
		return
	}
	s.Vicent.Cancel()
	writeJSON(w, 200, s.vicentView(r))
}

// startVicent: POST /api/v1/vicent/start makes it ready (in the background).
func (s *Server) startVicent(w http.ResponseWriter, r *http.Request) {
	if !s.needVicent(w) {
		return
	}
	if b := s.vicentBlocked(r); b == "" {
		if err := s.Vicent.Wake(r.Context()); err != nil && !errors.Is(err, vicent.ErrNotReady) {
			writeErr(w, err)
			return
		}
	}
	writeJSON(w, 200, s.vicentView(r))
}

// restartVicent: POST /api/v1/vicent/restart, when it stopped answering.
func (s *Server) restartVicent(w http.ResponseWriter, r *http.Request) {
	if !s.needVicent(w) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		_ = s.Vicent.Restart(ctx)
	}()
	writeJSON(w, 200, s.vicentView(r))
}

// vicentLink: POST /api/v1/vicent/link {path} → {url}, a one-minute link that
// opens Vicent at path for this device.
func (s *Server) vicentLink(w http.ResponseWriter, r *http.Request) {
	if !s.needVicent(w) {
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if b := s.vicentBlocked(r); b != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Vicent cannot open here", "state": b})
		return
	}
	if err := s.Vicent.Wake(r.Context()); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Vicent is not ready", "state": s.Vicent.Status(r.Context()).State})
		return
	}
	link, err := s.Preview.IssueApp(r.Context(), s.previewViewer(r), uiOrigin(r), req.Path)
	if err != nil {
		var pe *preview.Error
		if errors.As(err, &pe) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": pe.Error(), "state": pe.State})
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]string{"url": link})
}

// removeVicent: DELETE /api/v1/vicent?data=keep|delete. keep removes the app
// and keeps its projects; delete removes them too.
func (s *Server) removeVicent(w http.ResponseWriter, r *http.Request) {
	if !s.needVicent(w) {
		return
	}
	data := r.URL.Query().Get("data")
	if data != "keep" && data != "delete" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "data must be keep or delete"})
		return
	}
	if err := s.Vicent.Remove(r.Context(), data == "keep"); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, s.vicentView(r))
}

// vicentMenu: PUT /api/v1/vicent/menu {hidden}
func (s *Server) vicentMenu(w http.ResponseWriter, r *http.Request) {
	if !s.needVicent(w) {
		return
	}
	var req struct {
		Hidden bool `json:"hidden"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.Vicent.SetHidden(r.Context(), req.Hidden); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, s.vicentView(r))
}
