package preview

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/LucasUltremare/brine/internal/store"
)

// launcher is brine-launch built for the tests: the fake container runtime
// runs it on this machine, so dial and ports are the real thing.
var launcher string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "brine-preview")
	if err != nil {
		panic(err)
	}
	launcher = filepath.Join(dir, "brine-launch")
	out, err := exec.Command("go", "build", "-o", launcher, "github.com/LucasUltremare/brine/cmd/brine-launch").CombinedOutput()
	if err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// fakeRuntime plays the container runtime: what `exec -i NAME argv` does
// for each container name.
type fakeRuntime struct {
	mu    sync.Mutex
	kind  map[string]string // container -> ok, empty, old, paused, gone
	calls int
}

func (f *fakeRuntime) set(container, kind string) {
	f.mu.Lock()
	f.kind[container] = kind
	f.mu.Unlock()
}

func (f *fakeRuntime) Command(container string, argv []string) (string, []string, []string, error) {
	f.mu.Lock()
	kind := f.kind[container]
	f.calls++
	f.mu.Unlock()
	sh := func(script string) (string, []string, []string, error) {
		return "/bin/sh", []string{"-c", script}, os.Environ(), nil
	}
	switch kind {
	case "old":
		return sh(`echo "usage: brine-launch init | start --cli NAME" >&2; exit 2`)
	case "paused":
		return sh(`echo "Error response from daemon: Container ` + container + ` is paused, unpause the container before exec" >&2; exit 1`)
	case "gone":
		return sh(`echo "Error response from daemon: No such container: ` + container + `" >&2; exit 1`)
	case "empty":
		if argv[1] == "ports" {
			return sh(`echo '[]'`)
		}
	case "flood": // a replaced launcher that never stops writing
		if argv[1] == "ports" {
			return sh(`yes '[{"port":1}]'`)
		}
	case "manyports":
		if argv[1] == "ports" {
			return sh(`printf '['; for i in $(seq 1 200); do printf '{"port":%d,"process":"p\377x"},' $((i+1000)); done; printf '{"port":9}]'`)
		}
	case "fixed": // a fixed list, whatever this machine listens on
		if argv[1] == "ports" {
			return sh(`echo '[{"port":5173,"process":"node vite"},{"port":3000,"process":"node next"}]'`)
		}
	}
	return launcher, argv[1:], os.Environ(), nil
}

type harness struct {
	t        *testing.T
	s        *Service
	rt       *fakeRuntime
	pport    int
	base     string // http://127.0.0.1:PPORT
	mu       sync.Mutex
	sessions map[string]store.Session
	viewers  bool
	revoked  map[string]chan struct{}
	panicOn  string // Lookup panics for this session
}

// newHarness serves a Service on n preview ports of 127.0.0.1.
func newHarness(t *testing.T, n int) *harness {
	t.Helper()
	h := &harness{t: t, rt: &fakeRuntime{kind: map[string]string{}}, sessions: map[string]store.Session{},
		revoked: map[string]chan struct{}{}}
	var ls []net.Listener
	var ports []int
	for range n {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ls = append(ls, l)
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	h.s = New(Config{
		Ports: ports,
		Lookup: func(_ context.Context, id string) (store.Session, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if id == h.panicOn {
				panic("lookup bug")
			}
			x, ok := h.sessions[id]
			if !ok {
				return x, store.ErrNotFound
			}
			return x, nil
		},
		Command: h.rt.Command,
		Identify: func(r *http.Request) (Viewer, bool) {
			for _, c := range r.Cookies() {
				switch c.Name + "=" + c.Value {
				case "brine_auth=owner":
					return Viewer{Owner: true}, true
				case "brine_auth=dev1":
					return Viewer{DeviceID: "d1"}, true
				case "brine_auth=view1":
					return Viewer{DeviceID: "v1", ReadOnly: true}, true
				}
			}
			return Viewer{}, false
		},
		Revoked: func(id string) <-chan struct{} {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.revoked[id] == nil {
				h.revoked[id] = make(chan struct{})
			}
			return h.revoked[id]
		},
		ViewersAllowed: func(context.Context) bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.viewers
		},
		HostOK:   func(host string) bool { return host == "127.0.0.1" },
		UIOrigin: func(*http.Request) string { return "http://127.0.0.1:7433" },
	})
	for _, l := range ls {
		srv := &http.Server{Handler: h.s}
		go func() { _ = srv.Serve(l) }()
		t.Cleanup(func() { srv.Close() })
	}
	t.Cleanup(h.s.Close)
	h.pport = ports[0]
	h.base = fmt.Sprintf("http://127.0.0.1:%d", h.pport)
	return h
}

func (h *harness) session(id, status, kind string) {
	h.mu.Lock()
	h.sessions[id] = store.Session{ID: id, Name: id, Status: status, ContainerName: "brine-" + id}
	h.mu.Unlock()
	h.rt.set("brine-"+id, kind)
}

func (h *harness) revoke(id string) {
	h.mu.Lock()
	close(h.revoked[id])
	h.mu.Unlock()
}

// browser is a client with a cookie jar that, like a browser, shares
// cookies between the ports of a host.
func (h *harness) browser(auth string) *http.Client {
	jar, _ := cookiejar.New(nil)
	if auth != "" {
		jar.SetCookies(&url.URL{Scheme: "http", Host: "127.0.0.1"}, []*http.Cookie{{Name: "brine_auth", Value: auth, Path: "/"}})
	}
	return &http.Client{Jar: jar, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// open issues a link and enters it; it returns the preview origin.
func (h *harness) open(c *http.Client, id string, port int, v Viewer) string {
	h.t.Helper()
	link, err := h.s.Issue(context.Background(), id, port, v, "http://127.0.0.1:7433", "/")
	if err != nil {
		h.t.Fatalf("issue: %v", err)
	}
	resp, body := get(h.t, c, link)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `href="/"`) {
		h.t.Fatalf("enter: %d %q", resp.StatusCode, body)
	}
	u, _ := url.Parse(link)
	return "http://" + u.Host
}

func get(t *testing.T, c *http.Client, u string, hdr ...string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", u, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

// site is the "dev server" in the container.
func site(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "host=%s origin=%s referer=%s cookie=%s", r.Host, r.Header.Get("Origin"), r.Header.Get("Referer"), r.Header.Get("Cookie"))
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, fmt.Sprintf("http://localhost:%d/target?x=1", port), http.StatusFound)
	})
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://example.com/", http.StatusFound)
	})
	mux.HandleFunc("/cookies", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Set-Cookie", "brine_auth=evil; Path=/")
		w.Header().Add("Set-Cookie", "__Host-brine_auth=evil; Path=/; Secure")
		w.Header().Add("Set-Cookie", fmt.Sprintf("BRINE_PV_%d=evil; Path=/", port))
		w.Header().Add("Set-Cookie", "site=1; Path=/")
		w.Header().Add("Set-Cookie", "sid=secret; Path=/; Domain=127.0.0.1; HttpOnly")
		w.Header().Add("Set-Cookie", "bpv0123456789ab_sid=forged; Path=/")
		w.Header().Set("Clear-Site-Data", `"cookies"`)
		w.Header().Set("Strict-Transport-Security", "max-age=1")
	})
	mux.HandleFunc("/noframe", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		io.WriteString(w, "secret page")
	})
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 3 {
			fmt.Fprintf(w, "data: %d\n\n", i)
			w.(http.Flusher).Flush()
			select {
			case <-time.After(300 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		fmt.Fprintf(w, "%d %v", n, err)
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil) // checks Origin against Host, like Vite
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if c.Write(r.Context(), typ, append([]byte("echo "), b...)) != nil {
				return
			}
		}
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { srv.Close() })
	return port
}

