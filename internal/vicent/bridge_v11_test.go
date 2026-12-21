package vicent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/store"
)

// echoServer stands for a port in a session's container: it answers each
// line with its name.
func echoServer(t *testing.T, name string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				s := bufio.NewScanner(c)
				for s.Scan() {
					fmt.Fprintf(c, "%s:%s\n", name, s.Text())
				}
			}()
		}
	}()
	return l.Addr().String()
}

type portWorld struct {
	mu     sync.Mutex
	listen map[string][]int  // session -> ports listening
	addr   map[string]string // "session:port" -> where it really is
	dialed []string          // "session:port" Brine dialled
}

func (w *portWorld) hooks() TunnelHooks {
	return TunnelHooks{
		Ports: func(_ context.Context, x store.Session) ([]int, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			return slices.Clone(w.listen[x.ID]), nil
		},
		Dial: func(ctx context.Context, x store.Session, port int) (net.Conn, error) {
			k := fmt.Sprintf("%s:%d", x.ID, port)
			w.mu.Lock()
			w.dialed = append(w.dialed, k)
			a := w.addr[k]
			w.mu.Unlock()
			if a == "" {
				return nil, errors.New("refused")
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", a)
		},
	}
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if f() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

// Contract v1.1: the tunnel to the session's own backend, the app's
// settings, stills.
func TestBridgeScreenAlwaysOpens(t *testing.T) {
	ctx := context.Background()
	h := newBridgeHarness(t)
	var logs bytes.Buffer
	h.b.Log = slog.New(slog.NewTextHandler(&logs, nil))
	var evMu sync.Mutex
	var events bytes.Buffer
	h.b.Publish = func(typ string, d any) {
		b, _ := json.Marshal(d)
		evMu.Lock()
		fmt.Fprintf(&events, "%s %s\n", typ, b)
		evMu.Unlock()
	}
	h.session("web")
	h.session("other")
	w := &portWorld{
		listen: map[string][]int{"web": {5173, 8000, 5432, 7633}, "other": {9999}},
		addr:   map[string]string{"web:8000": echoServer(t, "web-api"), "web:5432": echoServer(t, "web-db"), "other:9999": echoServer(t, "other"), "web:5173": echoServer(t, "dev")},
	}
	h.b.Tunnels, h.b.TunnelEvery = w.hooks(), 50*time.Millisecond

	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Port: 5173, Paths: []string{"/login", "/"}, Settings: "yes", By: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if !o.Server || o.Stills != 2 {
		t.Fatalf("opened %+v", o)
	}
	p, _ := h.v.Project(o.Project)
	if !slices.Equal(p.Stills, []string{"0.png", "0-phone.png", "1.png", "1-phone.png", "paths.json"}) {
		t.Fatalf("stills %q", p.Stills)
	}

	// The list: what listens, but the dev server's port and Vicent's.
	eventually(t, "the tunnel's ports", func() bool {
		ps, up := h.v.TunnelPorts(o.Project)
		return up && slices.Equal(ps, []int{5432, 8000})
	})
	// The settings arrive once the tunnel is up.
	eventually(t, "the settings", func() bool {
		p, _ := h.v.Project(o.Project)
		return p.Env["API_KEY"] == "very-secret"
	})

	st, err := h.v.Stream(o.Project, 8000)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(st, "hello\n")
	line, err := bufio.NewReader(st).ReadString('\n')
	if err != nil || line != "web-api:hello\n" {
		t.Fatalf("through the tunnel: %q %v", line, err)
	}

	// Another session's port, the dev server's, Vicent's own, the host's
	// ssh: refused at once, never dialled.
	for _, port := range []int{9999, 5173, 7633, 22} {
		s, err := h.v.Stream(o.Project, port)
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, fmt.Sprintf("port %d refused", port), s.Closed)
	}
	w.mu.Lock()
	for _, d := range w.dialed {
		if d != "web:8000" {
			t.Errorf("Brine dialled %s", d)
		}
	}
	w.mu.Unlock()

	// A new server in the session joins the list.
	w.mu.Lock()
	w.listen["web"] = append(w.listen["web"], 3001)
	w.mu.Unlock()
	eventually(t, "the list updated", func() bool {
		ps, _ := h.v.TunnelPorts(o.Project)
		return slices.Equal(ps, []int{3001, 5432, 8000})
	})

	// Taking the settings back.
	if err := h.b.SetSettings(ctx, o.Project, false, "owner"); err != nil {
		t.Fatal(err)
	}
	if p, _ := h.v.Project(o.Project); len(p.Env) != 0 {
		t.Fatalf("settings kept: %d", len(p.Env))
	}

	// Vicent closes the project: the tunnel ends and stays down.
	h.v.CloseTunnel(o.Project)
	eventually(t, "the tunnel down", func() bool { return !h.b.Tunnel(o.Project).Up })
	time.Sleep(300 * time.Millisecond)
	if _, up := h.v.TunnelPorts(o.Project); up {
		t.Fatal("the tunnel came back after the project closed")
	}

	// Opened again; then the session stops: the tunnel ends.
	if _, err := h.b.Open(ctx, OpenRequest{Session: "web", Port: 5173, Replace: true, By: "owner"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the tunnel again", func() bool { _, up := h.v.TunnelPorts(o.Project); return up })
	h.ss.mu.Lock()
	h.ss.status["web"] = store.StatusStopped
	h.ss.mu.Unlock()
	eventually(t, "the tunnel closed with the session", func() bool { _, up := h.v.TunnelPorts(o.Project); return !up })
	h.b.StopTunnel(o.Project)

	// The values never in a log, an event, the audit or an error.
	evMu.Lock()
	all := logs.String() + events.String()
	evMu.Unlock()
	for _, e := range h.audit {
		all += e.Action + e.Detail + e.Outcome + e.Target
	}
	if strings.Contains(all, "very-secret") {
		t.Fatalf("a value leaked: %s", all)
	}
	if !strings.Contains(events.String(), `"step":"tunnel"`) {
		t.Error("no tunnel step")
	}
}

// Without a server in the session, the screen opens all the same: no
// stills, and the person is offered to start it.
func TestBridgeNoServerStillOpens(t *testing.T) {
	ctx := context.Background()
	h := newBridgeHarness(t)
	h.session("web")
	w := &portWorld{listen: map[string][]int{}, addr: map[string]string{}}
	h.b.Tunnels, h.b.TunnelEvery = w.hooks(), 50*time.Millisecond
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Paths: []string{"/"}, Settings: "no"})
	if err != nil || o.Server || o.Stills != 0 {
		t.Fatalf("%+v %v", o, err)
	}
	if err := h.b.StartServer(ctx, o.Project, "owner"); err != nil || len(h.ss.told) != 1 || !strings.Contains(h.ss.told[0], "web server") {
		t.Fatalf("start server: %v %q", err, h.ss.told)
	}
	h.b.StopTunnel(o.Project)
	_ = io.EOF
}
