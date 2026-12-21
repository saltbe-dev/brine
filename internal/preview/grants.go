package preview

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"html"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/store"
)

const (
	// tokenTTL is how long a link from the API can be opened.
	tokenTTL = time.Minute
	// grantIdle ends a preview cookie unused this long.
	grantIdle = 12 * time.Hour
	// identityCache is how long a device check is reused.
	identityCache = time.Second
	// maxPending bounds unopened links (each lives a minute).
	maxPending = 256
	// maxPendingPerViewer: past it, a device's oldest unopened link goes,
	// so one device (or a site in its frame) cannot take every slot.
	maxPendingPerViewer = 8
	// auditEvery: one audit entry per device, session and port this often.
	auditEvery = 10 * time.Minute
)

// EnterPath trades a link's token for the preview cookie.
const EnterPath = "/__brine/enter"

// StatusPath answers the error pages' polls.
const StatusPath = "/__brine/status"

// cookiePrefix names the preview cookies; Brine's own is brine_auth. Both are
// kept from the site (proxy.go).
const cookiePrefix = "brine_pv_"

// cookieName is the preview cookie of a port; with HTTPS it gets the
// __Host- prefix, so nothing but this exact origin can set it.
func cookieName(port int, secure bool) string {
	n := cookiePrefix + itoa(port)
	if secure {
		return "__Host-" + n
	}
	return n
}

// pending is a link the API issued and nobody opened yet.
type pending struct {
	grant
	path string
	exp  time.Time
}

// grant is an opened preview: a cookie on one preview port.
type grant struct {
	session  string
	cport    int    // port in the container
	pport    int    // preview port
	gen      uint64 // the pool generation it was issued for
	viewer   string // Viewer.key
	deviceID string
	host     string // UI host name (no port)
	uiOrigin string // where the UI runs
	ancestor string // the only origin that may frame it: the UI's, or an app's interface
	secure   bool
	last     time.Time
}

func hashKey(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Issue returns a link that opens the session's port in the preview, for v
// on the UI at uiOrigin ("http://127.0.0.1:7433"). path is where to land.
func (s *Service) Issue(ctx context.Context, id string, port int, v Viewer, uiOrigin, path string) (string, error) {
	u, err := url.Parse(uiOrigin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", stateErr(StateUnavailable, port)
	}
	host := u.Hostname()
	if e := s.allowed(ctx, v, host); e != nil {
		return "", e
	}
	if !validPort(port) {
		return "", stateErr(StatePortClosed, port)
	}
	if _, err := s.running(ctx, id); err != nil {
		return "", err
	}
	now := time.Now()
	pport, gen, err := s.pool.assign(id, now, func(other string) bool {
		x, err := s.cfg.Lookup(ctx, other)
		return err == nil && x.Status == store.StatusRunning
	})
	if err != nil {
		return "", err
	}
	token := randomToken()
	s.mu.Lock()
	s.dropOldestPending(v.key())
	if len(s.tokens) >= maxPending {
		s.mu.Unlock()
		return "", stateErr(StateBusy, port)
	}
	s.tokens[hashKey(token)] = &pending{
		grant: grant{session: id, cport: port, pport: pport, gen: gen, viewer: v.key(), deviceID: v.DeviceID,
			host: host, uiOrigin: u.Scheme + "://" + u.Host, ancestor: u.Scheme + "://" + u.Host, secure: u.Scheme == "https"},
		path: cleanPath(path), exp: now.Add(tokenTTL),
	}
	s.mu.Unlock()
	link := url.URL{Scheme: u.Scheme, Host: net.JoinHostPort(host, itoa(pport)), Path: EnterPath,
		RawQuery: url.Values{"t": {token}}.Encode()}
	return link.String(), nil
}

// dropOldestPending keeps a viewer under maxPendingPerViewer unopened links
// once one more is added. Called with s.mu held.
func (s *Service) dropOldestPending(viewer string) {
	n, oldest, oldestExp := 0, "", time.Time{}
	for k, p := range s.tokens {
		if p.viewer != viewer {
			continue
		}
		n++
		if oldest == "" || p.exp.Before(oldestExp) {
			oldest, oldestExp = k, p.exp
		}
	}
	if n >= maxPendingPerViewer {
		delete(s.tokens, oldest)
	}
}

// ShouldAudit reports whether opening this preview goes in the audit log:
// once per device, session and port every auditEvery, not every new link.
func (s *Service) ShouldAudit(id string, port int, v Viewer) bool {
	k := v.key() + "\x00" + id + "\x00" + itoa(port)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.audited[k]; ok && now.Sub(t) < auditEvery {
		return false
	}
	s.audited[k] = now
	return true
}

// cleanPath keeps a path on the preview's own origin.
func cleanPath(p string) string {
	if p == "" || p[0] != '/' || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "\\\r\n\t") ||
		strings.HasPrefix(p, "/__brine/") {
		return "/"
	}
	if u, err := url.Parse(p); err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return p
}

