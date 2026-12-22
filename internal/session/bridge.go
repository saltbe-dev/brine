package session

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/execx"
	"github.com/LucasUltremare/brine/internal/store"
)

// The bridge between a session and Vicent (internal/vicent, bridge.go;
// docs/vicent-tab.md): a copy of the session's work goes to Vicent as a git
// bundle, and Vicent's commits come back as one. Every git command here runs
// in the session's own container, never on this computer: the clone's
// config, hooks and attributes belong to whatever ran in the session.
//
// The session's index, branch, stash and files are left alone until the
// person accepts the changes: the snapshot is built in a throwaway index,
// and kept under refs/brine/vicent/<link>/.

// MaxBundle bounds a bundle either way (the snapshot, and what comes back).
const MaxBundle = 100 << 20

// ErrTooLarge: the session's files do not fit MaxBundle.
var ErrTooLarge = errors.New("too large")

// Exec runs argv where the session's clone is, with the clone's path
// in Workspace.Dir.
type Exec func(ctx context.Context, argv []string, o env.ExecOpts) (execx.Result, error)

// Workspace is a session's clone, reached through its container.
type Workspace struct {
	Exec Exec
	Dir  string
}

// Workspace returns a running session's clone.
func (m *Manager) Workspace(ctx context.Context, idOrName string) (Workspace, error) {
	x, err := m.st.Session(ctx, idOrName)
	if err != nil {
		return Workspace{}, err
	}
	if x.Status != store.StatusRunning {
		return Workspace{}, fmt.Errorf("%w: session %s is %s", ErrConflict, x.Name, x.Status)
	}
	name := x.ContainerName
	return Workspace{Dir: workspace, Exec: func(ctx context.Context, argv []string, o env.ExecOpts) (execx.Result, error) {
		return m.be.Exec(ctx, name, argv, o)
	}}, nil
}

// linkRe is a link id (Brine makes them, hex): safe in a ref name.
var linkRe = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// ValidLink reports whether s can name a link.
func ValidLink(s string) bool { return linkRe.MatchString(s) }

// ValidObject reports whether s is a full git object id.
func ValidObject(s string) bool { return objectID.MatchString(s) }

// bridgeGit is how every script calls git: no fsmonitor, no hooks, paths as
// they are. (Filters a .gitattributes names still run, in the container.)
const bridgeGit = `g() { git -c core.fsmonitor=false -c core.hooksPath=/dev/null -c core.quotePath=false -c gc.auto=0 "$@"; }
gd=$(cd "$(g rev-parse --git-dir)" && pwd)
t=$(mktemp -d) || exit 1
trap 'rm -rf "$t"' EXIT
`

// envFiles are the .env files that never leave (tracked or not), as git
// pathspecs; their examples do.
const envFiles = `':(glob).env' ':(glob).env.*' ':(glob)**/.env' ':(glob)**/.env.*' ':(glob).envrc' ':(glob)**/.envrc'`

// buildDirs never go to Vicent and never come back from it, at any depth,
// whatever the project's .gitignore says: dependencies and build output
// (Vicent runs its own install). .git is never in a tree to begin with.
var buildDirs = []string{"node_modules", ".vite", ".next", ".nuxt", ".svelte-kit", ".astro",
	"dist", "build", ".turbo", ".cache", ".parcel-cache", "coverage"}

// buildFiles are buildDirs as git pathspecs; notBuild, everything else.
var buildFiles, notBuild = buildSpecs("glob"), ". " + buildSpecs("exclude,glob")

func buildSpecs(magic string) string {
	specs := make([]string, len(buildDirs))
	for i, d := range buildDirs {
		specs[i] = fmt.Sprintf("':(%s)**/%s/**'", magic, d)
	}
	return strings.Join(specs, " ")
}

const envKeep = `(^|/)\.env\.(example|sample|template|dist|defaults)$`

