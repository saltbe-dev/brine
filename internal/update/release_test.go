//go:build linux || darwin

package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.1.4", "0.1.3", true}, {"0.2.0", "0.1.9", true}, {"1.0.0", "0.9.9", true}, {"0.1.10", "0.1.9", true},
		{"0.1.3", "0.1.3", false}, {"0.1.2", "0.1.3", false}, {"0.1.4", "0.1.0-dev", false}, {"x", "0.1.0", false},
	} {
		if got := newer(c.a, c.b); got != c.want {
			t.Errorf("newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

// fakeRelease serves a latest release of version, whose archive holds a
// "brine" script that prints that version.
func fakeRelease(t *testing.T, version string, corrupt bool) *httptest.Server {
	t.Helper()
	script := "#!/bin/sh\ncase \"$1\" in version) echo \"brine " + version + "\";; image) echo test/img:" + version + ";; esac\n"
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "brine_x/brine", Mode: 0o755, Size: int64(len(script)), Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte(script))
	_ = tw.Close()
	_ = gz.Close()
	archive := buf.Bytes()
	sum := sha256.Sum256(archive)
	if corrupt {
		sum[0] ^= 0xff
	}
	file := "brine_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/releases/latest", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name":"v` + version + `"}`))
	})
	mux.HandleFunc("/repos/o/r/compare/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"commits":[{"commit":{"message":"Older change"}},{"commit":{"message":"Newest change\n\nbody"}}]}`))
	})
	mux.HandleFunc("/o/r/releases/download/v"+version+"/SHA256SUMS", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(hex.EncodeToString(sum[:]) + "  ./" + file + "\n"))
	})
	mux.HandleFunc("/o/r/releases/download/v"+version+"/"+file, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func releaseService(t *testing.T, srv *httptest.Server) (*Service, string) {
	t.Helper()
	t.Setenv("BRINE_REPO", "o/r")
	exe := filepath.Join(t.TempDir(), "bin", "brine")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho brine 0.1.3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Service{Version: "0.1.3", Src: t.TempDir(), Exe: exe, API: srv.URL, Download: srv.URL}, exe
}

func TestReleaseUpdate(t *testing.T) {
	srv := fakeRelease(t, "0.1.4", false)
	s, exe := releaseService(t, srv)
	if st := s.State(); !st.Supported || st.Mode != "release" {
		t.Fatalf("release install not recognised: %+v", st)
	}
	st, err := s.Check(context.Background())
	if err != nil || !st.Available || st.Latest != "0.1.4" {
		t.Fatalf("check: %v %+v", err, st)
	}
	if len(st.Notes) != 2 || st.Notes[0] != "Newest change" {
		t.Fatalf("notes: %q", st.Notes)
	}
	if err := s.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(exe)
	if !strings.Contains(string(b), "brine 0.1.4") {
		t.Fatalf("binary not replaced: %s", b)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(exe), ".brine.new")); !os.IsNotExist(err) {
		t.Fatal("left a .brine.new behind")
	}
}

func TestReleaseUpdateRefusesBadChecksum(t *testing.T) {
	srv := fakeRelease(t, "0.1.4", true)
	s, exe := releaseService(t, srv)
	if err := s.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.Wait(ctx); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("want a checksum error, got %v", err)
	}
	if b, _ := os.ReadFile(exe); !strings.Contains(string(b), "0.1.3") {
		t.Fatal("binary changed despite a bad checksum")
	}
}

func TestReleaseUpToDate(t *testing.T) {
	srv := fakeRelease(t, "0.1.3", false)
	s, _ := releaseService(t, srv)
	st, err := s.Check(context.Background())
	if err != nil || st.Available {
		t.Fatalf("same version offered as an update: %v %+v", err, st)
	}
}

