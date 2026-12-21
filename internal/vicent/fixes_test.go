package vicent

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/vicent/fakebridge"
)

func (h *bridgeHarness) puts(what string) int {
	n := 0
	for _, c := range h.v.Calls {
		if strings.HasPrefix(c, what) {
			n++
		}
	}
	return n
}

// A refused list is not sent again every few seconds, nor logged each time.
func TestCLIsRefusedQuietly(t *testing.T) {
	h := newBridgeHarness(t)
	var logs bytes.Buffer
	h.b.Log = slog.New(slog.NewTextHandler(&logs, nil))
	h.v.RefuseCLIs = true
	limits := map[string]int64{}
	h.b.M.cfg.ChatLimits = func(context.Context) (map[string]int64, error) { return limits, nil }
	defer func(d time.Duration) { cliRetry = d }(cliRetry)
	cliRetry = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.b.RunCLIs(ctx, 10*time.Millisecond)
	eventually(t, "a first try", func() bool { return h.puts("PUT /api/brine/clis") == 1 })
	time.Sleep(200 * time.Millisecond)
	if n := h.puts("PUT /api/brine/clis"); n != 1 || strings.Count(logs.String(), "telling it the CLIs") != 1 {
		t.Fatalf("%d tries, logs %q", n, logs.String())
	}
	cancel()
	time.Sleep(30 * time.Millisecond)
	// A new list goes at once; the same one again after cliRetry.
	limits = map[string]int64{"codex": 1}
	cliRetry = 100 * time.Millisecond
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	go h.b.RunCLIs(ctx, 10*time.Millisecond)
	eventually(t, "the new list", func() bool { return h.puts("PUT /api/brine/clis") == 2 })
	eventually(t, "the same list, later", func() bool { return h.puts("PUT /api/brine/clis") >= 3 })
	if n := h.puts("PUT /api/brine/clis"); n > 6 {
		t.Fatalf("%d tries", n)
	}
}

