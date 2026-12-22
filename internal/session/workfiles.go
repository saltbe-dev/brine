package session

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/store"
)

// A project's .env files live outside git, in Brine's vault
// (internal/projfiles). Each new session of the project gets a copy, and the
// person can put them in the open sessions too. They are written in the
// session's own container: a path is checked here (relative, no "..", never
// .git) and again there, where realpath must land inside the clone, so a
// symbolic link the agent made cannot lead out. The clone's info/exclude
// keeps them out of its commits.

// MaxEdit is the biggest file the Files screen opens or saves.
const MaxEdit = 1 << 20

const maxPathLen = 1024

// IsEnvFile reports whether the base name is .env or .env.*: files whose
// values are secrets, kept by Brine instead of git.
func IsEnvFile(p string) bool {
	b := path.Base(p)
	return b == ".env" || strings.HasPrefix(b, ".env.")
}

// WorkPath checks a path relative to a clone and returns it cleaned. "" is
// the clone itself, allowed only where root is.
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
		return bad("the path must be inside the project")
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return bad("the path must be inside the project")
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

// putEnvScript runs in the container: $1 the clone, $2 the path, $3 the
// size; stdin is the content. Exit codes: 4 outside the clone, 5 its folder
// is not there, 6 not a regular file.
const putEnvScript = `set -u
root=$(realpath -e -- "$1") || exit 5; p="$2"
inside() { case "$1" in "$root"|"$root"/*) ;; *) exit 4;; esac
	case "$1" in "$root/.git"|"$root/.git/"*) exit 4;; esac; }
d=$(realpath -e -- "$root/$(dirname -- "$p")" 2>/dev/null) || exit 5; inside "$d"; [ -d "$d" ] || exit 6
t="$d/$(basename -- "$p")"
if [ -e "$t" ] || [ -L "$t" ]; then t=$(realpath -e -- "$t" 2>/dev/null) || exit 5; inside "$t"; [ -f "$t" ] || exit 6; fi
tmp=$(mktemp "$d/.brine-env.XXXXXX") || exit 1
trap 'rm -f "$tmp"' EXIT
cat > "$tmp" || exit 1
[ "$(stat -c %s -- "$tmp")" = "$3" ] || { echo "the file did not arrive whole" >&2; exit 1; }
if [ -e "$t" ]; then cat "$tmp" > "$t"; else chmod 600 "$tmp" && mv -T -- "$tmp" "$t"; fi || exit 1
cd "$root" && f=$(git rev-parse --git-path info/exclude 2>/dev/null) || exit 0
mkdir -p "$(dirname -- "$f")"
for x in .env '.env.*'; do grep -qxF -- "$x" "$f" 2>/dev/null || printf '%s\n' "$x" >> "$f"; done
exit 0
`

// ProjectEnv gives a project's .env files (path → content); nil: none.
type ProjectEnv func(ctx context.Context, projectID string) (map[string][]byte, error)

// SetProjectEnv sets where new sessions get their project's .env files from.
func (m *Manager) SetProjectEnv(f ProjectEnv) { m.projectEnv = f }

// PutEnvFiles writes files into a running session's clone, replacing what
// is there. It answers the paths that could not be written, with why.
func (m *Manager) PutEnvFiles(ctx context.Context, idOrName string, files map[string][]byte) (map[string]string, error) {
	x, err := m.runningSession(ctx, idOrName)
	if err != nil {
		return nil, err
	}
	return m.putEnvFiles(ctx, x, files), nil
}

func (m *Manager) putEnvFiles(ctx context.Context, x store.Session, files map[string][]byte) map[string]string {
	failed := map[string]string{}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		data := files[p]
		c, err := WorkPath(p, false)
		if err == nil && (!IsEnvFile(c) || len(data) > MaxEdit) {
			err = fmt.Errorf("%w: not a .env file Brine keeps", ErrBadRequest)
		}
		if err != nil {
			failed[p] = err.Error()
			continue
		}
		r, err := m.be.Exec(ctx, x.ContainerName, []string{"sh", "-c", putEnvScript, "sh", env.Workdir, c, strconv.Itoa(len(data))},
			env.ExecOpts{Stdin: bytes.NewReader(data), Timeout: 20 * time.Second})
		switch {
		case err != nil:
			failed[p] = err.Error()
		case r.Code == 4:
			failed[p] = "it leads outside the session"
		case r.Code == 5:
			failed[p] = "its folder is not in this session"
		case r.Code == 6:
			failed[p] = "something else has that name"
		case r.Code != 0:
			failed[p] = "could not write it: " + lastLine(string(r.Stderr))
		}
	}
	return failed
}

// newSessionEnv gives a new session its project's .env files. A file that
// cannot be written does not stop the session.
func (m *Manager) newSessionEnv(ctx context.Context, x store.Session) {
	if m.projectEnv == nil {
		return
	}
	files, err := m.projectEnv(ctx, x.ProjectID)
	if err != nil || len(files) == 0 {
		return
	}
	_ = m.putEnvFiles(ctx, x, files)
}
