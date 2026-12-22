// Package projfiles is the project's Files screen: hand edits to the
// project's default branch, and the project's .env files, which never go to
// git.
//
// Edits happen in a working copy that belongs to Brine
// (<data>/projects/<id>/files), a clone of origin's default branch as the
// project's folder last fetched it. The project's folder only gives commits
// (its remote-tracking refs move, as for new sessions; its branches, index
// and files never do), and no session clone is ever touched. The working
// copy is never mounted into a container that could write to it, so git may
// run in it on this computer; hooks are off all the same.
//
// What is changed in the working copy and not sent is the draft: it stays on
// disk, so it survives closing the page. Sending commits it in the person's
// name and pushes it through orch.Publisher: the secret scan runs, and a
// push is never forced. When main moved meanwhile, the draft is put on the
// new main first (git stash), and conflicts are solved in the editor before
// anything goes.
package projfiles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/LucasUltremare/brine/internal/gitx"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

const (
	// Branch is the working copy's branch.
	Branch = "brine-files"
	// MaxListed is how many entries of one folder are listed.
	MaxListed = 2000
	// MaxEnvFiles bounds a project's .env files.
	MaxEnvFiles = 50

	mainRef = "refs/brine/main"
	// settingSent + project id: the last Sent, as JSON.
	settingSent = "files.sent."
	// settingSeen + session id: the sent commit the session was told about.
	settingSeen = "files.seen."
	envSecret   = "project-env/"
)

var (
	// ErrBehind: main has commits the draft is not on yet.
	ErrBehind = errors.New("main has new commits: bring them into the draft first")
	// ErrProtected: the remote refused a push to its default branch.
	// ErrNoRemote: the project's folder has no origin to read main from.
	ErrNoRemote  = errors.New("the project has no remote")
	ErrProtected = errors.New("the default branch is protected: send the draft as a branch and open a pull request instead")
)

// Secrets holds the .env files, encrypted (vault.Vault).
type Secrets interface {
	Get(ctx context.Context, name string) ([]byte, error)
	Put(ctx context.Context, name string, plaintext []byte) error
	Delete(ctx context.Context, name string) error
}

// Pusher publishes the working copy's branch (OrchPusher in Brine).
type Pusher interface {
	Push(ctx context.Context, x store.Session, to string) (string, error)
	OpenPR(ctx context.Context, x store.Session, to, title, body string) (string, error)
}

