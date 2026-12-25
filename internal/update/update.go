// Package update keeps Brine current. A source install (get.sh clones the
// repository into ~/.local/share/brine-src and builds it) updates by
// fetching that branch, checking it out and running the new
// scripts/install.sh. A release install (get-release.sh) updates from the
// latest GitHub release (release.go). Either way the daemon then restarts on
// the new binary; sessions are containers, so they keep running.
package update

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// EventChanged is published with the State whenever it changes.
const EventChanged = "update.changed"

// ErrBusy is returned when an update is already running.
var ErrBusy = errors.New("an update is already running")

// ErrUnsupported is returned when this install cannot update itself.
var ErrUnsupported = errors.New("this Brine cannot update itself")

const keepLines = 400

// State is what Settings → Updates shows.
type State struct {
	Version   string `json:"version"`
	Current   string `json:"current,omitempty"` // commit this binary was built from
	Branch    string `json:"branch,omitempty"`
	Mode      string `json:"mode,omitempty"` // "source" or "release"
	Supported bool   `json:"supported"`
	Why       string `json:"why,omitempty"` // when not supported
	// WhyCode and WhyArgs say it for the UI to put in words of its own:
	// "no-checkout" (src, command), "not-source" (src), "no-bin" (exe).
	WhyCode   string     `json:"why_code,omitempty"`
	WhyArgs   []string   `json:"why_args,omitempty"`
	Latest    string     `json:"latest,omitempty"`
	Available bool       `json:"available"`
	Notes     []string   `json:"notes,omitempty"` // what changed, newest first
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	CheckErr  string     `json:"check_error,omitempty"`
	Checking  bool       `json:"checking"`
	Running   bool       `json:"running"`
	Step      string     `json:"step,omitempty"`
	Lines     int        `json:"lines"`         // lines logged by the current or last update
	Log       []string   `json:"log,omitempty"` // its last lines
	Error     string     `json:"error,omitempty"`
	Restart   bool       `json:"restarting,omitempty"`
	Updated   string     `json:"updated_from,omitempty"` // set after a restart into a new build
}

// Service checks for and applies updates. Safe for concurrent use.
type Service struct {
	Version string
	Commit  string // stamped at build time (-X main.commit), may be empty
	Src     string // the source checkout (see SourceDir)
	Exe     string // this binary, resolved at start (before it is replaced)
	Runtime string // docker or podman, passed to install.sh
	LogFile string // full log of the last update
	Log     *slog.Logger
	Publish func(typ string, data any)
	// Restart is called after a successful install. nil: just report.
	Restart func()
	// Auto says whether a newer version found by the periodic check is
	// installed right away (nil: only reported, for "Update now").
	Auto func(ctx context.Context) bool
	// API and Download override https://api.github.com and
	// https://github.com for release installs (tests).
	API, Download string
	// Signed reads releases with the user's GitHub sign-in. It is used only
	// when GitHub answers 404 without one: the repository is private (nil:
	// not available).
	Signed Signed

	mu  sync.Mutex
	st  State
	ini sync.Once
}

// Signed reads a repository's releases with a GitHub sign-in.
type Signed interface {
	LatestTag(ctx context.Context, repo string) (string, error)
	// Subjects returns the commit subjects between two tags, oldest first.
	Subjects(ctx context.Context, repo, from, to string) ([]string, error)
	// DownloadRelease puts files of a release in a new folder, which the
	// caller removes.
	DownloadRelease(ctx context.Context, repo, tag string, files ...string) (string, error)
}

// SourceDir is where the install command keeps the source.
func SourceDir() string {
	if d := os.Getenv("BRINE_SRC"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "brine-src")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "brine-src")
}

func (s *Service) init() {
	s.ini.Do(func() {
		s.st.Version = s.Version
		s.st.Updated = os.Getenv("BRINE_UPDATED_FROM")
		_ = os.Unsetenv("BRINE_UPDATED_FROM")
		s.st.Current = s.Commit
		if s.isRelease() {
			s.st.Supported, s.st.Mode = true, "release"
			return
		}
		if why, code, args := s.unsupported(); why != "" {
			s.st.Why, s.st.WhyCode, s.st.WhyArgs = why, code, args
			return
		}
		s.st.Supported, s.st.Mode = true, "source"
		if b, err := s.git(context.Background(), "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
			s.st.Branch = b
		}
		if s.st.Current == "" {
			// Built by an install from before commits were stamped: it was
			// built from the checkout's HEAD.
			if h, err := s.git(context.Background(), "rev-parse", "HEAD"); err == nil {
				s.st.Current = h
			}
		}
	})
}

func (s *Service) unsupported() (why, code string, args []string) {
	if fi, err := os.Stat(filepath.Join(s.Src, ".git")); err != nil || !fi.IsDir() {
		cmd := s.releaseCommand()
		return "This Brine is neither a release build nor installed from source (no checkout in " + s.Src + "). To switch to release updates, run: " + cmd, "no-checkout", []string{s.Src, cmd}
	}
	if _, err := os.Stat(filepath.Join(s.Src, "scripts", "install.sh")); err != nil {
		return s.Src + " is not Brine's source.", "not-source", []string{s.Src}
	}
	if _, _, ok := s.prefix(); !ok {
		return "This brine (" + s.Exe + ") does not run from a bin folder, so the installer would not replace it.", "no-bin", []string{s.Exe}
	}
	return "", "", nil
}

