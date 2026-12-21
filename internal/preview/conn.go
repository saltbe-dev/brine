package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/LucasUltremare/brine/internal/store"
)

// Process limits: each connection to a site is one exec process.
const (
	MaxConnsPerSession = 12
	MaxConnsTotal      = 64
)

// Exit codes of `brine-launch dial`. Must match cmd/brine-launch/preview.go.
const (
	exitUsage    = 2 // a launcher without the command
	exitRefused  = 3
	exitInternal = 4
)

var (
	// handshake bounds the wait for dial's ready byte (exec can be slow
	// with Docker Desktop's VM).
	handshake = 10 * time.Second
	// limitWait is how long a connection waits for a free slot.
	limitWait = 10 * time.Second
	// portsTimeout bounds `brine-launch ports`.
	portsTimeout = 10 * time.Second
	portsTTL     = time.Second
)

type limits struct {
	mu    sync.Mutex
	per   map[string]int
	total int
	free  chan struct{} // closed and replaced on every release
}

func (l *limits) acquire(ctx context.Context, id string, per int) (func(), error) {
	deadline := time.NewTimer(limitWait)
	defer deadline.Stop()
	for {
		l.mu.Lock()
		if l.per == nil {
			l.per, l.free = map[string]int{}, make(chan struct{})
		}
		if l.per[id] < per && l.total < MaxConnsTotal {
			l.per[id]++
			l.total++
			l.mu.Unlock()
			var once sync.Once
			return func() { once.Do(func() { l.release(id) }) }, nil
		}
		wait := l.free
		l.mu.Unlock()
		select {
		case <-wait:
		case <-deadline.C:
			return nil, stateErr(StateBusy, 0)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (l *limits) release(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.per[id]--
	l.total--
	if l.per[id] <= 0 {
		delete(l.per, id)
	}
	close(l.free)
	l.free = make(chan struct{})
}

func (l *limits) count(id string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.per[id]
}

// What `brine-launch ports` may answer: code in the container can replace
// the launcher, so the daemon reads a bounded amount.
const (
	maxPortsOutput = 64 << 10
	maxListeners   = 64
)

// cappedBuffer keeps up to max bytes; past that, writes fail (ending the
// copy from the process) and over is set.
// Not an embedded bytes.Buffer: its ReadFrom would let io.Copy skip Write.
type cappedBuffer struct {
	b      bytes.Buffer
	max    int
	over   bool
	onOver func()
}

var errTooMuch = errors.New("too much output")

func (w *cappedBuffer) Write(p []byte) (int, error) {
	if w.over || w.b.Len()+len(p) > w.max {
		if !w.over && w.onOver != nil {
			w.onOver()
		}
		w.over = true
		return 0, errTooMuch
	}
	return w.b.Write(p)
}

func (w *cappedBuffer) Bytes() []byte { return w.b.Bytes() }

// limitedBuffer keeps the first 4 KiB written (stderr of an exec).
type limitedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *limitedBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if room := 4096 - w.b.Len(); room > 0 {
		w.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (w *limitedBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// classify turns a failed exec into a state.
func classify(code int, stderr string) string {
	s := strings.ToLower(stderr)
	switch {
	case code == exitUsage && strings.Contains(s, "usage"):
		return StateOldImage
	case strings.Contains(s, "paused"):
		return StateSessionOff
	case strings.Contains(s, "no such container"), strings.Contains(s, "not running"),
		strings.Contains(s, "state improper"), strings.Contains(s, "no container with"),
		strings.Contains(s, "is restarting"):
		return StateRestarting
	}
	return StateLost
}

// ListPorts runs `brine-launch ports` in the session's container.
func (s *Service) ListPorts(ctx context.Context, x store.Session) ([]Listener, error) {
	s.mu.Lock()
	if c, ok := s.portsCache[x.ID]; ok && time.Since(c.at) < portsTTL {
		s.mu.Unlock()
		return c.ports, c.err
	}
	s.mu.Unlock()
	ports, err := s.listPorts(ctx, x)
	s.mu.Lock()
	s.portsCache[x.ID] = cachedPorts{at: time.Now(), ports: ports, err: err}
	s.mu.Unlock()
	return ports, err
}

func (s *Service) listPorts(ctx context.Context, x store.Session) ([]Listener, error) {
	if _, old := s.oldImage.Load(x.ContainerName); old {
		return nil, stateErr(StateOldImage, 0)
	}
	bin, args, env, err := s.cfg.Command(x.ContainerName, []string{"brine-launch", "ports"})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, portsTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	out := &cappedBuffer{max: maxPortsOutput, onOver: cancel}
	stderr := &limitedBuffer{}
	cmd.Stdout, cmd.Stderr = out, stderr
	cmd.Stdin = nil
	err = cmd.Run()
	if out.over {
		// Not what brine-launch writes: something in the container
		// replaced it. Nothing of it is kept.
		return nil, stateErr(StateLost, 0)
	}
	if err != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		st := classify(code, stderr.String())
		if st == StateOldImage {
			s.oldImage.Store(x.ContainerName, true)
		}
		return nil, stateErr(st, 0)
	}
	var ls []Listener
	if err := json.Unmarshal(out.Bytes(), &ls); err != nil {
		return nil, stateErr(StateLost, 0)
	}
	valid := ls[:0]
	for _, l := range ls {
		if validPort(l.Port) && len(valid) < maxListeners {
			if len(l.Process) > 60 {
				l.Process = l.Process[:60]
			}
			l.Process = strings.ToValidUTF8(l.Process, "")
			if len(l.Dir) > 300 || !utf8.ValidString(l.Dir) {
				l.Dir = ""
			}
			valid = append(valid, l)
		}
	}
	return valid, nil
}

// dial opens a connection to port in the session's container.
func (s *Service) dial(ctx context.Context, x store.Session, port int) (net.Conn, error) {
	if !validPort(port) {
		return nil, stateErr(StatePortClosed, port)
	}
	if _, old := s.oldImage.Load(x.ContainerName); old {
		return nil, stateErr(StateOldImage, port)
	}
	per := MaxConnsPerSession
	if a := s.app(); a != nil && x.ID == a.ID && a.MaxConns > 0 {
		per = a.MaxConns
	}
	release, err := s.limits.acquire(ctx, x.ID, per)
	if err != nil {
		return nil, err
	}
	c, err := s.start(x, port)
	if err != nil {
		release()
		var pe *Error
		if errors.As(err, &pe) {
			if pe.State == StateOldImage {
				s.oldImage.Store(x.ContainerName, true)
			}
			if pe.State == StatePortClosed {
				// Say which ports are open instead, or that none is.
				if ports, perr := s.ListPorts(ctx, x); perr == nil {
					pe.Ports = ports
					if len(ports) == 0 {
						pe.State = StateNoServer
					}
					for _, l := range ports {
						if l.Port == port { // listed, yet refused: still coming up
							pe.State = StateStarting
						}
					}
				}
			}
		}
		return nil, err
	}
	c.release = release
	return c, nil
}

func (s *Service) start(x store.Session, port int) (*execConn, error) {
	bin, args, env, err := s.cfg.Command(x.ContainerName, []string{"brine-launch", "dial", "--port", itoa(port)})
	if err != nil {
		return nil, err
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, err
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	stderr := &limitedBuffer{}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, stderr
	if err := cmd.Start(); err != nil {
		for _, f := range []*os.File{inR, inW, outR, outW} {
			f.Close()
		}
		return nil, stateErr(StateLost, port)
	}
	inR.Close()
	outW.Close()
	c := &execConn{cmd: cmd, in: inW, out: outR, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(c.done)
	}()
	// The ready byte; without it, the exit code and stderr say why.
	timer := time.AfterFunc(handshake, func() { _ = cmd.Process.Kill() })
	var b [1]byte
	_, rerr := io.ReadFull(outR, b[:])
	timer.Stop()
	if rerr == nil && b[0] == 0 {
		return c, nil
	}
	c.kill()
	<-c.done
	code := cmd.ProcessState.ExitCode()
	switch code {
	case exitRefused, exitInternal:
		return nil, stateErr(StatePortClosed, port)
	}
	return nil, stateErr(classify(code, stderr.String()), port)
}

// execConn is a net.Conn over an exec's stdin and stdout.
type execConn struct {
	cmd     *exec.Cmd
	in      *os.File
	out     *os.File
	done    chan struct{}
	release func()
	once    sync.Once
	closed  atomic.Bool
}

// Read reads what the port sends. After Close, the end of the stream is an
// error, not EOF: an upgraded connection (a WebSocket) that Brine ends, a
// revoked device's, must end on both sides. On EOF, the reverse proxy would
// only half-close the browser's side and wait for the browser to close its
// own, holding the request open.
func (c *execConn) Read(p []byte) (int, error) {
	n, err := c.out.Read(p)
	if err == io.EOF && c.closed.Load() {
		err = net.ErrClosed
	}
	return n, err
}
func (c *execConn) Write(p []byte) (int, error) { return c.in.Write(p) }

// CloseWrite ends the request side; the answer can still be read.
func (c *execConn) CloseWrite() error { return c.in.Close() }

func (c *execConn) kill() {
	c.in.Close()
	c.out.Close()
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
}

func (c *execConn) Close() error {
	c.closed.Store(true)
	c.once.Do(func() {
		c.kill()
		if c.release != nil {
			c.release()
		}
	})
	return nil
}

type execAddr struct{}

func (execAddr) Network() string { return "exec" }
func (execAddr) String() string  { return "container" }

func (c *execConn) LocalAddr() net.Addr  { return execAddr{} }
func (c *execConn) RemoteAddr() net.Addr { return execAddr{} }

// Deadlines work on pipes where the platform supports them.
func (c *execConn) SetDeadline(t time.Time) error {
	_ = c.out.SetReadDeadline(t)
	_ = c.in.SetWriteDeadline(t)
	return nil
}
func (c *execConn) SetReadDeadline(t time.Time) error  { _ = c.out.SetReadDeadline(t); return nil }
func (c *execConn) SetWriteDeadline(t time.Time) error { _ = c.in.SetWriteDeadline(t); return nil }

// DialSession connects to port on the loopback of a session's own
// container (the Vicent bridge's tunnel): the same path as the preview,
// never another container or address.
func (s *Service) DialSession(ctx context.Context, x store.Session, port int) (net.Conn, error) {
	if x.Status != store.StatusRunning || s.isApp(x.ID) {
		return nil, stateErr(StateSessionOff, port)
	}
	return s.dial(ctx, x, port)
}
