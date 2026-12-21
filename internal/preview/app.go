package preview

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/store"
)

// An app is a program Brine runs for the person in a container of its own
// (Vicent, internal/vicent), shown in a tab of the UI rather than in a
// session. It gets two preview ports of its own, outside the pool: its
// interface, and its frames (the pages of the project open in it, which are
// untrusted code). The same proxy serves them, with these differences:
//
//   - One link opens both ports, for one device: the entry on the
//     interface's port sets a grant cookie for each port. A revoked device,
//     or one that becomes view-only, loses both at once. View-only devices
//     never open an app, whatever the preview setting says.
//   - The interface's port may only be framed by the UI; the frames' port
//     only by the interface. The frames' port accepts requests the
//     interface started (it frames and fetches them), and no other page's.
//   - Every X-App header from the browser (AppHeaderPrefix) is removed, and
//     the proxy sets its own: the per-run secret on the interface's port
//     only (never on the frames', where the project's code runs), and the
//     origins of the UI, the interface and the frames.
//   - The app sees the browser's Origin and Referer as they are (it checks
//     Origin itself), and Host is 127.0.0.1 with its container port.
//   - Its storage is not cleared on entry: what the person was doing stays.
//   - Nothing is injected in its pages (no Select mode).
type App struct {
	// ID names the app among sessions ("a-vicent"); never a session id.
	ID string
	// UIPort and FramesPort are its preview ports; UICPort and FramesCPort
	// where it listens in its container.
	UIPort, FramesPort   int
	UICPort, FramesCPort int
	// Container is the app's container name now.
	Container func() string
	// Wake makes the app ready to answer (resumes a paused container); an
	// *Error says why it cannot.
	Wake func(ctx context.Context) error
	// Secret is this run's secret, sent to the interface's port only.
	Secret func() string
	// Track counts a request while it is open (the app is not idle); it
	// returns the function that ends it.
	Track func() func()
	// HeaderPrefix starts the headers the proxy owns ("X-Vicent-"); the
	// browser's are removed. Headers names the ones it sets.
	HeaderPrefix string
	Headers      AppHeaders
	// MaxConns bounds the app's connections (0: MaxConnsPerSession).
	MaxConns int
	// Private is a path on the interface's port only Brine's server may
	// call ("/api/brine"): a browser asking for it, or anything under it,
	// gets 404.
	Private string
}

// AppHeaders are the names of the headers the proxy sets for an app.
type AppHeaders struct {
	Secret        string // the secret (interface only)
	ParentOrigin  string // the UI's origin on this connection
	UIOrigin      string // the interface's public origin
	PreviewOrigin string // the frames' public origin
}

// appGen is the generation of an app's grants: its ports never change hands.
const appGen = 1

func (s *Service) app() *App { return s.cfg.App }

// appPort reports whether pport is one of the app's, and which.
func (s *Service) appPort(pport int) (frames, ok bool) {
	a := s.app()
	if a == nil {
		return false, false
	}
	switch pport {
	case a.UIPort:
		return false, true
	case a.FramesPort:
		return true, true
	}
	return false, false
}

// owner is the session (or app) and generation that hold a preview port.
func (s *Service) owner(pport int) (string, uint64, bool) {
	if _, ok := s.appPort(pport); ok {
		return s.app().ID, appGen, true
	}
	return s.pool.owner(pport)
}

func (s *Service) isApp(id string) bool { return s.app() != nil && id == s.app().ID }

// appSession stands for the app where the proxy expects a session.
func (s *Service) appSession(ctx context.Context) (store.Session, error) {
	a := s.app()
	if err := a.Wake(ctx); err != nil {
		return store.Session{}, asErr(err)
	}
	return store.Session{ID: a.ID, ContainerName: a.Container(), Status: store.StatusRunning}, nil
}