// prefix is the install prefix of this binary: PREFIX/bin/brine.
func (s *Service) prefix() (string, string, bool) {
	dir := filepath.Dir(s.Exe)
	if s.Exe == "" || filepath.Base(dir) != "bin" {
		return "", "", false
	}
	return filepath.Dir(dir), filepath.Base(s.Exe), true
}

// State returns the current state.
func (s *Service) State() State {
	s.init()
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st
	st.Notes = append([]string(nil), s.st.Notes...)
	st.Log = append([]string(nil), s.st.Log...)
	return st
}

func (s *Service) change(f func(*State)) {
	s.mu.Lock()
	f(&s.st)
	s.mu.Unlock()
	if s.Publish != nil {
		s.Publish(EventChanged, s.State())
	}
}

// Run checks shortly after start and then every interval.
func (s *Service) Run(ctx context.Context, first, every time.Duration) {
	s.init()
	if !s.st.Supported {
		return
	}
	t := time.NewTimer(first)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		st, err := s.Check(ctx)
		if err != nil && s.Log != nil && !errors.Is(err, ErrBusy) {
			s.Log.Info("update check failed", "err", err)
		}
		if err == nil && st.Available && s.Auto != nil && s.Auto(ctx) {
			if s.Log != nil {
				s.Log.Info("installing the update on its own", "latest", st.Latest)
			}
			if err := s.Apply(ctx); err != nil && s.Log != nil && !errors.Is(err, ErrBusy) {
				s.Log.Warn("update did not start", "err", err)
			}
		}
		t.Reset(every)
	}
}

// Check fetches the branch and reports whether it moved past this build.
func (s *Service) Check(ctx context.Context) (State, error) {
	s.init()
	if !s.st.Supported {
		return s.State(), fmt.Errorf("%w: %s", ErrUnsupported, s.st.Why)
	}
	s.mu.Lock()
	if s.st.Checking || s.st.Running {
		s.mu.Unlock()
		return s.State(), ErrBusy
	}
	s.st.Checking = true
	s.mu.Unlock()
	s.change(func(*State) {})

	fetch := s.fetch
	if s.st.Mode == "release" {
		fetch = s.fetchRelease
	}
	latest, notes, err := fetch(ctx)
	now := time.Now()
	s.change(func(st *State) {
		st.Checking = false
		st.CheckedAt = &now
		if err != nil {
			st.CheckErr = err.Error()
			return
		}
		st.CheckErr = ""
		st.Latest = latest
		if st.Mode == "release" {
			st.Available = newer(latest, st.Version)
		} else {
			st.Available = latest != "" && latest != st.Current
		}
		st.Notes = notes
		if !st.Available {
			st.Notes = nil
		}
	})
	return s.State(), err
}

// fetch gets the branch's head (FETCH_HEAD) and the subjects since this build.
func (s *Service) fetch(ctx context.Context) (string, []string, error) {
	branch := s.st.Branch
	if branch == "" || branch == "HEAD" {
		branch = "main"
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := s.git(ctx, "fetch", "--quiet", "--depth", "50", "origin", branch); err != nil {
		return "", nil, fmt.Errorf("could not reach GitHub: %w", err)
	}
	latest, err := s.git(ctx, "rev-parse", "FETCH_HEAD")
	if err != nil {
		return "", nil, err
	}
	var notes []string
	cur := s.st.Current
	rng := cur + "..FETCH_HEAD"
	out, err := s.git(ctx, "log", "--no-merges", "--format=%s", "-n", "30", rng)
	if err != nil || cur == "" {
		out, _ = s.git(ctx, "log", "--no-merges", "--format=%s", "-n", "10", "FETCH_HEAD")
	}
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			notes = append(notes, l)
		}
	}
	return latest, notes, nil
}

// Apply installs the latest build in the background. It returns at once;
// progress comes as EventChanged. On success Restart is called.
func (s *Service) Apply(ctx context.Context) error {
	s.init()
	if !s.st.Supported {
		return fmt.Errorf("%w: %s", ErrUnsupported, s.st.Why)
	}
	s.mu.Lock()
	if s.st.Running || s.st.Checking {
		s.mu.Unlock()
		return ErrBusy
	}
	s.st.Running, s.st.Error, s.st.Step, s.st.Lines, s.st.Log = true, "", "Getting the new version", 0, nil
	s.mu.Unlock()
	s.change(func(*State) {})
	go s.apply(context.WithoutCancel(ctx))
	return nil
}

