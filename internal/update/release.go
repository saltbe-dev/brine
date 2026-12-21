package update

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// A release install (scripts/get-release.sh) has no source checkout: just
// the binary in PREFIX/bin, stamped with its version. It updates from the
// repository's latest GitHub release: download the archive for this OS and
// CPU, check it against the release's SHA256SUMS, swap the binary, pull the
// new session image, restart.

// DefaultRepo is where releases come from (BRINE_REPO overrides it).
const DefaultRepo = "saltbe-dev/brine"

var semver = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)$`)

// newer reports whether version a is later than b (both X.Y.Z).
func newer(a, b string) bool {
	ma, mb := semver.FindStringSubmatch(a), semver.FindStringSubmatch(b)
	if ma == nil || mb == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(ma[i])
		y, _ := strconv.Atoi(mb[i])
		if x != y {
			return x > y
		}
	}
	return false
}

func (s *Service) repo() string {
	if r := os.Getenv("BRINE_REPO"); r != "" {
		return r
	}
	return DefaultRepo
}

// fetcher reads this repository's releases.
func (s *Service) fetcher() *Fetcher {
	return &Fetcher{Repo: s.repo(), API: s.API, Download: s.Download, UserAgent: "brine/" + s.Version, Signed: s.Signed}
}

// isRelease reports whether this is a release build installed in a bin
// folder without a source checkout.
func (s *Service) isRelease() bool {
	if fi, err := os.Stat(filepath.Join(s.Src, ".git")); err == nil && fi.IsDir() {
		return false
	}
	_, _, inBin := s.prefix()
	return inBin && semver.MatchString(s.Version)
}

// errNotFound is GitHub's answer for what does not exist and for what is
// private.
var errNotFound = errors.New("not found")

// fetchRelease returns the latest release's version and the subjects of the
// commits since this one (best effort).
func (s *Service) fetchRelease(ctx context.Context) (string, []string, error) {
	_, latest, notes, err := s.latestRelease(ctx)
	return latest, notes, err
}

// latestRelease is fetchRelease with the release itself.
func (s *Service) latestRelease(ctx context.Context) (Release, string, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	f := s.fetcher()
	rel, err := f.Latest(ctx)
	if errors.Is(err, ErrNoRelease) {
		if s.Signed == nil {
			return rel, "", nil, fmt.Errorf("%s is private or has no release; start Brine and update from Settings → Updates, which can use your GitHub sign-in", s.repo())
		}
		return rel, "", nil, fmt.Errorf("%s is private or has no release: %w", s.repo(), err)
	}
	if err != nil {
		return rel, "", nil, err
	}
	signed := rel.Signed
	latest := strings.TrimPrefix(rel.Tag, "v")
	if !semver.MatchString(latest) {
		return rel, "", nil, fmt.Errorf("the latest release has an unexpected tag %q", rel.Tag)
	}
	var notes []string
	if newer(latest, s.Version) {
		if signed {
			subj, _ := s.Signed.Subjects(ctx, s.repo(), "v"+s.Version, rel.Tag)
			for i := len(subj) - 1; i >= 0 && len(notes) < 30; i-- {
				if l := strings.TrimSpace(subj[i]); l != "" {
					notes = append(notes, l)
				}
			}
			return rel, latest, notes, nil
		}
		var cmp struct {
			Commits []struct {
				Commit struct {
					Message string `json:"message"`
				} `json:"commit"`
			} `json:"commits"`
		}
		if f.getJSON(ctx, f.apiBase()+"/repos/"+s.repo()+"/compare/v"+s.Version+"...v"+latest, &cmp) == nil {
			for i := len(cmp.Commits) - 1; i >= 0 && len(notes) < 30; i-- {
				subj, _, _ := strings.Cut(cmp.Commits[i].Commit.Message, "\n")
				if subj = strings.TrimSpace(subj); subj != "" {
					notes = append(notes, subj)
				}
			}
		}
	}
	return rel, latest, notes, nil
}

// installRelease replaces this binary with the latest release's and pulls
// its session image.
func (s *Service) installRelease(ctx context.Context, say func(string)) error {
	say("Getting the new version")
	rel, latest, notes, err := s.latestRelease(ctx)
	if err != nil {
		return err
	}
	s.change(func(st *State) { st.Latest, st.Notes = latest, notes })
	if !newer(latest, s.Version) {
		return fmt.Errorf("already on the latest release (%s)", s.Version)
	}
	file := "brine_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"

	say("Downloading Brine " + latest)
	dctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	tmp, err := os.CreateTemp("", "brine-update-*.tar.gz")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err := s.fetcher().Fetch(dctx, rel, file, tmp, 512<<20, nil); err != nil {
		return err
	}
	s.logLine("checksum ok: " + file)

	say("Installing")
	next := filepath.Join(filepath.Dir(s.Exe), ".brine.new")
	if err := extractBinary(tmp, next); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("cannot write to %s; update from a terminal instead: %s", filepath.Dir(s.Exe), s.releaseCommand())
		}
		return err
	}
	out, err := exec.CommandContext(ctx, next, "version").CombinedOutput()
	if err != nil || !strings.Contains(string(out), latest) {
		os.Remove(next)
		return fmt.Errorf("the new brine does not run as expected: %v: %s", err, strings.TrimSpace(string(out)))
	}
	// Renamed over the running binary: Linux and macOS keep the old file
	// alive for this process.
	if err := os.Rename(next, s.Exe); err != nil {
		os.Remove(next)
		return fmt.Errorf("could not replace %s (%v); update from a terminal instead: %s", s.Exe, err, s.releaseCommand())
	}
	s.logLine(strings.TrimSpace(string(out)))

	// The new binary names its own session image. Brine also pulls it on
	// start; doing it now keeps the restart short.
	if img, err := exec.CommandContext(ctx, s.Exe, "image").Output(); err == nil && s.Runtime != "" {
		image := strings.TrimSpace(string(img))
		say("Pulling the session image " + image)
		cmd := exec.CommandContext(ctx, s.Runtime, "pull", image)
		pr, pw := io.Pipe()
		cmd.Stdout, cmd.Stderr = pw, pw
		if err := cmd.Start(); err == nil {
			done := make(chan struct{})
			go func() {
				defer close(done)
				sc := bufio.NewScanner(pr)
				for sc.Scan() {
					s.logLine(sc.Text())
				}
			}()
			if err := cmd.Wait(); err != nil {
				s.logLine("could not pull it now (" + err.Error() + "); Brine pulls it on start")
			}
			pw.Close()
			<-done
		}
	}
	return nil
}

// releaseCommand is the get-release.sh line that installs the latest release
// over this binary, with its runtime and prefix.
func (s *Service) releaseCommand() string {
	cmd := "curl -fsSL https://raw.githubusercontent.com/" + s.repo() + "/main/scripts/get-release.sh | sh"
	var args []string
	if s.Runtime != "" {
		args = append(args, "--runtime", s.Runtime)
	}
	if prefix, _, ok := s.prefix(); ok {
		args = append(args, "--prefix", prefix)
	}
	if len(args) > 0 {
		cmd += " -s -- " + strings.Join(args, " ")
	}
	return cmd
}

// extractBinary writes the archive's "brine" file to dst (mode 0755).
func extractBinary(r io.Reader, dst string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		hd, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("the archive has no brine binary")
		}
		if err != nil {
			return err
		}
		if hd.Typeflag != tar.TypeReg || filepath.Base(hd.Name) != "brine" {
			continue
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, io.LimitReader(tr, 512<<20))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(dst)
		}
		return err
	}
}
