package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/store"
)

// The Files tab: a person reads and edits the files of a session's clone by
// hand. Everything runs in the session's own container, like its diff: host
// tools never touch a clone a container writes to, and what the container
// answers is untrusted. A path is checked twice: here (relative, no "..",
// never .git) and in the container, where realpath must land inside the
// clone, so a symbolic link cannot lead out of it.

const (
	// MaxEdit is the biggest file the editor opens or saves.
	MaxEdit = 1 << 20
	// MaxListed is how many entries of one folder are listed.
	MaxListed  = 2000
	maxPathLen = 1024
)

// WorkEntry is one entry of a folder.
type WorkEntry struct {
	Name string `json:"name"`
	// Dir is set for a folder (or a link to one inside the clone).
	Dir  bool  `json:"dir,omitempty"`
	Link bool  `json:"link,omitempty"`
	Size int64 `json:"size"`
}

// WorkFile is a file opened in the editor.
type WorkFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	// Binary or TooLarge files come without Content.
	Binary   bool   `json:"binary,omitempty"`
	TooLarge bool   `json:"too_large,omitempty"`
	Content  string `json:"content"`
	// Version is the content's hash; a save names the version it replaces.
	Version string `json:"version"`
	// Committable: a .env file git does not ignore.
	Committable bool `json:"committable,omitempty"`
}

// IsEnvFile reports whether the base name is .env or .env.*: files whose
// values are secrets.
func IsEnvFile(p string) bool {
	b := path.Base(p)
	return b == ".env" || strings.HasPrefix(b, ".env.")
}

// WorkPath checks a path relative to the clone and returns it cleaned. ""
// is the clone itself, allowed only where root is.
func WorkPath(p string, root bool) (string, error) {
	bad := func(why string) (string, error) {
		return "", fmt.Errorf("%w: %s", ErrBadRequest, why)
	}
	if len(p) > maxPathLen {
		return bad("the path is too long")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return bad("the path has a character Brine does not accept")
		}
	}
	if strings.HasPrefix(p, "/") {
		return bad("the path must be inside the session")
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return bad("the path must be inside the session")
		}
		if part == ".git" {
			return bad("git's own folder is not edited by hand")
		}
	}
	c := path.Clean("/" + p)[1:]
	if c == "" && !root {
		return bad("name a file")
	}
	return c, nil
}

// workScript runs in the container: $1 the operation, $2 the clone, $3 the
// path, then the operation's arguments. Exit codes: 3 already exists or
// changed, 4 outside the clone, 5 not found, 6 not a file or a folder that
// fits.
const workScript = `set -u
op="$1"; root=$(realpath -e -- "$2") || exit 5; p="$3"; shift 3
inside() { case "$1" in "$root"|"$root"/*) ;; *) exit 4;; esac
	case "$1" in "$root/.git"|"$root/.git/"*) exit 4;; esac; }
real() { r=$(realpath -e -- "$root/$1" 2>/dev/null) || exit 5; inside "$r"; printf '%s' "$r"; }
# parent: the resolved folder that holds $1 (the entry itself may be a link).
parent() { d=$(dirname -- "$1"); r=$(realpath -e -- "$root/$d" 2>/dev/null) || exit 5; inside "$r"
	[ -d "$r" ] || exit 6; printf '%s' "$r"; }
gone() { [ ! -e "$1" ] && [ ! -L "$1" ]; }
case "$op" in
list)
	d=$(real "$p") || exit $?; [ -d "$d" ] || exit 6
	find "$d" -mindepth 1 -maxdepth 1 ! -name .git -printf '%y\t%Y\t%s\t%f\0' 2>/dev/null | head -z -n "$1"
	;;
read)
	f=$(real "$p") || exit $?; [ -f "$f" ] || exit 6
	size=$(stat -c %s -- "$f") || exit 5
	printf '%s\n' "$size"
	[ "$size" -le "$1" ] && head -c "$(($1 + 1))" -- "$f"
	exit 0
	;;
write)
	# $1: the version replaced ("new": none, "any": whatever is there); stdin: the content.
	dir=$(parent "$p") || exit $?; t="$dir/$(basename -- "$p")"
	if gone "$t"; then
		[ "$1" = new ] || [ "$1" = any ] || exit 3
	else
		[ "$1" = new ] && exit 3
		f=$(real "$p") || exit $?; [ -f "$f" ] || exit 6; t="$f"
		if [ "$1" != any ]; then [ "$(sha256sum -- "$t" | cut -c1-64)" = "$1" ] || exit 3; fi
	fi
	tmp=$(mktemp "$dir/.brine-edit.XXXXXX") || exit 1
	trap 'rm -f "$tmp"' EXIT
	cat > "$tmp" || exit 1
	[ "$(stat -c %s -- "$tmp")" = "$2" ] || { echo "the file did not arrive whole" >&2; exit 1; }
	if gone "$t"; then chmod 644 "$tmp" && mv -T -- "$tmp" "$t"; else cat "$tmp" > "$t"; fi || exit 1
	sha256sum -- "$t" | cut -c1-64
	;;
mkdir)
	dir=$(parent "$p") || exit $?; t="$dir/$(basename -- "$p")"
	gone "$t" || exit 3; mkdir -- "$t"
	;;
move)
	# $1: the new path.
	from=$(parent "$p") || exit $?; from="$from/$(basename -- "$p")"
	gone "$from" && exit 5
	to=$(parent "$1") || exit $?; to="$to/$(basename -- "$1")"
	gone "$to" || exit 3
	case "$to/" in "$from/"*) exit 6;; esac
	mv -T -- "$from" "$to"
	;;
delete)
	dir=$(parent "$p") || exit $?; t="$dir/$(basename -- "$p")"
	[ "$t" = "$root" ] && exit 6
	gone "$t" && exit 5
	rm -rf -- "$t"
	;;
ignored)
	cd "$root" && git check-ignore -q --no-index -- "$p"
	;;
*) exit 2 ;;
esac
`

