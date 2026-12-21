package fakebridge

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"
)

func zipNames(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return []string{"<bad zip>"}
	}
	var out []string
	for _, f := range zr.File {
		out = append(out, f.Name)
	}
	return out
}

// Window is what each side may send on a new stream before the other
// grants more (frame 4).
const Window = 256 << 10

// tunnel is Vicent's end of a project's tunnel: instead of listening on
// the ports, a test opens streams by hand (Stream).
type tunnel struct {
	ws    *websocket.Conn
	ctx   context.Context
	mu    sync.Mutex
	ports []int
	next  uint32
	conns map[uint32]*fstream
	shut  map[uint32]bool
	wmu   sync.Mutex
}

// fstream is one stream's flow, as Vicent keeps it: what came from Brine
// and was not read yet, and the windows.
type fstream struct {
	mu      sync.Mutex
	cond    *sync.Cond
	buf     bytes.Buffer
	closed  bool
	room    int  // what Brine may still send
	credit  int  // what Vicent may still send
	read    int  // read since the last grant
	overrun bool // Brine sent beyond the window
}

func newFstream() *fstream {
	f := &fstream{room: Window, credit: Window}
	f.cond = sync.NewCond(&f.mu)
	return f
}

func (f *fstream) end() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	f.cond.Broadcast()
}

func (s *Server) tunnel(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	p, ok := s.projects[r.PathValue("id")]
	s.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(32<<10 + 64) // as Vicent: a full data frame fits
	t := &tunnel{ws: ws, ctx: r.Context(), conns: map[uint32]*fstream{}, shut: map[uint32]bool{}}
	s.mu.Lock()
	p.tun = t
	s.mu.Unlock()
	defer ws.CloseNow()
	for {
		typ, msg, err := ws.Read(r.Context())
		if err != nil {
			t.mu.Lock()
			for _, c := range t.conns {
				c.end()
			}
			t.mu.Unlock()
			s.mu.Lock()
			if p.tun == t {
				p.tun = nil
			}
			s.mu.Unlock()
			return
		}
		if typ == websocket.MessageText {
			var m struct {
				Ports []int `json:"ports"`
			}
			if json.Unmarshal(msg, &m) == nil {
				t.mu.Lock()
				t.ports = m.Ports
				t.mu.Unlock()
			}
			continue
		}
		if len(msg) < 5 {
			continue
		}
		id := binary.BigEndian.Uint32(msg[1:5])
		t.mu.Lock()
		c := t.conns[id]
		if msg[0] == 3 {
			t.shut[id] = true
			delete(t.conns, id)
		}
		t.mu.Unlock()
		if c == nil {
			continue
		}
		// Never waits on a stream.
		switch msg[0] {
		case 2:
			c.mu.Lock()
			if len(msg)-5 > c.room {
				c.overrun, c.closed = true, true
			} else {
				c.room -= len(msg) - 5
				c.buf.Write(msg[5:])
			}
			c.mu.Unlock()
			c.cond.Broadcast()
		case 3:
			c.end()
		case 4:
			if len(msg) == 9 {
				c.mu.Lock()
				c.credit += int(binary.BigEndian.Uint32(msg[5:]))
				c.mu.Unlock()
				c.cond.Broadcast()
			}
		}
	}
}

// TunnelPorts is the list Brine sent for a project, and whether its
// tunnel is up.
func (s *Server) TunnelPorts(id string) ([]int, bool) {
	s.mu.Lock()
	p, ok := s.projects[id]
	var t *tunnel
	if ok {
		t = p.tun
	}
	s.mu.Unlock()
	if t == nil {
		return nil, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.ports), true
}

// Stream is one connection through the tunnel, as a program in Vicent's
// container would open it.
type Stream struct {
	t  *tunnel
	id uint32
	f  *fstream
}

