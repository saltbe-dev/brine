package vicent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/LucasUltremare/brine/internal/store"
)

// The tunnel (contract v1.1, step 1): while a project is open in Vicent,
// the ports that listen in its session's container are reachable at the
// same ports inside Vicent's, so the copy talks to the session's own API
// and database. Brine opens it, never Vicent: a WebSocket from Brine's
// server to GET /api/brine/projects/{id}/tunnel.
//
// The frames (docs/vicent-tab.md, "The tunnel"):
//   - text, Brine → Vicent: {"ports":[…]}, the list, at the start and
//     whenever it changes. Vicent listens on them on its loopback.
//   - binary, both ways: kind (1 byte), stream (4 bytes, big-endian,
//     chosen by Vicent), payload.
//     1 open (Vicent → Brine): the port, 2 bytes. Brine dials it in that
//     session's container, or closes the stream at once.
//     2 data: up to 32 KiB.
//     3 close: either side; the stream is over.
//
// Brine dials only ports in the list it sent, only in that session's
// container (never another session, this computer or another address).
// The dev server's own port and Vicent's 7633 and 7634 are left out.

// Tunnel frame kinds.
const (
	tunOpen  = 1
	tunData  = 2
	tunClose = 3
)

// Tunnel limits.
const (
	TunnelMaxStreams = 64
	TunnelIdle       = 5 * time.Minute
	tunChunk         = 32 << 10
)

// TunnelHooks reach the session's container (internal/preview).
type TunnelHooks struct {
	// Ports lists the ports listening in the session's container.
	Ports func(ctx context.Context, x store.Session) ([]int, error)
	// Dial connects to port on the loopback of the session's container.
	Dial func(ctx context.Context, x store.Session, port int) (net.Conn, error)
}

type tunnel struct {
	project string
	link    string
	cancel  context.CancelFunc
	done    chan struct{}

	mu      sync.Mutex
	ports   []int
	streams map[uint32]*tstream
	up      bool
}

type tstream struct {
	conn net.Conn
	in   chan []byte
	done chan struct{}
	last time.Time
	once sync.Once
}

// TunnelState is what the UI shows of a tunnel.
type TunnelState struct {
	Up    bool  `json:"up"`
	Ports []int `json:"ports"`
}

