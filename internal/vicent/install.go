package vicent

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LucasUltremare/brine/internal/update"
)

// Errors of install and remove.
var (
	ErrBusy       = errors.New("Vicent is being installed")
	ErrNoRelease  = errors.New("no release of Vicent is available yet")
	ErrExternal   = errors.New("this Vicent is your own (BRINE_VICENT_BIN): Brine does not install over it or remove it")
	ErrNotPresent = errors.New("Vicent is not installed")
)

// Limits of a release.
const (
	maxArchive = 1 << 30   // the .tar.gz
	maxFile    = 512 << 20 // each binary in it
)

// files are what Brine takes from a release, and nothing else: Vicent, and
// ffmpeg and ffprobe when the release ships them.
var files = []string{"vicent", "ffmpeg", "ffprobe"}

var versionRe = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// releaseCache is the latest release, looked up at most every 10 minutes.
type releaseCache struct {
	at       time.Time
	checking bool
	rel      update.Release
	version  string
	err      error
}

const releaseTTL = 10 * time.Minute

func (c releaseCache) status() (string, string, int64) {
	switch {
	case c.at.IsZero():
		return "checking", "", 0
	case c.err != nil || c.version == "":
		return "none", "", 0
	}
	return "available", c.version, 0
}

// asset is the release file for this computer's containers.
func (m *Manager) asset(version string) string {
	return "vicent_" + version + "_linux_" + m.cfg.Arch + ".tar.gz"
}

// CheckRelease looks for the latest release in the background, unless it was
// looked up recently (or force).
func (m *Manager) CheckRelease(force bool) {
	m.mu.Lock()
	if m.rel.checking || (!force && !m.rel.at.IsZero() && time.Since(m.rel.at) < releaseTTL) || m.cfg.Fetcher == nil {
		m.mu.Unlock()
		return
	}
	m.rel.checking = true
	m.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		rel, version, err := m.latest(ctx)
		m.mu.Lock()
		m.rel = releaseCache{at: time.Now(), rel: rel, version: version, err: err}
		m.mu.Unlock()
		if err != nil && !errors.Is(err, ErrNoRelease) {
			m.cfg.Log.Info("vicent: no release", "err", err)
		}
		m.publish()
	}()
}

// latest returns the latest release, if it has a file for these containers.
func (m *Manager) latest(ctx context.Context) (update.Release, string, error) {
	if m.cfg.Arch != "amd64" && m.cfg.Arch != "arm64" {
		return update.Release{}, "", fmt.Errorf("%w: Vicent runs on amd64 and arm64 only", ErrNoRelease)
	}
	rel, err := m.cfg.Fetcher.Latest(ctx)
	if errors.Is(err, update.ErrNoRelease) {
		return rel, "", fmt.Errorf("%w: %v", ErrNoRelease, err)
	}
	if err != nil {
		return rel, "", err
	}
	version := strings.TrimPrefix(rel.Tag, "v")
	if !versionRe.MatchString(version) {
		return rel, "", fmt.Errorf("%w: unexpected tag %q", ErrNoRelease, rel.Tag)
	}
	// A release that lists its files must have ours.
	if len(rel.Sizes) > 0 {
		if _, ok := rel.Sizes[m.asset(version)]; !ok {
			return rel, "", fmt.Errorf("%w: %s has no %s", ErrNoRelease, rel.Tag, m.asset(version))
		}
	}
	return rel, version, nil
}

func (m *Manager) releaseSize() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rel.version == "" {
		return 0
	}
	return m.rel.rel.Sizes[m.asset(m.rel.version)]
}

// job is an install or update running in the background.
type job struct {
	cancel   context.CancelFunc
	progress Install
	done     chan struct{}
}

