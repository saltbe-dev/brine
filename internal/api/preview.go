package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/LucasUltremare/brine/internal/preview"
	"github.com/LucasUltremare/brine/internal/store"
)

// SettingPreviewViewers lets view-only devices open previews. Off by
// default: clicking in a site can change its data.
const SettingPreviewViewers = "preview.viewers"

// stateCloudflare: the preview is not served through a Cloudflare Tunnel.
const stateCloudflare = "cloudflare"

const cloudflareReason = "The preview is not available through Cloudflare Tunnel: the tunnel publishes a single address for Brine, " +
	"and a site served there would share the origin of Brine itself. Use the local network or Tailscale."

// SettingAutoUpdate: a newer Brine found by the periodic check is installed
// on its own. On unless turned off ("false").
const SettingAutoUpdate = "update.auto"

// AutoUpdate reads SettingAutoUpdate.
func AutoUpdate(ctx context.Context, st *store.Store) bool {
	v, _, _ := st.Setting(ctx, SettingAutoUpdate)
	return v != "false"
}

// PreviewViewers reads SettingPreviewViewers.
func PreviewViewers(ctx context.Context, st *store.Store) bool {
	v, _, _ := st.Setting(ctx, SettingPreviewViewers)
	return v == "true"
}

// PreviewIdentity identifies the caller on a preview port from its Brine
// cookie (shared by every port of the host). The owner token counts on a
// loopback host name only, as on the UI.
func (a *Auth) PreviewIdentity(r *http.Request) (preview.Viewer, bool) {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		return preview.Viewer{}, false
	}
	id, _, ok := a.identifyAt(r, host == "127.0.0.1" || host == "localhost" || host == "::1")
	if !ok {
		return preview.Viewer{}, false
	}
	return preview.Viewer{DeviceID: id.DeviceID, Owner: id.Owner, ReadOnly: id.ReadOnly}, true
}

// Revoked is closed when the device is revoked.
func (a *Auth) Revoked(id string) <-chan struct{} { return a.revokedCh(id) }

// upgradeCookie moves a device's cookie to the __Host- name over HTTPS
// (devices paired before it existed).
func (a *Auth) upgradeCookie(w http.ResponseWriter, r *http.Request) {
	for _, c := range r.Cookies() {
		if c.Name == CookieName && strings.HasPrefix(c.Value, deviceTokenPrefix) {
			a.setCookie(w, r, c.Value, 400*24*3600)
			http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
				SameSite: http.SameSiteStrictMode, Secure: true})
			return
		}
	}
}

// clearAuthCookies signs this browser out, under either name.
func clearAuthCookies(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: secure(r)})
	if secure(r) {
		http.SetCookie(w, &http.Cookie{Name: hostCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: true})
	}
}

// hostname is the host name r was sent to, without the port. Over HTTPS on
// the default port (Tailscale) the browser sends no port at all.
func hostname(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.Host); err == nil {
		return h
	}
	return strings.TrimSuffix(strings.TrimPrefix(r.Host, "["), "]")
}

// uiOrigin is where this UI runs, as the preview's frame ancestor.
func uiOrigin(r *http.Request) string {
	if r.TLS != nil {
		return "https://" + r.Host
	}
	return "http://" + r.Host
}

func (s *Server) previewViewer(r *http.Request) preview.Viewer {
	id := IdentityFrom(r.Context())
	return preview.Viewer{DeviceID: id.DeviceID, Owner: id.Owner, ReadOnly: id.ReadOnly}
}

// previewBlocked says why this request cannot have a preview at all.
func (s *Server) previewBlocked(r *http.Request) *preview.Info {
	if s.Preview == nil || fromSocket(r.Context()) {
		return &preview.Info{State: preview.StateUnavailable, Ports: []preview.Listener{}, Message: "The preview is off in this Brine."}
	}
	host := hostname(r)
	if s.Net != nil && strings.EqualFold(s.Net.Status().Cloudflare.Hostname, host) {
		return &preview.Info{State: stateCloudflare, Ports: []preview.Listener{}, Message: cloudflareReason}
	}
	return nil
}

// getPreview: GET /api/v1/sessions/{id}/preview
func (s *Server) getPreview(w http.ResponseWriter, r *http.Request) {
	if b := s.previewBlocked(r); b != nil {
		writeJSON(w, 200, b)
		return
	}
	x, err := s.M.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	in, err := s.Preview.Info(r.Context(), x.ID, s.previewViewer(r), hostname(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, in)
}

// openPreview: POST /api/v1/sessions/{id}/preview {port, path} → {url}, a
// one-minute link for this device.
func (s *Server) openPreview(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Port int    `json:"port"`
		Path string `json:"path"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if b := s.previewBlocked(r); b != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": b.Message, "state": b.State})
		return
	}
	x, err := s.M.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	link, err := s.Preview.Issue(r.Context(), x.ID, req.Port, s.previewViewer(r), uiOrigin(r), req.Path)
	if err != nil {
		var pe *preview.Error
		if errors.As(err, &pe) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": pe.Error(), "state": pe.State})
			return
		}
		writeErr(w, err)
		return
	}
	if s.Orch != nil && s.Preview.ShouldAudit(x.ID, req.Port, s.previewViewer(r)) {
		s.Orch.Gate.Audit(r.Context(), store.AuditEntry{Actor: who(r), Action: "open_preview", Target: x.Name,
			Detail: "port " + strconv.Itoa(req.Port), Outcome: "ok"})
	}
	writeJSON(w, 200, map[string]string{"url": link})
}