func TestProxyRewritesAndFilters(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := site(t)
	c := h.browser("owner")
	origin := h.open(c, "s1", port, Viewer{Owner: true})
	c.Jar.SetCookies(&url.URL{Scheme: "http", Host: "127.0.0.1"}, []*http.Cookie{{Name: "theirs", Value: "1", Path: "/"}})

	resp, body := get(t, c, origin+"/", "Origin", origin, "Referer", origin+"/page")
	// theirs=1 is the host's (another port's, another service's): not the site's.
	want := fmt.Sprintf("host=localhost:%d origin=http://localhost:%d referer=http://localhost:%d/page cookie=", port, port, port)
	if resp.StatusCode != 200 || body != want {
		t.Fatalf("got %d %q\nwant %q", resp.StatusCode, body, want)
	}
	if fa := resp.Header.Get("Content-Security-Policy"); fa != "frame-ancestors http://127.0.0.1:7433" {
		t.Errorf("CSP = %q", fa)
	}

	resp, _ = get(t, c, origin+"/redirect")
	if loc := resp.Header.Get("Location"); loc != "/target?x=1" {
		t.Errorf("redirect to the site itself: Location %q", loc)
	}
	resp, _ = get(t, c, origin+"/away")
	if loc := resp.Header.Get("Location"); loc != "https://example.com/" {
		t.Errorf("redirect elsewhere: Location %q", loc)
	}

	resp, _ = get(t, c, origin+"/cookies")
	got := resp.Header.Values("Set-Cookie")
	ns := h.s.namespace(h.pport, 1)
	if len(got) != 2 || got[0] != "site=1; Path=/" || got[1] != ns+"sid=secret; Path=/; HttpOnly" {
		t.Errorf("Set-Cookie passed: %q", got)
	}
	// The site gets back what it set, under its names; nothing else.
	_, body = get(t, c, origin+"/")
	_, cookies, _ := strings.Cut(body, "cookie=")
	if parts := strings.Split(cookies, "; "); len(parts) != 2 || !slices.Contains(parts, "site=1") || !slices.Contains(parts, "sid=secret") {
		t.Errorf("site's cookies: %q", cookies)
	}
	for _, k := range []string{"Clear-Site-Data", "Strict-Transport-Security"} {
		if resp.Header.Get(k) != "" {
			t.Errorf("%s passed through", k)
		}
	}
}

