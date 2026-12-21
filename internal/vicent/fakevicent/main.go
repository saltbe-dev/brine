// fakevicent is a stand-in for Vicent in Brine's tests: the smallest program
// that keeps Vicent's side of the embedding contract (docs/vicent-tab.md).
// It is never shipped.
//
//	VICENT_EMBEDDED=1 VICENT_LISTEN=... VICENT_PREVIEW_LISTEN=... VICENT_EMBED_SECRET_FILE=... fakevicent up
//
// The secret's file is deleted once read, before the ports open.
// Interface (VICENT_LISTEN): everything needs X-Vicent-Embed (except GET
// /healthz, {"ok":true,"busy":false}); changes need Origin = X-Vicent-UI-Origin; pages may be framed
// by X-Vicent-Parent-Origin only. Frames (VICENT_PREVIEW_LISTEN): framed by
// X-Vicent-UI-Origin only. Both answer /echo (what reached them), /sse,
// /ws (an echo), /video (Range), POST /upload (bytes and SHA-256).
package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/LucasUltremare/brine/internal/vicent/fakebridge"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// video is what /video serves: 1 MiB that tells where each byte is.
var video = func() []byte {
	b := make([]byte, 1<<20)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return b
}()

func main() {
	if len(os.Args) < 2 || os.Args[1] != "up" {
		fmt.Fprintln(os.Stderr, "usage: fakevicent up")
		os.Exit(2)
	}
	if os.Getenv("VICENT_EMBEDDED") != "1" {
		fmt.Fprintln(os.Stderr, "fakevicent only plays the embedded mode")
		os.Exit(2)
	}
	// Read the secret, then delete its file before any port opens.
	b, err := os.ReadFile(os.Getenv("VICENT_EMBED_SECRET_FILE"))
	if err == nil {
		err = os.Remove(os.Getenv("VICENT_EMBED_SECRET_FILE"))
	}
	secret := strings.TrimSpace(string(b))
	if err != nil || len(secret) < 32 {
		fmt.Fprintln(os.Stderr, "fakevicent: no embed secret")
		os.Exit(1)
	}
	ui, err := net.Listen("tcp", os.Getenv("VICENT_LISTEN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	frames, err := net.Listen("tcp", os.Getenv("VICENT_PREVIEW_LISTEN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	go func() { _ = http.Serve(frames, framesHandler()) }()
	_ = http.Serve(ui, uiHandler(secret))
}

func uiHandler(secret string) http.Handler {
	mux := common()
	dir, _ := os.MkdirTemp("", "fakevicent-bridge")
	bridge := &fakebridge.Server{Secret: secret, Dir: dir}
	mux.Handle("/api/brine", bridge)
	mux.Handle("/api/brine/", bridge)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		parent := r.Header.Get("X-Vicent-Parent-Origin")
		p, _ := json.Marshal(parent)
		fmt.Fprintf(w, `<!doctype html><title>Vicent</title><p>fake</p><script>parent.postMessage({vicent:"ready"},%s)</script>`, p)
	})
	mux.HandleFunc("/set-cookie", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "vc", Value: "1", Path: "/", HttpOnly: true})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true,"busy":false}`)
			return
		}
		got := r.Header.Get("X-Vicent-Embed")
		if subtle.ConstantTimeCompare([]byte(got), []byte(secret)) != 1 {
			http.Error(w, "not embedded", http.StatusUnauthorized)
			return
		}
		uiOrigin := r.Header.Get("X-Vicent-UI-Origin")
		if strings.HasPrefix(r.URL.Path, "/api/brine") {
			mux.ServeHTTP(w, r) // Brine's server: no browser origin
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && (uiOrigin == "" || r.Header.Get("Origin") != uiOrigin) {
			http.Error(w, "bad origin", http.StatusForbidden)
			return
		}
		if parent := r.Header.Get("X-Vicent-Parent-Origin"); parent != "" {
			w.Header().Set("Content-Security-Policy", "frame-ancestors "+parent)
		}
		mux.ServeHTTP(w, r)
	})
}

func framesHandler() http.Handler {
	mux := common()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "<!doctype html><title>frame</title><p>project frame</p>")
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The browser checks every page around a frame: the interface, and
		// Brine around it.
		if ui := r.Header.Get("X-Vicent-UI-Origin"); ui != "" {
			w.Header().Set("Content-Security-Policy", "frame-ancestors "+ui+" "+r.Header.Get("X-Vicent-Parent-Origin"))
		}
		mux.ServeHTTP(w, r)
	})
}

// common are the routes both ports answer.
func common() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		var names []string
		for _, c := range r.Cookies() {
			names = append(names, c.Name)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"host": r.Host, "headers": r.Header, "cookies": names,
		})
	})
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 3 {
			fmt.Fprintf(w, "data: %d\n\n", i)
			w.(http.Flusher).Flush()
			select {
			case <-time.After(200 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/video", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "v.mp4", time.Unix(0, 0), bytes.NewReader(video))
	})
	mux.HandleFunc("POST /upload", func(w http.ResponseWriter, r *http.Request) {
		h := sha256.New()
		n, err := io.Copy(h, r.Body)
		_ = json.NewEncoder(w).Encode(map[string]any{"bytes": n, "sha256": hex.EncodeToString(h.Sum(nil)), "err": fmt.Sprint(err)})
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		// As Vite does: the browser's Origin must be the public origin
		// Brine announced for this port.
		var allowed []string
		for _, k := range []string{"X-Vicent-UI-Origin", "X-Vicent-Preview-Origin"} {
			if u, err := url.Parse(r.Header.Get(k)); err == nil && u.Host != "" {
				allowed = append(allowed, u.Host)
			}
		}
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: allowed})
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
	return mux
}