func TestReleaseCommand(t *testing.T) {
	t.Setenv("BRINE_REPO", "o/r")
	s := &Service{Exe: "/usr/local/bin/brine", Runtime: "podman"}
	want := "curl -fsSL https://raw.githubusercontent.com/o/r/main/scripts/get-release.sh | sh -s -- --runtime podman --prefix /usr/local"
	if got := s.releaseCommand(); got != want {
		t.Fatalf("got %q", got)
	}
	// A dev build without a checkout points at that command.
	s = &Service{Version: "0.1.0-dev", Src: t.TempDir(), Exe: "/usr/local/bin/brine", Runtime: "podman"}
	if st := s.State(); st.Supported || !strings.Contains(st.Why, want) {
		t.Fatalf("why: %q", st.Why)
	} else if st.WhyCode != "no-checkout" || len(st.WhyArgs) != 2 || st.WhyArgs[1] != want {
		t.Fatalf("why code: %q %q", st.WhyCode, st.WhyArgs)
	}
}

// fakeSigned serves what the sign-in would: the public server has nothing.
type fakeSigned struct {
	err  error
	srv  *httptest.Server
	dirs []string
}

func (f *fakeSigned) LatestTag(context.Context, string) (string, error) { return "v0.1.4", f.err }

func (f *fakeSigned) Subjects(context.Context, string, string, string) ([]string, error) {
	return []string{"Older change", "Newest change"}, f.err
}

func (f *fakeSigned) DownloadRelease(ctx context.Context, repo, tag string, files ...string) (string, error) {
	dir, err := os.MkdirTemp("", "signed-")
	if err != nil {
		return "", err
	}
	f.dirs = append(f.dirs, dir)
	for _, n := range files {
		var b bytes.Buffer
		if err := (&Fetcher{}).download(ctx, f.srv.URL+"/"+repo+"/releases/download/"+tag+"/"+n, &b, 1<<20); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, n), b.Bytes(), 0o600); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// A private repository answers 404: the release comes through the sign-in,
// with the same checksum check.
func TestPrivateReleaseUpdate(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		private := httptest.NewServer(http.NotFoundHandler())
		defer private.Close()
		s, exe := releaseService(t, private)
		if _, err := s.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "private") {
			t.Fatalf("without a sign-in: %v", err)
		}
		f := &fakeSigned{srv: fakeRelease(t, "0.1.4", corrupt), err: os.ErrPermission}
		s.Signed = f
		if _, err := s.Check(context.Background()); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("signed out: %v", err)
		}
		f.err = nil
		st, err := s.Check(context.Background())
		if err != nil || !st.Available || len(st.Notes) != 2 || st.Notes[0] != "Newest change" {
			t.Fatalf("check: %v %+v", err, st)
		}
		if err := s.Apply(context.Background()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err = s.Wait(ctx)
		b, _ := os.ReadFile(exe)
		if corrupt != (err != nil) || corrupt == strings.Contains(string(b), "brine 0.1.4") {
			t.Fatalf("corrupt %v: %v %s", corrupt, err, b)
		}
		if _, err := os.Stat(f.dirs[0]); !os.IsNotExist(err) {
			t.Fatal("left the download behind")
		}
	}
}

// The periodic check installs a newer release on its own when Auto says so,
// and only reports it otherwise.
func TestRunInstallsOnItsOwn(t *testing.T) {
	for _, auto := range []bool{true, false} {
		srv := fakeRelease(t, "0.1.4", false)
		s, exe := releaseService(t, srv)
		restarted := make(chan struct{}, 1)
		s.Restart = func() { restarted <- struct{}{} }
		s.Auto = func(context.Context) bool { return auto }
		ctx, cancel := context.WithCancel(context.Background())
		go s.Run(ctx, time.Millisecond, time.Hour)
		select {
		case <-restarted:
			if !auto {
				t.Fatal("installed with Auto off")
			}
			if b, _ := os.ReadFile(exe); !strings.Contains(string(b), "brine 0.1.4") {
				t.Fatalf("binary not replaced: %s", b)
			}
		case <-time.After(5 * time.Second):
			if auto {
				t.Fatal("did not install on its own")
			}
			if st := s.State(); !st.Available || st.Running {
				t.Fatalf("with Auto off, want reported only: %+v", st)
			}
		}
		cancel()
	}
}
