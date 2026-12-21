package main

// The preview of a session's web server (internal/preview in the daemon)
// reaches it through these two commands, run with `exec -i`: no container
// port is ever published.
//
//	brine-launch ports           the TCP ports listening on this container's
//	                             loopback or on every address, as JSON
//	brine-launch dial --port N   connect to 127.0.0.1:N (then [::1]:N), write
//	                             one 0x00 byte, then join stdin/stdout to it
//
// A launcher from before them prints the usage and exits 2: the daemon reads
// that as "this session's image is too old for the preview".

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Exit codes of dial, read by the daemon (internal/preview). Must match it.
const (
	exitRefused  = 3 // nothing listens on the port
	exitInternal = 4 // the port is Brine's own
)

// exitError makes main exit with a given code.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

// Listener is one listening port.
type Listener struct {
	Port    int    `json:"port"`
	Process string `json:"process,omitempty"`
	// Dir is the server's folder in the project (its working directory
	// under /workspace, "." for the root), for the app's folder in Vicent.
	Dir string `json:"dir,omitempty"`
}

// procRoot is /proc (tests point it at a fixture).
var procRoot = "/proc"

func portsCmd(w io.Writer) error {
	ls, err := listeners(procRoot)
	if err != nil {
		return err
	}
	if ls == nil {
		ls = []Listener{}
	}
	return json.NewEncoder(w).Encode(ls)
}

// listeners lists the ports a browser could be shown: listening on loopback
// or on every address, minus Brine's own.
func listeners(root string) ([]Listener, error) {
	inodes := map[string]int{} // socket inode -> port
	found := false
	for _, f := range []string{"net/tcp", "net/tcp6"} {
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			continue
		}
		found = true
		for ino, port := range parseListen(b) {
			inodes[ino] = port
		}
	}
	if !found {
		return nil, errors.New("cannot read /proc/net/tcp")
	}
	owners := socketOwners(root, inodes)
	byPort := map[int]Listener{}
	internal := map[int]bool{relayPort(): true}
	for ino, port := range inodes {
		o := owners[ino]
		if isInternal(o) {
			internal[port] = true
			continue
		}
		l := byPort[port]
		l.Port = port
		if l.Process == "" {
			l.Process = o.name()
		}
		if l.Dir == "" {
			l.Dir = o.dir
		}
		byPort[port] = l
	}
	var out []Listener
	for p, l := range byPort {
		if !internal[p] {
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out, nil
}

func relayPort() int {
	_, p, _ := net.SplitHostPort(relayAddr)
	n, _ := strconv.Atoi(p)
	return n
}

// parseListen reads /proc/net/tcp or tcp6: inode -> port of the sockets in
// LISTEN (0A) on a loopback or unspecified address.
func parseListen(b []byte) map[string]int {
	out := map[string]int{}
	for i, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 10 || f[3] != "0A" {
			continue
		}
		addr, portHex, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		port, err := strconv.ParseUint(portHex, 16, 16)
		if err != nil || port == 0 {
			continue
		}
		ip := procIP(addr)
		if ip == nil || !(ip.IsLoopback() || ip.IsUnspecified()) {
			continue
		}
		if f[9] == "0" {
			continue
		}
		out[f[9]] = int(port)
	}
	return out
}

// procIP decodes the kernel's hex address: 32-bit words in host (little
// endian on every platform Brine's image is built for) order.
func procIP(h string) net.IP {
	raw, err := hex.DecodeString(h)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return nil
	}
	ip := make(net.IP, len(raw))
	for w := 0; w < len(raw); w += 4 {
		ip[w], ip[w+1], ip[w+2], ip[w+3] = raw[w+3], raw[w+2], raw[w+1], raw[w]
	}
	if v4 := ip.To4(); v4 != nil {
		return v4
	}
	return ip
}

type owner struct {
	comm string
	args []string
	dir  string
}

// workDir is a process's folder relative to the project's clone ("" when
// outside it).
func workDir(cwd string) string {
	rel, err := filepath.Rel("/workspace", cwd)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") || len(rel) > 300 {
		return ""
	}
	return rel
}

