package preview

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/store"
)

// recheck is how often an open request (a WebSocket, a stream) checks that
// its device, grant and session still hold.
var recheck = 2 * time.Second

// responseHeaderTimeout: a dev server's first page can compile for a while.
const responseHeaderTimeout = 2 * time.Minute

type ctxKey struct{}

// target is what one proxied request goes to.
type target struct {
	x     store.Session
	g     *grant
	pport int
}

// ServeHTTP serves every preview port.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if v := recover(); v != nil {
			if v == http.ErrAbortHandler {
				panic(v)
			}
			s.cfg.Log.Error("preview: panic", "err", v)
			http.Error(w, "preview error", http.StatusInternalServerError)
		}
	}()
	pport := localPort(r)
	frames, isApp := s.appPort(pport)
	hostname, hostPort, err := net.SplitHostPort(r.Host)
	if pport == 0 || !(s.pool.has(pport) || isApp) || err != nil || hostPort != itoa(pport) ||
		s.cfg.HostOK == nil || !s.cfg.HostOK(hostname) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	if isApp && !frames && s.appPrivateFor(r) {
		// Only Brine's server calls the app there (DialApp), never a browser.
		http.NotFound(w, r)
		return
	}
	if r.URL.Path == EnterPath {
		s.enter(w, r, pport, hostname)
		return
	}
	if r.Header.Get("Service-Worker") != "" {
		// A service worker would outlive the session on this origin.
		http.Error(w, "service workers are not allowed in Brine's preview", http.StatusForbidden)
		return
	}
	if (!isApp && crossSite(r)) || (isApp && s.appCrossSite(r, frames)) {
		s.fail(w, r, nil, stateErr(StateExpired, 0), http.StatusForbidden)
		return
	}
	g := s.grantFor(r, pport)
	if g == nil {
		s.fail(w, r, nil, stateErr(StateExpired, 0), http.StatusUnauthorized)
		return
	}
	if e := s.check(r, g); e != nil {
		s.fail(w, r, g, e, http.StatusForbidden)
		return
	}
	s.pool.touch(pport, time.Now())
	if r.URL.Path == StatusPath {
		s.status(w, r, g)
		return
	}
	if r.URL.Path == PickPath && !isApp {
		servePick(w, r)
		return
	}
	x, err := s.running(r.Context(), g.session)
	if err != nil {
		s.fail(w, r, g, asErr(err), http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := s.guard(r, g)
	defer cancel()
	if isApp && s.app().Track != nil {
		defer s.app().Track()()
	}
	ctx = context.WithValue(ctx, ctxKey{}, &target{x: x, g: g, pport: pport})
	s.proxy(x.ID).ServeHTTP(w, r.WithContext(ctx))
}

// localPort is the port the request arrived on.
func localPort(r *http.Request) int {
	a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return 0
	}
	_, p, err := net.SplitHostPort(a.String())
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}

// crossSite refuses requests another origin started: another session's
// preview, the UI, any web page. Ports of one host are "same-site", so
// SameSite cookies do not tell them apart; the browser's Sec-Fetch-Site and
// Origin do. Navigations count too (a site could open another session's
// preview): only /__brine/enter, which needs a one-time token, may be
// reached from elsewhere, and it moves on to the site from its own origin.
func crossSite(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-site", "cross-site":
		return true
	}
	if o := r.Header.Get("Origin"); o != "" && o != originOf(r) {
		return true
	}
	return false
}

func originOf(r *http.Request) string {
	if r.TLS != nil {
		return "https://" + r.Host
	}
	return "http://" + r.Host
}

// guard ends the request when the device is revoked, loses access, or the
// session stops.
func (s *Service) guard(r *http.Request, g *grant) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(r.Context())
	var revoked <-chan struct{}
	if g.deviceID != "" && s.cfg.Revoked != nil {
		revoked = s.cfg.Revoked(g.deviceID)
	}
	go func() {
		defer s.survive("guard", cancel)
		t := time.NewTicker(recheck)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-revoked:
				cancel()
				return
			case <-s.stop:
				cancel()
				return
			case <-t.C:
				if s.check(r, g) != nil {
					cancel()
					return
				}
				if _, err := s.running(context.WithoutCancel(ctx), g.session); err != nil {
					s.dropTransport(g.session)
					cancel()
					return
				}
			}
		}
	}()
	return ctx, cancel
}