// enter trades a token for the preview cookie, bound to the device that
// opens it, and sends the browser on without the token in the address.
func (s *Service) enter(w http.ResponseWriter, r *http.Request, pport int, hostname string) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	if r.Method != http.MethodGet {
		s.fail(w, r, nil, stateErr(StateExpired, 0), http.StatusMethodNotAllowed)
		return
	}
	token := r.URL.Query().Get("t")
	s.mu.Lock()
	p := s.tokens[hashKey(token)]
	delete(s.tokens, hashKey(token)) // single use, even when refused below
	s.mu.Unlock()
	if token == "" || p == nil || time.Now().After(p.exp) || p.pport != pport || !strings.EqualFold(p.host, hostname) {
		s.fail(w, r, nil, stateErr(StateExpired, 0), http.StatusUnauthorized)
		return
	}
	if sess, gen, ok := s.owner(pport); !ok || sess != p.session || gen != p.gen {
		s.fail(w, r, nil, stateErr(StateExpired, 0), http.StatusUnauthorized)
		return
	}
	v, ok := s.identify(r)
	if !ok || v.key() != p.viewer {
		s.fail(w, r, nil, stateErr(StateExpired, 0), http.StatusUnauthorized)
		return
	}
	if _, app := s.appPort(pport); app {
		s.enterApp(w, p)
		return
	}
	value := randomToken()
	g := p.grant
	g.last = time.Now()
	s.mu.Lock()
	s.grants[hashKey(value)] = &g
	s.mu.Unlock()
	// Storage is per browser, not per port owner: clear it on each device's
	// first entry of this generation, and whenever the browser still holds a
	// preview cookie this port no longer knows (an older owner, an earlier
	// daemon run). Cookies are left alone: they belong to the host, Brine's
	// sign-in included.
	stale := s.staleCookie(r, pport)
	if s.pool.clearOnce(pport, p.gen, p.viewer) || stale {
		h.Set("Clear-Site-Data", `"cache", "storage"`)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName(pport, g.secure), Value: value, Path: "/",
		HttpOnly: true, Secure: g.secure, SameSite: http.SameSiteStrictMode})
	moveOn(w, p.path, g.uiOrigin)
}

// enterApp sets an app's two grants (interface and frames), for the device
// that opened the link, and moves on to the interface. The app's storage is
// left alone.
func (s *Service) enterApp(w http.ResponseWriter, p *pending) {
	g := p.grant
	g.last = time.Now()
	ui, frames := s.appGrants(g)
	for _, x := range []grant{ui, frames} {
		value := randomToken()
		s.mu.Lock()
		s.grants[hashKey(value)] = &x
		s.mu.Unlock()
		// Cookies belong to the host: the interface's port can set the
		// frames' cookie, and the browser sends it there.
		http.SetCookie(w, &http.Cookie{Name: cookieName(x.pport, x.secure), Value: value, Path: "/",
			HttpOnly: true, Secure: x.secure, SameSite: http.SameSiteStrictMode})
	}
	moveOn(w, p.path, g.uiOrigin)
}

