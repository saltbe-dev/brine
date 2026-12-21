package preview

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The Vicent tab end to end: the proxy, brine-launch dial and a stand-in for
// Vicent (internal/vicent/fakevicent) that keeps Vicent's side of the
// contract.

type appHarness struct {
	*harness
	ui, frames string // the browser's origins of the two ports
	uiC, frC   int    // the fake's ports ("in the container")
	secret     string
	woke       atomic.Int32
	open       atomic.Int32
	wakeErr    atomic.Pointer[error]
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startFake builds and runs fakevicent on two free ports.
func startFake(t *testing.T) (ui, frames int, secret string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "vicent")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/LucasUltremare/brine/internal/vicent/fakevicent").CombinedOutput(); err != nil {
		t.Fatalf("build fakevicent: %v %s", err, out)
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	secret = hex.EncodeToString(b)
	file := filepath.Join(dir, "secret")
	if err := os.WriteFile(file, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	ui, frames = freePort(t), freePort(t)
	cmd := exec.Command(bin, "up")
	cmd.Env = append(os.Environ(), "VICENT_EMBEDDED=1", fmt.Sprintf("VICENT_LISTEN=127.0.0.1:%d", ui),
		fmt.Sprintf("VICENT_PREVIEW_LISTEN=127.0.0.1:%d", frames), "VICENT_EMBED_SECRET_FILE="+file)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for i := 0; ; i++ {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", ui))
		if err == nil {
			resp.Body.Close()
			break
		}
		if i > 100 {
			t.Fatal("fakevicent did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return ui, frames, secret
}

func newAppHarness(t *testing.T) *appHarness {
	t.Helper()
	uiC, frC, secret := startFake(t)
	h := &harness{t: t, rt: &fakeRuntime{kind: map[string]string{}}, revoked: map[string]chan struct{}{}}
	ah := &appHarness{harness: h, uiC: uiC, frC: frC, secret: secret}
	var ls []net.Listener
	for range 2 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ls = append(ls, l)
	}
	uiP, frP := ls[0].Addr().(*net.TCPAddr).Port, ls[1].Addr().(*net.TCPAddr).Port
	base := newHarness(t, 1) // for its Identify, Revoked and HostOK
	cfg := base.s.cfg
	cfg.Ports = nil
	cfg.Revoked = func(id string) <-chan struct{} {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.revoked[id] == nil {
			h.revoked[id] = make(chan struct{})
		}
		return h.revoked[id]
	}
	cfg.Command = h.rt.Command
	cfg.App = &App{
		ID: "a-vicent", UIPort: uiP, FramesPort: frP, UICPort: uiC, FramesCPort: frC,
		Container: func() string { return "brine-a-0123456789ab" },
		Wake: func(context.Context) error {
			ah.woke.Add(1)
			if e := ah.wakeErr.Load(); e != nil {
				return *e
			}
			return nil
		},
		Secret: func() string { return secret },
		Track: func() func() {
			ah.open.Add(1)
			return func() { ah.open.Add(-1) }
		},
		HeaderPrefix: "X-Vicent-",
		Headers: AppHeaders{Secret: "X-Vicent-Embed", ParentOrigin: "X-Vicent-Parent-Origin",
			UIOrigin: "X-Vicent-UI-Origin", PreviewOrigin: "X-Vicent-Preview-Origin"},
		MaxConns: 24,
		Private:  "/api/brine",
	}
	h.s = New(cfg)
	for _, l := range ls {
		srv := &http.Server{Handler: h.s}
		go func() { _ = srv.Serve(l) }()
		t.Cleanup(func() { srv.Close() })
	}
	t.Cleanup(h.s.Close)
	ah.ui = fmt.Sprintf("http://127.0.0.1:%d", uiP)
	ah.frames = fmt.Sprintf("http://127.0.0.1:%d", frP)
	return ah
}

// fetchMeta sends Sec-Fetch-Site as a browser would: same-origin when the
// request has no Origin or its own, same-site or cross-site otherwise. A
// test that sets it keeps its value; "-" sends none.
type fetchMeta struct{ next http.RoundTripper }

func (f fetchMeta) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	switch site := r.Header.Get("Sec-Fetch-Site"); {
	case site == "-":
		r.Header.Del("Sec-Fetch-Site")
	case site == "":
		own := r.URL.Scheme + "://" + r.URL.Host
		if strings.HasPrefix(own, "ws") {
			own = "http" + strings.TrimPrefix(own, "ws")
		}
		o := r.Header.Get("Origin")
		switch {
		case o == "" || o == own:
			r.Header.Set("Sec-Fetch-Site", "same-origin")
		case strings.HasPrefix(o, "http://127.0.0.1:"):
			r.Header.Set("Sec-Fetch-Site", "same-site")
		default:
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		}
	}
	return f.next.RoundTrip(r)
}

// browser is a client that sends fetch metadata.
func (ah *appHarness) browser(auth string) *http.Client {
	c := ah.harness.browser(auth)
	c.Transport = fetchMeta{next: http.DefaultTransport}
	return c
}

// enter opens the app's link in c.
func (ah *appHarness) enter(c *http.Client, v Viewer, path string) {
	ah.t.Helper()
	link, err := ah.s.IssueApp(context.Background(), v, "http://127.0.0.1:7433", path)
	if err != nil {
		ah.t.Fatalf("issue: %v", err)
	}
	if !strings.HasPrefix(link, ah.ui+EnterPath+"?t=") {
		ah.t.Fatalf("link %q", link)
	}
	// Brine's frame opens it: another origin of the same site.
	resp, body := get(ah.t, c, link, "Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "iframe", "Sec-Fetch-Mode", "navigate")
	if resp.StatusCode != 200 || !strings.Contains(body, `href="`+path+`"`) {
		ah.t.Fatalf("enter: %d %q", resp.StatusCode, body)
	}
	if resp.Header.Get("Clear-Site-Data") != "" {
		ah.t.Fatal("the app's storage was cleared on entry")
	}
}

type echo struct {
	Host    string              `json:"host"`
	Headers map[string][]string `json:"headers"`
	Cookies []string            `json:"cookies"`
}

func (ah *appHarness) echo(c *http.Client, origin string, hdr ...string) (int, echo) {
	ah.t.Helper()
	resp, body := get(ah.t, c, origin+"/echo", hdr...)
	var e echo
	if resp.StatusCode == 200 {
		if err := json.Unmarshal([]byte(body), &e); err != nil {
			ah.t.Fatalf("echo: %v %q", err, body)
		}
	}
	return resp.StatusCode, e
}

func hv(e echo, k string) string {
	v := http.Header(e.Headers).Values(k)
	return strings.Join(v, ",")
}

func TestAppHeadersAndSecret(t *testing.T) {
	ah := newAppHarness(t)
	c := ah.browser("dev1")
	ah.enter(c, Viewer{DeviceID: "d1"}, "/projects/x?y=1")
	c.Jar.SetCookies(&url.URL{Scheme: "http", Host: "127.0.0.1"}, []*http.Cookie{{Name: "other", Value: "1", Path: "/"}})

	forged := []string{"X-Vicent-Embed", "forged", "x-vicent-parent-origin", "http://evil", "X-Vicent-UI-Origin", "http://evil",
		"X-Vicent-Preview-Origin", "http://evil", "X-Vicent-Other", "1", "X-Forwarded-For", "6.6.6.6"}
	code, e := ah.echo(c, ah.ui, forged...)
	if code != 200 {
		t.Fatalf("interface: %d", code)
	}
	if e.Host != fmt.Sprintf("127.0.0.1:%d", ah.uiC) {
		t.Errorf("Host %q", e.Host)
	}
	if hv(e, "X-Vicent-Embed") != ah.secret {
		t.Errorf("secret not set, or a forged one passed: %q", hv(e, "X-Vicent-Embed"))
	}
	if hv(e, "X-Vicent-Parent-Origin") != "http://127.0.0.1:7433" || hv(e, "X-Vicent-UI-Origin") != ah.ui ||
		hv(e, "X-Vicent-Preview-Origin") != ah.frames || hv(e, "X-Vicent-Other") != "" || hv(e, "X-Forwarded-For") != "" {
		t.Errorf("headers %v", e.Headers)
	}
	for _, n := range e.Cookies {
		if strings.Contains(n, "brine") || n == "other" {
			t.Errorf("cookie %q reached Vicent", n)
		}
	}

	code, e = ah.echo(c, ah.frames, forged...)
	if code != 200 {
		t.Fatalf("frames: %d", code)
	}
	if hv(e, "X-Vicent-Embed") != "" {
		t.Fatal("the secret reached the frames' port, where the project's code runs")
	}
	if e.Host != fmt.Sprintf("127.0.0.1:%d", ah.frC) || hv(e, "X-Vicent-UI-Origin") != ah.ui ||
		hv(e, "X-Vicent-Parent-Origin") != "http://127.0.0.1:7433" || hv(e, "X-Vicent-Preview-Origin") != ah.frames {
		t.Errorf("frames headers %q %v", e.Host, e.Headers)
	}

	// Vicent alone refuses everything but /healthz.
	resp, _ := get(t, http.DefaultClient, fmt.Sprintf("http://127.0.0.1:%d/echo", ah.uiC))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("fake without the secret: %d", resp.StatusCode)
	}
	if ah.woke.Load() == 0 {
		t.Fatal("the app was not woken")
	}
}

func TestAppFrameAncestorsAndOrigins(t *testing.T) {
	ah := newAppHarness(t)
	c := ah.browser("owner")
	ah.enter(c, Viewer{Owner: true}, "/")
	resp, body := get(t, c, ah.ui+"/")
	if resp.StatusCode != 200 || !strings.Contains(body, `vicent:"ready"`) {
		t.Fatalf("page %d %q", resp.StatusCode, body)
	}
	for _, csp := range resp.Header.Values("Content-Security-Policy") {
		if csp != "frame-ancestors http://127.0.0.1:7433" {
			t.Errorf("interface CSP %q", csp)
		}
	}
	// The frames sit in the interface, which sits in Brine: the browser
	// checks both, so both are named (by the proxy, and by Vicent).
	resp, _ = get(t, c, ah.frames+"/")
	if csps := resp.Header.Values("Content-Security-Policy"); len(csps) != 2 {
		t.Errorf("frames CSP %q", csps)
	}
	for _, csp := range resp.Header.Values("Content-Security-Policy") {
		if csp != "frame-ancestors "+ah.ui+" http://127.0.0.1:7433" {
			t.Errorf("frames CSP %q", csp)
		}
	}

	post := func(origin, path, from string, extra ...string) int {
		req, _ := http.NewRequest("POST", origin+path, strings.NewReader("x"))
		if from != "" {
			req.Header.Set("Origin", from)
		}
		for i := 0; i+1 < len(extra); i += 2 {
			req.Header.Set(extra[i], extra[i+1])
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := post(ah.ui, "/upload", ah.ui); got != 200 {
		t.Errorf("a change from the interface: %d", got)
	}
	if got := post(ah.ui, "/upload", "http://127.0.0.1:7440"); got != http.StatusForbidden {
		t.Errorf("a change from a session's preview reached Vicent: %d", got)
	}
	if got := post(ah.ui, "/upload", ""); got != http.StatusForbidden {
		t.Errorf("a change without Origin: %d (Vicent must refuse it)", got)
	}
	if got := post(ah.frames, "/upload", ah.ui, "Sec-Fetch-Site", "same-site"); got != 200 {
		t.Errorf("the interface fetching its frames: %d", got)
	}
	if got := post(ah.frames, "/upload", "http://127.0.0.1:7440", "Sec-Fetch-Site", "same-site"); got != http.StatusForbidden {
		t.Errorf("another site fetching the frames: %d", got)
	}
	if got := post(ah.frames, "/upload", "https://evil.example", "Sec-Fetch-Site", "cross-site"); got != http.StatusForbidden {
		t.Errorf("another host: %d", got)
	}
	// The interface's port takes requests of its own origin only, like a site.
	if r, _ := get(t, c, ah.ui+"/echo", "Sec-Fetch-Site", "same-site"); r.StatusCode != http.StatusForbidden {
		t.Errorf("same-site request to the interface: %d", r.StatusCode)
	}
	// Only the interface's own pages reach it: a project's page on the frames
	// port (same site) cannot, not even with a navigation, an image or a
	// stream, and neither can a request without fetch metadata.
	for _, h := range [][]string{
		{"Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "iframe", "Sec-Fetch-Mode", "navigate"},
		{"Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "image"},
		{"Sec-Fetch-Site", "same-site", "Accept", "text/event-stream"},
		{"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Dest", "document", "Sec-Fetch-Mode", "navigate"},
		{"Sec-Fetch-Site", "none", "Sec-Fetch-Dest", "document", "Sec-Fetch-Mode", "navigate"},
		{"Sec-Fetch-Site", "-"},
	} {
		if r, _ := get(t, c, ah.ui+"/sse", h...); r.StatusCode != http.StatusForbidden {
			t.Errorf("interface answered %v: %d", h, r.StatusCode)
		}
	}
	if r, _ := get(t, c, ah.ui+"/echo", "Sec-Fetch-Site", "same-origin", "Origin", ah.frames); r.StatusCode != http.StatusForbidden {
		t.Errorf("same-origin claim with the frames' Origin: %d", r.StatusCode)
	}
	// WebSockets on the interface: its own Origin only, with or without
	// fetch metadata on the handshake.
	for _, tc := range []struct {
		origin, site string
		ok           bool
	}{
		{ah.ui, "", true},
		{ah.ui, "-", true},
		{ah.frames, "", false},
		{ah.frames, "same-origin", false},
		{ah.ui, "same-site", false},
		{"", "-", false},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		h := http.Header{}
		if tc.origin != "" {
			h.Set("Origin", tc.origin)
		}
		if tc.site != "" {
			h.Set("Sec-Fetch-Site", tc.site)
		}
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ah.ui, "http")+"/ws", &websocket.DialOptions{HTTPClient: c, HTTPHeader: h})
		if (err == nil) != tc.ok {
			t.Errorf("ws from %q (site %q): %v", tc.origin, tc.site, err)
		}
		if ws != nil {
			ws.Close(websocket.StatusNormalClosure, "")
		}
		cancel()
	}
	// A frame navigation from the interface carries no Origin.
	if r, _ := get(t, c, ah.frames+"/", "Sec-Fetch-Site", "same-site", "Sec-Fetch-Dest", "iframe"); r.StatusCode != 200 {
		t.Errorf("framed by the interface: %d", r.StatusCode)
	}
	if r, _ := get(t, c, ah.ui+"/", "Service-Worker", "script"); r.StatusCode != http.StatusForbidden {
		t.Errorf("service worker: %d", r.StatusCode)
	}
}

func TestAppStreams(t *testing.T) {
	ah := newAppHarness(t)
	c := ah.browser("dev1")
	ah.enter(c, Viewer{DeviceID: "d1"}, "/")

	// SSE: events arrive as they are sent.
	resp, err := c.Get(ah.ui + "/sse")
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(resp.Body)
	var got []string
	for sc.Scan() {
		if l := sc.Text(); strings.HasPrefix(l, "data: ") {
			got = append(got, l)
		}
	}
	resp.Body.Close()
	if len(got) != 3 {
		t.Fatalf("SSE: %q", got)
	}

	// Range, for video.
	resp, body := get(t, c, ah.ui+"/video", "Range", "bytes=1000-1999")
	if resp.StatusCode != http.StatusPartialContent || len(body) != 1000 || body[0] != byte(1000*7%256) {
		t.Fatalf("range: %d %d", resp.StatusCode, len(body))
	}
	resp, body = get(t, c, ah.frames+"/video", "Range", "bytes=0-9")
	if resp.StatusCode != http.StatusPartialContent || len(body) != 10 {
		t.Fatalf("frames range: %d %d", resp.StatusCode, len(body))
	}

	// A large upload, streamed.
	data := make([]byte, 48<<20)
	_, _ = rand.Read(data)
	sum := sha256.Sum256(data)
	req, _ := http.NewRequest("POST", ah.ui+"/upload", bytes.NewReader(data))
	req.Header.Set("Origin", ah.ui)
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var up struct {
		Bytes  int64  `json:"bytes"`
		SHA256 string `json:"sha256"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&up)
	resp.Body.Close()
	if up.Bytes != int64(len(data)) || up.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("upload: %+v", up)
	}

	// WebSockets on both ports (Vicent's own, and Vite's HMR in the frames).
	for _, origin := range []string{ah.ui, ah.frames} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(origin, "http")+"/ws",
			&websocket.DialOptions{HTTPClient: c, HTTPHeader: http.Header{"Origin": {origin}}})
		if err != nil {
			cancel()
			t.Fatalf("ws %s: %v", origin, err)
		}
		if err := ws.Write(ctx, websocket.MessageText, []byte("hi")); err != nil {
			t.Fatal(err)
		}
		_, b, err := ws.Read(ctx)
		if err != nil || string(b) != "echo hi" {
			t.Fatalf("ws read: %q %v", b, err)
		}
		ws.Close(websocket.StatusNormalClosure, "")
		cancel()
	}
}

func TestAppRevokedDeviceLosesBothPorts(t *testing.T) {
	ah := newAppHarness(t)
	c := ah.browser("dev1")
	ah.enter(c, Viewer{DeviceID: "d1"}, "/")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var socks []*websocket.Conn
	for _, origin := range []string{ah.ui, ah.frames} {
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(origin, "http")+"/ws",
			&websocket.DialOptions{HTTPClient: c, HTTPHeader: http.Header{"Origin": {origin}}})
		if err != nil {
			t.Fatal(err)
		}
		socks = append(socks, ws)
	}
	if ah.open.Load() != 2 {
		t.Fatalf("open requests: %d", ah.open.Load())
	}
	ah.harness.mu.Lock()
	ch := ah.revoked["d1"]
	ah.harness.mu.Unlock()
	if ch == nil {
		t.Fatal("the guard does not watch the device")
	}
	close(ch)
	var wg sync.WaitGroup
	for _, ws := range socks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if _, _, err := ws.Read(ctx); err != nil {
					if ctx.Err() != nil {
						t.Error("socket still open after the revocation")
					}
					return
				}
			}
		}()
	}
	wg.Wait()
	// The device's cookie no longer identifies it: both ports refuse.
	c.Jar.SetCookies(&url.URL{Scheme: "http", Host: "127.0.0.1"}, []*http.Cookie{{Name: "brine_auth", Value: "gone", Path: "/"}})
	time.Sleep(identityCache + 100*time.Millisecond)
	for _, origin := range []string{ah.ui, ah.frames} {
		if code, _ := ah.echo(c, origin); code == 200 {
			t.Errorf("%s still answers a revoked device", origin)
		}
	}
	for i := 0; ah.open.Load() != 0 && i < 50; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if ah.open.Load() != 0 {
		t.Errorf("requests still counted open: %d", ah.open.Load())
	}
}

func TestAppRefusesViewOnlyAndStrangers(t *testing.T) {
	ah := newAppHarness(t)
	ah.mu.Lock()
	ah.viewers = true // previews allowed for viewers: the app still is not
	ah.mu.Unlock()
	if _, err := ah.s.IssueApp(context.Background(), Viewer{DeviceID: "v1", ReadOnly: true}, "http://127.0.0.1:7433", "/"); asErr(err).State != StateViewOnly {
		t.Fatalf("view-only device got a link: %v", err)
	}
	// A device that became view-only after it opened the app.
	c := ah.browser("dev1")
	ah.enter(c, Viewer{DeviceID: "d1"}, "/")
	c.Jar.SetCookies(&url.URL{Scheme: "http", Host: "127.0.0.1"}, []*http.Cookie{{Name: "brine_auth", Value: "view1", Path: "/"}})
	time.Sleep(identityCache + 100*time.Millisecond)
	for _, origin := range []string{ah.ui, ah.frames} {
		if code, _ := ah.echo(c, origin); code == 200 {
			t.Errorf("%s answers a view-only device", origin)
		}
	}
	// No grant at all.
	stranger := ah.browser("dev1")
	for _, origin := range []string{ah.ui, ah.frames} {
		if code, _ := ah.echo(stranger, origin); code != http.StatusUnauthorized {
			t.Errorf("%s without a grant: %d", origin, code)
		}
	}
	// Another device's link cannot be entered.
	link, _ := ah.s.IssueApp(context.Background(), Viewer{Owner: true}, "http://127.0.0.1:7433", "/")
	if resp, _ := get(t, ah.browser("dev1"), link); resp.StatusCode == 200 {
		t.Error("a device entered the owner's link")
	}
	// An address that cannot serve the app.
	if _, err := ah.s.IssueApp(context.Background(), Viewer{Owner: true}, "https://brine.example.com", "/"); asErr(err).State != StateUnavailable {
		t.Errorf("tunnel host: %v", err)
	}
}

func TestAppWakeFailureShowsState(t *testing.T) {
	ah := newAppHarness(t)
	c := ah.browser("owner")
	ah.enter(c, Viewer{Owner: true}, "/")
	e := error(stateErr(StateRestarting, 0))
	ah.wakeErr.Store(&e)
	resp, body := get(t, c, ah.ui+"/", "Sec-Fetch-Dest", "iframe")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("X-Brine-Preview") != StateRestarting {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("X-Brine-Preview"))
	}
	if !strings.Contains(body, `"parent":"http://127.0.0.1:7433"`) {
		t.Fatalf("the state page does not tell the UI: %q", body)
	}
	// Brine's own page on the frames port: framed by both, told to its parent.
	resp, body = get(t, c, ah.frames+"/", "Sec-Fetch-Dest", "iframe")
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, `"parent":"`+ah.ui+`"`) {
		t.Fatalf("frames state page: %d %q", resp.StatusCode, body)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.HasSuffix(csp, "frame-ancestors "+ah.ui+" http://127.0.0.1:7433") {
		t.Errorf("frames state page CSP %q", csp)
	}
	ah.wakeErr.Store(nil)
	if code, _ := ah.echo(c, ah.ui); code != 200 {
		t.Fatalf("after waking: %d", code)
	}
}

// Browsers send Sec-Fetch-Site over HTTPS and on loopback only. There its
// absence is refused; on plain HTTP in the local network Origin decides.
func TestAppInterfaceRuleByContext(t *testing.T) {
	ah := newAppHarness(t)
	type tc struct {
		host, method, origin, site string
		ws, tls                    bool
		refused                    bool
	}
	lan, lo := "192.168.1.20:7436", "127.0.0.1:7436"
	own := func(h string, tls bool) string {
		if tls {
			return "https://" + h
		}
		return "http://" + h
	}
	for _, c := range []tc{
		// Plain HTTP on the local network: no fetch metadata.
		{host: lan, method: "GET", refused: false},
		{host: lan, method: "HEAD", origin: own(lan, false), refused: false},
		{host: lan, method: "GET", origin: "http://192.168.1.20:7437", refused: true},
		{host: lan, method: "POST", origin: own(lan, false), refused: false},
		{host: lan, method: "POST", refused: true},
		{host: lan, method: "POST", origin: "http://192.168.1.20:7437", refused: true},
		{host: lan, method: "GET", ws: true, origin: own(lan, false), refused: false},
		{host: lan, method: "GET", ws: true, refused: true},
		{host: lan, method: "GET", ws: true, origin: "http://192.168.1.20:7437", refused: true},
		// When a browser does send it there, it still counts.
		{host: lan, method: "GET", site: "same-site", refused: true},
		// Loopback and HTTPS: the header is required.
		{host: lo, method: "GET", refused: true},
		{host: lo, method: "GET", site: "same-origin", refused: false},
		{host: "localhost:7436", method: "GET", refused: true},
		{host: lan, tls: true, method: "GET", refused: true},
		{host: lan, tls: true, method: "GET", origin: own(lan, true), refused: true},
		{host: lan, tls: true, method: "GET", site: "same-origin", refused: false},
		{host: lan, tls: true, method: "POST", site: "same-origin", origin: own(lan, true), refused: false},
	} {
		r := httptest.NewRequest(c.method, "http://"+c.host+"/x", nil)
		r.Host = c.host
		if c.tls {
			r.TLS = &tls.ConnectionState{}
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		if c.ws {
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
		}
		if got := ah.s.appCrossSite(r, false); got != c.refused {
			t.Errorf("%+v: refused=%v", c, got)
		}
	}
}

// Vicent's /api/brine is Brine's server's alone: a browser gets 404 however
// it spells the path, and the frames' port (the project's own) is not
// concerned. Brine's server reaches it through DialApp.
func TestAppPrivatePath(t *testing.T) {
	ah := newAppHarness(t)
	c := ah.browser("owner")
	ah.enter(c, Viewer{Owner: true}, "/")
	for _, p := range []string{"/api/brine", "/api/brine/projects", "/API/Brine", "/.//api//brine", "/api/./brine/projects/p1/bundle",
		"/x/../api/brine", "/api%2Fbrine", "/api/%62rine", "/api/brine?x=1", "/api/brine/"} {
		for _, hdr := range [][]string{{"X-Vicent-Embed", ah.secret}, nil} {
			req, _ := http.NewRequest("GET", ah.ui+"/", nil)
			req.URL.Opaque = p
			for i := 0; i+1 < len(hdr); i += 2 {
				req.Header.Set(hdr[i], hdr[i+1])
			}
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 404 || strings.Contains(string(body), "api") {
				t.Errorf("%s: %d %q", p, resp.StatusCode, body)
			}
		}
	}
	// Brine's own call.
	conn, err := ah.s.DialApp(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /api/brine HTTP/1.1\r\nHost: 127.0.0.1:7633\r\nX-Vicent-Embed: %s\r\nConnection: close\r\n\r\n", ah.secret)
	b, _ := io.ReadAll(conn)
	if !strings.HasPrefix(string(b), "HTTP/1.1 200") || !strings.Contains(string(b), `{"api":1}`) {
		t.Fatalf("DialApp: %q", b)
	}
}

// A connection Brine closed ends in an error, never EOF: on EOF the reverse
// proxy would half-close a WebSocket and keep the request open until the
// browser closes its side (a revoked device's socket would stay counted).
func TestExecConnClosedIsNotEOF(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	c := &execConn{out: r, in: w, done: make(chan struct{})}
	w.Close() // the dial process went away
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("the port closing its side: %v, want EOF", err)
	}
	c.closed.Store(true)
	if _, err := c.Read(make([]byte, 1)); err == io.EOF || err == nil {
		t.Fatalf("after Close: %v", err)
	}
}
