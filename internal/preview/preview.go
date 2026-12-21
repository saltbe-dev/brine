// Package preview shows a session's web server (a dev server such as Vite)
// in the browser, next to its terminal.
//
// Design:
//
//   - No container port is published. Each TCP connection to the site is one
//     `exec -i brine-launch dial --port N` in the session's container, which
//     joins its stdin/stdout to 127.0.0.1:N (then [::1]:N). An http.Transport
//     per session keeps those connections alive for reuse; a limit per session
//     and in total bounds the processes. `brine-launch ports` lists the ports.
//   - The site is untrusted code, so it is served from its own origin: a port
//     of a small pool (one per session, so sessions are isolated from each
//     other as well as from the UI), on the same host names as the UI except a
//     Cloudflare Tunnel. A port given to another session gets a new generation:
//     every grant of the old one stops working.
//   - Access: the UI asks the API for a link with a single-use token valid for
//     a minute, bound to the session, the container port, the preview port and
//     the device. /__brine/enter trades it for an HttpOnly cookie and removes
//     it from the address. Every request then checks that cookie and the
//     device's own Brine cookie (cookies are shared between the ports of a
//     host), so a revoked device loses the preview at once.
//   - Neither cookie ever reaches the site, and the site cannot set them. The
//     site gets only the cookies it set itself (cookies.go): not those of
//     other sessions' sites or of other services on the same host name.
//   - Every failure is a page that says what to do and retries by itself.
package preview

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/LucasUltremare/brine/internal/store"
)

// Viewer is who asks: the owner on this computer or a paired device.
type Viewer struct {
	DeviceID string
	Owner    bool
	ReadOnly bool
}

func (v Viewer) key() string {
	if v.Owner {
		return "owner"
	}
	return "device:" + v.DeviceID
}

// Config wires the service.
type Config struct {
	// Ports is the pool of preview ports that are listening.
	Ports []int
	// Lookup returns a session by id.
	Lookup func(ctx context.Context, id string) (store.Session, error)
	// Command is env.OCI.ExecCommand: argv in a container, stdin attached.
	Command func(container string, argv []string) (bin string, args, env []string, err error)
	// Identify reads the caller's Brine cookie on a preview port.
	Identify func(r *http.Request) (Viewer, bool)
	// Revoked is closed when a device is revoked (nil: never).
	Revoked func(deviceID string) <-chan struct{}
	// ViewersAllowed says whether view-only devices may open previews.
	ViewersAllowed func(ctx context.Context) bool
	// HostOK reports whether a host name (no port) may serve previews.
	HostOK func(hostname string) bool
	// UIOrigin is the exact origin of Brine's UI for the scheme and host
	// name r came on ("http://127.0.0.1:7433"), or "" when unknown. Pages
	// that answer without a grant may be framed by it, and by nothing else.
	UIOrigin func(r *http.Request) string
	// App is the app shown on two ports of its own (app.go; nil: none).
	App *App
	Log *slog.Logger
}

// States of a preview. The UI shows a message for each (ui/src/lib/preview.ts).
const (
	StateOK          = "ok"
	StateNoServer    = "no-server"       // nothing listens in the container
	StatePortClosed  = "port-closed"     // the chosen port stopped listening
	StateStarting    = "starting"        // the server accepted but has not answered
	StateSessionOff  = "session-off"     // the session is paused or stopped
	StateCreating    = "creating"        // the session is starting
	StateRestarting  = "restarting"      // the container is not running right now
	StateLost        = "lost"            // the container runtime failed
	StateOldImage    = "old-image"       // the launcher predates the preview
	StateBusy        = "busy"            // too many connections at once
	StateExpired     = "expired"         // no valid preview cookie: open it again
	StateFrameDenied = "frame-refused"   // the site does not allow being framed
	StateNoPort      = "no-preview-port" // every preview port is in use
	StateViewOnly    = "view-only"       // this device may not open previews
	StateUnavailable = "unavailable"     // this address cannot serve previews
)

// Error is a preview failure with its state.
type Error struct {
	State string
	Port  int
	Ports []Listener
	Msg   string
}

func (e *Error) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	return message(e.State, e.Port, "en")
}

func stateErr(state string, port int) *Error { return &Error{State: state, Port: port} }

// Listener is a port a web server listens on in the container.
type Listener struct {
	Port    int    `json:"port"`
	Process string `json:"process,omitempty"`
	// Dir is the server's folder in the project ("." the root; "" unknown).
	Dir string `json:"dir,omitempty"`
}

// Service runs previews.
type Service struct {
	cfg    Config
	pool   *pool
	limits limits

	cookieMu    sync.Mutex
	cookies     map[string]keptCookies // CookiesFor
	mu          sync.Mutex
	tokens      map[string]*pending // sha256(token) -> pending entry
	grants      map[string]*grant   // sha256(cookie) -> grant
	transports  map[string]*http.Transport
	portsCache  map[string]cachedPorts
	ids         map[string]idCache
	audited     map[string]time.Time
	salt        string      // this run's: cookie namespaces differ from the last run's
	siteCookies cookieNames // names of cookies sites set readable, per namespace
	oldImage    sync.Map    // container name -> true

	stop chan struct{}
}