// moveOn answers an entry with a page that goes on to path. Not a redirect:
// the browser would count the redirected request as started by the UI
// (same-site), which the proxy refuses. This page moves on from the
// preview's own origin.
func moveOn(w http.ResponseWriter, path, uiOrigin string) {
	h := w.Header()
	n := nonce()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+n+"'; style-src 'nonce-"+n+"'; base-uri 'none'; form-action 'none'; frame-ancestors "+uiOrigin)
	_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><title>Brine preview</title>` +
		`<style nonce="` + n + `">body{background:#050d1b}</style><a id="go" href="` + html.EscapeString(path) + `">Open</a>` +
		`<script nonce="` + n + `">location.replace(document.getElementById("go").getAttribute("href"))</script>`))
}

// grantFor finds the request's valid grant for this port. Every cookie of
// the right name is tried, so one the site planted cannot hide the real one.
func (s *Service) grantFor(r *http.Request, pport int) *grant {
	_, gen, ok := s.owner(pport)
	if !ok {
		return nil
	}
	names := map[string]bool{cookieName(pport, false): true, cookieName(pport, true): true}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range r.Cookies() {
		if !names[c.Name] {
			continue
		}
		g := s.grants[hashKey(c.Value)]
		if g == nil || g.pport != pport || g.gen != gen || time.Since(g.last) > grantIdle {
			continue
		}
		if c.Name == cookieName(pport, true) != g.secure {
			continue
		}
		g.last = time.Now()
		return g
	}
	return nil
}

// staleCookie reports whether r carries a preview cookie of this port that
// is not a live grant of its current generation.
func (s *Service) staleCookie(r *http.Request, pport int) bool {
	_, gen, _ := s.owner(pport)
	names := map[string]bool{cookieName(pport, false): true, cookieName(pport, true): true}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range r.Cookies() {
		if !names[c.Name] {
			continue
		}
		if g := s.grants[hashKey(c.Value)]; g == nil || g.pport != pport || g.gen != gen {
			return true
		}
	}
	return false
}

type idCache struct {
	at time.Time
	v  Viewer
	ok bool
}

// identify asks who the caller is, reusing the answer for a second.
func (s *Service) identify(r *http.Request) (Viewer, bool) {
	if s.cfg.Identify == nil {
		return Viewer{}, false
	}
	var b strings.Builder
	b.WriteString(r.Host)
	for _, c := range r.Cookies() {
		if strings.Contains(strings.ToLower(c.Name), "brine_auth") {
			b.WriteString("\x00" + c.Name + "=" + c.Value)
		}
	}
	key := hashKey(b.String())
	s.mu.Lock()
	c, ok := s.ids[key]
	s.mu.Unlock()
	if ok && time.Since(c.at) < identityCache {
		return c.v, c.ok
	}
	v, okID := s.cfg.Identify(r)
	s.mu.Lock()
	s.ids[key] = idCache{at: time.Now(), v: v, ok: okID}
	s.mu.Unlock()
	return v, okID
}

// check says whether g still holds for r: same device, still allowed, the
// port still the session's. It returns the state to show when not.
func (s *Service) check(r *http.Request, g *grant) *Error {
	if _, gen, ok := s.owner(g.pport); !ok || gen != g.gen {
		return stateErr(StateExpired, 0)
	}
	v, ok := s.identify(r)
	if !ok || v.key() != g.viewer {
		return stateErr(StateExpired, 0)
	}
	if v.ReadOnly && s.isApp(g.session) {
		return stateErr(StateViewOnly, 0)
	}
	if v.ReadOnly && (s.cfg.ViewersAllowed == nil || !s.cfg.ViewersAllowed(r.Context())) {
		return stateErr(StateViewOnly, 0)
	}
	return nil
}

var errGone = errors.New("preview ended")
