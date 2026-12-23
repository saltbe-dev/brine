package gunter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/update"
)

// releaseServer serves one release of Gunter as GitHub would.
func releaseServer(t *testing.T, tag string, bin []byte) *httptest.Server {
	t.Helper()
	asset := "gunter_linux_" + runtime.GOARCH
	sum := sha256.Sum256(bin)
	sums := hex.EncodeToString(sum[:]) + "  " + asset + "\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + Repo + "/releases/latest":
			_, _ = w.Write([]byte(`{"tag_name":"` + tag + `","assets":[{"name":"` + asset + `","size":` + itoa(len(bin)) + `}]}`))
		case "/" + Repo + "/releases/download/" + tag + "/SHA256SUMS":
			_, _ = w.Write([]byte(sums))
		case "/" + Repo + "/releases/download/" + tag + "/" + asset:
			_, _ = w.Write(bin)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func itoa(n int) string {
	var b []byte
	if n == 0 {
		return "0"
	}
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func installManager(t *testing.T, srv *httptest.Server) *Manager {
	return New(Config{DataDir: t.TempDir(), Instance: "t", Settings: &fakeSettings{}, Secrets: &fakeSecrets{},
		Fetcher: &update.Fetcher{Repo: Repo, API: srv.URL, Download: srv.URL, Client: srv.Client()},
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil))})
}

func TestInstallOnlyThePinnedRelease(t *testing.T) {
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		t.Skip("needs a Linux binary of this CPU")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(bin)
	srv := releaseServer(t, "v1.2.3", bin)
	asset := "gunter_linux_" + runtime.GOARCH
	defer func(p map[string]map[string]string) { Pins = p }(Pins)

	// Nothing pinned: nothing offered, nothing downloaded.
	Pins = map[string]map[string]string{}
	m := installManager(t, srv)
	if err := m.Install(); !errors.Is(err, ErrNoRelease) {
		t.Fatalf("unpinned: %v", err)
	}

	// Pinned with another checksum: the release's own SHA256SUMS agrees
	// with the binary, but the pin does not, so it is refused.
	Pins = map[string]map[string]string{"1.2.3": {asset: strings.Repeat("ab", 32)}}
	m = installManager(t, srv)
	if err := m.Install(); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	st := m.Status(context.Background())
	if st.Installed || st.Install == nil || st.Install.Phase != "failed" || !strings.Contains(st.Install.Error, "pins") {
		t.Fatalf("wrong pin: %+v %+v", st, st.Install)
	}
	if left, _ := filepath.Glob(filepath.Join(m.Dir(), ".install-*")); len(left) != 0 {
		t.Fatalf("left %v", left)
	}

	// Pinned right: installed, its version known.
	Pins = map[string]map[string]string{"1.2.3": {asset: hex.EncodeToString(sum[:])}, "1.0.0": {asset: strings.Repeat("00", 32)}}
	m = installManager(t, srv)
	if err := m.Install(); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	st = m.Status(context.Background())
	if !st.Installed || st.Version != "1.2.3" || st.Update {
		t.Fatalf("installed: %+v %+v", st, st.Install)
	}
	fi, err := os.Stat(m.Bin())
	if err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("binary %v", err)
	}
	// A newer pin is an update.
	Pins["1.3.0"] = map[string]string{asset: strings.Repeat("cd", 32)}
	if st := m.Status(context.Background()); !st.Update || st.Pinned != "1.3.0" {
		t.Fatalf("update: %+v", st)
	}
}

// Every pin is a version with a full checksum for both CPUs.
func TestPinsAreComplete(t *testing.T) {
	for v, files := range Pins {
		if !versionRe.MatchString(v) {
			t.Errorf("version %q", v)
		}
		for _, asset := range []string{"gunter_linux_amd64", "gunter_linux_arm64"} {
			if b, err := hex.DecodeString(files[asset]); err != nil || len(b) != sha256.Size {
				t.Errorf("%s %s: checksum %q", v, asset, files[asset])
			}
		}
	}
}
