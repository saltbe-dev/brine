package gunter

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

// Brine reaches Gunter the way it reaches an app (internal/preview): an exec
// of `brine-launch dial --port 8930` in Gunter's container, whose stdin and
// stdout are the connection. Gunter listens on its container's loopback
// only; no port is published on this computer and no network is shared with
// the sessions. Each new connection is one exec; the HTTP client keeps them
// alive.

// Port is where Gunter listens in its container.
const Port = 8930

// Address is the address Gunter sees for its own (its loopback): Host must be
// a loopback name with this port.
const Address = "127.0.0.1:8930"

// Commander is env.OCI.ExecCommand: argv in a container, stdin attached.
type Commander func(container string, argv []string) (bin string, args, env []string, err error)

const handshake = 10 * time.Second

func dialExec(ctx context.Context, cmdr Commander, container string) (net.Conn, error) {
	bin, args, env, err := cmdr(container, []string{"brine-launch", "dial", "--port", strconv.Itoa(Port)})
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
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, nil
	if err := cmd.Start(); err != nil {
		for _, f := range []*os.File{inR, inW, outR, outW} {
			f.Close()
		}
		return nil, err
	}
	inR.Close()
	outW.Close()
	c := &execConn{cmd: cmd, in: inW, out: outR, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(c.done)
	}()
	ready := make(chan error, 1)
	go func() {
		var b [1]byte
		_, err := io.ReadFull(outR, b[:])
		if err == nil && b[0] != 0 {
			err = errors.New("bad handshake")
		}
		ready <- err
	}()
	t := time.NewTimer(handshake)
	defer t.Stop()
	select {
	case err = <-ready:
	case <-t.C:
		err = errors.New("no answer")
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// execConn is a net.Conn over an exec's stdin and stdout.
type execConn struct {
	cmd  *exec.Cmd
	in   *os.File
	out  *os.File
	done chan struct{}
	once sync.Once
}

func (c *execConn) Read(p []byte) (int, error)  { return c.out.Read(p) }
func (c *execConn) Write(p []byte) (int, error) { return c.in.Write(p) }
func (c *execConn) Close() error {
	c.once.Do(func() {
		_ = c.in.Close()
		_ = c.out.Close()
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
	})
	return nil
}

type execAddr struct{}

func (execAddr) Network() string { return "exec" }
func (execAddr) String() string  { return "gunter" }

func (c *execConn) LocalAddr() net.Addr  { return execAddr{} }
func (c *execConn) RemoteAddr() net.Addr { return execAddr{} }
func (c *execConn) SetDeadline(t time.Time) error {
	_ = c.in.SetWriteDeadline(t)
	_ = c.out.SetReadDeadline(t)
	return nil
}
func (c *execConn) SetReadDeadline(t time.Time) error  { _ = c.out.SetReadDeadline(t); return nil }
func (c *execConn) SetWriteDeadline(t time.Time) error { _ = c.in.SetWriteDeadline(t); return nil }

// transport is an HTTP transport whose every connection is a dial into the
// container. Dial replaces it in tests.
func transport(dial func(ctx context.Context) (net.Conn, error)) *http.Transport {
	return &http.Transport{
		DialContext:           func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 0, // long polls and MCP streams hold the answer open
		DisableCompression:    true,
	}
}