// Opening: the tunnel is up before the copy says it is open; after cuts
// it comes back at once; after Vicent closed and restored the project it
// opens again when the person looks at it.
func TestTunnelComesBack(t *testing.T) {
	ctx := context.Background()
	h := newBridgeHarness(t)
	h.session("web")
	w := &portWorld{listen: map[string][]int{"web": {5173, 8000}}, addr: map[string]string{"web:8000": echoServer(t, "api"), "web:5173": echoServer(t, "dev")}}
	h.b.Tunnels, h.b.TunnelEvery = w.hooks(), 50*time.Millisecond
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Port: 5173, Paths: []string{"/"}, Settings: "no"})
	if err != nil {
		t.Fatal(err)
	}
	defer h.b.StopTunnel(o.Project)
	if st := h.b.Tunnel(o.Project); !st.Up || !slices.Equal(st.Ports, []int{8000}) {
		t.Fatalf("open returned before the tunnel was up: %+v", st)
	}
	for i := range 4 { // without the reset, the 4th would wait 4 s
		h.v.CutTunnel(o.Project)
		time.Sleep(100 * time.Millisecond)
		start := time.Now()
		for {
			if _, up := h.v.TunnelPorts(o.Project); up {
				break
			}
			if time.Since(start) > 1500*time.Millisecond {
				t.Fatalf("cut %d: not back", i)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	h.v.CloseTunnel(o.Project) // the project went to Vicent's trash
	eventually(t, "the tunnel down", func() bool { return !h.b.Tunnel(o.Project).Up })
	l, _ := h.b.LinkFor(ctx, o.Project)
	h.b.KeepTunnel(ctx, l) // restored, and opened in the tab
	eventually(t, "the tunnel back", func() bool { _, up := h.v.TunnelPorts(o.Project); return up })
}

// Pictures never hold the opening up; they follow for every frame, each
// path once, taken with the person's own cookies.
func TestPicturesFollow(t *testing.T) {
	ctx := context.Background()
	defer func(a, b time.Duration) { stillWait, stillEvery = a, b }(stillWait, stillEvery)
	stillWait, stillEvery = 200*time.Millisecond, 50*time.Millisecond
	h := newBridgeHarness(t)
	h.session("web")
	w := &portWorld{listen: map[string][]int{"web": {5173}}, addr: map[string]string{"web:5173": echoServer(t, "dev")}}
	h.b.Tunnels, h.b.TunnelEvery = w.hooks(), 50*time.Millisecond
	h.b.Cookies = func(session string, port int) string {
		if session == "web" && port == 5173 {
			return "sid=lu-123"
		}
		return ""
	}
	h.ss.stillDelay = 300 * time.Millisecond
	start := time.Now()
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Port: 5173, Paths: []string{"/account", "/"}, Settings: "no"})
	if err != nil {
		t.Fatal(err)
	}
	defer h.b.StopTunnel(o.Project)
	if time.Since(start) > time.Second || o.Stills != 0 {
		t.Fatalf("waited %v for %d pictures", time.Since(start), o.Stills)
	}
	allStill := func() bool {
		p, _ := h.v.Project(o.Project)
		for _, f := range p.Frames {
			if !f.Still {
				return false
			}
		}
		return len(p.Frames) > 0
	}
	for i := 0; i < 3 && !allStill(); i++ {
		eventually(t, "the pictures", allStill)
	}
	// A frame added in Vicent gets one too, once.
	if _, err := h.b.AddScreen(ctx, "web", "", "/settings", "owner"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the new frame's picture", func() bool { return slices.Contains(h.v.StillPuts, o.Project+" /settings") })
	time.Sleep(300 * time.Millisecond)
	seen := map[string]int{}
	for _, p := range h.v.StillPuts {
		seen[p]++
	}
	for p, n := range seen {
		if n != 1 {
			t.Errorf("%s put %d times", p, n)
		}
	}
	h.ss.mu.Lock()
	for i, in := range h.ss.stillIn {
		if in != "sid=lu-123" || strings.Contains(h.ss.stillArgv[i], "lu-123") {
			t.Errorf("picture %d: stdin %q argv %q", i, in, h.ss.stillArgv[i])
		}
	}
	h.ss.mu.Unlock()
}

// An older Vicent (404): tried once, then left alone.
func TestPicturesOlderVicent(t *testing.T) {
	ctx := context.Background()
	defer func(a, b time.Duration) { stillWait, stillEvery = a, b }(stillWait, stillEvery)
	stillWait, stillEvery = 100*time.Millisecond, 20*time.Millisecond
	h := newBridgeHarness(t)
	h.v.NoStills = true
	h.session("web")
	w := &portWorld{listen: map[string][]int{"web": {5173}}, addr: map[string]string{"web:5173": echoServer(t, "dev")}}
	h.b.Tunnels, h.b.TunnelEvery = w.hooks(), 20*time.Millisecond
	h.ss.stillDelay = 200 * time.Millisecond
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Port: 5173, Paths: []string{"/a", "/b"}, Settings: "no"})
	if err != nil {
		t.Fatal(err)
	}
	defer h.b.StopTunnel(o.Project)
	eventually(t, "a try", func() bool { return h.puts("PUT /api/brine/projects/"+o.Project+"/frames/") == 1 })
	time.Sleep(500 * time.Millisecond)
	if n := h.puts("PUT /api/brine/projects/" + o.Project + "/frames/"); n != 1 {
		t.Fatalf("%d tries at an older Vicent", n)
	}
	_ = fakebridge.PNG
}

// The settings question again (Vicent asked): names, never values.
func TestSettingsAskedAgain(t *testing.T) {
	ctx := context.Background()
	h := newBridgeHarness(t)
	h.session("web")
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Paths: []string{"/"}, Settings: "no"})
	if err != nil {
		t.Fatal(err)
	}
	files, err := h.b.SettingsFiles(ctx, o.Project)
	b, _ := json.Marshal(files)
	if err != nil || !strings.Contains(string(b), "API_KEY") || strings.Contains(string(b), "very-secret") {
		t.Fatalf("%s %v", b, err)
	}
	if err := h.b.SetSettings(ctx, o.Project, true, "owner"); err != nil {
		t.Fatal(err)
	}
	if p, _ := h.v.Project(o.Project); p.Env["API_KEY"] != "very-secret" {
		t.Fatal("the yes did not reach Vicent")
	}
	if _, err := h.b.SettingsFiles(ctx, "nope"); err == nil {
		t.Fatal("a project that is not linked")
	}
}