func (o owner) name() string {
	if o.comm == "" {
		return ""
	}
	// node vite, python3 -m http.server: the script says more than the
	// interpreter. Recent Node names its main thread "MainThread", so the
	// interpreter comes from the command line when it is one of these.
	interp := map[string]bool{"node": true, "bun": true, "deno": true, "python": true, "python3": true, "ruby": true, "php": true}
	comm := o.comm
	if len(o.args) > 0 && interp[filepath.Base(o.args[0])] {
		comm = filepath.Base(o.args[0])
	}
	if interp[comm] {
		for _, a := range o.args[min(1, len(o.args)):] {
			if a == "" || strings.HasPrefix(a, "-") {
				continue
			}
			base := filepath.Base(a)
			if len(base) > 40 {
				base = base[:40]
			}
			return comm + " " + base
		}
	}
	return o.comm
}

// isInternal: Brine's own listeners, never offered nor dialled.
func isInternal(o owner) bool {
	if o.comm == "brine-launch" {
		return true
	}
	cmd := strings.Join(o.args, " ")
	return strings.Contains(cmd, "brine-browser-mcp") || strings.Contains(cmd, "@playwright/mcp")
}

// socketOwners finds which process holds each socket (only this user's
// processes are readable, which is every process a CLI started).
func socketOwners(root string, inodes map[string]int) map[string]owner {
	out := map[string]owner{}
	if len(inodes) == 0 {
		return out
	}
	procs, _ := os.ReadDir(root)
	for _, p := range procs {
		if _, err := strconv.Atoi(p.Name()); err != nil {
			continue
		}
		dir := filepath.Join(root, p.Name())
		fds, err := os.ReadDir(filepath.Join(dir, "fd"))
		if err != nil {
			continue
		}
		var o *owner
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(dir, "fd", fd.Name()))
			if err != nil || !strings.HasPrefix(link, "socket:[") {
				continue
			}
			ino := strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")
			if _, ok := inodes[ino]; !ok {
				continue
			}
			if o == nil {
				comm, _ := os.ReadFile(filepath.Join(dir, "comm"))
				cmdline, _ := os.ReadFile(filepath.Join(dir, "cmdline"))
				cwd, _ := os.Readlink(filepath.Join(dir, "cwd"))
				o = &owner{comm: strings.TrimSpace(string(comm)), args: strings.Split(string(bytes.TrimRight(cmdline, "\x00")), "\x00"), dir: workDir(cwd)}
			}
			out[ino] = *o
		}
	}
	return out
}

// dialTimeout bounds each connection attempt.
var dialTimeout = 3 * time.Second

func dialCmd(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("dial", flag.ContinueOnError)
	port := fs.Int("port", 0, "port on this container's loopback")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *port < 1 || *port > 65535 {
		return errors.New("--port must be 1 to 65535")
	}
	if internalPort(*port) {
		return &exitError{exitInternal, fmt.Sprintf("port %d is Brine's own", *port)}
	}
	var c net.Conn
	var err error
	// Only this container's loopback: the address is fixed here, never chosen by the caller.
	for _, host := range []string{"127.0.0.1", "::1"} {
		if c, err = net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(*port)), dialTimeout); err == nil {
			break
		}
	}
	if err != nil {
		return &exitError{exitRefused, fmt.Sprintf("nothing is listening on port %d", *port)}
	}
	defer c.Close()
	if _, err := stdout.Write([]byte{0}); err != nil {
		return nil
	}
	pipe(c, stdin, stdout)
	return nil
}

// pipe joins conn to stdin/stdout until the server closes (or stdout fails).
// The end of stdin only half-closes the connection: the answer still comes.
func pipe(c net.Conn, stdin io.Reader, stdout io.Writer) {
	go func() {
		_, _ = io.Copy(c, stdin)
		if cw, ok := c.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	_, _ = io.Copy(stdout, c)
}

func internalPort(port int) bool {
	if port == relayPort() {
		return true
	}
	inodes := map[string]int{}
	for _, f := range []string{"net/tcp", "net/tcp6"} {
		if b, err := os.ReadFile(filepath.Join(procRoot, f)); err == nil {
			for ino, p := range parseListen(b) {
				if p == port {
					inodes[ino] = p
				}
			}
		}
	}
	for _, o := range socketOwners(procRoot, inodes) {
		if isInternal(o) {
			return true
		}
	}
	return false
}