func (t *tunnel) send(b []byte) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	ctx, cancel := context.WithTimeout(t.ctx, 5*time.Second)
	defer cancel()
	return t.ws.Write(ctx, websocket.MessageBinary, b)
}

// Stream opens a stream to port through a project's tunnel.
func (s *Server) Stream(id string, port int) (*Stream, error) {
	s.mu.Lock()
	p, ok := s.projects[id]
	var t *tunnel
	if ok {
		t = p.tun
	}
	s.mu.Unlock()
	if t == nil {
		return nil, errors.New("no tunnel")
	}
	fs := newFstream()
	t.mu.Lock()
	t.next++
	sid := t.next
	t.conns[sid] = fs
	t.mu.Unlock()
	f := make([]byte, 7)
	f[0] = 1
	binary.BigEndian.PutUint32(f[1:5], sid)
	binary.BigEndian.PutUint16(f[5:], uint16(port))
	if err := t.send(f); err != nil {
		return nil, err
	}
	return &Stream{t: t, id: sid, f: fs}, nil
}

// Write sends b in data frames of at most 32 KiB, waiting for Brine's
// window.
func (st *Stream) Write(b []byte) (int, error) {
	done := 0
	for len(b) > 0 {
		st.f.mu.Lock()
		for st.f.credit == 0 && !st.f.closed {
			st.f.cond.Wait()
		}
		if st.f.closed {
			st.f.mu.Unlock()
			return done, io.ErrClosedPipe
		}
		k := min(st.f.credit, 32<<10, len(b))
		st.f.credit -= k
		st.f.mu.Unlock()
		f := make([]byte, 5+k)
		f[0] = 2
		binary.BigEndian.PutUint32(f[1:5], st.id)
		copy(f[5:], b[:k])
		if err := st.t.send(f); err != nil {
			return done, err
		}
		done += k
		b = b[k:]
	}
	return done, nil
}

// Read reads what Brine sent, and grants Brine more as it goes.
func (st *Stream) Read(b []byte) (int, error) {
	f := st.f
	f.mu.Lock()
	for f.buf.Len() == 0 && !f.closed {
		f.cond.Wait()
	}
	if f.buf.Len() == 0 {
		f.mu.Unlock()
		return 0, io.EOF
	}
	n, _ := f.buf.Read(b)
	f.read += n
	g := 0
	if f.read >= Window/2 && !f.closed {
		g, f.read = f.read, 0
		f.room += g
	}
	f.mu.Unlock()
	if g > 0 {
		w := make([]byte, 9)
		w[0] = 4
		binary.BigEndian.PutUint32(w[1:5], st.id)
		binary.BigEndian.PutUint32(w[5:], uint32(g))
		_ = st.t.send(w)
	}
	return n, nil
}

// Overrun reports whether Brine sent beyond the window.
func (st *Stream) Overrun() bool {
	st.f.mu.Lock()
	defer st.f.mu.Unlock()
	return st.f.overrun
}

// Closed reports whether Brine closed the stream.
func (st *Stream) Closed() bool {
	st.t.mu.Lock()
	defer st.t.mu.Unlock()
	return st.t.shut[st.id]
}

// CloseTunnel ends a project's tunnel as Vicent does when the project
// closes.
func (s *Server) CloseTunnel(id string) {
	s.mu.Lock()
	p, ok := s.projects[id]
	var t *tunnel
	if ok {
		t = p.tun
	}
	s.mu.Unlock()
	if t != nil {
		_ = t.ws.Close(websocket.StatusNormalClosure, "project closed")
	}
}

var _ net.Conn = (*net.TCPConn)(nil)

// CutTunnel breaks a project's tunnel without a word, as a Vicent that
// restarts does.
func (s *Server) CutTunnel(id string) {
	s.mu.Lock()
	p, ok := s.projects[id]
	var t *tunnel
	if ok {
		t = p.tun
	}
	s.mu.Unlock()
	if t != nil {
		_ = t.ws.CloseNow()
	}
}
