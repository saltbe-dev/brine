package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LucasUltremare/brine/internal/mcpauth"
	"github.com/LucasUltremare/brine/internal/store"
)

// Web access has two kinds of credential, both carried in an HttpOnly,
// SameSite=Strict cookie:
//
//   - the owner token, stored in the data dir (0600). `brine ui` prints a link
//     with it in the URL fragment (never sent to a server or written to logs).
//     It is accepted only on a loopback host name, so it works on this computer
//     and never through LAN, Tailscale or a tunnel.
//   - device tokens, issued by pairing with a single-use 8-character code.
//     Only their SHA-256 is stored, and a revoked device is cut off at once,
//     open terminals included.

// CookieName holds the credential in the browser. Over HTTPS it is
// hostCookie instead, which only this exact origin can set.
const CookieName = "brine_auth"

const hostCookie = "__Host-" + CookieName

const deviceTokenPrefix = "brine_"

// LoadOrCreateToken reads the owner token, creating it on first run.
func LoadOrCreateToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		t := strings.TrimSpace(string(b))
		if len(t) == 64 {
			return t, nil
		}
	}
	return createSecret(path)
}

func createSecret(path string) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	t := hex.EncodeToString(buf)
	if err := os.WriteFile(path, []byte(t+"\n"), 0o600); err != nil {
		return "", err
	}
	return t, nil
}

// Auth guards the web listeners and owns devices and pairing.
type Auth struct {
	Token string
	// Port is the loopback listener's port, for the Host allowlist.
	Port string
	// Store holds devices and pairing codes. Without it only the owner token works.
	Store *store.Store
	// PairingKey keys the HMAC under which pairing codes are stored.
	PairingKey []byte
	// Instance is a random id per daemon run, answered by the public ping so
	// a tunnel test can tell this daemon apart from another one.
	Instance string
	// MCP serves /mcp, /oauth/ and /.well-known/ for CLIs on other
	// computers (internal/mcpauth). Nil: those paths answer 404.
	MCP http.Handler

	hosts atomic.Pointer[map[string]bool] // extra Host values (LAN, Tailscale, tunnel)

	mu       sync.Mutex
	revoked  map[string]chan struct{} // device id -> closed on revoke
	touched  map[string]time.Time
	failures []time.Time // recent failed pairing attempts
}

// Identity says who made a request.
type Identity struct {
	Owner    bool   `json:"owner"`
	DeviceID string `json:"device_id,omitempty"`
	Name     string `json:"name"`
	// ReadOnly devices can watch sessions but not type or change anything.
	ReadOnly bool `json:"read_only,omitempty"`
}

type identityKey struct{}

// IdentityFrom returns the request's identity. Requests on the Unix socket
// carry none and are the owner.
func IdentityFrom(ctx context.Context) Identity {
	if id, ok := ctx.Value(identityKey{}).(Identity); ok {
		return id
	}
	return Identity{Owner: true, Name: "This computer"}
}

// fromSocket reports whether the request came over the owner-only Unix
// socket (web requests always carry an identity).
func fromSocket(ctx context.Context) bool {
	_, web := ctx.Value(identityKey{}).(Identity)
	return !web
}

// SetHosts replaces the extra Host header values accepted besides loopback
// (for example "192.168.1.20:7433" or "brine-x7k2.tail1234.ts.net").
func (a *Auth) SetHosts(hosts []string) {
	m := map[string]bool{}
	for _, h := range hosts {
		if h != "" {
			m[strings.ToLower(h)] = true
		}
	}
	a.hosts.Store(&m)
}