func (m *Manager) work(ctx context.Context, x store.Session, stdin []byte, op, p string, args ...string) ([]byte, int, error) {
	argv := append([]string{"sh", "-c", workScript, "sh", op, env.Workdir, p}, args...)
	o := env.ExecOpts{Timeout: 30 * time.Second, MaxBytes: MaxEdit + 4096}
	if stdin != nil {
		o.Stdin = bytes.NewReader(stdin)
	}
	r, err := m.be.Exec(ctx, x.ContainerName, argv, o)
	if err != nil {
		return nil, 0, fmt.Errorf("running in %s: %w", x.Name, err)
	}
	return r.Stdout, r.Code, nil
}

// workErr turns the script's exit code into an error.
func workErr(code int, p string) error {
	switch code {
	case 0:
		return nil
	case 3:
		return fmt.Errorf("%w: %s already exists or changed", ErrConflict, p)
	case 4:
		return fmt.Errorf("%w: %s leads outside the session", ErrBadRequest, p)
	case 5:
		return fmt.Errorf("%w: %s is not there", store.ErrNotFound, p)
	case 6:
		return fmt.Errorf("%w: %s is not something Brine can do that with", ErrBadRequest, p)
	}
	return fmt.Errorf("could not change %s (exit %d)", p, code)
}

func versionOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// ListWork lists one folder of a running session's clone.
func (m *Manager) ListWork(ctx context.Context, idOrName, dir string) ([]WorkEntry, bool, error) {
	dir, err := WorkPath(dir, true)
	if err != nil {
		return nil, false, err
	}
	x, err := m.runningSession(ctx, idOrName)
	if err != nil {
		return nil, false, err
	}
	out, code, err := m.work(ctx, x, nil, "list", dir, strconv.Itoa(MaxListed+1))
	if err == nil {
		err = workErr(code, dir)
	}
	if err != nil {
		return nil, false, err
	}
	l, more := parseList(out)
	return l, more, nil
}

// parseList reads find's "%y\t%Y\t%s\t%f\0" records.
func parseList(out []byte) ([]WorkEntry, bool) {
	l := []WorkEntry{}
	for _, rec := range bytes.Split(out, []byte{0}) {
		f := strings.SplitN(string(rec), "\t", 4)
		if len(f) != 4 || f[3] == "" || f[3] == ".git" || strings.ContainsRune(f[3], '/') || !utf8.ValidString(f[3]) {
			continue
		}
		size, _ := strconv.ParseInt(f[2], 10, 64)
		e := WorkEntry{Name: printable(f[3], 255), Link: f[0] == "l", Dir: f[1] == "d", Size: max(size, 0)}
		if e.Dir {
			e.Size = 0
		}
		l = append(l, e)
	}
	more := len(l) > MaxListed
	if more {
		l = l[:MaxListed]
	}
	return l, more
}

