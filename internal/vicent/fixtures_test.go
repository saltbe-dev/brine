package vicent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/LucasUltremare/brine/internal/gitx"
)

var hexID = regexp.MustCompile(`\b[0-9a-f]{40}([0-9a-f]{24})?\b`)

// The bodies Brine sends Vicent, from Brine's own code, as JSON fixtures
// in testdata for Vicent's side to compare with: indented, the commits
// written <commit> and the link's id <link>, nothing else changed.
// BRINE_UPDATE_FIXTURES=1 writes them; else they must not change.
func TestBodyFixtures(t *testing.T) {
	ctx := context.Background()
	h := newBridgeHarness(t)
	h.session("web")
	w := &portWorld{listen: map[string][]int{"web": {5173}}, addr: map[string]string{"web:5173": echoServer(t, "dev")}}
	h.b.Tunnels, h.b.TunnelEvery = w.hooks(), time.Hour
	o, err := h.b.Open(ctx, OpenRequest{Session: "web", Port: 5173, Paths: []string{"/login", "/"}, Settings: "no"})
	if err != nil {
		t.Fatal(err)
	}
	defer h.b.StopTunnel(o.Project)
	l, _ := h.b.LinkFor(ctx, o.Project)

	repo := t.TempDir()
	h.git(repo, "init", "-q", "-b", "main")
	write(t, repo, "tokens.css", ":root{}\n")
	h.git(repo, "add", "-A")
	h.git(repo, "commit", "-q", "-m", "one")
	h.b.Refs = RefHooks{
		Repo: func(context.Context, RefSource) (string, string, string, error) {
			return repo, "design-system", "", nil
		},
		Bundle: gitx.New().Reference,
	}
	if _, err := h.b.AddReference(ctx, o.Project, RefSource{Kind: "project", ID: "p1"}, "owner"); err != nil {
		t.Fatal(err)
	}

	h.b.M.cfg.ChatLimits = func(context.Context) (map[string]int64, error) {
		return map[string]int64{"codex": 1797880850000}, nil
	}
	cctx, cancel := context.WithCancel(ctx)
	go h.b.RunCLIs(cctx, time.Hour)
	eventually(t, "the list", func() bool { return h.v.Body("clis") != nil })
	cancel()

	for name, body := range map[string][]byte{
		"clis": h.v.Body("clis"), "open-meta": h.v.Body("open-meta"), "reference-meta": h.v.Body("reference-meta"),
	} {
		s := hexID.ReplaceAllString(string(body), "<commit>")
		s = strings.ReplaceAll(s, l.ID, "<link>")
		var out bytes.Buffer
		if err := json.Indent(&out, []byte(s), "", "  "); err != nil {
			t.Fatalf("%s: %v: %s", name, err, s)
		}
		out.WriteByte('\n')
		file := filepath.Join("testdata", "bridge-"+name+".json")
		if os.Getenv("BRINE_UPDATE_FIXTURES") == "1" {
			if err := os.MkdirAll("testdata", 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, out.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(want, out.Bytes()) {
			t.Errorf("%s changed (BRINE_UPDATE_FIXTURES=1 writes it):\n%s", file, out.String())
		}
	}
}