// snapshotScript: $1 the clone, $2 the link, $3 the cap in bytes. A commit
// of the work tree as it is (tracked, changed and new files git does not
// ignore), without parents: Vicent gets the files, not the history. Prints
// "ok <commit> <size>" then the bundle, or "toolarge <size>".
var snapshotScript = `set -e
cd "$1"
` + bridgeGit + `
if [ -f "$gd/index" ]; then cp -p "$gd/index" "$t/index"; fi # -p: its time, for git to see racily clean files
export GIT_INDEX_FILE="$t/index"
g add -A -- ` + notBuild + `
g ls-files -z -- ` + envFiles + ` | { grep -zvE '` + envKeep + `' || true; } > "$t/env"
g update-index -z --force-remove --stdin < "$t/env"
g ls-files -z -- ` + buildFiles + ` > "$t/build"
g update-index -z --force-remove --stdin < "$t/build"
tree=$(g write-tree)
c=$(g -c user.name=Brine -c user.email=brine@localhost commit-tree "$tree" -m "The session's files, for Vicent")
g update-ref "refs/brine/vicent/$2/base" "$c"
g bundle create -q "$t/b" "refs/brine/vicent/$2/base" 2>/dev/null
n=$(wc -c < "$t/b")
if [ "$n" -gt "$3" ]; then echo "toolarge $n"; exit 0; fi
echo "ok $c $n"
cat "$t/b"
`

// envNamesScript lists the .env files in the clone (ignored ones too): only
// their names are told, so Vicent can say what the app expects.
const envNamesScript = `cd "$1" || exit 1
{ git -c core.fsmonitor=false ls-files -z --cached --others -- ` + envFiles + `
  git -c core.fsmonitor=false ls-files -z --others --ignored --exclude-standard -- ` + envFiles + `; } 2>/dev/null | head -c 65536
exit 0
`

// Snapshot is a copy of a session's work for Vicent.
type Snapshot struct {
	Base   string // the commit in the bundle
	Bundle []byte
	// Missing names the .env files that stay behind.
	Missing []string
}

// Snapshot makes the bundle of the session's work for link.
func (w Workspace) Snapshot(ctx context.Context, link string) (Snapshot, error) {
	if !ValidLink(link) {
		return Snapshot{}, fmt.Errorf("%w: bad link", ErrBadRequest)
	}
	r, err := w.Exec(ctx, []string{"sh", "-c", snapshotScript, "brine-vicent", w.Dir, link, strconv.Itoa(MaxBundle)},
		env.ExecOpts{Timeout: 3 * time.Minute, MaxBytes: MaxBundle + 4096})
	if err != nil {
		return Snapshot{}, err
	}
	if r.Code != 0 {
		return Snapshot{}, fmt.Errorf("copying the session's files: %s", lastLine(string(r.Stderr)))
	}
	head, rest, _ := bytes.Cut(r.Stdout, []byte("\n"))
	f := strings.Fields(string(head))
	switch {
	case len(f) == 2 && f[0] == "toolarge":
		return Snapshot{}, fmt.Errorf("%w: %s bytes", ErrTooLarge, f[1])
	case len(f) != 3 || f[0] != "ok" || !ValidObject(f[1]) || r.Truncated:
		return Snapshot{}, errors.New("copying the session's files: unexpected output")
	}
	n, err := strconv.Atoi(f[2])
	if err != nil || n != len(rest) || !bytes.HasPrefix(rest, []byte("# v2 git bundle")) && !bytes.HasPrefix(rest, []byte("# v3 git bundle")) {
		return Snapshot{}, errors.New("copying the session's files: the bundle is incomplete")
	}
	s := Snapshot{Base: f[1], Bundle: rest}
	if r, err := w.Exec(ctx, []string{"sh", "-c", envNamesScript, "brine-vicent", w.Dir}, env.ExecOpts{Timeout: 30 * time.Second}); err == nil {
		s.Missing = envNames(string(r.Stdout))
	}
	return s, nil
}

var envName = regexp.MustCompile(`(^|/)\.env(rc|\.[^/]*)?$`)
var envExample = regexp.MustCompile(envKeep)

// envNames keeps the .env names worth telling: not examples, not in
// dependencies, at most 30.
func envNames(out string) []string {
	seen := map[string]bool{}
	var names []string
	for _, p := range strings.Split(out, "\x00") {
		if p == "" || !envName.MatchString(p) || envExample.MatchString(p) || strings.Contains("/"+p, "/node_modules/") || seen[p] {
			continue
		}
		seen[p] = true
		names = append(names, shownPath(p))
	}
	sort.Strings(names)
	if len(names) > 30 {
		names = names[:30]
	}
	return names
}

