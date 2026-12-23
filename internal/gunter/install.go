package gunter

import (
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LucasUltremare/brine/internal/update"
)

// Install and update (contract v1, section 1): a static Linux binary from a
// release of saltbe-dev/gunter, checked twice: against the release's
// SHA256SUMS (internal/update) and against the checksum pinned here. Only a
// pinned release is ever installed: a checksum read from the same place as
// the binary proves nothing on its own. A new Gunter comes with a new Brine
// that pins it.

// Pins are the releases this Brine may install: version (X.Y.Z) → binary
// name → SHA-256 (hex). Add a release here, with the sums of its
// SHA256SUMS checked by hand, to offer it.
var Pins = map[string]map[string]string{
	"0.1.0": {
		"gunter_linux_amd64": "b28810226ce9d172f597f4666b7010f4705843f8a3e054ead33697a9fac64dd1",
		"gunter_linux_arm64": "e3e55f9a5b48637863ce3093109397a15ddd08ac712ac9d916b52690362b285e",
	},
}

// Errors of install and remove.
var (
	ErrBusy       = errors.New("Gunter is being installed")
	ErrNoRelease  = errors.New("this Brine pins no release of Gunter yet")
	ErrExternal   = errors.New("this Gunter is your own (BRINE_GUNTER_BIN): Brine does not install over it or remove it")
	ErrNotPresent = errors.New("Gunter is not installed")
)

// maxBinary bounds the download.
const maxBinary = 256 << 20

var versionRe = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// asset is the binary for the containers' CPU.
func (m *Manager) asset() string { return "gunter_linux_" + m.cfg.Arch }

// pinned is the newest pinned release with a binary for this CPU, and its
// checksum ("" when none).
func (m *Manager) pinned() (version, sum string) {
	for v, files := range Pins {
		s := strings.ToLower(files[m.asset()])
		if !versionRe.MatchString(v) || len(s) != 64 {
			continue
		}
		if version == "" || newer(v, version) {
			version, sum = v, s
		}
	}
	return version, sum
}

// Install job.
type job struct {
	cancel   context.CancelFunc
	progress Progress
	done     chan struct{}
}

// Progress is the progress of an install or update.
type Progress struct {
	Phase string `json:"phase"` // download, install, done, failed
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
	Error string `json:"error,omitempty"`
}

// Install downloads and installs the pinned release in the background (an
// update when an older one is installed). When it is done, Gunter starts
// if it is turned on.
func (m *Manager) Install() error {
	if m.cfg.EnvBin != "" {
		return ErrExternal
	}
	if v, _ := m.pinned(); v == "" {
		return ErrNoRelease
	}
	m.mu.Lock()
	if m.job != nil && m.job.progress.Phase != "done" && m.job.progress.Phase != "failed" {
		m.mu.Unlock()
		return ErrBusy
	}
	ctx, cancel := context.WithCancel(context.Background())
	j := &job{cancel: cancel, progress: Progress{Phase: "download"}, done: make(chan struct{})}
	m.job = j
	m.mu.Unlock()
	m.publish()
	go func() {
		defer close(j.done)
		defer cancel()
		err := m.install(ctx, j)
		m.mu.Lock()
		switch {
		case err == nil:
			j.progress.Phase = "done"
		case ctx.Err() != nil:
			m.job = nil
		default:
			j.progress.Phase, j.progress.Error = "failed", err.Error()
		}
		m.mu.Unlock()
		if err != nil && ctx.Err() == nil {
			m.cfg.Log.Warn("gunter: install failed", "err", err)
		}
		if err == nil {
			m.cfg.Log.Info("gunter installed", "version", m.Version())
			if m.Enabled(context.Background()) {
				m.Start()
			}
		}
		m.publish()
	}()
	return nil
}

// Cancel stops an install; nothing of it stays.
func (m *Manager) Cancel() {
	m.mu.Lock()
	j := m.job
	m.mu.Unlock()
	if j == nil {
		return
	}
	j.cancel()
	<-j.done
	m.publish()
}

// Wait waits for the running install (tests).
func (m *Manager) Wait() {
	m.mu.Lock()
	j := m.job
	m.mu.Unlock()
	if j != nil {
		<-j.done
	}
}

func (m *Manager) install(ctx context.Context, j *job) error {
	if m.cfg.Fetcher == nil {
		return ErrNoRelease
	}
	version, sum := m.pinned()
	if version == "" {
		return ErrNoRelease
	}
	// The latest release says whether the repository is read with the
	// GitHub sign-in (private); the pinned one is what is downloaded.
	latest, err := m.cfg.Fetcher.Latest(ctx)
	if err != nil {
		return err
	}
	rel := update.Release{Tag: "v" + version, Signed: latest.Signed}
	if latest.Tag == rel.Tag {
		rel.Sizes = latest.Sizes
	}
	if err := os.MkdirAll(m.Dir(), 0o700); err != nil {
		return err
	}
	work, err := os.MkdirTemp(m.Dir(), ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	f, err := os.OpenFile(filepath.Join(work, "gunter"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o755)
	if err != nil {
		return err
	}
	defer f.Close()
	var lmu sync.Mutex
	var last time.Time
	err = m.cfg.Fetcher.Fetch(ctx, rel, m.asset(), f, maxBinary, func(done, total int64) {
		m.mu.Lock()
		j.progress.Done, j.progress.Total = done, total
		m.mu.Unlock()
		lmu.Lock()
		due := time.Since(last) > 300*time.Millisecond
		if due {
			last = time.Now()
		}
		lmu.Unlock()
		if due {
			m.publish()
		}
	})
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("the download stopped before its end")
	}
	if err != nil {
		return err
	}
	m.mu.Lock()
	j.progress.Phase = "install"
	m.mu.Unlock()
	m.publish()
	if err := checkPin(f, sum); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := checkELF(filepath.Join(work, "gunter"), m.cfg.Arch); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(work, "VERSION"), []byte(version+"\n"), 0o600); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The binary first, VERSION after it: each rename replaces at once.
	for _, n := range []string{"gunter", "VERSION"} {
		if err := os.Rename(filepath.Join(work, n), filepath.Join(m.Dir(), n)); err != nil {
			return err
		}
	}
	return nil
}

// checkPin compares the downloaded file with the pinned checksum.
func checkPin(f io.ReadSeeker, want string) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != strings.ToLower(want) {
		return errors.New("the binary does not match the checksum this Brine pins: it was not installed")
	}
	return nil
}

// checkELF refuses what is not a Linux program for arch.
func checkELF(file, arch string) error {
	f, err := elf.Open(file)
	if err != nil {
		return errors.New("not a Linux program")
	}
	defer f.Close()
	want := map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}[arch]
	if f.Machine != want || f.Class != elf.ELFCLASS64 || (f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN) {
		return fmt.Errorf("built for %v, not for %s", f.Machine, arch)
	}
	return nil
}

// newer reports whether version a is later than b (X.Y.Z); any release is
// newer than an unknown version.
func newer(a, b string) bool {
	if !versionRe.MatchString(a) {
		return false
	}
	if !versionRe.MatchString(b) {
		return true
	}
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := range 3 {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x > y
		}
	}
	return false
}