func TestWebSocketSSEAndUpload(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := site(t)
	c := h.browser("owner")
	origin := h.open(c, "s1", port, Viewer{Owner: true})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(origin, "http")+"/ws",
		&websocket.DialOptions{HTTPClient: c, HTTPHeader: http.Header{"Origin": {origin}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"one", "two"} {
		if err := ws.Write(ctx, websocket.MessageText, []byte(m)); err != nil {
			t.Fatal(err)
		}
		_, b, err := ws.Read(ctx)
		if err != nil || string(b) != "echo "+m {
			t.Fatalf("ws read %q %v", b, err)
		}
	}
	ws.Close(websocket.StatusNormalClosure, "")

	// SSE: the first event arrives while the stream is still open.
	resp, err := c.Get(origin + "/sse")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || line != "data: 0\n" || time.Since(start) > 250*time.Millisecond {
		t.Fatalf("first event %q after %v (%v)", line, time.Since(start), err)
	}
	resp.Body.Close()

	// 100 MiB upload, streamed.
	const size = 100 << 20
	req, _ := http.NewRequest("POST", origin+"/upload", io.LimitReader(zeros{}, size))
	req.Header.Set("Origin", origin)
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != fmt.Sprintf("%d <nil>", size) {
		t.Fatalf("upload: %q", b)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestConnectionsAreReused(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := site(t)
	c := h.browser("owner")
	origin := h.open(c, "s1", port, Viewer{Owner: true})
	get(t, c, origin+"/")
	h.rt.mu.Lock()
	before := h.rt.calls
	h.rt.mu.Unlock()
	for range 5 {
		get(t, c, origin+"/")
	}
	h.rt.mu.Lock()
	after := h.rt.calls
	h.rt.mu.Unlock()
	if after != before {
		t.Errorf("%d new exec processes for 5 sequential requests; want the pooled one reused", after-before)
	}
}

func TestFrameRefused(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := site(t)
	c := h.browser("owner")
	origin := h.open(c, "s1", port, Viewer{Owner: true})
	resp, body := get(t, c, origin+"/noframe", "Sec-Fetch-Dest", "iframe")
	if resp.Header.Get("X-Brine-Preview") != StateFrameDenied || strings.Contains(body, "secret page") ||
		!strings.Contains(body, "Open in a new tab") || resp.Header.Get("X-Frame-Options") != "" {
		t.Fatalf("iframe: %d %v %q", resp.StatusCode, resp.Header, body)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors http://127.0.0.1:7433") {
		t.Errorf("page CSP %q", resp.Header.Get("Content-Security-Policy"))
	}
	// In its own tab the site is shown as it is.
	_, body = get(t, c, origin+"/noframe", "Sec-Fetch-Dest", "document")
	if body != "secret page" {
		t.Fatalf("new tab: %q", body)
	}
}

func info(t *testing.T, h *harness, id string, v Viewer) Info {
	t.Helper()
	in, err := h.s.Info(context.Background(), id, v, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestStates(t *testing.T) {
	h := newHarness(t, 1)
	owner := Viewer{Owner: true}

	h.session("empty", store.StatusRunning, "empty")
	if in := info(t, h, "empty", owner); in.State != StateNoServer || len(in.Ports) != 0 {
		t.Errorf("no server: %+v", in)
	}
	h.session("many", store.StatusRunning, "fixed")
	if in := info(t, h, "many", owner); in.State != StateOK || len(in.Ports) != 2 || in.Ports[0].Process != "node vite" {
		t.Errorf("several ports: %+v", in)
	}
	h.session("paused", store.StatusPaused, "ok")
	if in := info(t, h, "paused", owner); in.State != StateSessionOff {
		t.Errorf("paused session: %+v", in)
	}
	h.session("stopped", store.StatusStopped, "ok")
	if in := info(t, h, "stopped", owner); in.State != StateSessionOff {
		t.Errorf("stopped session: %+v", in)
	}
	h.session("creating", store.StatusCreating, "ok")
	if in := info(t, h, "creating", owner); in.State != StateCreating {
		t.Errorf("creating: %+v", in)
	}
	h.session("frozen", store.StatusRunning, "paused") // the runtime says paused first
	if in := info(t, h, "frozen", owner); in.State != StateSessionOff {
		t.Errorf("container paused: %+v", in)
	}
	h.session("old", store.StatusRunning, "old")
	if in := info(t, h, "old", owner); in.State != StateOldImage || !strings.Contains(in.Message, "new session") {
		t.Errorf("old image: %+v", in)
	}
	if _, err := h.s.Issue(context.Background(), "nope", 80, owner, "http://127.0.0.1:7433", "/"); err == nil {
		t.Error("unknown session issued a link")
	}
	if in, _ := h.s.Info(context.Background(), "empty", owner, "brine.example.com"); in.State != StateUnavailable {
		t.Errorf("tunnel host: %+v", in)
	}
}

// closedPort is a port nothing listens on.
func closedPort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return p
}

func TestPagesAndRecovery(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "empty")
	c := h.browser("owner")
	port := closedPort(t)
	origin := h.open(c, "s1", port, Viewer{Owner: true})

	// No server: a page (never blank) that polls and tells the UI.
	resp, body := get(t, c, origin+"/", "Sec-Fetch-Dest", "iframe")
	if resp.Header.Get("X-Brine-Preview") != StateNoServer || !strings.Contains(body, "npm run dev") ||
		!strings.Contains(body, "postMessage") || !strings.Contains(body, `"retry":true`) {
		t.Fatalf("no server page: %d %v\n%s", resp.StatusCode, resp.Header, body)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'nonce-") {
		t.Errorf("page without its CSP: %q", resp.Header.Get("Content-Security-Policy"))
	}
	// Assets get short text, not a page.
	resp, body = get(t, c, origin+"/app.js", "Sec-Fetch-Dest", "script")
	if resp.StatusCode != http.StatusBadGateway || strings.Contains(body, "<html") {
		t.Errorf("asset: %d %q", resp.StatusCode, body)
	}
	// Portuguese for a Portuguese browser.
	_, body = get(t, c, origin+"/", "Sec-Fetch-Dest", "document", "Accept-Language", "pt-BR,pt")
	if !strings.Contains(body, "Nenhum servidor") {
		t.Errorf("pt page: %s", body)
	}
	// French and Spanish too.
	_, body = get(t, c, origin+"/", "Sec-Fetch-Dest", "document", "Accept-Language", "fr-FR,fr;q=0.9,en;q=0.8")
	if !strings.Contains(body, "Aucun serveur web") || !strings.Contains(body, `lang="fr"`) {
		t.Errorf("fr page: %s", body)
	}
	_, body = get(t, c, origin+"/", "Sec-Fetch-Dest", "document", "Accept-Language", "es-419,es;q=0.9")
	if !strings.Contains(body, "no hay ningún servidor web") || !strings.Contains(body, `lang="es"`) {
		t.Errorf("es page: %s", body)
	}

	// Port closed while another listens.
	h.rt.set("brine-s1", "fixed")
	h.s.portsCache = map[string]cachedPorts{}
	resp, _ = get(t, c, origin+"/", "Sec-Fetch-Dest", "iframe")
	if resp.Header.Get("X-Brine-Preview") != StatePortClosed {
		t.Errorf("port closed: %v", resp.Header)
	}

	// The container restarts: the runtime refuses exec for a moment.
	h.rt.set("brine-s1", "gone")
	_, body = get(t, c, origin+StatusPath)
	if !strings.Contains(body, StateRestarting) {
		t.Errorf("restarting: %s", body)
	}

	// The server comes up on that port: the status poll says ok and the
	// page loads.
	h.rt.set("brine-s1", "ok")
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Skip("port taken meanwhile")
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "up") })}
	go func() { _ = srv.Serve(l) }()
	_, body = get(t, c, origin+StatusPath)
	if !strings.Contains(body, `"state":"ok"`) {
		t.Fatalf("status after the server came up: %s", body)
	}
	if _, body = get(t, c, origin+"/"); body != "up" {
		t.Fatalf("page after recovery: %q", body)
	}

	// The connection drops (server restarts): the next request dials again.
	srv.Close()
	l, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Skip("port taken meanwhile")
	}
	srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "again") })}
	go func() { _ = srv.Serve(l) }()
	defer srv.Close()
	var got string
	for range 3 { // the first may meet the dead pooled connection
		if _, got = get(t, c, origin+"/"); got == "again" {
			break
		}
	}
	if got != "again" {
		t.Fatalf("after the connection dropped: %q", got)
	}
}

func TestStarting(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	// Accepts, then hangs up without an answer: a server still booting.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	c := h.browser("owner")
	origin := h.open(c, "s1", l.Addr().(*net.TCPAddr).Port, Viewer{Owner: true})
	resp, _ := get(t, c, origin+"/", "Sec-Fetch-Dest", "iframe")
	if resp.Header.Get("X-Brine-Preview") != StateStarting {
		t.Fatalf("got %v", resp.Header)
	}
}

func TestPausedWhileOpen(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := site(t)
	c := h.browser("owner")
	origin := h.open(c, "s1", port, Viewer{Owner: true})
	h.session("s1", store.StatusPaused, "paused")
	resp, body := get(t, c, origin+"/", "Sec-Fetch-Dest", "iframe")
	if resp.Header.Get("X-Brine-Preview") != StateSessionOff || !strings.Contains(body, "Resume") {
		t.Fatalf("paused: %v %s", resp.Header, body)
	}
	h.session("s1", store.StatusRunning, "ok")
	if _, body = get(t, c, origin+"/"); !strings.HasPrefix(body, "host=") {
		t.Fatalf("after resume: %q", body)
	}
}

func TestOldImageDial(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "old")
	c := h.browser("owner")
	origin := h.open(c, "s1", 5173, Viewer{Owner: true})
	resp, _ := get(t, c, origin+"/", "Sec-Fetch-Dest", "iframe")
	if resp.Header.Get("X-Brine-Preview") != StateOldImage {
		t.Fatalf("got %v", resp.Header)
	}
}