// fetchScript: $1 the clone, $2 the link, $3 the base, $4 the head; the
// bundle on stdin. Its commits land in refs/brine/vicent/<link>/theirs, only
// when the head descends from the base.
const fetchScript = `set -e
cd "$1"
` + bridgeGit + `
cat > "$t/b"
g bundle verify -q "$t/b" >/dev/null 2>&1 || { echo "the bundle does not fit this session's copy" >&2; exit 3; }
g fetch -q --no-tags --no-write-fetch-head "$t/b" "+refs/*:refs/brine/vicent/$2/in/*" 2>/dev/null || true
g fetch -q --no-tags --no-write-fetch-head "$t/b" "+HEAD:refs/brine/vicent/$2/in-head" 2>/dev/null || true
ok=0
if g cat-file -e "$4^{commit}" 2>/dev/null && g merge-base --is-ancestor "$3" "$4"; then ok=1; fi
g for-each-ref --format='%(refname)' "refs/brine/vicent/$2/in" "refs/brine/vicent/$2/in-head" | while read -r r; do g update-ref -d "$r"; done
[ "$ok" = 1 ] || { echo "the changes do not come from this session's copy" >&2; exit 3; }
g update-ref "refs/brine/vicent/$2/theirs" "$4"
`

// Fetch brings Vicent's commits (base..head, in bundle) into the clone.
func (w Workspace) Fetch(ctx context.Context, link, base, head string, bundle []byte) error {
	if !ValidLink(link) || !ValidObject(base) || !ValidObject(head) {
		return fmt.Errorf("%w: bad link or commit", ErrBadRequest)
	}
	r, err := w.Exec(ctx, []string{"sh", "-c", fetchScript, "brine-vicent", w.Dir, link, base, head},
		env.ExecOpts{Stdin: bytes.NewReader(bundle), Timeout: 3 * time.Minute})
	if err != nil {
		return err
	}
	if r.Code != 0 {
		return fmt.Errorf("%w: %s", ErrConflict, lastLine(string(r.Stderr)))
	}
	return nil
}

// prepareScript is shared by the review and the apply scripts. With $base
// and $theirs set, it makes:
//   - $theirs_tree: theirs without what Vicent keeps for itself (a new
//     vicent.json or .vicent/) or .env files it added, and with buildFiles
//     as they were in the base (whatever Vicent did to them);
//   - $ours: a tree of the work tree as it is now (throwaway index $t/ours);
//   - $merged: the three-way merge of the two against the base, and the
//     conflicted paths in $t/conflicts.
var prepareScript = `GIT_INDEX_FILE="$t/theirs" g read-tree "$theirs"
g diff --no-ext-diff --name-only --no-renames --diff-filter=A -z "$base" "$theirs" -- \
  ':(glob)vicent.json' ':(glob)**/vicent.json' ':(glob).vicent/**' ':(glob)**/.vicent/**' ` + envFiles + ` > "$t/own"
GIT_INDEX_FILE="$t/theirs" g update-index -z --force-remove --stdin < "$t/own"
GIT_INDEX_FILE="$t/theirs" g ls-files -z -- ` + buildFiles + ` > "$t/build"
GIT_INDEX_FILE="$t/theirs" g update-index -z --force-remove --stdin < "$t/build"
GIT_INDEX_FILE="$t/base" g read-tree "$base"
GIT_INDEX_FILE="$t/base" g ls-files -s -z -- ` + buildFiles + ` | GIT_INDEX_FILE="$t/theirs" g update-index -z --index-info
theirs_tree=$(GIT_INDEX_FILE="$t/theirs" g write-tree)
if [ -f "$gd/index" ]; then cp -p "$gd/index" "$t/ours"; fi
GIT_INDEX_FILE="$t/ours" g add -A
ours=$(GIT_INDEX_FILE="$t/ours" g write-tree)
set +e
g merge-tree --write-tree --name-only --no-messages -z --merge-base="$base" "$ours" "$theirs_tree" > "$t/merge"
code=$?
set -e
[ "$code" -le 1 ] || { echo "merge failed" >&2; exit 4; }
merged=$(head -z -n 1 "$t/merge" | tr -d '\0')
tail -z -n +2 "$t/merge" | head -c 65536 > "$t/conflicts"
# The commit: HEAD plus Vicent's change only (base..theirs merged into
# HEAD's tree), never the session's uncommitted edits. When the two cannot
# be told apart, $commit_tree is empty: nothing is committed.
old=$(g rev-parse -q --verify HEAD || true)
if [ -n "$old" ]; then head_tree=$(g rev-parse "$old^{tree}"); else head_tree=$(g hash-object -t tree /dev/null); fi
set +e
g merge-tree --write-tree --no-messages -z --merge-base="$base" "$head_tree" "$theirs_tree" > "$t/commit-merge"
ccode=$?
set -e
commit_tree=
if [ "$ccode" = 0 ]; then commit_tree=$(head -z -n 1 "$t/commit-merge" | tr -d '\0'); fi
`