// Install downloads and installs the latest release in the background (an
// update when one is installed). Leaving the page does not stop it; Cancel
// does. When it is done, Vicent starts.
func (m *Manager) Install() error {
	if m.cfg.EnvBin != "" {
		return ErrExternal
	}
	m.mu.Lock()
	if m.job != nil && m.job.progress.Phase != "done" && m.job.progress.Phase != "failed" {
		m.mu.Unlock()
		return ErrBusy
	}
	ctx, cancel := context.WithCancel(context.Background())
	j := &job{cancel: cancel, progress: Install{Phase: "download"}, done: make(chan struct{})}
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
			m.job = nil // cancelled: as if never asked
		default:
			j.progress.Phase, j.progress.Error = "failed", err.Error()
		}
		m.mu.Unlock()
		m.sizes.reset()
		if err != nil && ctx.Err() == nil {
			m.cfg.Log.Warn("vicent: install failed", "err", err)
		}
		if err == nil {
			m.cfg.Log.Info("vicent installed", "version", m.Version())
			m.setState(StateOff, "")
			m.publish()
			m.Start() // the tab opens it as soon as it answers
			return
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

func (m *Manager) progress(j *job, phase string, done, total int64) {
	m.mu.Lock()
	j.progress.Phase, j.progress.Done, j.progress.Total = phase, done, total
	m.mu.Unlock()
}

// install fetches the release, checks it and swaps the files in. A failure
// at any point leaves the installed version as it was, and no partial file.
func (m *Manager) install(ctx context.Context, j *job) error {
	if m.cfg.Fetcher == nil {
		return ErrNoRelease
	}
	rel, version, err := m.latest(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.rel = releaseCache{at: time.Now(), rel: rel, version: version}
	m.mu.Unlock()
	if err := os.MkdirAll(m.Dir(), 0o700); err != nil {
		return err
	}
	work, err := os.MkdirTemp(m.Dir(), ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	archive, err := os.Create(filepath.Join(work, "release.tar.gz"))
	if err != nil {
		return err
	}
	defer archive.Close()
	file := m.asset(version)
	total := rel.Sizes[file]
	m.progress(j, "download", 0, total)
	var last time.Time
	var lmu sync.Mutex
	err = m.cfg.Fetcher.Fetch(ctx, rel, file, archive, maxArchive, func(done, size int64) {
		m.progress(j, "download", done, size)
		lmu.Lock()
		due := time.Since(last) > 300*time.Millisecond || (size > 0 && done >= size)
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
	m.progress(j, "install", total, total)
	m.publish()
	stage := filepath.Join(work, "stage")
	if err := os.Mkdir(stage, 0o700); err != nil {
		return err
	}
	got, err := extract(archive, stage)
	if err != nil {
		return err
	}
	if !got["vicent"] {
		return errors.New("the release has no vicent binary")
	}
	for f := range got {
		if err := checkELF(filepath.Join(stage, f), m.cfg.Arch); err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
	}
	if err := os.WriteFile(filepath.Join(stage, "VERSION"), []byte(version+"\n"), 0o600); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Each file is renamed into place, which replaces it at once; Vicent
	// last, and VERSION after it. A running container keeps the files it
	// started with until it is made again.
	for _, f := range []string{"ffmpeg", "ffprobe", "vicent", "VERSION"} {
		dst := filepath.Join(m.Dir(), f)
		if f != "VERSION" && !got[f] {
			_ = os.Remove(dst) // a release without it: not an older one's
			continue
		}
		if err := os.Rename(filepath.Join(stage, f), dst); err != nil {
			return err
		}
	}
	return nil
}

// extract writes the release's files (files) into dir. An archive with a
// path that leaves its folder, a link or a device, is refused as a whole.
func extract(r io.Reader, dir string) (map[string]bool, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("the release is not a .tar.gz: %w", err)
	}
	tr := tar.NewReader(gz)
	want := map[string]bool{}
	for _, f := range files {
		want[f] = true
	}
	got := map[string]bool{}
	for {
		hd, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return got, nil
		}
		if err != nil {
			return nil, fmt.Errorf("the release archive is damaged: %w", err)
		}
		name := strings.TrimPrefix(hd.Name, "./")
		if name == "" || strings.HasPrefix(name, "/") || strings.Contains(hd.Name, "\\") || path.Clean(name) != strings.TrimSuffix(name, "/") ||
			strings.HasPrefix(path.Clean(name), "..") || strings.Contains(name, "/../") {
			return nil, fmt.Errorf("the release archive has an unsafe path %q", hd.Name)
		}
		switch hd.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return nil, fmt.Errorf("the release archive has a link or special file %q", hd.Name)
		}
		base := path.Base(name)
		// vicent, or one folder down (vicent_1.2.3_linux_amd64/vicent).
		if !want[base] || strings.Count(name, "/") > 1 || got[base] {
			continue
		}
		if hd.Size > maxFile {
			return nil, fmt.Errorf("%s in the release is larger than expected", base)
		}
		f, err := os.OpenFile(filepath.Join(dir, base), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
		if err != nil {
			return nil, err
		}
		_, err = io.Copy(f, io.LimitReader(tr, maxFile))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
		got[base] = true
	}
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
