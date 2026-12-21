package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/LucasUltremare/brine/internal/api"
	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/netx"
	"github.com/LucasUltremare/brine/internal/preview"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

// minPreviewPorts is the smallest pool; it also covers --max-active.
const minPreviewPorts = 16

// previewSetup is the preview of sessions' web servers (internal/preview):
// its service and the loopback servers of its ports.
type previewSetup struct {
	svc     *preview.Service
	app     *preview.App // Vicent's ports (nil: off)
	servers []*http.Server
	net     atomic.Pointer[netx.Manager] // set once the network manager exists
}

// startPreview listens on the preview ports of host (from first, one per
// active session at least) and starts the service. spec "off" disables it.
func startPreview(spec, host string, app *preview.App, m *session.Manager, be env.Backend, st *store.Store, auth *api.Auth, log *slog.Logger) (*previewSetup, error) {
	p := &previewSetup{}
	if spec == "off" || spec == "" {
		return p, nil
	}
	first, err := strconv.Atoi(spec)
	if err != nil || first < 1024 || first > 65000 {
		return nil, fmt.Errorf("--preview-ports: want the first port (1024 to 65000) or off, got %q", spec)
	}
	ec, ok := be.(interface {
		ExecCommand(name string, argv []string) (string, []string, []string, error)
	})
	if !ok {
		log.Warn("preview is off: this container runtime cannot stream an exec")
		return p, nil
	}
	n := max(minPreviewPorts, m.MaxActive())
	var ports []int
	var lns []net.Listener
	for port := first; port < first+n && port <= 65535; port++ {
		l, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			log.Warn("preview port unavailable", "port", port, "err", err)
			continue
		}
		ports, lns = append(ports, port), append(lns, l)
	}
	if app != nil {
		// Vicent's two ports listen whether or not it is installed: it can
		// be installed while Brine runs. They answer nothing without a grant.
		var al []net.Listener
		for _, port := range []int{app.UIPort, app.FramesPort} {
			l, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
			if err != nil {
				log.Warn("the Vicent tab is off: its port is in use", "port", port, "err", err)
				for _, x := range al {
					x.Close()
				}
				al, app = nil, nil
				break
			}
			al = append(al, l)
		}
		lns = append(lns, al...)
		p.app = app
	}
	if len(ports) < m.MaxActive() {
		log.Warn("fewer preview ports than active sessions: some previews will wait for a free port", "ports", len(ports), "max_active", m.MaxActive())
	}
	p.svc = preview.New(preview.Config{
		Ports: ports,
		Lookup: func(ctx context.Context, id string) (store.Session, error) {
			return st.Session(ctx, id)
		},
		Command:  ec.ExecCommand,
		Identify: auth.PreviewIdentity,
		Revoked:  auth.Revoked,
		ViewersAllowed: func(ctx context.Context) bool {
			return api.PreviewViewers(ctx, st)
		},
		HostOK:   p.hostOK,
		UIOrigin: p.uiOrigin,
		App:      p.app,
		Log:      log,
	})
	for _, l := range lns {
		srv := &http.Server{Handler: p.svc, ReadHeaderTimeout: 10 * time.Second}
		go func() { _ = srv.Serve(l) }()
		p.servers = append(p.servers, srv)
	}
	log.Info("preview ports", "first", first, "count", len(ports))
	return p, nil
}

// hostOK: loopback, and the LAN and tailnet names; never the tunnel's.
func (p *previewSetup) hostOK(h string) bool {
	switch h {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	nm := p.net.Load()
	if nm == nil {
		return false
	}
	for _, x := range nm.PreviewHosts() {
		if strings.EqualFold(x, h) {
			return true
		}
	}
	return false
}

// uiOrigin is the exact origin of the UI for the scheme and host name r came
// on: what the preview's own pages may be framed by. Never the tunnel's.
func (p *previewSetup) uiOrigin(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.Host)
	if err != nil || !p.hostOK(h) {
		return ""
	}
	nm := p.net.Load()
	if nm == nil {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return uiOriginFor(nm.Addresses(), scheme, h)
}

func uiOriginFor(addrs []netx.Address, scheme, h string) string {
	lh := strings.ToLower(h)
	for _, a := range addrs {
		u, err := url.Parse(a.URL)
		if err != nil || a.Kind == "tunnel" || u.Scheme != scheme {
			continue
		}
		uh := strings.ToLower(u.Hostname())
		match := uh == lh ||
			(a.Kind == "local" && (lh == "localhost" || lh == "::1" || lh == "127.0.0.1")) ||
			// MagicDNS short name, over plain HTTP.
			(a.Kind == "tailscale" && !strings.Contains(lh, ".") && strings.HasPrefix(uh, lh+"."))
		if !match {
			continue
		}
		if u.Port() == "" {
			return scheme + "://" + bracket(h)
		}
		return scheme + "://" + net.JoinHostPort(h, u.Port())
	}
	return ""
}

func bracket(h string) string {
	if strings.Contains(h, ":") {
		return "[" + h + "]"
	}
	return h
}

// frames are the preview origins a UI page at r may frame.
func (p *previewSetup) frames(r *http.Request) []string {
	if p.svc == nil {
		return nil
	}
	h, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		h = r.Host
	}
	if !p.hostOK(h) {
		return nil
	}
	scheme := "http://"
	if r.TLS != nil {
		scheme = "https://"
	}
	var out []string
	for _, port := range p.svc.Ports() {
		out = append(out, scheme+net.JoinHostPort(h, strconv.Itoa(port)))
	}
	// Vicent's interface; its frames are framed by the interface, not the UI.
	if p.app != nil {
		out = append(out, scheme+net.JoinHostPort(h, strconv.Itoa(p.app.UIPort)))
	}
	return out
}

// ports are every port the preview handler serves, Vicent's included.
func (p *previewSetup) ports() []int {
	if p.svc == nil {
		return nil
	}
	out := p.svc.Ports()
	if p.app != nil {
		out = append(out, p.app.UIPort, p.app.FramesPort)
	}
	return out
}

func (p *previewSetup) handler() http.Handler {
	if p.svc == nil {
		return nil
	}
	return p.svc
}

func (p *previewSetup) close() {
	for _, s := range p.servers {
		_ = s.Close()
	}
	if p.svc != nil {
		p.svc.Close()
	}
}