// Wait blocks until a running update ends and returns its error.
func (s *Service) Wait(ctx context.Context) error {
	for {
		st := s.State()
		if !st.Running {
			if st.Error != "" {
				return errors.New(st.Error)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (s *Service) apply(ctx context.Context) {
	err := s.install(ctx)
	if err != nil {
		s.logLine("✗ " + err.Error())
		s.change(func(st *State) { st.Running, st.Error, st.Step = false, err.Error(), "" })
		if s.Log != nil {
			s.Log.Warn("update failed", "err", err)
		}
		return
	}
	s.change(func(st *State) {
		st.Running, st.Step, st.Available, st.Notes = false, "Installed", false, nil
		st.Restart = s.Restart != nil
	})
	if s.Log != nil {
		s.Log.Info("update installed", "from", short(s.st.Current), "to", short(s.st.Latest))
	}
	if s.Restart != nil {
		// Let the event reach the browsers before the daemon goes away.
		time.Sleep(700 * time.Millisecond)
		from := s.st.Current
		if s.st.Mode == "release" {
			from = s.st.Version
		}
		_ = os.Setenv("BRINE_UPDATED_FROM", from)
		s.Restart()
	}
}

func (s *Service) install(ctx context.Context) error {
	var logf io.Writer = io.Discard
	if s.LogFile != "" {
		if f, err := os.OpenFile(s.LogFile, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600); err == nil {
			defer f.Close()
			logf = f
		}
	}
	say := func(step string) {
		s.logLine("==> " + step)
		fmt.Fprintln(logf, "==> "+step)
		s.change(func(st *State) { st.Step = step })
	}

	if s.st.Mode == "release" {
		return s.installRelease(ctx, say)
	}
	say("Getting the new version")
	latest, notes, err := s.fetch(ctx)
	if err != nil {
		return err
	}
	s.change(func(st *State) { st.Latest, st.Notes = latest, notes })
	if dirty, _ := s.git(ctx, "status", "--porcelain", "--untracked-files=no"); dirty != "" {
		return fmt.Errorf("the source in %s has local changes; commit or discard them, then update again", s.Src)
	}
	branch := s.st.Branch
	if branch == "" || branch == "HEAD" {
		branch = "main"
	}
	if _, err := s.git(ctx, "checkout", "--quiet", "-B", branch, "FETCH_HEAD"); err != nil {
		return err
	}

	prefix, _, _ := s.prefix()
	args := []string{filepath.Join(s.Src, "scripts", "install.sh"), "--prefix", prefix}
	if s.Runtime != "" {
		args = append(args, "--runtime", s.Runtime)
	}
	cmd := exec.CommandContext(ctx, "sh", args...)
	cmd.Dir = s.Src
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "CI=1", "NO_COLOR=1", "FORCE_COLOR=0",
		"PATH="+filepath.Join(prefix, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			fmt.Fprintln(logf, line)
			if step, ok := strings.CutPrefix(line, "==> "); ok {
				s.change(func(st *State) { st.Step = step })
			}
			s.logLine(line)
		}
	}()
	err = cmd.Wait()
	pw.Close()
	<-done
	if err != nil {
		return fmt.Errorf("the installer failed (%v); the last lines above say why", err)
	}
	// The new binary must at least run.
	out, err := exec.CommandContext(ctx, filepath.Join(prefix, "bin", "brine"), "version").CombinedOutput()
	if err != nil {
		return fmt.Errorf("the new brine does not run: %v: %s", err, strings.TrimSpace(string(out)))
	}
	s.logLine(strings.TrimSpace(string(out)))
	return nil
}

// ansi matches terminal colour and cursor sequences (the build tools'
// output), which the log shows as text.
var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

func (s *Service) logLine(l string) {
	l = ansi.ReplaceAllString(l, "")
	s.mu.Lock()
	s.st.Lines++
	s.st.Log = append(s.st.Log, l)
	if len(s.st.Log) > keepLines {
		s.st.Log = s.st.Log[len(s.st.Log)-keepLines:]
	}
	s.mu.Unlock()
	if s.Publish != nil {
		s.Publish(EventChanged, s.State())
	}
}

// git runs git in the source checkout. A private repository is reached with
// the GitHub CLI's sign-in when there is one (the same way the install
// command cloned it).
func (s *Service) git(ctx context.Context, args ...string) (string, error) {
	pre := []string{"-C", s.Src}
	if ghSignedIn(ctx) {
		pre = append(pre, "-c", "credential.https://github.com.helper=", "-c", "credential.https://github.com.helper=!gh auth git-credential")
	}
	cmd := exec.CommandContext(ctx, "git", append(pre, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", args[0], msg)
	}
	return strings.TrimSpace(string(out)), nil
}

var (
	ghOnce sync.Once
	ghOK   bool
)

// ghSignedIn reports whether a Linux/macOS gh is signed in (never the
// Windows one WSL can see). It does not read the token.
func ghSignedIn(ctx context.Context) bool {
	ghOnce.Do(func() {
		p, err := exec.LookPath("gh")
		if err != nil || strings.HasPrefix(p, "/mnt/") {
			return
		}
		c := exec.CommandContext(ctx, p, "auth", "status", "--hostname", "github.com")
		ghOK = c.Run() == nil
	})
	return ghOK
}

func short(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}