// Service is the Files screen's side of the daemon.
type Service struct {
	St      *store.Store
	DataDir string
	Secrets Secrets
	Pusher  Pusher
	// Fallback reads a remote the computer's git cannot (a GitHub sign-in).
	Fallback session.RemoteFetcher
	// Identity is who commits: the name and email of the project's folder,
	// else of the GitHub sign-in.
	Identity func(ctx context.Context, p store.Project) (name, email string)
	// Publish announces "project.files" with the project id.
	Publish func(typ string, data any)

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func (s *Service) lock(id string) func() {
	s.mu.Lock()
	if s.locks == nil {
		s.locks = map[string]*sync.Mutex{}
	}
	l := s.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		s.locks[id] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// Dir is the project's working copy.
func (s *Service) Dir(projectID string) string {
	return filepath.Join(s.DataDir, "projects", projectID, "files")
}

// ---- git

type repo struct{ dir string }

func (r repo) run(ctx context.Context, env []string, stdin []byte, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	a := append([]string{"-C", r.dir, "-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false",
		"-c", "user.name=Brine", "-c", "user.email=brine@localhost", "-c", "commit.gpgsign=false"}, args...)
	c := exec.CommandContext(cctx, "git", a...)
	c.Env = append(os.Environ(), append([]string{"GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1"}, env...)...)
	if stdin != nil {
		c.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if i := strings.LastIndexByte(msg, '\n'); i >= 0 {
			msg = msg[i+1:]
		}
		return out.String(), fmt.Errorf("git %s: %s", args[0], msg)
	}
	return out.String(), nil
}

func (r repo) git(ctx context.Context, args ...string) (string, error) {
	return r.run(ctx, nil, nil, args...)
}

func (r repo) rev(ctx context.Context, ref string) string {
	out, err := r.git(ctx, "rev-parse", "-q", "--verify", ref+"^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// ---- state

// Change is one file of the draft.
type Change struct {
	Path string `json:"path"`
	// Status: added, modified, deleted or conflict.
	Status string `json:"status"`
}

// Sent is the last draft sent.
type Sent struct {
	Commit string    `json:"commit"`
	To     string    `json:"to"`
	Branch string    `json:"branch,omitempty"` // set when it went as a branch
	PR     string    `json:"pr,omitempty"`
	At     time.Time `json:"at"`
	Title  string    `json:"title"`
	By     string    `json:"by,omitempty"`
	Result string    `json:"result,omitempty"`
}

// State is the working copy against main.
type State struct {
	Project string `json:"project"`
	// Default is origin's default branch ("main").
	Default string   `json:"default"`
	Base    string   `json:"base"`
	Main    string   `json:"main"`
	Behind  int      `json:"behind"`
	Changes []Change `json:"changes"`
	// FetchError: the remote could not be read; main is as last fetched.
	FetchError string `json:"fetch_error,omitempty"`
	Sent       *Sent  `json:"sent,omitempty"`
}

// Conflicts lists the files still in conflict.
func (st State) Conflicts() []string {
	var l []string
	for _, c := range st.Changes {
		if c.Status == "conflict" {
			l = append(l, c.Path)
		}
	}
	return l
}

func (s *Service) project(ctx context.Context, id string) (store.Project, error) {
	return s.St.Project(ctx, id)
}

// refresh reads the remote into the project's folder, then main into the
// working copy, which it makes the first time.
func (s *Service) refresh(ctx context.Context, p store.Project) (repo, gitx.Upstream, string, error) {
	g := gitx.New()
	fetchErr := ""
	if err := g.FetchOrigin(ctx, p.HostPath); err != nil {
		if s.Fallback != nil {
			br := "main"
			if up, e := g.DefaultUpstream(ctx, p.HostPath); e == nil {
				br = up.Branch
			}
			err = s.Fallback(ctx, p.ID, p.HostPath, br, err)
		}
		if err != nil {
			fetchErr = "Could not read the remote; main is as Brine last saw it."
		}
	}
	up, err := g.DefaultUpstream(ctx, p.HostPath)
	if err != nil {
		return repo{}, up, fetchErr, fmt.Errorf("%w: %s has no origin with a default branch, so there is no main to edit. Add one in %s (git remote add origin <url>, then git push -u origin <branch>) and open Files again", ErrNoRemote, p.Name, p.HostPath)
	}
	r := repo{dir: s.Dir(p.ID)}
	if err := s.setup(ctx, r); err != nil {
		return r, up, fetchErr, fmt.Errorf("could not prepare the working copy: %w", err)
	}
	if _, err := r.git(ctx, "fetch", "-q", "--no-tags", "--no-write-fetch-head", p.HostPath, "+"+up.Ref+":"+mainRef); err != nil {
		return r, up, fetchErr, err
	}
	if r.rev(ctx, "HEAD") == "" {
		if _, err := r.git(ctx, "checkout", "-q", "-f", "-B", Branch, mainRef); err != nil {
			return r, up, fetchErr, err
		}
	}
	return r, up, fetchErr, nil
}

// setup makes the working copy, or finishes one a failure left half made
// (a .git without a first checkout). Each step may run again. git's own
// template (init.templateDir) is not used, so a template without info/ or
// with hooks changes nothing; the folders git needs are made here.
func (s *Service) setup(ctx context.Context, r repo) error {
	if r.rev(ctx, "HEAD") != "" {
		return s.exclude(r)
	}
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	if _, err := r.run(ctx, []string{"GIT_TEMPLATE_DIR=" + os.DevNull}, nil, "init", "-q"); err != nil {
		return err
	}
	if _, err := r.git(ctx, "symbolic-ref", "HEAD", "refs/heads/"+Branch); err != nil {
		return err
	}
	return s.exclude(r)
}

// exclude keeps .env files out of the working copy's commits, through its
// info/exclude, which it makes when git's template had none.
func (s *Service) exclude(r repo) error {
	dir := filepath.Join(r.dir, ".git", "info")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f := filepath.Join(dir, "exclude")
	b, err := os.ReadFile(f)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	have := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		have[strings.TrimSpace(l)] = true
	}
	add := ""
	for _, x := range []string{".env", ".env.*"} {
		if !have[x] {
			add += x + "\n"
		}
	}
	if add == "" {
		return nil
	}
	if len(b) > 0 && !strings.HasSuffix(string(b), "\n") {
		add = "\n" + add
	}
	return os.WriteFile(f, append(b, add...), 0o600)
}

func (s *Service) state(ctx context.Context, p store.Project, r repo, up gitx.Upstream, fetchErr string) (State, error) {
	st := State{Project: p.Name, Default: up.Branch, FetchError: fetchErr, Changes: []Change{}}
	st.Base, st.Main = r.rev(ctx, "HEAD"), r.rev(ctx, mainRef)
	if n, err := r.git(ctx, "rev-list", "--count", "HEAD.."+mainRef); err == nil {
		st.Behind, _ = strconv.Atoi(strings.TrimSpace(n))
	}
	out, err := r.git(ctx, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames")
	if err != nil {
		return st, err
	}
	for _, e := range strings.Split(out, "\x00") {
		if len(e) < 4 {
			continue
		}
		xy, f := e[:2], e[3:]
		c := Change{Path: f, Status: "modified"}
		switch {
		case strings.Contains(xy, "U") || xy == "AA" || xy == "DD":
			c.Status = "conflict"
		case xy == "??" || strings.Contains(xy, "A"):
			c.Status = "added"
		case strings.Contains(xy, "D"):
			c.Status = "deleted"
		}
		st.Changes = append(st.Changes, c)
	}
	slices.SortFunc(st.Changes, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	st.Sent = s.lastSent(ctx, p.ID)
	return st, nil
}

// Open reads main and answers the draft's state. Without a draft, the
// working copy simply follows main.
func (s *Service) Open(ctx context.Context, projectID string) (State, error) {
	p, err := s.project(ctx, projectID)
	if err != nil {
		return State{}, err
	}
	defer s.lock(p.ID)()
	r, up, fe, err := s.refresh(ctx, p)
	if err != nil {
		return State{}, err
	}
	st, err := s.state(ctx, p, r, up, fe)
	if err != nil {
		return st, err
	}
	if len(st.Changes) == 0 && st.Base != st.Main {
		if _, err := r.git(ctx, "reset", "-q", "--hard", mainRef); err != nil {
			return st, err
		}
		return s.state(ctx, p, r, up, fe)
	}
	return st, nil
}

// Status is the state without reading the remote (after an edit); the
// first time, it is Open.
func (s *Service) Status(ctx context.Context, projectID string) (State, error) {
	p, err := s.project(ctx, projectID)
	if err != nil {
		return State{}, err
	}
	if (repo{dir: s.Dir(p.ID)}).rev(ctx, "HEAD") == "" {
		return s.Open(ctx, projectID)
	}
	defer s.lock(p.ID)()
	_, st, err := s.current(ctx, p)
	return st, err
}

// current is the state without reading the remote (after an edit).
func (s *Service) current(ctx context.Context, p store.Project) (repo, State, error) {
	r := repo{dir: s.Dir(p.ID)}
	if r.rev(ctx, "HEAD") == "" {
		return r, State{}, fmt.Errorf("%w: open the Files screen first", session.ErrConflict)
	}
	up, err := gitx.New().DefaultUpstream(ctx, p.HostPath)
	if err != nil {
		up.Branch = "main"
	}
	st, err := s.state(ctx, p, r, up, "")
	return r, st, err
}

// BringIn puts the draft on the newest main. Files both changed are left
// with conflict markers, to be solved in the editor.
func (s *Service) BringIn(ctx context.Context, projectID string) (State, error) {
	p, err := s.project(ctx, projectID)
	if err != nil {
		return State{}, err
	}
	defer s.lock(p.ID)()
	r, up, fe, err := s.refresh(ctx, p)
	if err != nil {
		return State{}, err
	}
	st, err := s.state(ctx, p, r, up, fe)
	if err != nil {
		return st, err
	}
	if len(st.Conflicts()) > 0 {
		return st, fmt.Errorf("%w: solve the conflicts first", session.ErrConflict)
	}
	if st.Base == st.Main {
		return st, nil
	}
	if len(st.Changes) > 0 {
		old := st.Base
		if _, err := r.git(ctx, "stash", "push", "-q", "--include-untracked", "-m", "brine-files"); err != nil {
			return st, err
		}
		if _, err := r.git(ctx, "reset", "-q", "--hard", mainRef); err != nil {
			return st, err
		}
		if _, popErr := r.git(ctx, "stash", "pop", "-q"); popErr != nil {
			now, _ := s.state(ctx, p, r, up, fe)
			if len(now.Conflicts()) > 0 {
				_, _ = r.git(ctx, "stash", "drop", "-q")
				return now, nil
			}
			// Nothing to solve in the editor (a new file of the draft has the
			// name of one main added): put the draft back as it was.
			_, _ = r.git(ctx, "reset", "-q", "--hard", old)
			_, _ = r.git(ctx, "clean", "-fdq")
			if _, err := r.git(ctx, "stash", "pop", "-q"); err != nil {
				return now, fmt.Errorf("the draft could not be put back: %w", err)
			}
			return now, fmt.Errorf("%w: main's new commits clash with the draft (%s); the draft is as it was", session.ErrConflict, popErr)
		}
	} else if _, err := r.git(ctx, "reset", "-q", "--hard", mainRef); err != nil {
		return st, err
	}
	s.announce(p.ID)
	return s.state(ctx, p, r, up, fe)
}

// Resolve solves a conflict by taking one side whole: "mine" (the draft) or
// "main".
func (s *Service) Resolve(ctx context.Context, projectID, file, side string) (State, error) {
	p, err := s.project(ctx, projectID)
	if err != nil {
		return State{}, err
	}
	file, err = s.path(file, false)
	if err != nil {
		return State{}, err
	}
	defer s.lock(p.ID)()
	r, st, err := s.current(ctx, p)
	if err != nil {
		return st, err
	}
	if !slices.Contains(st.Conflicts(), file) {
		return st, fmt.Errorf("%w: %s has no conflict", session.ErrBadRequest, file)
	}
	// After a stash pop, "ours" is main and "theirs" the draft.
	flag := map[string]string{"mine": "--theirs", "main": "--ours"}[side]
	if flag == "" {
		return st, fmt.Errorf("%w: take \"mine\" or \"main\"", session.ErrBadRequest)
	}
	if _, err := r.git(ctx, "checkout", flag, "--", file); err != nil {
		// That side deleted the file.
		if _, err := r.git(ctx, "rm", "-q", "--", file); err != nil {
			return st, err
		}
	} else if _, err := r.git(ctx, "add", "--", file); err != nil {
		return st, err
	}
	_, st, err = s.current(ctx, p)
	s.announce(p.ID)
	return st, err
}

// Discard drops the draft's change to one file, or the whole draft ("").
func (s *Service) Discard(ctx context.Context, projectID, file string) (State, error) {
	p, err := s.project(ctx, projectID)
	if err != nil {
		return State{}, err
	}
	if file, err = s.path(file, true); err != nil {
		return State{}, err
	}
	defer s.lock(p.ID)()
	r, st, err := s.current(ctx, p)
	if err != nil {
		return st, err
	}
	if file == "" {
		if _, err := r.git(ctx, "reset", "-q", "--hard", "HEAD"); err != nil {
			return st, err
		}
		if _, err := r.git(ctx, "clean", "-fdq"); err != nil {
			return st, err
		}
	} else if _, err := r.git(ctx, "cat-file", "-e", "HEAD:"+file); err == nil {
		if _, err := r.git(ctx, "checkout", "HEAD", "--", file); err != nil {
			return st, err
		}
	} else {
		_, _ = r.git(ctx, "rm", "-q", "--cached", "--ignore-unmatch", "--", file)
		if err := s.root(p.ID, func(rt *os.Root) error { return rt.Remove(file) }); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return st, err
		}
	}
	_, st, err = s.current(ctx, p)
	s.announce(p.ID)
	return st, err
}

// Diff is the draft against its base, file by file.
func (s *Service) Diff(ctx context.Context, projectID string) (session.Diff, error) {
	p, err := s.project(ctx, projectID)
	if err != nil {
		return session.Diff{}, err
	}
	defer s.lock(p.ID)()
	r := repo{dir: s.Dir(p.ID)}
	base := r.rev(ctx, "HEAD")
	if base == "" {
		return session.Diff{Files: []session.DiffFile{}}, nil
	}
	// A throwaway index: HEAD's tree, plus the new files as "intent to add",
	// so they show as new and the real index is left alone.
	idx, err := os.CreateTemp("", "brine-files-index-")
	if err != nil {
		return session.Diff{}, err
	}
	idx.Close()
	defer os.Remove(idx.Name())
	env := []string{"GIT_INDEX_FILE=" + idx.Name()}
	if _, err := r.run(ctx, env, nil, "read-tree", "HEAD"); err != nil {
		return session.Diff{}, err
	}
	others, err := r.run(ctx, env, nil, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return session.Diff{}, err
	}
	if others != "" {
		if _, err := r.run(ctx, env, []byte(others), "add", "--intent-to-add", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return session.Diff{}, err
		}
	}
	d := func(args ...string) string {
		out, _ := r.run(ctx, env, nil, append([]string{"-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff", "--no-textconv"}, append(args, "HEAD")...)...)
		return out
	}
	return session.DiffOf(base, d("--numstat", "-z"), d("--name-status", "-z"), d("--unified=3")), nil
}

// ---- files

// path checks a path for the working copy. .env files are not there: Brine
// keeps them (the Env* methods).
func (s *Service) path(p string, root bool) (string, error) {
	c, err := session.WorkPath(p, root)
	if err != nil {
		return "", err
	}
	if c != "" && session.IsEnvFile(c) {
		return "", fmt.Errorf("%w: .env files stay out of git; Brine keeps them with the project", session.ErrBadRequest)
	}
	return c, nil
}

// root runs f on the working copy, where no path (symbolic links included)
// can lead out. A link into .git is refused too.
func (s *Service) root(projectID string, f func(*os.Root) error) error {
	rt, err := os.OpenRoot(s.Dir(projectID))
	if err != nil {
		return err
	}
	defer rt.Close()
	return f(rt)
}

func (s *Service) intoGit(projectID, p string) bool {
	dir := s.Dir(projectID)
	// The deepest part of p that exists says where it leads: a link into
	// .git counts even when the folders below it are not there yet.
	var real string
	for q := p; ; q = path.Dir(q) {
		r, err := filepath.EvalSymlinks(filepath.Join(dir, filepath.FromSlash(q)))
		if err == nil {
			real = r
			break
		}
		if q == "." || q == "/" || q == "" {
			return false
		}
	}
	g, err := filepath.EvalSymlinks(filepath.Join(dir, ".git"))
	if err != nil {
		return false
	}
	return real == g || strings.HasPrefix(real, g+string(filepath.Separator))
}

func fsErr(err error, p string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: %s is not there", store.ErrNotFound, p)
	case errors.Is(err, fs.ErrExist):
		return fmt.Errorf("%w: %s already exists", session.ErrConflict, p)
	case strings.Contains(err.Error(), "escapes"):
		return fmt.Errorf("%w: %s leads outside the project", session.ErrBadRequest, p)
	}
	return err
}

// Entry is one entry of a folder.
type Entry struct {
	Name string `json:"name"`
	Dir  bool   `json:"dir,omitempty"`
	Link bool   `json:"link,omitempty"`
	Size int64  `json:"size"`
}

// List lists a folder of the working copy (the project must be open).
func (s *Service) List(ctx context.Context, projectID, dir string) ([]Entry, bool, error) {
	p, err := s.project(ctx, projectID)
	if err != nil {
		return nil, false, err
	}
	if dir, err = session.WorkPath(dir, true); err != nil {
		return nil, false, err
	}
	if s.intoGit(p.ID, dir) {
		return nil, false, fmt.Errorf("%w: git's own folder is not edited by hand", session.ErrBadRequest)
	}
	l := []Entry{}
	err = s.root(p.ID, func(rt *os.Root) error {
		name := dir
		if name == "" {
			name = "."
		}
		f, err := rt.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		ents, err := f.ReadDir(-1)
		if err != nil {
			return err
		}
		for _, e := range ents {
			n := e.Name()
			if n == ".git" || session.IsEnvFile(n) || !utf8.ValidString(n) {
				continue
			}
			en := Entry{Name: n, Dir: e.IsDir(), Link: e.Type()&fs.ModeSymlink != 0}
			if en.Link {
				if fi, err := rt.Stat(path.Join(name, n)); err == nil {
					en.Dir = fi.IsDir()
				}
			}
			if fi, err := e.Info(); err == nil && !en.Dir {
				en.Size = fi.Size()
			}
			l = append(l, en)
		}
		return nil
	})
	if err != nil {
		return nil, false, fsErr(err, dir)
	}
	slices.SortFunc(l, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	more := len(l) > MaxListed
	if more {
		l = l[:MaxListed]
	}
	return l, more, nil
}

// File is a file opened in the editor.
type File struct {
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Binary   bool   `json:"binary,omitempty"`
	TooLarge bool   `json:"too_large,omitempty"`
	Content  string `json:"content"`
	// Version is the content's hash; a save names the version it replaces.
	Version string `json:"version"`
	// Conflict: the file has main's and the draft's changes to choose from.
	Conflict bool `json:"conflict,omitempty"`
	// OutsideGit: a .env file Brine keeps for the project.
	OutsideGit bool `json:"outside_git,omitempty"`
}

func versionOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func fileOf(p string, b []byte) File {
	f := File{Path: p, Size: int64(len(b)), Version: versionOf(b)}
	switch {
	case len(b) > session.MaxEdit:
		f.TooLarge, f.Version = true, ""
	case bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b):
		f.Binary = true
	default:
		f.Content = string(b)
	}
	return f
}

// Read opens a file of the working copy.
func (s *Service) Read(ctx context.Context, projectID, p string) (File, error) {
	pr, err := s.project(ctx, projectID)
	if err != nil {
		return File{}, err
	}
	if p, err = s.path(p, false); err != nil {
		return File{}, err
	}
	if s.intoGit(pr.ID, p) {
		return File{}, fmt.Errorf("%w: git's own folder is not edited by hand", session.ErrBadRequest)
	}
	var f File
	err = s.root(pr.ID, func(rt *os.Root) error {
		fi, err := rt.Stat(p)
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%w: %s is not a file", session.ErrBadRequest, p)
		}
		if fi.Size() > session.MaxEdit {
			f = File{Path: p, Size: fi.Size(), TooLarge: true}
			return nil
		}
		b, err := rt.ReadFile(p)
		f = fileOf(p, b)
		return err
	})
	if err != nil {
		return File{}, fsErr(err, p)
	}
	if !f.Binary && !f.TooLarge && markers.MatchString(f.Content) {
		_, st, _ := s.current(ctx, pr)
		f.Conflict = slices.Contains(st.Conflicts(), p)
	}
	return f, nil
}

var markers = regexp.MustCompile(`(?m)^(<<<<<<<|>>>>>>>)( |$)`)

// Write saves a file. version is the one it replaces: "" for a new file,
// "any" to overwrite. A conflict saved without markers counts as solved.
func (s *Service) Write(ctx context.Context, projectID, p, version string, data []byte) (string, error) {
	pr, err := s.project(ctx, projectID)
	if err != nil {
		return "", err
	}
	if p, err = s.path(p, false); err != nil {
		return "", err
	}
	if err := checkVersion(version, len(data)); err != nil {
		return "", err
	}
	if s.intoGit(pr.ID, p) {
		return "", fmt.Errorf("%w: git's own folder is not edited by hand", session.ErrBadRequest)
	}
	defer s.lock(pr.ID)()
	err = s.root(pr.ID, func(rt *os.Root) error {
		mode := fs.FileMode(0o644)
		fi, err := rt.Stat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if version != "" && version != "any" {
				return fmt.Errorf("%w: %s was deleted", session.ErrConflict, p)
			}
			if _, err := rt.Lstat(p); err == nil {
				return fmt.Errorf("%w: %s is a broken link", session.ErrBadRequest, p)
			}
		case err != nil:
			return err
		case !fi.Mode().IsRegular():
			return fmt.Errorf("%w: %s is not a file", session.ErrBadRequest, p)
		case version == "":
			return fs.ErrExist
		default:
			mode = fi.Mode().Perm()
			if version != "any" {
				old, err := rt.ReadFile(p)
				if err != nil {
					return err
				}
				if versionOf(old) != version {
					return fmt.Errorf("%w: %s changed since it was opened", session.ErrConflict, p)
				}
			}
		}
		return rt.WriteFile(p, data, mode)
	})
	if err != nil {
		return "", fsErr(err, p)
	}
	if !markers.Match(data) {
		r, st, err := s.current(ctx, pr)
		if err == nil && slices.Contains(st.Conflicts(), p) {
			_, _ = r.git(ctx, "add", "--", p)
		}
	}
	s.announce(pr.ID)
	return versionOf(data), nil
}

func checkVersion(v string, n int) error {
	if n > session.MaxEdit {
		return fmt.Errorf("%w: the file is too big to edit here (at most %d MB)", session.ErrBadRequest, session.MaxEdit>>20)
	}
	if v != "" && v != "any" && (len(v) != 64 || strings.Trim(v, "0123456789abcdef") != "") {
		return fmt.Errorf("%w: bad version", session.ErrBadRequest)
	}
	return nil
}

// Mkdir makes a folder; Move renames; Delete removes a file or a folder.
func (s *Service) Mkdir(ctx context.Context, projectID, p string) error {
	return s.fileOp(ctx, projectID, p, func(rt *os.Root, p string) error { return rt.Mkdir(p, 0o755) })
}

func (s *Service) Move(ctx context.Context, projectID, from, to string) error {
	to, err := s.path(to, false)
	if err != nil {
		return err
	}
	if s.intoGit(projectID, to) {
		return fmt.Errorf("%w: git's own folder is not edited by hand", session.ErrBadRequest)
	}
	return s.fileOp(ctx, projectID, from, func(rt *os.Root, from string) error {
		if _, err := rt.Lstat(from); err != nil {
			return err
		}
		if _, err := rt.Lstat(to); err == nil {
			return fs.ErrExist
		}
		if to == from || strings.HasPrefix(to, from+"/") {
			return fmt.Errorf("%w: a folder cannot go into itself", session.ErrBadRequest)
		}
		return rt.Rename(from, to)
	})
}

func (s *Service) Delete(ctx context.Context, projectID, p string) error {
	return s.fileOp(ctx, projectID, p, func(rt *os.Root, p string) error {
		if _, err := rt.Lstat(p); err != nil {
			return err
		}
		return rt.RemoveAll(p)
	})
}

func (s *Service) fileOp(ctx context.Context, projectID, p string, f func(*os.Root, string) error) error {
	pr, err := s.project(ctx, projectID)
	if err != nil {
		return err
	}
	if p, err = s.path(p, false); err != nil {
		return err
	}
	if s.intoGit(pr.ID, p) {
		return fmt.Errorf("%w: git's own folder is not edited by hand", session.ErrBadRequest)
	}
	defer s.lock(pr.ID)()
	if _, err := os.Stat(filepath.Join(s.Dir(pr.ID), ".git")); err != nil {
		return fmt.Errorf("%w: open the Files screen first", session.ErrConflict)
	}
	if err := s.root(pr.ID, func(rt *os.Root) error { return f(rt, p) }); err != nil {
		return fsErr(err, p)
	}
	s.announce(pr.ID)
	return nil
}

func (s *Service) announce(projectID string) {
	if s.Publish != nil {
		s.Publish("project.files", map[string]string{"project_id": projectID})
	}
}

// ---- sending

// SendRequest is what the review sends.
type SendRequest struct {
	Message string `json:"message"`
	// AsBranch pushes to a branch of its own and opens a pull request,
	// for a default branch that refuses direct pushes.
	AsBranch bool `json:"as_branch,omitempty"`
}

var protectedRe = regexp.MustCompile(`(?i)protected branch|GH006|through a pull request|pre-receive hook declined|push declined`)

// Send commits the draft in the person's name and pushes it to main (or to
// a new branch with a pull request). by names them in the audit log.
func (s *Service) Send(ctx context.Context, projectID string, req SendRequest, by string) (Sent, error) {
	p, err := s.project(ctx, projectID)
	if err != nil {
		return Sent{}, err
	}
	msg := strings.TrimSpace(strings.ReplaceAll(req.Message, "\r\n", "\n"))
	title, body, _ := strings.Cut(msg, "\n")
	title = strings.TrimSpace(title)
	if title == "" || len(title) > 200 || len(msg) > 8000 || strings.ContainsRune(msg, 0) {
		return Sent{}, fmt.Errorf("%w: write a commit message (a first line of at most 200 characters)", session.ErrBadRequest)
	}
	if s.Pusher == nil {
		return Sent{}, fmt.Errorf("%w: publishing is not available", session.ErrConflict)
	}
	defer s.lock(p.ID)()
	r, up, fe, err := s.refresh(ctx, p)
	if err != nil {
		return Sent{}, err
	}
	st, err := s.state(ctx, p, r, up, fe)
	if err != nil {
		return Sent{}, err
	}
	switch {
	case len(st.Changes) == 0:
		return Sent{}, fmt.Errorf("%w: there are no changes to send", session.ErrBadRequest)
	case len(st.Conflicts()) > 0:
		return Sent{}, fmt.Errorf("%w: solve the conflicts first (%s)", session.ErrConflict, strings.Join(st.Conflicts(), ", "))
	case st.Behind > 0:
		return Sent{}, fmt.Errorf("%w: %w", session.ErrConflict, ErrBehind)
	}
	name, email := "Brine", "brine@localhost"
	if s.Identity != nil {
		if n, e := s.Identity(ctx, p); n != "" && e != "" {
			name, email = n, e
		}
	}
	if _, err := r.git(ctx, "add", "-A"); err != nil {
		return Sent{}, err
	}
	if _, err := r.run(ctx, nil, []byte(msg+"\n"), "-c", "user.name="+name, "-c", "user.email="+email,
		"commit", "-q", "--no-verify", "-F", "-"); err != nil {
		return Sent{}, err
	}
	commit := r.rev(ctx, "HEAD")
	x := store.Session{ID: "files-" + p.ID, Name: p.Name + " (Files)", ProjectID: p.ID, ClonePath: r.dir, Branch: Branch}
	undo := func() { _, _ = r.git(context.WithoutCancel(ctx), "reset", "-q", "--soft", "HEAD~1") }
	sent := Sent{Commit: commit, To: up.Branch, At: time.Now(), Title: title, By: by}
	if !req.AsBranch {
		out, err := s.Pusher.Push(ctx, x, up.Branch)
		if err != nil {
			undo()
			if protectedRe.MatchString(err.Error()) {
				return Sent{}, fmt.Errorf("%w: %w", session.ErrConflict, ErrProtected)
			}
			return Sent{}, fmt.Errorf("%w: %w", session.ErrConflict, err)
		}
		sent.Result = out
		_, _ = r.git(ctx, "update-ref", mainRef, "HEAD")
	} else {
		branch := "brine/files-" + time.Now().UTC().Format("20060102-150405")
		out, err := s.Pusher.Push(ctx, x, branch)
		if err != nil {
			undo()
			return Sent{}, fmt.Errorf("%w: %w", session.ErrConflict, err)
		}
		sent.Branch, sent.Result = branch, out
		pr, prErr := s.Pusher.OpenPR(ctx, x, branch, title, strings.TrimSpace(body))
		sent.PR = pr
		if prErr != nil {
			sent.Result += "\nThe pull request was not opened: " + prErr.Error()
		}
		// The draft now lives in the branch: the working copy goes back to main.
		_, _ = r.git(ctx, "reset", "-q", "--hard", mainRef)
	}
	if b, err := json.Marshal(sent); err == nil {
		_ = s.St.SetSetting(ctx, settingSent+p.ID, string(b))
	}
	// The project's folder learns about the new main, for new sessions.
	go func() {
		cctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_ = gitx.New().FetchOrigin(cctx, p.HostPath)
	}()
	s.announce(p.ID)
	return sent, nil
}

func (s *Service) lastSent(ctx context.Context, projectID string) *Sent {
	v, ok, err := s.St.Setting(ctx, settingSent+projectID)
	if err != nil || !ok || v == "" {
		return nil
	}
	var x Sent
	if json.Unmarshal([]byte(v), &x) != nil {
		return nil
	}
	return &x
}

// News is what a session has not been told about: main changed through
// Files after it started. nil: nothing.
func (s *Service) News(ctx context.Context, x store.Session) *Sent {
	sent := s.lastSent(ctx, x.ProjectID)
	if sent == nil || sent.Branch != "" || !x.CreatedAt.Before(sent.At) {
		return nil
	}
	if v, _, _ := s.St.Setting(ctx, settingSeen+x.ID); v == sent.Commit {
		return nil
	}
	return sent
}

// Seen notes that a session was told about main's commit.
func (s *Service) Seen(ctx context.Context, sessionID, commit string) error {
	return s.St.SetSetting(ctx, settingSeen+sessionID, commit)
}

// ---- .env files

// EnvFile is one of a project's .env files.
type EnvFile struct {
	Path string `json:"path"`
	Size int    `json:"size"`
	// Vars counts its KEY=value lines.
	Vars int `json:"vars"`
}

type envSet struct {
	Files map[string]string `json:"files"`
}

func (s *Service) envSet(ctx context.Context, projectID string) (envSet, error) {
	e := envSet{Files: map[string]string{}}
	if s.Secrets == nil {
		return e, fmt.Errorf("%w: the vault is not available", session.ErrConflict)
	}
	b, err := s.Secrets.Get(ctx, envSecret+projectID)
	if errors.Is(err, store.ErrNotFound) {
		return e, nil
	}
	if err != nil {
		return e, err
	}
	if err := json.Unmarshal(b, &e); err != nil {
		return e, err
	}
	if e.Files == nil {
		e.Files = map[string]string{}
	}
	return e, nil
}

func envPath(p string) (string, error) {
	c, err := session.WorkPath(p, false)
	if err != nil {
		return "", err
	}
	if !session.IsEnvFile(c) {
		return "", fmt.Errorf("%w: only .env and .env.* files are kept outside git", session.ErrBadRequest)
	}
	return c, nil
}

var envLine = regexp.MustCompile(`(?m)^[ \t]*(export[ \t]+)?[A-Za-z_][A-Za-z0-9_.-]*[ \t]*=`)

// EnvList lists a project's .env files, without their content.
func (s *Service) EnvList(ctx context.Context, projectID string) ([]EnvFile, error) {
	p, err := s.project(ctx, projectID)
	if err != nil {
		return nil, err
	}
	e, err := s.envSet(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	l := []EnvFile{}
	for k, v := range e.Files {
		l = append(l, EnvFile{Path: k, Size: len(v), Vars: len(envLine.FindAllStringIndex(v, -1))})
	}
	slices.SortFunc(l, func(a, b EnvFile) int { return strings.Compare(a.Path, b.Path) })
	return l, nil
}

// EnvRead opens one.
func (s *Service) EnvRead(ctx context.Context, projectID, p string) (File, error) {
	pr, err := s.project(ctx, projectID)
	if err != nil {
		return File{}, err
	}
	if p, err = envPath(p); err != nil {
		return File{}, err
	}
	e, err := s.envSet(ctx, pr.ID)
	if err != nil {
		return File{}, err
	}
	v, ok := e.Files[p]
	if !ok {
		return File{}, fmt.Errorf("%w: %s is not there", store.ErrNotFound, p)
	}
	f := fileOf(p, []byte(v))
	f.OutsideGit = true
	return f, nil
}

// EnvWrite saves one, as Write does.
func (s *Service) EnvWrite(ctx context.Context, projectID, p, version string, data []byte) (string, error) {
	pr, err := s.project(ctx, projectID)
	if err != nil {
		return "", err
	}
	if p, err = envPath(p); err != nil {
		return "", err
	}
	if err := checkVersion(version, len(data)); err != nil {
		return "", err
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", fmt.Errorf("%w: a .env file is text", session.ErrBadRequest)
	}
	defer s.lock(pr.ID)()
	e, err := s.envSet(ctx, pr.ID)
	if err != nil {
		return "", err
	}
	old, ok := e.Files[p]
	switch {
	case version == "" && ok:
		return "", fmt.Errorf("%w: %s already exists", session.ErrConflict, p)
	case version != "" && version != "any" && (!ok || versionOf([]byte(old)) != version):
		return "", fmt.Errorf("%w: %s changed since it was opened", session.ErrConflict, p)
	case !ok && len(e.Files) >= MaxEnvFiles:
		return "", fmt.Errorf("%w: at most %d files", session.ErrBadRequest, MaxEnvFiles)
	}
	e.Files[p] = string(data)
	if err := s.putEnv(ctx, pr.ID, e); err != nil {
		return "", err
	}
	s.announce(pr.ID)
	return versionOf(data), nil
}

// EnvDelete removes one.
func (s *Service) EnvDelete(ctx context.Context, projectID, p string) error {
	pr, err := s.project(ctx, projectID)
	if err != nil {
		return err
	}
	if p, err = envPath(p); err != nil {
		return err
	}
	defer s.lock(pr.ID)()
	e, err := s.envSet(ctx, pr.ID)
	if err != nil {
		return err
	}
	if _, ok := e.Files[p]; !ok {
		return fmt.Errorf("%w: %s is not there", store.ErrNotFound, p)
	}
	delete(e.Files, p)
	if len(e.Files) == 0 {
		err = s.Secrets.Delete(ctx, envSecret+pr.ID)
	} else {
		err = s.putEnv(ctx, pr.ID, e)
	}
	s.announce(pr.ID)
	return err
}

func (s *Service) putEnv(ctx context.Context, projectID string, e envSet) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return s.Secrets.Put(ctx, envSecret+projectID, b)
}

// EnvFiles gives a project's .env files to a session (session.ProjectEnv).
func (s *Service) EnvFiles(ctx context.Context, projectID string) (map[string][]byte, error) {
	if s.Secrets == nil {
		return nil, nil
	}
	e, err := s.envSet(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for k, v := range e.Files {
		out[k] = []byte(v)
	}
	return out, nil
}