// reviewScript: $1 the clone, $2 the base, $3 theirs, $4 the separator.
// Prints the conflicted paths, then the diff of Vicent's changes in the
// format parseDiff reads.
var reviewScript = `set -e
cd "$1"
` + bridgeGit + `
base="$2"; theirs="$3"; sep="$4"
` + prepareScript + `
cat "$t/conflicts"
printf '%s' "$sep"
if [ -n "$commit_tree" ]; then echo commit; else echo uncommitted; fi
printf '%s' "$sep"
d() { g diff --no-color --no-ext-diff --no-textconv -M "$@" "$base" "$theirs_tree"; }
printf '%s\n' "$base"
printf '%s' "$sep"
d --numstat -z | head -c ` + strconv.Itoa(diffListCap) + `
printf '%s' "$sep"
d --name-status -z | head -c ` + strconv.Itoa(diffListCap) + `
printf '%s' "$sep"
d --unified=3 | head -c ` + strconv.Itoa(diffScriptCap) + `
exit 0
`

// Review is what Vicent's commits change, and what would conflict with the
// session's work as it is now.
type Review struct {
	Diff      Diff     `json:"diff"`
	Conflicts []string `json:"conflicts"`
	// Uncommitted: Vicent's changes touch the session's own uncommitted
	// edits so that they cannot be told apart. Accepting leaves everything
	// in the work tree, with no commit.
	Uncommitted bool `json:"uncommitted"`
}

// Review compares base..theirs with the session's work.
func (w Workspace) Review(ctx context.Context, base, theirs string) (Review, error) {
	if !ValidObject(base) || !ValidObject(theirs) {
		return Review{}, fmt.Errorf("%w: bad commit", ErrBadRequest)
	}
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	sep := "--brine-" + hex.EncodeToString(b) + "--"
	r, err := w.Exec(ctx, []string{"sh", "-c", reviewScript, "brine-vicent", w.Dir, base, theirs, sep},
		env.ExecOpts{Timeout: 2 * time.Minute, MaxBytes: 4 << 20})
	if err != nil {
		return Review{}, err
	}
	if r.Code != 0 {
		return Review{}, fmt.Errorf("comparing the changes: %s", lastLine(string(r.Stderr)))
	}
	conflicts, rest, ok := strings.Cut(string(r.Stdout), sep)
	mode, rest, ok2 := strings.Cut(rest, sep)
	if !ok || !ok2 {
		return Review{}, errors.New("comparing the changes: unexpected output")
	}
	return Review{Diff: parseDiff(rest, sep), Conflicts: pathList(conflicts), Uncommitted: strings.TrimSpace(mode) != "commit"}, nil
}

func pathList(nul string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, p := range strings.Split(nul, "\x00") {
		if p != "" && !seen[p] && len(out) < DiffMaxFiles {
			seen[p] = true
			out = append(out, shownPath(p))
		}
	}
	return out
}