func (a *Auth) loopbackHost(host string) bool {
	h, p, err := net.SplitHostPort(host)
	if err != nil || p != a.Port {
		return false
	}
	switch h {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

func (a *Auth) validHost(host string) bool {
	if a.loopbackHost(host) {
		return true
	}
	if m := a.hosts.Load(); m != nil {
		return (*m)[strings.ToLower(host)]
	}
	return false
}

func tokenHash(t string) []byte {
	h := sha256.Sum256([]byte(t))
	return h[:]
}

// identify checks the cookie. ok is false for anonymous requests.
func (a *Auth) identify(r *http.Request) (Identity, bool) {
	id, _, ok := a.identifyAt(r, a.loopbackHost(r.Host))
	return id, ok
}

// identifyAt tries every Brine cookie the request carries: a page on
// another port of this host (a session's preview) can plant cookies with
// these names, and must not be able to sign the UI out by doing so. loopback
// says whether the owner token counts. name is the cookie that matched.
func (a *Auth) identifyAt(r *http.Request, loopback bool) (id Identity, name string, ok bool) {
	for _, c := range r.Cookies() {
		if (c.Name != CookieName && c.Name != hostCookie) || c.Value == "" {
			continue
		}
		if strings.HasPrefix(c.Value, deviceTokenPrefix) {
			if a.Store == nil {
				continue
			}
			d, err := a.Store.DeviceByToken(r.Context(), tokenHash(c.Value))
			if err != nil {
				continue
			}
			a.touch(d.ID)
			return Identity{DeviceID: d.ID, Name: d.Name, ReadOnly: d.Role == store.RoleView}, c.Name, true
		}
		if loopback && subtle.ConstantTimeCompare([]byte(c.Value), []byte(a.Token)) == 1 {
			return Identity{Owner: true, Name: "This computer"}, c.Name, true
		}
	}
	return Identity{}, "", false
}

// touch records last use, at most once a minute per device.
func (a *Auth) touch(id string) {
	now := time.Now()
	a.mu.Lock()
	if a.touched == nil {
		a.touched = map[string]time.Time{}
	}
	last := a.touched[id]
	if now.Sub(last) < time.Minute {
		a.mu.Unlock()
		return
	}
	a.touched[id] = now
	a.mu.Unlock()
	_ = a.Store.TouchDevice(context.Background(), id, now)
}

// revokedCh returns the channel closed when a device is revoked.
func (a *Auth) revokedCh(id string) chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.revoked == nil {
		a.revoked = map[string]chan struct{}{}
	}
	ch, ok := a.revoked[id]
	if !ok {
		ch = make(chan struct{})
		a.revoked[id] = ch
	}
	return ch
}

// LongLived returns a context for a WebSocket: it outlives the request but is
// cancelled as soon as the requesting device is revoked.
func LongLived(r *http.Request) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	if ch, ok := r.Context().Value(revokeKey{}).(chan struct{}); ok {
		go func() {
			select {
			case <-ch:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	return ctx, cancel
}

type revokeKey struct{}

// crossSite refuses any API call another origin made, whatever the method
// (WebSockets and GETs included). Other ports of this host, such as a
// session's preview, are "same-site": SameSite=Strict cookies reach the API
// from them, so the browser's Sec-Fetch-Site and the Origin are checked.
func crossSite(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-site", "cross-site":
		return true
	}
	return r.Header.Get("Origin") != "" && !sameOrigin(r)
}

// sameOrigin is the CSRF check for state-changing requests.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	return o == "http://"+r.Host || o == "https://"+r.Host
}

// Wrap applies, in order: Host allowlist (DNS rebinding), security headers,
// CSRF origin check, the public sign-in and pairing endpoints, and the
// credential requirement for the rest of the API. The static UI shell is
// public so the page can explain how to sign in or pair.
func (a *Auth) Wrap(api, ui http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.validHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cache-Control", "no-store")
		// A page that opens the UI (a session's preview) gets no handle on it.
		h.Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups")

		// Never the UI here: these carry their own (OAuth) credentials,
		// and no cookie or device token works on them.
		if mcpauth.Handles(r.URL.Path) {
			if a.MCP == nil {
				http.NotFound(w, r)
				return
			}
			a.MCP.ServeHTTP(w, r)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			h.Del("Cache-Control")
			ui.ServeHTTP(w, r)
			return
		}
		if (r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r)) || crossSite(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request refused"})
			return
		}
		switch {
		case r.URL.Path == "/api/v1/auth/local" && r.Method == http.MethodPost:
			a.login(w, r)
			return
		case r.URL.Path == "/api/v1/pair" && r.Method == http.MethodPost:
			a.redeem(w, r)
			return
		case r.URL.Path == "/api/v1/ping" && r.Method == http.MethodGet:
			writeJSON(w, 200, map[string]any{"brine": true, "instance": a.Instance})
			return
		}
		id, name, ok := a.identifyAt(r, a.loopbackHost(r.Host))
		if ok && id.DeviceID != "" && secure(r) && name == CookieName {
			a.upgradeCookie(w, r)
		}
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not signed in: pair this device, or run `brine ui` on the computer running Brine"})
			return
		}
		if id.ReadOnly && !viewerMayCall(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "this device can only watch: pair it again with full access to make changes"})
			return
		}
		ctx := context.WithValue(r.Context(), identityKey{}, id)
		if id.DeviceID != "" {
			ctx = context.WithValue(ctx, revokeKey{}, a.revokedCh(id.DeviceID))
		}
		api.ServeHTTP(w, r.WithContext(ctx))
	})
}