// survive keeps a bug in a background check from ending the daemon: it logs
// the panic and runs then (which ends what the goroutine watched over).
func (s *Service) survive(what string, then func()) {
	if v := recover(); v != nil {
		s.cfg.Log.Error("preview: panic", "in", what, "err", v)
		if then != nil {
			then()
		}
	}
}

func asErr(err error) *Error {
	var pe *Error
	if errors.As(err, &pe) {
		return pe
	}
	return stateErr(StateLost, 0)
}

// transport is the session's pool of exec connections.
func (s *Service) transport(id string) *http.Transport {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.transports[id]; ok {
		return t
	}
	t := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			tg, ok := ctx.Value(ctxKey{}).(*target)
			if !ok {
				return nil, errGone
			}
			return s.dial(ctx, tg.x, tg.g.cport)
		},
		MaxIdleConnsPerHost:   6,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
		DisableCompression:    true,
		ForceAttemptHTTP2:     false,
	}
	s.transports[id] = t
	return t
}

func (s *Service) proxy(id string) http.Handler {
	return &httputil.ReverseProxy{
		Transport:     s.transport(id),
		FlushInterval: -1, // SSE, streaming and HMR updates pass at once
		Rewrite:       s.rewrite,
		ModifyResponse: func(resp *http.Response) error {
			tg := resp.Request.Context().Value(ctxKey{}).(*target)
			return s.modify(resp, tg)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			tg, _ := r.Context().Value(ctxKey{}).(*target)
			if r.Context().Err() != nil && tg != nil {
				if e := s.check(r, tg.g); e != nil {
					s.fail(w, r, tg.g, e, http.StatusForbidden)
					return
				}
			}
			e := asErr(err)
			if e.State == StateLost && !errors.As(err, new(*Error)) {
				// Connected, but no answer: the server is still coming up
				// (or crashed while answering).
				e = stateErr(StateStarting, 0)
			}
			if tg != nil && e.Port == 0 {
				e.Port = tg.g.cport
			}
			var g *grant
			if tg != nil {
				g = tg.g
			}
			s.fail(w, r, g, e, http.StatusBadGateway)
		},
	}
}

// rewrite addresses the site as it expects on its own machine: many dev
// servers refuse an unknown Host or Origin.
func (s *Service) rewrite(pr *httputil.ProxyRequest) {
	tg := pr.In.Context().Value(ctxKey{}).(*target)
	if s.isApp(tg.g.session) {
		s.appRewrite(pr, tg)
		return
	}
	local := "localhost:" + itoa(tg.g.cport)
	pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", local, local
	own := originOf(pr.In)
	if o := pr.In.Header.Get("Origin"); o != "" {
		pr.Out.Header.Set("Origin", "http://"+local)
	}
	if ref := pr.In.Header.Get("Referer"); ref != "" {
		if rest, ok := strings.CutPrefix(ref, own); ok && (rest == "" || rest[0] == '/') {
			pr.Out.Header.Set("Referer", "http://"+local+rest)
		} else {
			pr.Out.Header.Del("Referer")
		}
	}
	s.requestCookies(pr.Out, s.namespace(tg.pport, tg.g.gen))
	s.keepCookies(tg.x.ID, tg.g.cport, pr.Out.Header.Get("Cookie"))
	if frameNavigation(pr.In) {
		// A plain body, so the selector's tag can go in (injectPick).
		pr.Out.Header.Del("Accept-Encoding")
	}
}

