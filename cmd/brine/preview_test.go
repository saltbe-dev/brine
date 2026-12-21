package main

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/netx"
	"github.com/LucasUltremare/brine/internal/preview"
	"github.com/LucasUltremare/brine/internal/vicent"
)

func TestPreviewFrames(t *testing.T) {
	p := &previewSetup{}
	if p.frames(httptest.NewRequest("GET", "http://127.0.0.1:7433/", nil)) != nil || p.handler() != nil || p.ports() != nil {
		t.Fatal("preview off, yet something is served")
	}
	p.svc = preview.New(preview.Config{Ports: []int{7440, 7441}})
	defer p.close()
	for host, want := range map[string]string{
		"127.0.0.1:7433":      "http://127.0.0.1:7440 http://127.0.0.1:7441",
		"localhost:7433":      "http://localhost:7440 http://localhost:7441",
		"[::1]:7433":          "http://[::1]:7440 http://[::1]:7441",
		"192.168.1.20:7433":   "", // no network manager: not a preview host
		"brine.example.com":   "",
		"evil.example.com:80": "",
	} {
		r := httptest.NewRequest("GET", "http://"+host+"/", nil)
		r.Host = host
		if got := strings.Join(p.frames(r), " "); got != want {
			t.Errorf("%s: %q, want %q", host, got, want)
		}
	}
	if _, err := startPreview("80", "127.0.0.1", nil, nil, nil, nil, nil, nil); err == nil {
		t.Error("a privileged first port was accepted")
	}
	if p, err := startPreview("off", "127.0.0.1", nil, nil, nil, nil, nil, nil); err != nil || p.svc != nil {
		t.Error("off is not off")
	}
}

func TestUIOriginFor(t *testing.T) {
	addrs := []netx.Address{
		{Kind: "tailscale", URL: "https://box.tail1.ts.net", Secure: true},
		{Kind: "tunnel", URL: "https://brine.example.com", Secure: true},
		{Kind: "lan", URL: "http://192.168.1.20:7435"},
		{Kind: "local", URL: "http://127.0.0.1:7433"},
	}
	for _, c := range []struct{ scheme, host, want string }{
		{"http", "127.0.0.1", "http://127.0.0.1:7433"},
		{"http", "localhost", "http://localhost:7433"},
		{"http", "::1", "http://[::1]:7433"},
		{"http", "192.168.1.20", "http://192.168.1.20:7435"},
		{"https", "box.tail1.ts.net", "https://box.tail1.ts.net"},
		{"http", "box.tail1.ts.net", ""}, // not how the UI is served there
		{"https", "brine.example.com", ""},
		{"http", "192.168.1.99", ""},
	} {
		if got := uiOriginFor(addrs, c.scheme, c.host); got != c.want {
			t.Errorf("%s://%s: %q, want %q", c.scheme, c.host, got, c.want)
		}
	}
	// The MagicDNS short name over plain HTTP.
	plain := []netx.Address{{Kind: "tailscale", URL: "http://box.tail1.ts.net:7433"}}
	if got := uiOriginFor(plain, "http", "box"); got != "http://box:7433" {
		t.Errorf("short name: %q", got)
	}
}

func TestVicentApp(t *testing.T) {
	if a, err := vicentApp("off", nil); a != nil || err != nil {
		t.Fatal("off is not off")
	}
	if _, err := vicentApp("80", &vicent.Manager{}); err == nil {
		t.Fatal("a privileged port was accepted")
	}
	a, err := vicentApp("7436", &vicent.Manager{})
	if err != nil || a.UIPort != 7436 || a.FramesPort != 7437 || a.UICPort != 7633 || a.FramesCPort != 7634 ||
		a.Headers.Secret != "X-Vicent-Embed" || a.HeaderPrefix != "X-Vicent-" {
		t.Fatalf("%+v %v", a, err)
	}
	p := &previewSetup{svc: preview.New(preview.Config{Ports: []int{7440}}), app: a}
	defer p.svc.Close()
	if got := fmt.Sprint(p.ports()); got != "[7440 7436 7437]" {
		t.Errorf("ports %s", got)
	}
	r := httptest.NewRequest("GET", "http://127.0.0.1:7433/", nil)
	if got := strings.Join(p.frames(r), " "); got != "http://127.0.0.1:7440 http://127.0.0.1:7436" {
		t.Errorf("the UI frames %q (Vicent's frames port is framed by its interface only)", got)
	}
}