// Tunnel says whether a project's tunnel is up, and its ports.
func (b *Bridge) Tunnel(project string) TunnelState {
	b.mu.Lock()
	t := b.tunnels[project]
	b.mu.Unlock()
	if t == nil {
		return TunnelState{Ports: []int{}}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return TunnelState{Up: t.up, Ports: slices.Clone(t.ports)}
}

// tunnelPorts is the list for a session: what listens, minus the dev
// server's own port and Vicent's.
func (b *Bridge) tunnelPorts(ctx context.Context, x store.Session, devPort int) []int {
	if b.Tunnels.Ports == nil {
		return []int{}
	}
	ps, err := b.Tunnels.Ports(ctx, x)
	if err != nil {
		return []int{}
	}
	out := []int{}
	for _, p := range ps {
		if p < 1 || p > 65535 || p == devPort || p == UIPort || p == FramesPort || slices.Contains(out, p) {
			continue
		}
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// startTunnel opens (or keeps) the tunnel of a link's project.
func (b *Bridge) startTunnel(l Link) {
	if b.Tunnels.Dial == nil || l.Project == "" {
		return
	}
	b.mu.Lock()
	if b.tunnels == nil {
		b.tunnels = map[string]*tunnel{}
	}
	if t := b.tunnels[l.Project]; t != nil {
		if t.link == l.ID {
			b.mu.Unlock()
			return
		}
		t.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &tunnel{project: l.Project, link: l.ID, cancel: cancel, done: make(chan struct{}), streams: map[uint32]*tstream{}}
	b.tunnels[l.Project] = t
	b.mu.Unlock()
	go func() {
		defer close(t.done)
		b.runTunnel(ctx, t)
		b.mu.Lock()
		if b.tunnels[l.Project] == t {
			delete(b.tunnels, l.Project)
		}
		b.mu.Unlock()
	}()
}

// StopTunnel closes a project's tunnel and waits for it.
func (b *Bridge) StopTunnel(project string) {
	b.mu.Lock()
	t := b.tunnels[project]
	b.mu.Unlock()
	if t != nil {
		t.cancel()
		<-t.done
	}
}

// errTunnelEnd: the tunnel must not come back (the project closed, the
// session stopped, the link moved on).
var errTunnelEnd = errors.New("tunnel over")

// runTunnel keeps the tunnel up while it should be, connecting again after
// a cut. It never wakes Vicent: it waits for it to be ready.
func (b *Bridge) runTunnel(ctx context.Context, t *tunnel) {
	for attempt := 0; ctx.Err() == nil; attempt++ {
		err := b.tunnelOnce(ctx, t)
		if errors.Is(err, errTunnelEnd) || ctx.Err() != nil {
			return
		}
		wait := min(time.Duration(attempt+1)*time.Second, 15*time.Second)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// still reports whether the tunnel should stay: the link is the project's,
// and its session runs.
func (b *Bridge) stillLinked(ctx context.Context, t *tunnel) (Link, store.Session, bool) {
	l, ok := b.LinkFor(ctx, t.project)
	if !ok || l.ID != t.link {
		return l, store.Session{}, false
	}
	x, err := b.Sessions.Get(ctx, l.Session)
	if err != nil || x.Status != store.StatusRunning {
		return l, x, false
	}
	return l, x, true
}

func (b *Bridge) tunnelOnce(ctx context.Context, t *tunnel) error {
	l, x, ok := b.stillLinked(ctx, t)
	if !ok {
		return errTunnelEnd
	}
	if b.M.getState() != StateReady {
		return errors.New("Vicent is not ready")
	}
	c := b.client()
	hdr := http.Header{}
	hdr.Set("X-Vicent-Embed", b.M.Secret())
	ws, resp, err := websocket.Dial(ctx, "ws://127.0.0.1:7633/api/brine/projects/"+t.project+"/tunnel", &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return c.dial(ctx) }}},
		HTTPHeader: hdr, Host: "127.0.0.1:7633",
	})
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone) {
			return errTunnelEnd // an older Vicent, or the project closed
		}
		return err
	}
	ws.SetReadLimit(tunChunk + 64)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer ws.CloseNow()
	defer t.closeAll()
	var wmu sync.Mutex
	send := func(typ websocket.MessageType, p []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		wctx, wcancel := context.WithTimeout(ctx, 30*time.Second)
		defer wcancel()
		return ws.Write(wctx, typ, p)
	}
	sendPorts := func(ports []int) error {
		bs, _ := json.Marshal(map[string][]int{"ports": ports})
		return send(websocket.MessageText, bs)
	}
	ports := b.tunnelPorts(ctx, x, l.DevPort)
	t.setPorts(ports, true)
	defer t.setPorts(nil, false)
	if err := sendPorts(ports); err != nil {
		return err
	}
	b.sendSettings(ctx, l)
	// The list, the session and the link, every few seconds; idle streams.
	go func() {
		tick := time.NewTicker(b.tunnelEvery())
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			l, x, ok := b.stillLinked(ctx, t)
			if !ok {
				_ = ws.Close(websocket.StatusNormalClosure, "the link ended")
				cancel()
				return
			}
			if now := b.tunnelPorts(ctx, x, l.DevPort); !slices.Equal(now, t.getPorts()) {
				t.setPorts(now, true)
				_ = sendPorts(now)
			}
			t.closeIdle(func(id uint32) { _ = send(websocket.MessageBinary, frame(tunClose, id, nil)) })
		}
	}()
	for {
		typ, msg, err := ws.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return errTunnelEnd // Vicent closed the project
			}
			if ctx.Err() != nil {
				if _, _, ok := b.stillLinked(context.Background(), t); !ok {
					return errTunnelEnd
				}
			}
			return err
		}
		if typ != websocket.MessageBinary || len(msg) < 5 {
			continue
		}
		kind, id, payload := msg[0], binary.BigEndian.Uint32(msg[1:5]), msg[5:]
		switch kind {
		case tunOpen:
			if len(payload) != 2 {
				_ = send(websocket.MessageBinary, frame(tunClose, id, nil))
				continue
			}
			port := int(binary.BigEndian.Uint16(payload))
			b.openStream(ctx, t, x, id, port, send)
		case tunData:
			if s := t.stream(id); s != nil {
				select {
				case s.in <- slices.Clone(payload):
				case <-s.done:
				default:
					// A stream that does not drain must not hold up the others.
					t.drop(id)
					_ = send(websocket.MessageBinary, frame(tunClose, id, nil))
				}
			}
		case tunClose:
			t.drop(id)
		}
	}
}

