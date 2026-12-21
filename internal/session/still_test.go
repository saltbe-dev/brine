package session_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/execx"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/session/bridgetest"
)

// A page behind a sign-in: the picture shows what the person sees, with
// their cookies, and the cookies go on stdin only.
func TestStillWithCookies(t *testing.T) {
	if _, err := os.Stat("/opt/chrome-headless-shell/chrome"); err != nil {
		t.Skip("no headless Chrome here")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no node here")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		color := "rgb(255,0,0)" // signed out
		if c, err := r.Cookie("sid"); err == nil && c.Value == "lu-123" {
			color = "rgb(0,255,0)"
		}
		fmt.Fprintf(w, `<html><body style="margin:0;background:%s"></body></html>`, color)
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	port := l.Addr().(*net.TCPAddr).Port

	var argvs [][]string
	ran := &bridgetest.Ran{}
	ws := bridgetest.Local(t, t.TempDir(), ran)
	exec0 := ws.Exec
	ws.Exec = func(ctx context.Context, argv []string, o env.ExecOpts) (execx.Result, error) {
		argvs = append(argvs, argv)
		return exec0(ctx, argv, o)
	}
	center := func(b []byte) (uint32, uint32) {
		img, err := png.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		r, g, _, _ := img.At(img.Bounds().Dx()/2, img.Bounds().Dy()/2).RGBA()
		return r >> 8, g >> 8
	}
	b, err := ws.Still(context.Background(), port, "/account", 390, 844, "theme=dark; sid=lu-123")
	if err != nil {
		t.Fatal(err)
	}
	if r, g := center(b); g < 200 || r > 50 {
		t.Fatalf("not the signed-in page: r=%d g=%d", r, g)
	}
	b, err = ws.Still(context.Background(), port, "/account", 390, 844, "")
	if err != nil {
		t.Fatal(err)
	}
	if r, g := center(b); r < 200 || g > 50 {
		t.Fatalf("not the signed-out page: r=%d g=%d", r, g)
	}
	for _, a := range argvs {
		if strings.Contains(strings.Join(a, " "), "lu-123") {
			t.Fatal("a cookie in argv")
		}
	}
}

// A broken page (a dev server's error overlay, a 5xx) gets no picture,
// nor does a port with nothing listening, which is not broken; a good one does, with no cookies at all.
func TestStillOfBrokenPage(t *testing.T) {
	if _, err := os.Stat("/opt/chrome-headless-shell/chrome"); err != nil {
		t.Skip("no headless Chrome here")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no node here")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vite":
			fmt.Fprint(w, `<html><body>app<script>customElements.define('vite-error-overlay',class extends HTMLElement{});document.body.appendChild(document.createElement('vite-error-overlay'))</script></body></html>`)
		case "/next":
			fmt.Fprint(w, `<html><body><nextjs-portal></nextjs-portal><script>document.querySelector('nextjs-portal').attachShadow({mode:'open'}).innerHTML='<div data-nextjs-dialog>x</div>'</script></body></html>`)
		case "/next-badge":
			fmt.Fprint(w, `<html><body>ok<nextjs-portal></nextjs-portal><script>document.querySelector('nextjs-portal').attachShadow({mode:'open'}).innerHTML='<button>1 issue</button>'</script></body></html>`)
		case "/500":
			w.WriteHeader(500)
			fmt.Fprint(w, "Internal Server Error")
		default:
			fmt.Fprint(w, `<html><body>fine</body></html>`)
		}
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	port := l.Addr().(*net.TCPAddr).Port
	ws := bridgetest.Local(t, t.TempDir(), &bridgetest.Ran{})
	for p, broken := range map[string]bool{"/vite": true, "/next": true, "/500": true, "/next-badge": false, "/": false} {
		_, err := ws.Still(context.Background(), port, p, 640, 480, "")
		if broken != errors.Is(err, session.ErrBrokenPage) || (!broken && err != nil) {
			t.Errorf("%s: %v", p, err)
		}
	}
	l2, _ := net.Listen("tcp", "127.0.0.1:0")
	gone := l2.Addr().(*net.TCPAddr).Port
	l2.Close()
	if _, err := ws.Still(context.Background(), gone, "/", 640, 480, ""); err == nil || errors.Is(err, session.ErrBrokenPage) {
		t.Errorf("nothing listening: %v, not broken", err)
	}
}
