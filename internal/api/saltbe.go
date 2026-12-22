package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"

	"github.com/LucasUltremare/brine/internal/saltbe"
	"github.com/LucasUltremare/brine/internal/session"
)

// CloudAccount is an optional hosted account: Brine signs in to it over
// HTTP (OAuth 2.0 / OpenID Connect) and asks it for the plan. Brine never
// needs it; the one implementation is saltbe.Account, a plain HTTP client.
// The browser comes back to the account's own loopback listener, not to
// this server; done is called from there.
type CloudAccount interface {
	Enabled() bool
	Begin(ctx context.Context, back string, done func(saltbe.Profile, error)) (link string, err error)
	Profile(ctx context.Context) (saltbe.Profile, bool)
	// BeginDevice signs in by code, from a browser on any computer. Brine
	// waits for it by itself; Device is the one in progress.
	BeginDevice(ctx context.Context, done func(saltbe.Profile, error)) (saltbe.DeviceCode, error)
	Device() (saltbe.DeviceCode, bool)
	CancelDevice()
	SignOut(ctx context.Context) error
}

var _ CloudAccount = (*saltbe.Account)(nil)

// cloud is the account, or a disabled one when there is none.
func (s *Server) cloud() CloudAccount {
	if s.Saltbe == nil {
		return (*saltbe.Account)(nil)
	}
	return s.Saltbe
}

func (s *Server) getSaltbe(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"available": s.cloud().Enabled(), "signed_in": false}
	if p, ok := s.cloud().Profile(r.Context()); ok {
		out["signed_in"], out["profile"] = true, p
	}
	if d, ok := s.cloud().Device(); ok && !IdentityFrom(r.Context()).ReadOnly {
		out["device"] = d
	}
	writeJSON(w, 200, out)
}

// loopbackHost is the request's host when it is this computer's loopback.
func loopbackHost(r *http.Request) (string, bool) {
	h, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		h = r.Host
	}
	ip := net.ParseIP(h)
	return r.Host, ip != nil && ip.IsLoopback()
}

// saltbeSignIn starts a sign-in. On the computer running Brine the answer is
// the link to open ({"url"}). From any other device that may control Brine, or
// with {"device": true}, it is a code to confirm on Saltbe ({"device"}): the
// browser could not come back to Brine's loopback address.
func (s *Server) saltbeSignIn(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Device bool `json:"device"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, errors.Join(session.ErrBadRequest, err))
		return
	}
	done := func(p saltbe.Profile, err error) {
		switch {
		case errors.Is(err, saltbe.ErrCancelled), errors.Is(err, saltbe.ErrExpired):
		case err != nil:
			s.log("saltbe sign-in failed", "err", err)
		default:
			s.log("signed in to Saltbe", "plan", p.Plan)
		}
		if s.Hub != nil {
			s.Hub.Publish("saltbe.changed", map[string]any{"signed_in": err == nil})
			s.Chip.Wake() // the vault follows the sign-in
		}
	}
	if req.Device || !IdentityFrom(r.Context()).Owner {
		d, err := s.cloud().BeginDevice(r.Context(), done)
		if err != nil {
			writeErr(w, errors.Join(session.ErrBadRequest, err))
			return
		}
		if s.Hub != nil {
			s.Hub.Publish("saltbe.changed", map[string]any{"signed_in": false})
			s.Chip.Wake() // the vault follows the sign-in
		}
		writeJSON(w, 200, map[string]any{"device": d})
		return
	}
	host, ok := loopbackHost(r)
	if !ok {
		host = s.Listen // the Unix socket (brine CLI): use the web address
	}
	link, err := s.cloud().Begin(r.Context(), "http://"+host+"/settings/account", done)
	if err != nil {
		writeErr(w, errors.Join(session.ErrBadRequest, err))
		return
	}
	writeJSON(w, 200, map[string]string{"url": link})
}

func (s *Server) saltbeCancel(w http.ResponseWriter, _ *http.Request) {
	s.cloud().CancelDevice()
	w.WriteHeader(http.StatusNoContent)
}

// saltbeSignOut is for every device that may control Brine, like the sign-in
// (view-only devices are stopped before they get here).
func (s *Server) saltbeSignOut(w http.ResponseWriter, r *http.Request) {
	if err := s.cloud().SignOut(r.Context()); errors.Is(err, saltbe.ErrNotRevoked) {
		// Signed out here all the same; the tokens are gone from this computer.
		s.log("saltbe sign-out: the service did not confirm", "err", err)
	} else if err != nil {
		writeErr(w, err)
		return
	}
	if s.Hub != nil {
		s.Hub.Publish("saltbe.changed", map[string]any{"signed_in": false})
		s.Chip.Wake() // the vault follows the sign-in
	}
	w.WriteHeader(http.StatusNoContent)
}