// IssueApp returns a link that opens the app at path, for v on the UI at
// uiOrigin: one entry, two grants (interface and frames).
func (s *Service) IssueApp(ctx context.Context, v Viewer, uiOrigin, path string) (string, error) {
	a := s.app()
	if a == nil {
		return "", stateErr(StateUnavailable, 0)
	}
	u, err := url.Parse(uiOrigin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", stateErr(StateUnavailable, 0)
	}
	host := u.Hostname()
	if s.cfg.HostOK == nil || !s.cfg.HostOK(host) {
		return "", stateErr(StateUnavailable, 0)
	}
	if v.ReadOnly {
		return "", stateErr(StateViewOnly, 0)
	}
	token := randomToken()
	s.mu.Lock()
	s.dropOldestPending(v.key())
	if len(s.tokens) >= maxPending {
		s.mu.Unlock()
		return "", stateErr(StateBusy, 0)
	}
	s.tokens[hashKey(token)] = &pending{
		grant: grant{session: a.ID, cport: a.UICPort, pport: a.UIPort, gen: appGen, viewer: v.key(), deviceID: v.DeviceID,
			host: host, uiOrigin: u.Scheme + "://" + u.Host, ancestor: u.Scheme + "://" + u.Host, secure: u.Scheme == "https"},
		path: cleanPath(path), exp: time.Now().Add(tokenTTL),
	}
	s.mu.Unlock()
	link := url.URL{Scheme: u.Scheme, Host: net.JoinHostPort(host, itoa(a.UIPort)), Path: EnterPath,
		RawQuery: url.Values{"t": {token}}.Encode()}
	return link.String(), nil
}

// appOrigin is the public origin of one of the app's ports for a grant.
func appOrigin(g *grant, port int) string {
	scheme := "http://"
	if g.secure {
		scheme = "https://"
	}
	return scheme + net.JoinHostPort(g.host, itoa(port))
}

// appGrants turns an opened app link into its two grants.
func (s *Service) appGrants(g grant) (ui, frames grant) {
	a := s.app()
	ui, frames = g, g
	frames.pport, frames.cport = a.FramesPort, a.FramesCPort
	frames.ancestor = appOrigin(&g, a.UIPort)
	return ui, frames
}

// appCrossSite is crossSite for the app's ports.
//
// The interface takes only what its own pages start: Sec-Fetch-Site must be
// same-origin, so a project's page on the frames port (same site, another
// origin) cannot reach it, not even with a navigation or an image. The one
// way in from elsewhere is Brine's frame opening /__brine/enter, which needs
// a one-time token, is answered before this check and moves on from the
// interface's own origin. A request without Sec-Fetch-Site is refused too,
// where browsers send it (HTTPS, loopback); on plain HTTP elsewhere, where
// they do not, Origin decides (see below).
// WebSockets must also carry the interface's own Origin; a browser that sends
// no Sec-Fetch-Site on the handshake is judged by that Origin alone.
//
// The frames: also what the interface started, which is the only other
// origin allowed to send an Origin; requests without one (navigations,
// images) are let through from the same site, since a frame's navigation
// carries none. Another host altogether never.
func (s *Service) appCrossSite(r *http.Request, frames bool) bool {
	if !frames {
		site, o := r.Header.Get("Sec-Fetch-Site"), r.Header.Get("Origin")
		if isUpgrade(r) {
			return o != originOf(r) || (site != "" && site != "same-origin")
		}
		if site == "" && !secureContext(r) {
			// Plain HTTP on the local network: browsers send no fetch
			// metadata there, so Origin decides. Reads without one or with
			// the interface's own; changes only with its own.
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				return o != "" && o != originOf(r)
			}
			return o != originOf(r)
		}
		if site != "same-origin" {
			return true
		}
		return o != "" && o != originOf(r)
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return true
	}
	o := r.Header.Get("Origin")
	if o == "" || o == originOf(r) {
		return false
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		return true
	}
	scheme := "http://"
	if r.TLS != nil {
		scheme = "https://"
	}
	return o != scheme+net.JoinHostPort(host, itoa(s.app().UIPort))
}