func TestTokens(t *testing.T) {
	h := newHarness(t, 2)
	h.session("s1", store.StatusRunning, "ok")
	port := site(t)
	ctx := context.Background()
	dev := Viewer{DeviceID: "d1"}
	link, err := h.s.Issue(ctx, "s1", port, dev, "http://127.0.0.1:7433", "//evil.example/x")
	if err != nil {
		t.Fatal(err)
	}
	// Another device cannot use it, and that spends it.
	other := h.browser("owner")
	if resp, _ := get(t, other, link); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("other device: %d", resp.StatusCode)
	}
	c := h.browser("dev1")
	if resp, _ := get(t, c, link); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("token used twice: %d", resp.StatusCode)
	}
	// A fresh one works, lands on / (not another host) and leaves no token in the address.
	link, _ = h.s.Issue(ctx, "s1", port, dev, "http://127.0.0.1:7433", "//evil.example/x")
	resp, body := get(t, c, link)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `href="/"`) || strings.Contains(body, "evil") {
		t.Fatalf("enter: %d %q", resp.StatusCode, body)
	}
	if cd := resp.Header.Get("Clear-Site-Data"); cd == "" {
		t.Error("the first entry of a generation should clear the origin's storage")
	}
	var pv *http.Cookie
	for _, ck := range resp.Cookies() {
		pv = ck
	}
	if pv == nil || !pv.HttpOnly || pv.SameSite != http.SameSiteStrictMode || pv.Name != cookieName(h.pport, false) {
		t.Fatalf("cookie %+v", pv)
	}
	u, _ := url.Parse(link)
	origin := "http://" + u.Host
	if _, body := get(t, c, origin+"/"); !strings.HasPrefix(body, "host=") {
		t.Fatalf("site: %q", body)
	}
	// The Brine cookie alone opens nothing: not the enter page without a
	// token, not the site.
	fresh := h.browser("dev1")
	for _, u := range []string{origin + EnterPath, origin + EnterPath + "?t=", origin + EnterPath + "?t=guess", origin + "/"} {
		resp, body := get(t, fresh, u)
		if resp.StatusCode == 200 || strings.HasPrefix(body, "host=") || len(resp.Cookies()) > 0 {
			t.Errorf("%s with only brine_auth: %d %q", u, resp.StatusCode, body)
		}
	}
	// The cookie alone, without the device's Brine cookie, is not enough.
	bare := h.browser("")
	bare.Jar.SetCookies(&url.URL{Scheme: "http", Host: "127.0.0.1"}, []*http.Cookie{{Name: pv.Name, Value: pv.Value, Path: "/"}})
	if resp, body := get(t, bare, origin+"/"); resp.StatusCode != http.StatusForbidden || strings.HasPrefix(body, "host=") {
		t.Fatalf("stolen cookie: %d", resp.StatusCode)
	}
	// The same cookie on another preview port is nothing.
	other2 := fmt.Sprintf("http://127.0.0.1:%d/", h.s.pool.ports[1])
	if resp, _ := get(t, c, other2); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("other port: %d", resp.StatusCode)
	}
	// An expired link.
	link, _ = h.s.Issue(ctx, "s1", port, dev, "http://127.0.0.1:7433", "/")
	h.s.mu.Lock()
	for _, p := range h.s.tokens {
		p.exp = time.Now().Add(-time.Second)
	}
	h.s.mu.Unlock()
	if resp, _ := get(t, c, link); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired: %d", resp.StatusCode)
	}
	// Wrong host for this port.
	req, _ := http.NewRequest("GET", origin+"/", nil)
	req.Host = "evil.example:" + fmt.Sprint(h.pport)
	if resp, err := c.Do(req); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("forbidden host: %v %v", resp, err)
	}
}

func TestCookieTossing(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := site(t)
	c := h.browser("dev1")
	origin := h.open(c, "s1", port, Viewer{DeviceID: "d1"})
	// The site's script plants cookies with Brine's names (document.cookie
	// cannot be stopped): a more specific path makes them come first.
	host := &url.URL{Scheme: "http", Host: "127.0.0.1", Path: "/x/"}
	c.Jar.SetCookies(host, []*http.Cookie{
		{Name: cookieName(h.pport, false), Value: "planted", Path: "/x/"},
		{Name: "brine_auth", Value: "planted", Path: "/x/"},
	})
	resp, body := get(t, c, origin+"/x/")
	if resp.StatusCode != 200 || strings.Contains(body, "planted") || strings.Contains(body, "brine") {
		t.Fatalf("with planted cookies: %d %q", resp.StatusCode, body)
	}
}

func TestPoolReassignAndExhaustion(t *testing.T) {
	h := newHarness(t, 1)
	h.session("a", store.StatusRunning, "ok")
	h.session("b", store.StatusRunning, "ok")
	port := site(t)
	owner := Viewer{Owner: true}
	ca := h.browser("owner")
	origin := h.open(ca, "a", port, owner)

	// a runs and used its port just now: b gets a clear refusal.
	_, err := h.s.Issue(context.Background(), "b", port, owner, "http://127.0.0.1:7433", "/")
	if pe, ok := err.(*Error); !ok || pe.State != StateNoPort || !strings.Contains(pe.Error(), "All 1 preview ports") {
		t.Fatalf("exhausted: %v", err)
	}
	// a stops: b gets the port, and a's cookie stops working on it.
	h.session("a", store.StatusStopped, "ok")
	cb := h.browser("owner")
	if got := h.open(cb, "b", port, owner); got != origin {
		t.Fatalf("b got %s", got)
	}
	if resp, _ := get(t, ca, origin+"/"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a's cookie after reassignment: %d", resp.StatusCode)
	}
	// Entering a's old link is refused too.
	h.session("a", store.StatusRunning, "ok")
	if _, err := h.s.Issue(context.Background(), "a", port, owner, "http://127.0.0.1:7433", "/"); err == nil {
		t.Fatal("a took b's port while b is in use")
	}
}

