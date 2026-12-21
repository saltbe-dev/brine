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

// tunnel is Vicent's end of a project's tunnel: instead of listening on
// the ports, a test opens streams by hand (Stream).
type tunnel struct {
	ws    *websocket.Conn
	ctx   context.Context
	mu    sync.Mutex
	ports []int
	next  uint32
	conns map[uint32]*io.PipeWriter
	shut  map[uint32]bool
	wmu   sync.Mutex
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
	t := &tunnel{ws: ws, ctx: r.Context(), conns: map[uint32]*io.PipeWriter{}, shut: map[uint32]bool{}}
	s.mu.Lock()
	p.tun = t
	s.mu.Unlock()
	defer ws.CloseNow()
	for {
		typ, msg, err := ws.Read(r.Context())
		if err != nil {
			t.mu.Lock()
			for _, c := range t.conns {
				c.Close()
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
		if msg[0] == 2 {
			_, _ = c.Write(msg[5:])
		} else if msg[0] == 3 {
			c.Close()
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
	r  *io.PipeReader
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
	r, w := io.Pipe()
	t.mu.Lock()
	t.next++
	sid := t.next
	t.conns[sid] = w
	t.mu.Unlock()
	f := make([]byte, 7)
	f[0] = 1
	binary.BigEndian.PutUint32(f[1:5], sid)
	binary.BigEndian.PutUint16(f[5:], uint16(port))
	if err := t.send(f); err != nil {
		return nil, err
	}
	return &Stream{t: t, id: sid, r: r}, nil
}

func (st *Stream) Write(b []byte) (int, error) {
	f := make([]byte, 5+len(b))
	f[0] = 2
	binary.BigEndian.PutUint32(f[1:5], st.id)
	copy(f[5:], b)
	return len(b), st.t.send(f)
}

func (st *Stream) Read(b []byte) (int, error) { return st.r.Read(b) }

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