// appRewrite addresses the app: Host is its own address in the container,
// the browser's X-App headers go, the proxy's are set.
func (s *Service) appRewrite(pr *httputil.ProxyRequest, tg *target) {
	a := s.app()
	frames := tg.g.pport == a.FramesPort
	local := "127.0.0.1:" + itoa(tg.g.cport)
	pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", local, local
	stripAppHeaders(pr.Out.Header, a.HeaderPrefix)
	h := a.Headers
	if !frames && h.Secret != "" {
		pr.Out.Header.Set(h.Secret, a.Secret())
	}
	set := func(k, v string) {
		if k != "" {
			pr.Out.Header.Set(k, v)
		}
	}
	set(h.ParentOrigin, tg.g.uiOrigin)
	set(h.UIOrigin, appOrigin(tg.g, a.UIPort))
	set(h.PreviewOrigin, appOrigin(tg.g, a.FramesPort))
	// Forwarded headers would name Brine's side of the connection.
	for _, k := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
		pr.Out.Header.Del(k)
	}
	s.requestCookies(pr.Out, s.namespace(tg.pport, tg.g.gen))
}

// stripAppHeaders removes every header starting with prefix
// (case-insensitively), and any the Connection header would let through.
func stripAppHeaders(h http.Header, prefix string) {
	if prefix == "" {
		return
	}
	p := strings.ToLower(prefix)
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), p) {
			delete(h, k)
		}
	}
}

// appModify: the app's answer may be framed by its ancestors only.
func (s *Service) appModify(resp *http.Response, tg *target) error {
	h := resp.Header
	if loc := h.Get("Location"); loc != "" {
		h.Set("Location", rewriteLocation(loc, tg.g.cport))
	}
	s.responseCookies(h, s.namespace(tg.pport, tg.g.gen))
	for _, k := range []string{"Clear-Site-Data", "Strict-Transport-Security", "Alt-Svc", "Service-Worker-Allowed"} {
		h.Del(k)
	}
	stripAppHeaders(h, s.app().HeaderPrefix)
	h.Del("X-Frame-Options") // superseded by frame-ancestors below
	h.Add("Content-Security-Policy", "frame-ancestors "+tg.g.ancestors())
	return nil
}

// secureContext: where browsers send fetch metadata, HTTPS or a loopback
// host. Elsewhere (http://192.168.x.x) they send none.
func secureContext(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// isUpgrade: a WebSocket handshake (or another protocol upgrade).
func isUpgrade(r *http.Request) bool {
	if r.Header.Get("Upgrade") == "" {
		return false
	}
	for _, v := range r.Header.Values("Connection") {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), "upgrade") {
				return true
			}
		}
	}
	return false
}

// appPrivateFor reports whether r asks for the app's private path, however it
// is spelled: case, dots, doubled or encoded slashes.
func (s *Service) appPrivateFor(r *http.Request) bool {
	priv := strings.ToLower(s.app().Private)
	if priv == "" {
		return false
	}
	for _, raw := range []string{r.URL.Path, r.URL.RawPath, r.RequestURI} {
		if raw == "" {
			continue
		}
		p := raw
		if i := strings.IndexAny(p, "?#"); i >= 0 {
			p = p[:i]
		}
		for range 3 {
			u, err := url.PathUnescape(p)
			if err != nil || u == p {
				break
			}
			p = u
		}
		p = strings.ToLower(path.Clean("/" + strings.ReplaceAll(p, "\\", "/")))
		if p == priv || strings.HasPrefix(p, priv+"/") {
			return true
		}
	}
	return false
}

// DialApp opens a connection to the app's interface in its container, for
// Brine's own calls to it. It wakes the app; an *Error says why it cannot.
func (s *Service) DialApp(ctx context.Context) (net.Conn, error) {
	a := s.app()
	if a == nil {
		return nil, stateErr(StateUnavailable, 0)
	}
	x, err := s.appSession(ctx)
	if err != nil {
		return nil, err
	}
	return s.dial(ctx, x, a.UICPort)
}
