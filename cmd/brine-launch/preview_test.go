package main

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const tcpHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

func tcpLine(addr, st, inode string) string {
	return "   0: " + addr + " 00000000:0000 " + st + " 00000000:00000000 00:00000000 00000000  1000        0 " + inode + " 1 0000000000000000 100 0 0 10 0\n"
}

// fakeProc writes a /proc with the given tcp tables and processes, each
// holding sockets (by inode).
func fakeProc(t *testing.T, tcp, tcp6 string, procs map[string]struct {
	comm, cmdline string
	inodes        []string
}) string {
	t.Helper()
	root := t.TempDir()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "net"), 0o755))
	must(os.WriteFile(filepath.Join(root, "net", "tcp"), []byte(tcpHeader+tcp), 0o644))
	must(os.WriteFile(filepath.Join(root, "net", "tcp6"), []byte(tcpHeader+tcp6), 0o644))
	for pid, p := range procs {
		dir := filepath.Join(root, pid)
		must(os.MkdirAll(filepath.Join(dir, "fd"), 0o755))
		must(os.WriteFile(filepath.Join(dir, "comm"), []byte(p.comm+"\n"), 0o644))
		if p.comm == "node" {
			must(os.Symlink("/workspace/apps/web", filepath.Join(dir, "cwd")))
		}
		must(os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.ReplaceAll(p.cmdline, " ", "\x00")+"\x00"), 0o644))
		for i, ino := range p.inodes {
			must(os.Symlink("socket:["+ino+"]", filepath.Join(dir, "fd", strconv.Itoa(i+3))))
		}
	}
	return root
}

func TestListeners(t *testing.T) {
	tcp := tcpLine("0100007F:1F90", "0A", "101") + // 127.0.0.1:8080
		tcpLine("00000000:1435", "0A", "102") + // 0.0.0.0:5173
		tcpLine("0500000A:0BB8", "0A", "103") + // 10.0.0.5:3000, not loopback
		tcpLine("0100007F:0FA0", "01", "104") + // 127.0.0.1:4000, established
		tcpLine("0100007F:1D0A", "0A", "105") + // 127.0.0.1:7434, Brine's relay
		tcpLine("0100007F:2328", "0A", "106") // 127.0.0.1:9000, the browser MCP
	tcp6 := tcpLine("00000000000000000000000001000000:1435", "0A", "201") + // [::1]:5173
		tcpLine("00000000000000000000000000000000:0BB9", "0A", "202") // [::]:3001
	root := fakeProc(t, tcp, tcp6, map[string]struct {
		comm, cmdline string
		inodes        []string
	}{
		"10": {"node", "node /workspace/node_modules/.bin/vite --port 5173", []string{"102", "201"}},
		"11": {"python3", "python3 -m http.server 8080", []string{"101"}},
		"12": {"brine-launch", "brine-launch init", []string{"105"}},
		"13": {"node", "node /usr/local/bin/brine-browser-mcp", []string{"106"}},
	})
	got, err := listeners(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []Listener{{3001, "", ""}, {5173, "node vite", "apps/web"}, {8080, "python3 http.server", ""}}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("listener %d = %+v, want %+v", i, got[i], want[i])
		}
	}

	procRoot = root
	defer func() { procRoot = "/proc" }()
	for port, internal := range map[int]bool{7434: true, 9000: true, 5173: false, 8080: false} {
		if internalPort(port) != internal {
			t.Errorf("internalPort(%d) = %v", port, !internal)
		}
	}
	var buf bytes.Buffer
	if err := portsCmd(&buf); err != nil || !strings.Contains(buf.String(), `"port":5173`) {
		t.Fatalf("ports printed %q (%v)", buf.String(), err)
	}
}

func TestListenersNoProc(t *testing.T) {
	if _, err := listeners(t.TempDir()); err == nil {
		t.Fatal("a missing /proc/net/tcp should be an error")
	}
}

func TestProcIP(t *testing.T) {
	for in, want := range map[string]string{
		"0100007F":                         "127.0.0.1",
		"00000000":                         "0.0.0.0",
		"00000000000000000000000001000000": "::1",
		"0000000000000000FFFF00000100007F": "127.0.0.1", // ::ffff:127.0.0.1
		"zz":                               "<nil>",
	} {
		if got := procIP(in).String(); got != want {
			t.Errorf("procIP(%s) = %s, want %s", in, got, want)
		}
	}
}

// echoServer answers each connection with "hi " + everything it read.
func echoServer(t *testing.T, network, addr string) int {
	t.Helper()
	l, err := net.Listen(network, addr)
	if err != nil {
		t.Skipf("cannot listen on %s: %v", addr, err)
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
				b, _ := io.ReadAll(c)
				_, _ = c.Write(append([]byte("hi "), b...))
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func TestDial(t *testing.T) {
	procRoot = t.TempDir() // no Brine listeners
	defer func() { procRoot = "/proc" }()
	for _, tc := range []struct{ network, addr string }{{"tcp4", "127.0.0.1:0"}, {"tcp6", "[::1]:0"}} {
		port := echoServer(t, tc.network, tc.addr)
		var out bytes.Buffer
		err := dialCmd([]string{"--port", strconv.Itoa(port)}, strings.NewReader("ping"), &out)
		if err != nil {
			t.Fatal(err)
		}
		if out.String() != "\x00hi ping" {
			t.Errorf("%s: got %q", tc.network, out.String())
		}
	}
}

func TestDialRefused(t *testing.T) {
	procRoot = t.TempDir()
	defer func() { procRoot = "/proc" }()
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	var out bytes.Buffer
	err := dialCmd([]string{"--port", strconv.Itoa(port)}, strings.NewReader(""), &out)
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != exitRefused || out.Len() != 0 {
		t.Fatalf("got %v, wrote %q", err, out.String())
	}
	err = dialCmd([]string{"--port", "7434"}, strings.NewReader(""), &out)
	if !errors.As(err, &ee) || ee.code != exitInternal {
		t.Fatalf("Brine's relay port: got %v", err)
	}
	for _, bad := range []string{"0", "70000", "x"} {
		if err := dialCmd([]string{"--port", bad}, strings.NewReader(""), &out); err == nil || errors.As(err, &ee) {
			t.Errorf("--port %s: got %v", bad, err)
		}
	}
}

func TestOwnerName(t *testing.T) {
	for _, c := range []struct {
		o    owner
		want string
	}{
		{owner{comm: "node", args: []string{"node", "node_modules/.bin/vite", "--port", "5173"}}, "node vite"},
		{owner{comm: "MainThread", args: []string{"node", "node_modules/.bin/vite"}}, "node vite"},
		{owner{comm: "MainThread", args: []string{"/usr/local/bin/node", "--inspect", "server.js"}}, "node server.js"},
		{owner{comm: "python3", args: []string{"python3", "-m", "http.server"}}, "python3 http.server"},
		{owner{comm: "nginx", args: []string{"nginx: master process"}}, "nginx"},
		{owner{}, ""},
	} {
		if got := c.o.name(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.o, got, c.want)
		}
	}
}

func TestWorkDir(t *testing.T) {
	for in, want := range map[string]string{"/workspace": ".", "/workspace/apps/web": "apps/web", "/tmp": "", "/workspace/../etc": "", "": ""} {
		if got := workDir(in); got != want {
			t.Errorf("workDir(%q) = %q, want %q", in, got, want)
		}
	}
}