func TestViewOnlyAndRevoke(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := site(t)
	ctx := context.Background()
	viewer := Viewer{DeviceID: "v1", ReadOnly: true}
	if _, err := h.s.Issue(ctx, "s1", port, viewer, "http://127.0.0.1:7433", "/"); err == nil {
		t.Fatal("view-only device opened a preview by default")
	}
	if in := info(t, h, "s1", viewer); in.State != StateViewOnly {
		t.Errorf("info: %+v", in)
	}
	h.mu.Lock()
	h.viewers = true
	h.mu.Unlock()
	cv := h.browser("view1")
	origin := h.open(cv, "s1", port, viewer)
	if resp, _ := get(t, cv, origin+"/"); resp.StatusCode != 200 {
		t.Fatalf("allowed viewer: %d", resp.StatusCode)
	}
	h.mu.Lock()
	h.viewers = false
	h.mu.Unlock()
	time.Sleep(identityCache)
	if resp, _ := get(t, cv, origin+"/"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("after the setting went off: %d", resp.StatusCode)
	}

	// Revoking a device ends its open WebSocket.
	c := h.browser("dev1")
	origin = h.open(c, "s1", port, Viewer{DeviceID: "d1"})
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(wctx, "ws"+strings.TrimPrefix(origin, "http")+"/ws",
		&websocket.DialOptions{HTTPClient: c, HTTPHeader: http.Header{"Origin": {origin}}})
	if err != nil {
		t.Fatal(err)
	}
	h.revoke("d1")
	if _, _, err := ws.Read(wctx); err == nil {
		t.Fatal("WebSocket still open after revoke")
	}
	if wctx.Err() != nil {
		t.Fatal("the WebSocket was not closed by the revoke")
	}
}