type cachedPorts struct {
	at    time.Time
	ports []Listener
	err   error
}

// New starts the service.
func New(cfg Config) *Service {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	s := &Service{cfg: cfg, pool: newPool(cfg.Ports), tokens: map[string]*pending{}, grants: map[string]*grant{},
		transports: map[string]*http.Transport{}, portsCache: map[string]cachedPorts{}, ids: map[string]idCache{},
		audited: map[string]time.Time{}, salt: randomToken(),
		stop: make(chan struct{})}
	go s.janitor()
	return s
}

// Close ends the service's background work and pooled connections.
func (s *Service) Close() {
	select {
	case <-s.stop:
		return
	default:
		close(s.stop)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, t := range s.transports {
		t.CloseIdleConnections()
		delete(s.transports, id)
	}
}

// Ports is the pool.
func (s *Service) Ports() []int { return append([]int(nil), s.pool.ports...) }

// janitor drops expired tokens and grants, and the pooled connections of
// sessions that stopped running.
func (s *Service) janitor() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
		}
		func() {
			defer s.survive("janitor", nil)
			s.sweep(context.Background(), time.Now())
		}()
	}
}

func (s *Service) sweep(ctx context.Context, now time.Time) {
	s.mu.Lock()
	for k, p := range s.tokens {
		if now.After(p.exp) {
			delete(s.tokens, k)
		}
	}
	for k, g := range s.grants {
		if now.Sub(g.last) > grantIdle {
			delete(s.grants, k)
		}
	}
	ids := make([]string, 0, len(s.transports))
	for id := range s.transports {
		ids = append(ids, id)
	}
	keep := map[string]bool{}
	if a := s.app(); a != nil {
		keep[s.namespace(a.UIPort, appGen)] = true
		keep[s.namespace(a.FramesPort, appGen)] = true
	}
	for _, port := range s.pool.ports {
		if _, gen, ok := s.pool.owner(port); ok {
			keep[s.namespace(port, gen)] = true
		}
	}
	s.siteCookies.forget(keep)
	for k, t := range s.audited {
		if now.Sub(t) > auditEvery {
			delete(s.audited, k)
		}
	}
	for k, c := range s.ids {
		if now.Sub(c.at) > identityCache {
			delete(s.ids, k)
		}
	}
	s.mu.Unlock()
	for _, id := range ids {
		if s.isApp(id) {
			continue // its manager says when it is gone; idle connections time out
		}
		if x, err := s.cfg.Lookup(ctx, id); err != nil || x.Status != store.StatusRunning {
			s.dropTransport(id)
		}
	}
}

func (s *Service) dropTransport(id string) {
	s.mu.Lock()
	t := s.transports[id]
	delete(s.transports, id)
	s.mu.Unlock()
	if t != nil {
		t.CloseIdleConnections()
	}
}

// running checks the session and turns its status into a state.
func (s *Service) running(ctx context.Context, id string) (store.Session, error) {
	if s.isApp(id) {
		return s.appSession(ctx)
	}
	x, err := s.cfg.Lookup(ctx, id)
	if err != nil {
		return x, err
	}
	switch x.Status {
	case store.StatusRunning:
		return x, nil
	case store.StatusCreating:
		return x, stateErr(StateCreating, 0)
	default:
		return x, stateErr(StateSessionOff, 0)
	}
}

func validPort(p int) bool { return p >= 1 && p <= 65535 }

// Info is what the session's Preview tab shows before it opens a page.
type Info struct {
	State string     `json:"state"`
	Ports []Listener `json:"ports"`
	// Message explains a state other than ok, in English (the UI has its own texts).
	Message string `json:"message,omitempty"`
}

// Info lists the session's ports, or says why there is no preview.
func (s *Service) Info(ctx context.Context, id string, v Viewer, hostname string) (Info, error) {
	if e := s.allowed(ctx, v, hostname); e != nil {
		return infoOf(e), nil
	}
	x, err := s.running(ctx, id)
	if err != nil {
		var pe *Error
		if errors.As(err, &pe) {
			return infoOf(pe), nil
		}
		return Info{}, err
	}
	ports, err := s.ListPorts(ctx, x)
	if err != nil {
		var pe *Error
		if errors.As(err, &pe) {
			return infoOf(pe), nil
		}
		return Info{}, err
	}
	if len(ports) == 0 {
		return infoOf(stateErr(StateNoServer, 0)), nil
	}
	return Info{State: StateOK, Ports: ports}, nil
}

func infoOf(e *Error) Info {
	ports := e.Ports
	if ports == nil {
		ports = []Listener{}
	}
	return Info{State: e.State, Ports: ports, Message: e.Error()}
}

func (s *Service) allowed(ctx context.Context, v Viewer, hostname string) *Error {
	if len(s.pool.ports) == 0 || s.cfg.HostOK == nil || !s.cfg.HostOK(hostname) {
		return stateErr(StateUnavailable, 0)
	}
	if v.ReadOnly && (s.cfg.ViewersAllowed == nil || !s.cfg.ViewersAllowed(ctx)) {
		return stateErr(StateViewOnly, 0)
	}
	return nil
}

func itoa(n int) string { return strconv.Itoa(n) }