// modify fixes the site's answer for its new address and strips what could
// reach beyond its origin.
func (s *Service) modify(resp *http.Response, tg *target) error {
	if s.isApp(tg.g.session) {
		return s.appModify(resp, tg)
	}
	h := resp.Header
	if loc := h.Get("Location"); loc != "" {
		h.Set("Location", rewriteLocation(loc, tg.g.cport))
	}
	s.responseCookies(h, s.namespace(tg.pport, tg.g.gen))
	// Host-wide effects: cookies of every port (Brine's sign-in), HTTPS
	// pinning, other services, a worker scope.
	for _, k := range []string{"Clear-Site-Data", "Strict-Transport-Security", "Alt-Svc", "Service-Worker-Allowed"} {
		h.Del(k)
	}
	if resp.Request.Header.Get("Sec-Fetch-Dest") == "iframe" && refusesFrame(h, tg.g.ancestor) {
		resp.Body.Close()
		e := stateErr(StateFrameDenied, tg.g.cport)
		body, csp := s.page(resp.Request, tg.g, e)
		for k := range h {
			h.Del(k)
		}
		pageHeaders(h, csp)
		h.Set("X-Brine-Preview", e.State)
		resp.StatusCode = http.StatusOK
		resp.Body = io.NopCloser(strings.NewReader(body))
		resp.ContentLength = int64(len(body))
		return nil
	}
	h.Add("Content-Security-Policy", "frame-ancestors "+tg.g.ancestor)
	injectPick(resp)
	return nil
}

// rewriteLocation turns a redirect to the site's own address into a path.
func rewriteLocation(loc string, cport int) string {
	u, err := url.Parse(loc)
	if err != nil || u.Host == "" {
		return loc
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1", "0.0.0.0", "[::]", "::":
	default:
		return loc
	}
	p := u.Port()
	if p == "" {
		p = "80"
		if u.Scheme == "https" {
			p = "443"
		}
	}
	if p != itoa(cport) {
		return loc
	}
	out := u.EscapedPath()
	if out == "" {
		out = "/"
	}
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		out += "#" + u.EscapedFragment()
	}
	return out
}

// refusesFrame reads X-Frame-Options and CSP frame-ancestors the way a
// browser would for a frame inside the UI at uiOrigin.
func refusesFrame(h http.Header, uiOrigin string) bool {
	if h.Get("X-Frame-Options") != "" {
		return true // DENY, or SAMEORIGIN: the UI is another origin
	}
	for _, csp := range h.Values("Content-Security-Policy") {
		for _, d := range strings.Split(csp, ";") {
			f := strings.Fields(strings.TrimSpace(d))
			if len(f) == 0 || !strings.EqualFold(f[0], "frame-ancestors") {
				continue
			}
			ok := false
			for _, src := range f[1:] {
				src = strings.TrimSuffix(src, "/")
				if src == "*" || strings.EqualFold(src, uiOrigin) || src == strings.SplitN(uiOrigin, "//", 2)[0] {
					ok = true
				}
			}
			if !ok {
				return true
			}
		}
	}
	return false
}

// status answers the error pages' polls: can the site be reached now?
func (s *Service) status(w http.ResponseWriter, r *http.Request, g *grant) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	out := map[string]any{"state": StateOK, "port": g.cport}
	x, err := s.running(r.Context(), g.session)
	if err == nil {
		var c net.Conn
		ctx, cancel := context.WithTimeout(r.Context(), handshake+time.Second)
		c, err = s.dial(ctx, x, g.cport)
		cancel()
		if err == nil {
			c.Close()
		}
	}
	if err != nil {
		e := asErr(err)
		out["state"] = e.State
		if e.Ports != nil {
			out["ports"] = e.Ports
		}
	}
	_ = json.NewEncoder(w).Encode(out)
}

// The person's cookies for a session's port, as the last request through
// their preview carried them to that server (Brine's own already gone): for
// the pictures Vicent gets of pages behind a sign-in (CookiesFor). Kept in
// memory only, for a day at most, and never logged.
type keptCookies struct {
	value string
	at    time.Time
}

func (s *Service) keepCookies(session string, port int, v string) {
	k := session + ":" + itoa(port)
	s.cookieMu.Lock()
	defer s.cookieMu.Unlock()
	if s.cookies == nil {
		s.cookies = map[string]keptCookies{}
	}
	if v == "" {
		delete(s.cookies, k)
		return
	}
	s.cookies[k] = keptCookies{v, time.Now()}
}

// CookiesFor is what the person's preview of session's port last sent to it
// ("" for nothing, or after a day).
func (s *Service) CookiesFor(session string, port int) string {
	s.cookieMu.Lock()
	defer s.cookieMu.Unlock()
	c, ok := s.cookies[session+":"+itoa(port)]
	if !ok || time.Since(c.at) > 24*time.Hour {
		return ""
	}
	return c.value
}