func TestCrossSiteAndServiceWorker(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := site(t)
	c := h.browser("owner")
	origin := h.open(c, "s1", port, Viewer{Owner: true})
	for name, hdr := range map[string][]string{
		"fetch from another preview": {"Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "cors"},
		"other origin":               {"Origin", "http://127.0.0.1:7441"},
		"websocket from elsewhere":   {"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "websocket"},
		"service worker":             {"Service-Worker", "script"},
	} {
		if resp, _ := get(t, c, origin+"/", hdr...); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
	// The site's own navigations and fetches pass.
	for _, mode := range []string{"navigate", "cors", "websocket"} {
		if resp, _ := get(t, c, origin+"/", "Sec-Fetch-Site", "same-origin", "Sec-Fetch-Mode", mode); resp.StatusCode != 200 {
			t.Errorf("same-origin %s: %d", mode, resp.StatusCode)
		}
	}
}

// Session A's site reaches for session B's preview port. The browser sends
// along every cookie of the host (Brine's, and B's preview cookie, since the
// user opened B too); none of it may get A in.
func TestOtherSessionCannotUsePreview(t *testing.T) {
	h := newHarness(t, 2)
	h.session("a", store.StatusRunning, "ok")
	h.session("b", store.StatusRunning, "ok")
	port := site(t)
	c := h.browser("dev1")
	originA := h.open(c, "a", port, Viewer{DeviceID: "d1"})
	originB := h.open(c, "b", port, Viewer{DeviceID: "d1"})
	if originA == originB {
		t.Fatal("two sessions share a preview origin")
	}
	for name, hdr := range map[string][]string{
		"fetch":          {"Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "cors", "Sec-Fetch-Dest", "empty", "Origin", originA},
		"no-cors fetch":  {"Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "no-cors", "Sec-Fetch-Dest", "image"},
		"navigation":     {"Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document"},
		"framed":         {"Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "iframe"},
		"websocket":      {"Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "websocket", "Origin", originA},
		"old browser ws": {"Origin", originA},
	} {
		resp, body := get(t, c, originB+"/", hdr...)
		if resp.StatusCode != http.StatusForbidden || strings.HasPrefix(body, "host=") {
			t.Errorf("%s from A to B: %d %q", name, resp.StatusCode, body)
		}
	}
	// A's own cookie means nothing on B's port, even sent from B's origin.
	var aCookie *http.Cookie
	for _, ck := range c.Jar.Cookies(&url.URL{Scheme: "http", Host: "127.0.0.1"}) {
		if ck.Name == cookieName(h.s.pool.ports[0], false) {
			aCookie = ck
		}
	}
	only := h.browser("dev1")
	only.Jar.SetCookies(&url.URL{Scheme: "http", Host: "127.0.0.1"}, []*http.Cookie{
		{Name: cookieName(h.s.pool.ports[1], false), Value: aCookie.Value, Path: "/"}})
	if resp, body := get(t, only, originB+"/"); resp.StatusCode == 200 || strings.HasPrefix(body, "host=") {
		t.Errorf("A's cookie under B's name: %d %q", resp.StatusCode, body)
	}
}

func TestProcessLimit(t *testing.T) {
	old := limitWait
	limitWait = 50 * time.Millisecond
	defer func() { limitWait = old }()
	var l limits
	var rel []func()
	for range MaxConnsPerSession {
		r, err := l.acquire(context.Background(), "s1", MaxConnsPerSession)
		if err != nil {
			t.Fatal(err)
		}
		rel = append(rel, r)
	}
	if _, err := l.acquire(context.Background(), "s1", MaxConnsPerSession); err == nil {
		t.Fatal("over the per-session limit")
	}
	if r, err := l.acquire(context.Background(), "s2", MaxConnsPerSession); err != nil {
		t.Fatal("another session is blocked")
	} else {
		r()
	}
	go func() { time.Sleep(10 * time.Millisecond); rel[0]() }()
	if r, err := l.acquire(context.Background(), "s1", MaxConnsPerSession); err != nil {
		t.Fatal("a freed slot was not handed over")
	} else {
		r()
	}
	rel[0]() // twice is harmless
	if n := l.count("s1"); n != MaxConnsPerSession-1 {
		t.Fatalf("count %d", n)
	}
}

func TestHelpers(t *testing.T) {
	for in, want := range map[string]string{
		"http://localhost:5173/a?b=1#c": "/a?b=1#c",
		"http://127.0.0.1:5173":         "/",
		"http://[::1]:5173/x":           "/x",
		"http://localhost:3000/x":       "http://localhost:3000/x",
		"https://example.com/":          "https://example.com/",
		"/relative":                     "/relative",
	} {
		if got := rewriteLocation(in, 5173); got != want {
			t.Errorf("rewriteLocation(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"/a?b": "/a?b", "": "/", "//evil": "/", "/\\evil": "/", "http://x/": "/", "/__brine/enter": "/",
	} {
		if got := cleanPath(in); got != want {
			t.Errorf("cleanPath(%q) = %q", in, got)
		}
	}
	ui := "http://127.0.0.1:7433"
	for csp, refused := range map[string]bool{
		"default-src 'self'":                          false,
		"frame-ancestors 'none'":                      true,
		"frame-ancestors 'self'":                      true,
		"frame-ancestors *":                           false,
		"frame-ancestors http://127.0.0.1:7433":       false,
		"script-src x; frame-ancestors http://a.com/": true,
	} {
		h := http.Header{"Content-Security-Policy": {csp}}
		if refusesFrame(h, ui) != refused {
			t.Errorf("refusesFrame(%q) = %v", csp, !refused)
		}
	}
	if !refusesFrame(http.Header{"X-Frame-Options": {"SAMEORIGIN"}}, ui) {
		t.Error("X-Frame-Options ignored")
	}
	for _, n := range []string{"brine_auth", "__Host-brine_auth", "BRINE_PV_1", "__secure-brine_x"} {
		if !brineCookie(n) {
			t.Errorf("%s not filtered", n)
		}
	}
	if brineCookie("brinebox") || brineCookie("session") {
		t.Error("filters the site's cookies")
	}
	if classify(2, "usage: brine-launch") != StateOldImage || classify(1, "Error: container state improper") != StateRestarting ||
		classify(1, "boom") != StateLost {
		t.Error("classify")
	}
}

// Storage belongs to a browser, so every device clears it on its first entry
// of a generation, and so does a browser holding an older cookie of the port.
func TestStorageClearedPerDevice(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := site(t)
	enter := func(c *http.Client, v Viewer) string {
		link, err := h.s.Issue(context.Background(), "s1", port, v, "http://127.0.0.1:7433", "/")
		if err != nil {
			t.Fatal(err)
		}
		resp, _ := get(t, c, link)
		if resp.StatusCode != 200 {
			t.Fatalf("enter: %d", resp.StatusCode)
		}
		return resp.Header.Get("Clear-Site-Data")
	}
	owner, dev := h.browser("owner"), h.browser("dev1")
	if enter(owner, Viewer{Owner: true}) == "" || enter(dev, Viewer{DeviceID: "d1"}) == "" {
		t.Fatal("each device's first entry should clear the origin's storage")
	}
	if cd := enter(owner, Viewer{Owner: true}); cd != "" {
		t.Errorf("second entry cleared the site's storage again: %q", cd)
	}
	// A browser that still holds a cookie from an earlier run of the daemon.
	other := h.browser("dev1")
	other.Jar.SetCookies(&url.URL{Scheme: "http", Host: "127.0.0.1"}, []*http.Cookie{{Name: cookieName(h.pport, false), Value: "from-before", Path: "/"}})
	if enter(other, Viewer{DeviceID: "d1"}) == "" {
		t.Error("a stale preview cookie should clear the origin's storage")
	}
}

// The checks run when each WebSocket opens, not only for pages.
func TestWebSocketOpenChecks(t *testing.T) {
	h := newHarness(t, 1)
	h.session("a", store.StatusRunning, "ok")
	h.session("b", store.StatusRunning, "ok")
	port := site(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dial := func(c *http.Client, origin string) error {
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(origin, "http")+"/ws",
			&websocket.DialOptions{HTTPClient: c, HTTPHeader: http.Header{"Origin": {origin}}})
		if err == nil {
			ws.CloseNow()
		}
		return err
	}
	c := h.browser("dev1")
	origin := h.open(c, "a", port, Viewer{DeviceID: "d1"})
	if err := dial(c, origin); err != nil {
		t.Fatalf("with its cookie: %v", err)
	}
	if dial(h.browser("dev1"), origin) == nil {
		t.Error("WebSocket opened with only the Brine cookie")
	}
	// View-only, once the setting goes off.
	h.mu.Lock()
	h.viewers = true
	h.mu.Unlock()
	cv := h.browser("view1")
	h.open(cv, "a", port, Viewer{DeviceID: "v1", ReadOnly: true})
	h.mu.Lock()
	h.viewers = false
	h.mu.Unlock()
	time.Sleep(identityCache)
	if dial(cv, origin) == nil {
		t.Error("view-only WebSocket opened with the setting off")
	}
	// The port goes to b: a's cookie no longer opens a WebSocket on it.
	h.session("a", store.StatusStopped, "ok")
	h.open(h.browser("owner"), "b", port, Viewer{Owner: true})
	if dial(c, origin) == nil {
		t.Error("WebSocket opened with a cookie of the port's previous owner")
	}
}

// A bug in one request answers 500 and leaves the server running.
func TestPanicStaysInRequest(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := site(t)
	c := h.browser("owner")
	origin := h.open(c, "s1", port, Viewer{Owner: true})
	h.mu.Lock()
	h.panicOn = "s1"
	h.mu.Unlock()
	if resp, _ := get(t, c, origin+"/"); resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("panic: %d", resp.StatusCode)
	}
	h.mu.Lock()
	h.panicOn = ""
	h.mu.Unlock()
	if _, body := get(t, c, origin+"/"); !strings.HasPrefix(body, "host=") {
		t.Fatalf("after the panic: %q", body)
	}
}

// Session B's pages may be framed by the UI's exact origin, never by session
// A's preview port (or any other port of the host), and a page for someone
// without a grant says nothing about the session.
func TestFramingOnlyByUI(t *testing.T) {
	h := newHarness(t, 2)
	h.session("a", store.StatusRunning, "ok")
	h.session("b", store.StatusRunning, "fixed")
	port := site(t)
	c := h.browser("dev1")
	originA := h.open(c, "a", port, Viewer{DeviceID: "d1"})
	originB := h.open(c, "b", 5173, Viewer{DeviceID: "d1"})
	frame := []string{"Sec-Fetch-Dest", "iframe", "Sec-Fetch-Mode", "navigate"}
	check := func(name string, resp *http.Response, body string, private bool) {
		t.Helper()
		csp := strings.Join(resp.Header.Values("Content-Security-Policy"), ", ")
		var anc []string
		for _, d := range strings.Split(csp, ";") {
			if f := strings.Fields(d); len(f) > 0 && f[0] == "frame-ancestors" {
				anc = append(anc, f[1:]...)
			}
		}
		if len(anc) != 1 || anc[0] != "http://127.0.0.1:7433" {
			t.Errorf("%s: frame-ancestors %q (CSP %q)", name, anc, csp)
		}
		if strings.Contains(csp, originA) || strings.Contains(csp, ":*") {
			t.Errorf("%s: CSP lets another port frame it: %q", name, csp)
		}
		if private && (strings.Contains(body, "5173") || strings.Contains(body, "3000") || strings.Contains(body, "vite")) {
			t.Errorf("%s: session data for someone without a grant: %q", name, body)
		}
	}
	// No grant: a browser with only Brine's cookie, and a failed enter.
	stranger := h.browser("dev1")
	resp, body := get(t, stranger, originB+"/", frame...)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no grant: %d", resp.StatusCode)
	}
	check("no grant", resp, body, true)
	resp, body = get(t, stranger, originB+EnterPath+"?t=nope", frame...)
	check("failed enter", resp, body, true)
	// Requested from A's origin: refused, and still only the UI may frame it.
	resp, body = get(t, c, originB+"/", append(frame, "Sec-Fetch-Site", "same-site")...)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("from A: %d", resp.StatusCode)
	}
	check("from A", resp, body, true)
	// With the grant: B's state page (nothing on 5173 here) and A's site.
	resp, body = get(t, c, originB+"/", frame...)
	check("state page", resp, body, false)
	resp, body = get(t, c, originA+"/", frame...)
	check("site", resp, body, false)
	// The enter page itself.
	link, _ := h.s.Issue(context.Background(), "a", port, Viewer{DeviceID: "d1"}, "http://127.0.0.1:7433", "/")
	resp, body = get(t, c, link, frame...)
	check("enter", resp, body, false)
	if strings.Contains(body, "style=") {
		t.Error("inline style the page's CSP blocks")
	}
}

// A launcher replaced inside the container answers `ports` without end: the
// daemon keeps a bounded amount, stops it at once and reports a lost
// connection; a long list is cut.
func TestPortsOutputBounded(t *testing.T) {
	h := newHarness(t, 1)
	h.session("flood", store.StatusRunning, "flood")
	h.session("many", store.StatusRunning, "manyports")
	start := time.Now()
	if in := info(t, h, "flood", Viewer{Owner: true}); in.State != StateLost {
		t.Errorf("flood: %+v", in)
	}
	if d := time.Since(start); d > portsTimeout/2 {
		t.Errorf("flood took %v: not stopped at the cap", d)
	}
	if in := info(t, h, "many", Viewer{Owner: true}); in.State != StateOK || len(in.Ports) != maxListeners {
		t.Errorf("many: %s, %d ports", in.State, len(in.Ports))
	}
}

// A device that asks for links in a loop (or a site in its frame that makes
// the UI do so) keeps a few, and never takes the others' slots.
func TestPendingLinksPerDevice(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := site(t)
	ctx := context.Background()
	dev := Viewer{DeviceID: "d1"}
	var first, last string
	for i := range maxPending + 50 {
		link, err := h.s.Issue(ctx, "s1", port, dev, "http://127.0.0.1:7433", "/")
		if err != nil {
			t.Fatalf("link %d: %v", i, err)
		}
		if i == 0 {
			first = link
		}
		last = link
	}
	h.s.mu.Lock()
	n := len(h.s.tokens)
	h.s.mu.Unlock()
	if n != maxPendingPerViewer {
		t.Errorf("%d pending links for one device", n)
	}
	if _, err := h.s.Issue(ctx, "s1", port, Viewer{Owner: true}, "http://127.0.0.1:7433", "/"); err != nil {
		t.Errorf("another device: %v", err)
	}
	c := h.browser("dev1")
	if resp, _ := get(t, c, first); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("the oldest link still opens: %d", resp.StatusCode)
	}
	if resp, _ := get(t, c, last); resp.StatusCode != http.StatusOK {
		t.Errorf("the newest link: %d", resp.StatusCode)
	}
	if !h.s.ShouldAudit("s1", port, dev) || h.s.ShouldAudit("s1", port, dev) || !h.s.ShouldAudit("s1", port+1, dev) {
		t.Error("audit: once per device, session and port")
	}
}

// Another session's site, on another preview port, gets none of the first
// site's cookies, even those the browser sends it; a new daemon run or a new
// owner of the port starts with none.
func TestSiteCookiesStayWithTheSite(t *testing.T) {
	h := newHarness(t, 2)
	h.session("a", store.StatusRunning, "ok")
	h.session("b", store.StatusRunning, "ok")
	port := site(t)
	c := h.browser("owner")
	originA := h.open(c, "a", port, Viewer{Owner: true})
	originB := h.open(c, "b", port, Viewer{Owner: true})
	get(t, c, originA+"/cookies")
	_, bodyA := get(t, c, originA+"/")
	if !strings.Contains(bodyA, "sid=secret") {
		t.Fatalf("A's own cookie: %q", bodyA)
	}
	if _, body := get(t, c, originB+"/"); !strings.HasSuffix(body, "cookie=") {
		t.Errorf("B got A's cookies: %q", body)
	}
	// For Vicent's pictures: exactly what A's server got, nothing for B.
	_, seen, _ := strings.Cut(bodyA, "cookie=")
	if got := h.s.CookiesFor("a", port); got == "" || got != seen {
		t.Errorf("kept %q, the site saw %q", got, seen)
	}
	if got := h.s.CookiesFor("b", port); got != "" {
		t.Errorf("B: %q", got)
	}
	// The namespace depends on the run and the generation.
	other := New(Config{Ports: h.s.Ports()})
	defer other.Close()
	if other.namespace(h.pport, 1) == h.s.namespace(h.pport, 1) || h.s.namespace(h.pport, 1) == h.s.namespace(h.pport, 2) {
		t.Error("namespaces repeat")
	}
}

// htmlSite serves pages for the selector's tests; /seen tells what the last
// page request carried.
func htmlSite(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	lastAE := "-"
	page := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			lastAE = r.Header.Get("Accept-Encoding")
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("ETag", `"v1"`)
			io.WriteString(w, body)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/head", page(`<!doctype html><html lang="en"><head><title>t</title></head><body>hi</body></html>`))
	mux.HandleFunc("/attrs", page("<!DOCTYPE html>\n<HTML>\n<HEAD data-x=\"1\">\n<title>t</title></HEAD><body>hi</body></HTML>"))
	mux.HandleFunc("/nohead", page(`<!doctype html><html class="x"><body>hi</body></html>`))
	mux.HandleFunc("/doctype", page(`<!doctype html><header>top</header><p>hi</p>`))
	mux.HandleFunc("/bare", page(`<p>hi</p>`))
	mux.HandleFunc("/plain", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, "<head>not a page</head>")
	})
	mux.HandleFunc("/app.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		io.WriteString(w, "document.write('<head>')")
	})
	mux.HandleFunc("/gz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Encoding", "gzip")
		io.WriteString(w, "<head>compressed bytes</head>")
	})
	mux.HandleFunc("/missing", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(404)
		io.WriteString(w, "<html><head></head>not found</html>")
	})
	mux.HandleFunc("/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<!doctype html><html><head><title>s</title></head><body><p>shell</p>")
		w.(http.Flusher).Flush()
		select {
		case <-time.After(1500 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, "<p>late</p></body></html>")
	})
	mux.HandleFunc("/seen", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		io.WriteString(w, lastAE)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { srv.Close() })
	return l.Addr().(*net.TCPAddr).Port
}