// viewerMayCall lists what a view-only device may do: read, watch terminals
// (input is dropped), sign out and manage its own notifications.
func viewerMayCall(r *http.Request) bool {
	p := r.URL.Path
	// A fit estimate is a question, not a change.
	// A preview link: its handler refuses viewers unless the owner allowed them.
	if strings.HasPrefix(p, "/api/v1/push/") || p == "/api/v1/auth/logout" || p == "/api/v1/local-ai/fit" ||
		(r.Method == http.MethodPost && previewLink(p)) {
		return true
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	// A sign-in terminal would run an account login, and the repository list
	// uses the GitHub sign-in: not for viewers.
	// The bridge to Vicent shows a session's code and Vicent's changes.
	// Gunter's findings, logs and a fix's diff can hold a project's code.
	if strings.HasPrefix(p, "/api/v1/gunter/admin/") || (strings.HasPrefix(p, "/api/v1/gunter/fixes/") && strings.HasSuffix(p, "/diff")) {
		return false
	}
	// A project's .env files are secrets: not even their names.
	if strings.HasPrefix(p, "/api/v1/projects/") && (strings.HasSuffix(p, "/env") || strings.HasSuffix(p, "/env/file")) {
		return false
	}
	return !strings.HasSuffix(p, "/sign-in") && !strings.HasPrefix(p, "/api/v1/mcp/") &&
		!strings.HasPrefix(p, "/api/v1/github/") && p != "/api/v1/vicent/bridge" && !strings.HasPrefix(p, "/api/v1/vicent/bridge/")
}

// previewLink is exactly /api/v1/sessions/{id}/preview, not any path that
// ends that way (a session or a terminal may be named "preview").
func previewLink(p string) bool {
	rest, ok := strings.CutPrefix(p, "/api/v1/sessions/")
	id, tail, _ := strings.Cut(rest, "/")
	return ok && id != "" && tail == "preview"
}

func secure(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

// authCookie is the cookie's name for r: __Host- prefixed over HTTPS.
func authCookie(r *http.Request) string {
	if secure(r) {
		return hostCookie
	}
	return CookieName
}

func (a *Auth) setCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: authCookie(r), Value: value, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: secure(r),
		MaxAge: maxAge,
	})
}

func (a *Auth) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	if !a.loopbackHost(r.Host) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "this link only works on the computer running Brine; pair this device instead"})
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Token), []byte(a.Token)) != 1 {
		time.Sleep(300 * time.Millisecond) // slow down guessing
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid link"})
		return
	}
	a.setCookie(w, r, a.Token, 30*24*3600)
	w.WriteHeader(http.StatusNoContent)
}

// ---------- pairing ----------

// PairingTTL is how long a pairing code stays valid.
const PairingTTL = 10 * time.Minute

// codeAlphabet has no look-alikes (no I, L, O, 0, 1).
const codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

const (
	pairFailWindow = 10 * time.Minute
	pairFailMax    = 10
)