// applyScript: $1 the clone, $2 the base, $3 theirs, $4 the commit message.
// The three-way merge of the work tree, base and theirs: with a conflict
// nothing changes and the conflicted paths are printed after "conflict".
// Else the files change in place (read-tree refuses to overwrite a file
// that changed meanwhile), and one commit goes on the session's branch; the
// rest of the work stays as it was. The commit is HEAD plus Vicent's change only: the
// session's uncommitted edits stay uncommitted, in the work tree, even in
// the same files (whose index entries become the commit's: staged edits
// there become unstaged). When the two cannot be told apart, nothing is
// committed ("uncommitted <theirs tree>"). Hooks never run: the commit is
// made with commit-tree. Prints "ok <commit> <theirs tree>", or "same".
var applyScript = `set -e
cd "$1"
` + bridgeGit + `
base="$2"; theirs="$3"
` + prepareScript + `
if [ "$code" = 1 ]; then printf 'conflict\n'; cat "$t/conflicts"; exit 0; fi
g diff --no-ext-diff --name-only --no-renames -z "$ours" "$merged" > "$t/paths"
if [ ! -s "$t/paths" ]; then echo same; exit 0; fi
GIT_INDEX_FILE="$t/ours" g read-tree -m -u "$ours" "$merged"
if [ -z "$commit_tree" ] || [ "$commit_tree" = "$head_tree" ]; then echo "uncommitted $theirs_tree"; exit 0; fi
g diff --no-ext-diff --name-only --no-renames -z "$head_tree" "$commit_tree" > "$t/paths"
tree="$commit_tree"
if ! g var GIT_COMMITTER_IDENT >/dev/null 2>&1 || ! g var GIT_AUTHOR_IDENT >/dev/null 2>&1; then
  export GIT_AUTHOR_NAME=Brine GIT_AUTHOR_EMAIL=brine@localhost GIT_COMMITTER_NAME=Brine GIT_COMMITTER_EMAIL=brine@localhost
fi
if [ -n "$old" ]; then c=$(g -c commit.gpgsign=false commit-tree "$tree" -p "$old" -m "$4"); else c=$(g -c commit.gpgsign=false commit-tree "$tree" -m "$4"); fi
g update-ref -m "Brine: $4" HEAD "$c" $old
GIT_LITERAL_PATHSPECS=1 g reset -q "$c" --pathspec-from-file="$t/paths" --pathspec-file-nul
echo "ok $c $theirs_tree"
`

// Applied is a merge that went in.
type Applied struct {
	// Commit holds Vicent's changes only; "" when they could not be told
	// apart from the session's uncommitted edits (all left in the work tree).
	Commit string `json:"commit"`
	// Tree is theirs as applied (what Vicent keeps for itself left out):
	// the base to undo it.
	Tree string `json:"tree"`
}

// ErrNothing: theirs adds nothing to the session's work.
var ErrNothing = errors.New("nothing to apply")

// ConflictError lists the files a merge could not join.
type ConflictError struct{ Files []string }

func (e *ConflictError) Error() string {
	return "these files changed in the session too: " + strings.Join(e.Files, ", ")
}

// Apply merges base..theirs into the session's work and commits it with
// message. Undoing it is Apply(tree, base).
func (w Workspace) Apply(ctx context.Context, base, theirs, message string) (Applied, error) {
	message = strings.TrimSpace(message)
	if !ValidObject(base) || !ValidObject(theirs) || message == "" {
		return Applied{}, fmt.Errorf("%w: bad commit", ErrBadRequest)
	}
	r, err := w.Exec(ctx, []string{"sh", "-c", applyScript, "brine-vicent", w.Dir, base, theirs, message},
		env.ExecOpts{Timeout: 2 * time.Minute})
	if err != nil {
		return Applied{}, err
	}
	if r.Code != 0 {
		return Applied{}, fmt.Errorf("%w: could not bring the changes in: %s", ErrConflict, lastLine(string(r.Stderr)))
	}
	out := string(r.Stdout)
	if rest, ok := strings.CutPrefix(out, "conflict\n"); ok {
		return Applied{}, &ConflictError{Files: pathList(rest)}
	}
	f := strings.Fields(out)
	if len(f) == 1 && f[0] == "same" {
		return Applied{}, ErrNothing
	}
	if len(f) == 2 && f[0] == "uncommitted" && ValidObject(f[1]) {
		return Applied{Tree: f[1]}, nil
	}
	if len(f) != 3 || f[0] != "ok" || !ValidObject(f[1]) || !ValidObject(f[2]) {
		return Applied{}, errors.New("bringing the changes in: unexpected output")
	}
	return Applied{Commit: f[1], Tree: f[2]}, nil
}