func (b *Bridge) tunnelEvery() time.Duration {
	if b.TunnelEvery > 0 {
		return b.TunnelEvery
	}
	return 5 * time.Second
}

func frame(kind byte, id uint32, payload []byte) []byte {
	out := make([]byte, 5+len(payload))
	out[0] = kind
	binary.BigEndian.PutUint32(out[1:5], id)
	copy(out[5:], payload)
	return out
}

// openStream checks the port, registers the stream at once (data may
// follow before the dial ends: it waits in the stream's queue), then dials
// the port in the session's container and pipes it.
func (b *Bridge) openStream(ctx context.Context, t *tunnel, x store.Session, id uint32, port int, send func(websocket.MessageType, []byte) error) {
	refuse := func() { _ = send(websocket.MessageBinary, frame(tunClose, id, nil)) }
	s := &tstream{in: make(chan []byte, 64), done: make(chan struct{}), last: time.Now()}
	t.mu.Lock()
	listed := slices.Contains(t.ports, port)
	_, taken := t.streams[id]
	full := len(t.streams) >= TunnelMaxStreams
	if listed && !taken && !full {
		t.streams[id] = s
	}
	t.mu.Unlock()
	if !listed || taken || full {
		refuse()
		return
	}
	go func() {
		dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		conn, err := b.Tunnels.Dial(dctx, x, port)
		cancel()
		if err != nil {
			if t.drop(id) {
				refuse()
			}
			return
		}
		t.mu.Lock()
		if t.streams[id] != s {
			t.mu.Unlock()
			conn.Close()
			return
		}
		s.conn = conn
		t.mu.Unlock()
		b.pipeStream(t, s, id, conn, send, refuse)
	}()
}

func (b *Bridge) pipeStream(t *tunnel, s *tstream, id uint32, conn net.Conn, send func(websocket.MessageType, []byte) error, refuse func()) {
	// Vicent → the session.
	go func() {
		for {
			select {
			case p := <-s.in:
				t.touch(s)
				if _, err := conn.Write(p); err != nil {
					conn.Close()
					return
				}
			case <-s.done:
				return
			}
		}
	}()
	// The session → Vicent.
	buf := make([]byte, tunChunk)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			t.touch(s)
			if send(websocket.MessageBinary, frame(tunData, id, buf[:n])) != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	if t.drop(id) {
		refuse()
	}
}

func (t *tunnel) stream(id uint32) *tstream {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.streams[id]
}

func (t *tunnel) touch(s *tstream) {
	t.mu.Lock()
	s.last = time.Now()
	t.mu.Unlock()
}

// drop ends a stream; it reports whether it was still open.
func (t *tunnel) drop(id uint32) bool {
	t.mu.Lock()
	s := t.streams[id]
	delete(t.streams, id)
	t.mu.Unlock()
	if s == nil {
		return false
	}
	s.once.Do(func() {
		close(s.done)
		t.mu.Lock()
		c := s.conn
		t.mu.Unlock()
		if c != nil {
			c.Close()
		}
	})
	return true
}

func (t *tunnel) closeAll() {
	t.mu.Lock()
	ids := make([]uint32, 0, len(t.streams))
	for id := range t.streams {
		ids = append(ids, id)
	}
	t.mu.Unlock()
	for _, id := range ids {
		t.drop(id)
	}
}

func (t *tunnel) closeIdle(tell func(uint32)) {
	t.mu.Lock()
	var idle []uint32
	for id, s := range t.streams {
		if time.Since(s.last) > TunnelIdle {
			idle = append(idle, id)
		}
	}
	t.mu.Unlock()
	for _, id := range idle {
		if t.drop(id) {
			tell(id)
		}
	}
}

func (t *tunnel) setPorts(p []int, up bool) {
	t.mu.Lock()
	t.ports, t.up = p, up
	t.mu.Unlock()
}

func (t *tunnel) getPorts() []int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.ports)
}

// StartTunnels opens the tunnels of the links whose session runs (after a
// restart of Brine). They wait for Vicent to be ready, and end when Vicent
// says the project is closed.
func (b *Bridge) StartTunnels(ctx context.Context) {
	b.linkMu.Lock()
	ls := b.links(ctx)
	b.linkMu.Unlock()
	for _, l := range ls {
		if x, err := b.Sessions.Get(ctx, l.Session); err == nil && x.Status == store.StatusRunning && time.Since(l.At) < 7*24*time.Hour {
			b.startTunnel(*l)
		}
	}
}