// Each open sends every frame a fresh picture, over an old one too, even
// when the opening's own were late; a broken page gets none.
func TestPicturesFreshEachOpen(t *testing.T) {
	ctx := context.Background()
	defer func(a, b time.Duration) { stillWait, stillEvery = a, b }(stillWait, stillEvery)
	stillWait, stillEvery = 200*time.Millisecond, time.Hour
	h := newBridgeHarness(t)
	h.session("web")
	w := &portWorld{listen: map[string][]int{"web": {5173}}, addr: map[string]string{"web:5173": echoServer(t, "dev")}}
	h.b.Tunnels, h.b.TunnelEvery = w.hooks(), time.Hour
	h.ss.stillBroke = map[string]bool{"/broken": true}
	paths := []string{"/conta", "/", "/broken"}
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Port: 5173, Paths: paths, Settings: "no"})
	if err != nil {
		t.Fatal(err)
	}
	defer h.b.StopTunnel(o.Project)
	if o.Stills != 2 {
		t.Fatalf("%d pictures in the zip", o.Stills)
	}
	time.Sleep(300 * time.Millisecond)
	if len(h.v.Stills()) != 0 { // the zip had them all; /broken has none
		t.Fatalf("puts after the first open: %v", h.v.Stills())
	}
	h.ss.stillDelay = 400 * time.Millisecond // late: after stillWait
	o2, err := h.b.Open(ctx, OpenRequest{Session: "web", Port: 5173, Paths: paths, Settings: "no", Replace: true})
	if err != nil {
		t.Fatal(err)
	}
	if o2.Project != o.Project || o2.Stills != 0 {
		t.Fatalf("second open: %+v", o2)
	}
	want := []string{o.Project + " /conta", o.Project + " /"}
	eventually(t, "fresh pictures over the old ones", func() bool {
		return len(h.v.Stills()) >= 2
	})
	time.Sleep(500 * time.Millisecond)
	got := h.v.Stills()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("puts %v, want %v", got, want)
	}
}

// At an open, a frame whose page is broken now loses its old picture; one
// whose page failed otherwise (no server, a timeout) keeps it.
func TestPicturesDropBroken(t *testing.T) {
	ctx := context.Background()
	defer func(a, b time.Duration) { stillWait, stillEvery = a, b }(stillWait, stillEvery)
	stillWait, stillEvery = 200*time.Millisecond, time.Hour
	h := newBridgeHarness(t)
	h.session("web")
	w := &portWorld{listen: map[string][]int{"web": {5173}}, addr: map[string]string{"web:5173": echoServer(t, "dev")}}
	h.b.Tunnels, h.b.TunnelEvery = w.hooks(), time.Hour
	paths := []string{"/conta", "/", "/ok"}
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Port: 5173, Paths: paths, Settings: "no"})
	if err != nil {
		t.Fatal(err)
	}
	defer h.b.StopTunnel(o.Project)
	h.ss.mu.Lock()
	h.ss.stillBroke, h.ss.stillFail = map[string]bool{"/conta": true}, map[string]bool{"/": true}
	h.ss.mu.Unlock()
	if _, err := h.b.Open(ctx, OpenRequest{Session: "web", Port: 5173, Paths: paths, Settings: "no", Replace: true}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the broken page's picture gone", func() bool { return len(h.v.Drops()) > 0 })
	time.Sleep(300 * time.Millisecond)
	if d := h.v.Drops(); !slices.Equal(d, []string{o.Project + " /conta"}) {
		t.Fatalf("drops %v", d)
	}
	p, _ := h.v.Project(o.Project)
	for _, f := range p.Frames {
		if f.Still != (f.Path != "/conta") {
			t.Errorf("%s still=%v", f.Path, f.Still)
		}
	}
}

// Each frame's picture is taken at its own size: a phone frame as a phone.
func TestPicturesAtFrameSize(t *testing.T) {
	ctx := context.Background()
	defer func(a, b time.Duration) { stillWait, stillEvery = a, b }(stillWait, stillEvery)
	stillWait, stillEvery = 100*time.Millisecond, time.Hour
	h := newBridgeHarness(t)
	h.session("web")
	w := &portWorld{listen: map[string][]int{"web": {5173}}, addr: map[string]string{"web:5173": echoServer(t, "dev")}}
	h.b.Tunnels, h.b.TunnelEvery = w.hooks(), time.Hour
	paths := []string{"/a", "/b", "/c"}
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Port: 5173, Paths: paths, Settings: "no"})
	if err != nil {
		t.Fatal(err)
	}
	defer h.b.StopTunnel(o.Project)
	h.v.SizeFrame(o.Project, "/a", 390, 844)
	h.v.SizeFrame(o.Project, "/b", 1440, 900)
	h.ss.mu.Lock()
	h.ss.stillDelay, h.ss.stillArgv = 300*time.Millisecond, nil
	h.ss.mu.Unlock()
	if _, err := h.b.Open(ctx, OpenRequest{Session: "web", Port: 5173, Paths: paths, Settings: "no", Replace: true}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the pictures", func() bool { return len(h.v.Stills()) >= 3 })
	h.ss.mu.Lock()
	argv := strings.Join(h.ss.stillArgv, "\n")
	h.ss.mu.Unlock()
	for _, want := range []string{"/a 390 844", "/b 1440 900", "/c 1280 800"} {
		if !strings.Contains(argv, want) {
			t.Errorf("no picture %q in\n%s", want, argv)
		}
	}
}