func TestPickInjectedInFramePages(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := htmlSite(t)
	c := h.browser("owner")
	origin := h.open(c, "s1", port, Viewer{Owner: true})
	frame := []string{"Sec-Fetch-Dest", "iframe", "Accept-Encoding", "gzip, br"}

	for path, want := range map[string]string{
		"/head":    `<!doctype html><html lang="en"><head>` + pickTag + `<title>t</title></head><body>hi</body></html>`,
		"/attrs":   "<!DOCTYPE html>\n<HTML>\n<HEAD data-x=\"1\">" + pickTag + "\n<title>t</title></HEAD><body>hi</body></HTML>",
		"/nohead":  `<!doctype html><html class="x">` + pickTag + `<body>hi</body></html>`,
		"/doctype": `<!doctype html>` + pickTag + `<header>top</header><p>hi</p>`,
		"/bare":    pickTag + `<p>hi</p>`,
	} {
		resp, body := get(t, c, origin+path, frame...)
		if resp.StatusCode != 200 || body != want {
			t.Errorf("%s: %d\n got %q\nwant %q", path, resp.StatusCode, body, want)
		}
		if resp.Header.Get("Content-Length") != "" || resp.Header.Get("ETag") != "" {
			t.Errorf("%s: headers of the site's body kept: %v", path, resp.Header)
		}
		if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors http://127.0.0.1:7433") {
			t.Errorf("%s: CSP %q", path, resp.Header.Get("Content-Security-Policy"))
		}
		// The site was asked for a plain body.
		if _, seen := get(t, c, origin+"/seen"); seen != "" {
			t.Errorf("%s: site got Accept-Encoding %q", path, seen)
		}
	}

	// Anything but a page of the frame stays as the site sent it.
	for _, c2 := range []struct {
		path string
		hdr  []string
	}{
		{"/plain", frame},
		{"/app.js", []string{"Sec-Fetch-Dest", "iframe"}},
		{"/app.js", []string{"Sec-Fetch-Dest", "script"}},
		{"/gz", frame},
		{"/missing", frame},
		{"/head", []string{"Sec-Fetch-Dest", "document"}}, // its own tab
		{"/head", []string{"Sec-Fetch-Dest", "empty"}},    // fetch()
		{"/head", nil},
	} {
		_, body := get(t, c, origin+c2.path, c2.hdr...)
		if strings.Contains(body, PickPath) {
			t.Errorf("%s %v: injected: %q", c2.path, c2.hdr, body)
		}
	}
	// A new tab keeps the browser's Accept-Encoding.
	get(t, c, origin+"/head", "Sec-Fetch-Dest", "document", "Accept-Encoding", "gzip")
	if _, seen := get(t, c, origin+"/seen"); seen != "gzip" {
		t.Errorf("new tab: site got Accept-Encoding %q", seen)
	}
}

