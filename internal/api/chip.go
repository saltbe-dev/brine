package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/LucasUltremare/brine/internal/session"
)

// Chip (internal/chip): Saltbe's memory for agents, used instead of Brine's
// memory when the person turns it on and their account has it.
func (s *Server) chipRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/chip", s.getChip)
	mux.HandleFunc("PUT /api/v1/chip", s.auditedFunc("set_chip", nil, s.putChip))
}

func (s *Server) getChip(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.Chip.Status(r.Context()))
}

// putChip turns Chip on or off ({"on": true}). Turning it on when the
// sign-in was not granted the chip scope answers {"sign_in": true}: the
// page then signs in to Saltbe again (POST /api/v1/saltbe/sign-in), which
// asks for it now.
func (s *Server) putChip(w http.ResponseWriter, r *http.Request) {
	var req struct {
		On bool `json:"on"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		writeErr(w, errors.Join(session.ErrBadRequest, err))
		return
	}
	if !s.Chip.Available() {
		writeErr(w, errors.Join(session.ErrBadRequest, errors.New("Chip is not available on this Brine")))
		return
	}
	ctx := r.Context()
	if err := s.Chip.SetWanted(ctx, req.On); err != nil {
		writeErr(w, err)
		return
	}
	st := s.Chip.Status(ctx)
	if s.Hub != nil {
		s.Hub.Publish("chip.changed", map[string]any{"enabled": req.On})
	}
	writeJSON(w, 200, map[string]any{"status": st, "sign_in": req.On && !st.Scope})
}
