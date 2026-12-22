package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/LucasUltremare/brine/internal/chip"
	"github.com/LucasUltremare/brine/internal/session"
)

// Chip (internal/chip): Saltbe's memory for agents, used instead of Brine's
// memory when the person turns it on and their account has it.
func (s *Server) chipRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/chip", s.getChip)
	mux.HandleFunc("PUT /api/v1/chip", s.auditedFunc("set_chip", nil, s.putChip))
	mux.HandleFunc("POST /api/v1/chip/embed", s.chipEmbed)
}

// chipEmbed: POST /api/v1/chip/embed → {url, ticket, origin, expires_in}, a
// frame of Chip's own screens for the Chip tab (docs/chip.md). Brine asks
// Chip with its Saltbe token, which never reaches the page; the ticket works
// once, for a minute. A refusal says why in state: off (Chip is off or not
// offered), sign-in (sign in to Saltbe again), no-chip (the account has no
// Chip, and its time to export is over), unreachable (Chip's server did not
// answer as it should).
func (s *Server) chipEmbed(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	refuse := func(code int, state, msg string) {
		writeJSON(w, code, map[string]string{"error": msg, "state": state})
	}
	if !s.Chip.Available() {
		refuse(http.StatusNotFound, "off", "Chip is not available on this Brine")
		return
	}
	if !s.Chip.Wanted(ctx) {
		refuse(http.StatusConflict, "off", "Chip is off: turn it on in Settings")
		return
	}
	st := s.Chip.Status(ctx)
	switch {
	case !st.SignedIn || !st.Scope:
		refuse(http.StatusConflict, "sign-in", "sign in to Saltbe to use Chip")
		return
	case !st.HasChip && st.Export == nil:
		refuse(http.StatusConflict, "no-chip", "this Saltbe account does not have Chip")
		return
	}
	// An account that lost Chip gets the frame too, to export its notes:
	// Chip shows them read only.
	e, err := s.Chip.Embed(ctx)
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case err == nil:
		writeJSON(w, 200, e)
	case errors.Is(err, chip.ErrNoChip):
		refuse(http.StatusConflict, "no-chip", err.Error())
	case chip.IsSignIn(err):
		refuse(http.StatusConflict, "sign-in", "Chip refused Brine's Saltbe sign-in: sign in again")
	case errors.Is(err, chip.ErrOff):
		refuse(http.StatusConflict, "off", "Chip is off: turn it on in Settings")
	default:
		refuse(http.StatusBadGateway, "unreachable", err.Error())
	}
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