func TestPickStreamsPages(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := htmlSite(t)
	c := h.browser("owner")
	origin := h.open(c, "s1", port, Viewer{Owner: true})

	req, _ := http.NewRequest("GET", origin+"/stream", nil)
	req.Header.Set("Sec-Fetch-Dest", "iframe")
	start := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	first, err := br.ReadString('>') // "<!doctype html>"
	for err == nil && !strings.Contains(first, "<p>shell</p>") {
		var more string
		more, err = br.ReadString('>')
		first += more
	}
	if err != nil || time.Since(start) > time.Second {
		t.Fatalf("shell after %v (%v): %q", time.Since(start), err, first)
	}
	if !strings.Contains(first, "<head>"+pickTag) {
		t.Errorf("shell without the tag: %q", first)
	}
	rest, _ := io.ReadAll(br)
	if string(rest) != "<p>late</p></body></html>" || time.Since(start) < time.Second {
		t.Errorf("rest after %v: %q", time.Since(start), rest)
	}
}

func TestPickScriptNeedsGrant(t *testing.T) {
	h := newHarness(t, 1)
	h.session("s1", store.StatusRunning, "ok")
	port := htmlSite(t)

	// No grant: the same answer as any path.
	resp, body := get(t, h.browser("owner"), h.base+PickPath, "Sec-Fetch-Dest", "script")
	if resp.StatusCode != http.StatusUnauthorized || strings.Contains(body, "brinePick") {
		t.Fatalf("without grant: %d %q", resp.StatusCode, body)
	}
	c := h.browser("owner")
	origin := h.open(c, "s1", port, Viewer{Owner: true})
	resp, body = get(t, c, origin+PickPath, "Sec-Fetch-Dest", "script")
	if resp.StatusCode != 200 || body != string(pickJS) || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/javascript") ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(resp.Header.Get("Cache-Control"), "max-age=") {
		t.Fatalf("with grant: %d %v", resp.StatusCode, resp.Header)
	}
	// Another device's cookie does not open it.
	resp, _ = get(t, h.browser("dev1"), origin+PickPath)
	if resp.StatusCode == 200 {
		t.Fatal("served without this device's grant")
	}
	// Nor from another site.
	resp, _ = get(t, c, origin+PickPath, "Sec-Fetch-Site", "cross-site")
	if resp.StatusCode == 200 {
		t.Fatal("served to another site")
	}
}

func TestPickTagPosition(t *testing.T) {
	for in, want := range map[string]int{
		"":                         0,
		"<head>":                   6,
		"<HeAd >x":                 7,
		"<header><head>":           14,
		"<html><head":              6, // the head tag is not finished: after <html>
		"<!doctype html><headers>": 15,
		"<!DOCTYPE html>\n<p>":     15,
		"<body>":                   0,
	} {
		if got := tagPosition([]byte(in)); got != want {
			t.Errorf("tagPosition(%q) = %d, want %d", in, got, want)
		}
	}
	if settled([]byte("<html><bo")) || !settled([]byte("<html><body class=x>")) || !settled([]byte("<head>")) {
		t.Error("settled")
	}
}

// The selector must never move the site's own elements: the site's framework
// (React, Vue…) reconciles against the DOM it made, and a moved element shows
// as the wrong order after the next update. A move is drawn in the overlay.
func TestPickLeavesThePageAlone(t *testing.T) {
	js := string(pickJS)
	for _, call := range []string{".insertBefore(", ".replaceChild(", ".replaceWith(", ".insertAdjacentElement(", ".prepend(", ".before(", ".after("} {
		if strings.Contains(js, call) {
			t.Errorf("pick.js calls %s", call)
		}
	}
	// appendChild only on nodes of its own: the overlay's host, and the copy.
	allowed := map[string]bool{"document.documentElement": true, "o.ghost": true, "c": true}
	re := regexp.MustCompile(`([\w.]+)\.appendChild\(`)
	for _, m := range re.FindAllStringSubmatch(js, -1) {
		if !allowed[m[1]] {
			t.Errorf("pick.js appends to %s", m[1])
		}
	}
	if !strings.Contains(js, "document.documentElement.appendChild(host)") {
		t.Error("the overlay's host is not where the test expects it")
	}
}