// LoadOrCreatePairingKey reads the HMAC key for pairing codes.
func LoadOrCreatePairingKey(path string) ([]byte, error) {
	t, err := LoadOrCreateToken(path)
	if err != nil {
		return nil, err
	}
	return hex.DecodeString(t)
}

func normalizeCode(c string) string {
	c = strings.ToUpper(c)
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(codeAlphabet, r) {
			return r
		}
		return -1
	}, c)
}

func (a *Auth) codeHMAC(code string) []byte {
	m := hmac.New(sha256.New, a.PairingKey)
	m.Write([]byte(code))
	return m.Sum(nil)
}

// PairingCode is shown on a signed-in screen (or printed by `brine pair`).
type PairingCode struct {
	Code      string    `json:"code"` // formatted XXXX-XXXX
	ExpiresAt time.Time `json:"expires_at"`
	URL       string    `json:"url,omitempty"`
}

// NewCode issues a single-use pairing code. base, if set, is the address the
// new device will open (for the QR).
func (a *Auth) NewCode(ctx context.Context, base, role string) (PairingCode, error) {
	if a.Store == nil || len(a.PairingKey) == 0 {
		return PairingCode{}, errors.New("pairing is not configured")
	}
	var b strings.Builder
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return PairingCode{}, err
	}
	for _, x := range buf {
		// 256 % 31 != 0; the bias (under 1%) is irrelevant for a 10-minute,
		// single-use, rate-limited code.
		b.WriteByte(codeAlphabet[int(x)%len(codeAlphabet)])
	}
	code := b.String()
	exp := time.Now().Add(PairingTTL)
	if err := a.Store.AddPairingCode(ctx, a.codeHMAC(code), exp, role); err != nil {
		return PairingCode{}, err
	}
	pc := PairingCode{Code: code[:4] + "-" + code[4:], ExpiresAt: exp}
	if base != "" {
		pc.URL = strings.TrimRight(base, "/") + "/pair#c=" + code
	}
	return pc, nil
}

func (a *Auth) tooManyFailures(now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	keep := a.failures[:0]
	for _, t := range a.failures {
		if now.Sub(t) < pairFailWindow {
			keep = append(keep, t)
		}
	}
	a.failures = keep
	return len(a.failures) >= pairFailMax
}

func (a *Auth) recordFailure(now time.Time) {
	a.mu.Lock()
	a.failures = append(a.failures, now)
	a.mu.Unlock()
}

// redeem trades a pairing code for a device token (as a cookie).
func (a *Auth) redeem(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	now := time.Now()
	if a.Store == nil || a.tooManyFailures(now) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many wrong codes; wait a few minutes and get a new one"})
		return
	}
	code := normalizeCode(req.Code)
	role, err := "", errors.New("bad code")
	if len(code) == 8 {
		role, err = a.Store.UsePairingCode(r.Context(), a.codeHMAC(code), now)
	}
	if err != nil {
		a.recordFailure(now)
		time.Sleep(300 * time.Millisecond)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "that code is wrong, expired or already used"})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "Device"
	}
	if len([]rune(name)) > 60 {
		name = string([]rune(name)[:60])
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		writeJSON(w, 500, map[string]string{"error": "rng"})
		return
	}
	token := deviceTokenPrefix + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw))
	d := store.Device{ID: newDeviceID(), Name: name, CreatedAt: now, LastSeenAt: now, Role: role}
	if err := a.Store.AddDevice(r.Context(), d, tokenHash(token)); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	a.setCookie(w, r, token, 400*24*3600)
	writeJSON(w, http.StatusCreated, d)
}

func newDeviceID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "d-" + hex.EncodeToString(b)
}

// Revoke disables a device and closes its open connections.
func (a *Auth) Revoke(ctx context.Context, id string) error {
	if err := a.Store.RevokeDevice(ctx, id); err != nil {
		return err
	}
	ch := a.revokedCh(id)
	a.mu.Lock()
	select {
	case <-ch:
	default:
		close(ch)
	}
	a.mu.Unlock()
	return nil
}