// ReadWork opens a file of a running session's clone.
func (m *Manager) ReadWork(ctx context.Context, idOrName, p string) (WorkFile, error) {
	p, err := WorkPath(p, false)
	if err != nil {
		return WorkFile{}, err
	}
	x, err := m.runningSession(ctx, idOrName)
	if err != nil {
		return WorkFile{}, err
	}
	out, code, err := m.work(ctx, x, nil, "read", p, strconv.Itoa(MaxEdit))
	if err == nil {
		err = workErr(code, p)
	}
	if err != nil {
		return WorkFile{}, err
	}
	f, err := parseRead(p, out)
	if err != nil {
		return f, err
	}
	if IsEnvFile(p) {
		f.Committable = !m.workIgnored(ctx, x, p)
	}
	return f, nil
}

func parseRead(p string, out []byte) (WorkFile, error) {
	head, body, ok := bytes.Cut(out, []byte{'\n'})
	size, err := strconv.ParseInt(string(head), 10, 64)
	if !ok || err != nil || size < 0 {
		return WorkFile{}, fmt.Errorf("could not read %s", p)
	}
	f := WorkFile{Path: p, Size: size}
	switch {
	case size > MaxEdit || len(body) > MaxEdit:
		f.TooLarge = true
	case bytes.IndexByte(body, 0) >= 0 || !utf8.Valid(body):
		f.Binary = true
	default:
		f.Content = string(body)
	}
	if !f.TooLarge {
		f.Version = versionOf(body)
	}
	return f, nil
}

func (m *Manager) workIgnored(ctx context.Context, x store.Session, p string) bool {
	_, code, err := m.work(ctx, x, nil, "ignored", p)
	return err == nil && code == 0
}

// WriteWork saves a file. version is the one it replaces: "" for a new file,
// "any" to overwrite whatever is there. Answers the new version, and whether
// the file is a .env git would commit.
func (m *Manager) WriteWork(ctx context.Context, idOrName, p, version string, data []byte) (string, bool, error) {
	p, err := WorkPath(p, false)
	if err != nil {
		return "", false, err
	}
	if len(data) > MaxEdit {
		return "", false, fmt.Errorf("%w: the file is too big to edit here (at most %d MB)", ErrBadRequest, MaxEdit>>20)
	}
	if version == "" {
		version = "new"
	} else if version != "any" && (len(version) != 64 || strings.Trim(version, "0123456789abcdef") != "") {
		return "", false, fmt.Errorf("%w: bad version", ErrBadRequest)
	}
	x, err := m.runningSession(ctx, idOrName)
	if err != nil {
		return "", false, err
	}
	if data == nil {
		data = []byte{}
	}
	out, code, err := m.work(ctx, x, data, "write", p, version, strconv.Itoa(len(data)))
	if err == nil {
		err = workErr(code, p)
	}
	if err != nil {
		return "", false, err
	}
	m.forgetChanges(x.ID)
	v := strings.TrimSpace(string(out))
	if len(v) != 64 {
		v = versionOf(data)
	}
	return v, IsEnvFile(p) && !m.workIgnored(ctx, x, p), nil
}

// MakeWorkDir makes a folder; MoveWork renames; DeleteWork removes a file or
// a whole folder.
func (m *Manager) MakeWorkDir(ctx context.Context, idOrName, p string) error {
	return m.workOp(ctx, idOrName, "mkdir", p)
}

func (m *Manager) MoveWork(ctx context.Context, idOrName, from, to string) error {
	to, err := WorkPath(to, false)
	if err != nil {
		return err
	}
	return m.workOp(ctx, idOrName, "move", from, to)
}

func (m *Manager) DeleteWork(ctx context.Context, idOrName, p string) error {
	return m.workOp(ctx, idOrName, "delete", p)
}

func (m *Manager) workOp(ctx context.Context, idOrName, op, p string, args ...string) error {
	p, err := WorkPath(p, false)
	if err != nil {
		return err
	}
	x, err := m.runningSession(ctx, idOrName)
	if err != nil {
		return err
	}
	_, code, err := m.work(ctx, x, nil, op, p, args...)
	if err == nil {
		err = workErr(code, p)
	}
	if err == nil {
		m.forgetChanges(x.ID)
	}
	return err
}

// forgetChanges drops the cached Changes: a hand edit is a change too.
func (m *Manager) forgetChanges(id string) {
	m.changes.mu.Lock()
	delete(m.changes.m, id)
	m.changes.mu.Unlock()
}
