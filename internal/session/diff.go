package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Diff limits: past them a file is listed without its hunks ("too large,
// open the session").
const (
	DiffMaxFiles = 300
	DiffMaxBytes = 1 << 20
	// diffScriptCap is how much patch text the script sends at most: a
	// little over the budget, so the parser can tell where it was cut.
	diffScriptCap = DiffMaxBytes + 64<<10
	// diffListCap bounds the file lists the script sends.
	diffListCap = 512 << 10
	diffLineMax = 2000 // characters kept of one diff line
)

// Diff is what a session changed against where it started, files and
// hunks, untracked files included.
type Diff struct {
	Base  string     `json:"base"`
	Files []DiffFile `json:"files"`
	// Total counts every changed file; Files holds at most DiffMaxFiles.
	Total int `json:"total"`
	// Truncated says some files were left out of Files.
	Truncated bool `json:"truncated"`
}

// DiffFile is one changed file.
type DiffFile struct {
	Path    string `json:"path"`
	OldPath string `json:"old_path,omitempty"` // renames and copies
	// Status: added, deleted, modified, renamed, copied or changed (mode,
	// type).
	Status  string `json:"status"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	Binary  bool   `json:"binary,omitempty"`
	// TooLarge: the file's diff did not fit the limits; open the session.
	TooLarge bool   `json:"too_large,omitempty"`
	Hunks    []Hunk `json:"hunks,omitempty"`
}

// Hunk is one block of a unified diff. Each line keeps its first character:
// '+' added, '-' removed, ' ' context, '\' a note ("No newline at end of
// file").
type Hunk struct {
	Header string   `json:"header"`
	Lines  []string `json:"lines"`
}

// diffScript runs in the session's own container (never host git in a
// session clone). $1 separates the parts; it is random, so what the clone
// holds cannot fake it. Untracked files enter a throwaway copy of the index
// as "intent to add", so they show as new files and the real index is left
// alone. External diff tools and text conversions are off.
var diffScript = `cd /workspace || exit 1
sep="$1"
base=$(git merge-base HEAD host/HEAD 2>/dev/null || git rev-parse -q --verify HEAD 2>/dev/null) || base=$(git hash-object -t tree /dev/null)
idx=$(mktemp) || exit 1
trap 'rm -f "$idx"' EXIT
real=$(git rev-parse --git-path index)
[ -f "$real" ] && cp "$real" "$idx" || rm -f "$idx"
export GIT_INDEX_FILE="$idx"
git ls-files -z --others --exclude-standard | xargs -0 -r git add --intent-to-add -- 2>/dev/null
d() { git -c core.quotePath=false diff --no-color --no-ext-diff --no-textconv -M "$@" "$base"; }
printf '%s\n' "$base"
printf '%s' "$sep"
d --numstat -z | head -c ` + strconv.Itoa(diffListCap) + `
printf '%s' "$sep"
d --name-status -z | head -c ` + strconv.Itoa(diffListCap) + `
printf '%s' "$sep"
d --unified=3 | head -c ` + strconv.Itoa(diffScriptCap) + `
exit 0
`

// Diff computes a running session's diff in its container.
func (m *Manager) Diff(ctx context.Context, idOrName string) (Diff, error) {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	sep := "--brine-" + hex.EncodeToString(b) + "--"
	_, out, err := m.runScript(ctx, idOrName, diffScript, time.Minute, sep)
	if err != nil {
		return Diff{}, err
	}
	return parseDiff(out, sep), nil
}

// parseDiff reads the script's output. It came from the container, so
// everything is treated as untrusted text: bounded, and only shown.
func parseDiff(out, sep string) Diff {
	parts := strings.SplitN(out, sep, 4)
	if len(parts) != 4 {
		return Diff{Files: []DiffFile{}}
	}
	return DiffOf(parts[0], parts[1], parts[2], parts[3])
}

// DiffOf builds a Diff from git diff's --numstat -z, --name-status -z and
// --unified=3 outputs against base. The outputs are bounded here as the
// diff script bounds them.
func DiffOf(base, numstat, names, patch string) Diff {
	numstat, names = clipTo(numstat, diffListCap), clipTo(names, diffListCap)
	patch = clipTo(patch, diffScriptCap)
	d := Diff{Files: []DiffFile{}}
	d.Base = printable(strings.TrimSpace(base), 64)
	files := pairLists(numstat, names)
	d.Total = len(files)
	if len(files) > DiffMaxFiles {
		files, d.Truncated = files[:DiffMaxFiles], true
	}
	patches, cut := splitPatch(patch, len(patch) >= diffScriptCap)
	budget := DiffMaxBytes
	for i := range files {
		f := &files[i]
		if f.Binary {
			continue
		}
		p, ok := patches[f.Path]
		switch {
		case !ok && cut:
			// Past the end of what the script sent.
			f.TooLarge = f.Added+f.Removed > 0
		case !ok:
		case p.cut || len(p.text) > budget:
			f.TooLarge = true
		default:
			budget -= len(p.text)
			f.Hunks = parseHunks(p.text)
		}
	}
	for i := range files {
		files[i].Path, files[i].OldPath = shownPath(files[i].Path), shownPath(files[i].OldPath)
	}
	if files != nil {
		d.Files = files
	}
	return d
}

// pairLists joins git's --numstat -z and --name-status -z lists, which come
// in the same order.
func pairLists(numstat, names string) []DiffFile {
	var out []DiffFile
	ns := strings.Split(numstat, "\x00")
	st := strings.Split(names, "\x00")
	for i, j := 0, 0; i < len(ns) && j < len(st); {
		// numstat: "added\tremoved\tpath" or, for a rename, "added\tremoved\t" then old, new.
		fields := strings.SplitN(ns[i], "\t", 3)
		if len(fields) != 3 {
			break
		}
		var f DiffFile
		f.Binary = fields[0] == "-" && fields[1] == "-"
		f.Added, _ = strconv.Atoi(fields[0])
		f.Removed, _ = strconv.Atoi(fields[1])
		path := fields[2]
		i++
		if path == "" {
			if i+1 >= len(ns) {
				break
			}
			f.OldPath, path = ns[i], ns[i+1]
			i += 2
		}
		f.Path = path
		// name-status: "M" path, or "R100" old new.
		code := st[j]
		j++
		if code == "" {
			break
		}
		switch code[0] {
		case 'R', 'C':
			j += 2
		default:
			j++
		}
		f.Status = statusName(code[0])
		out = append(out, f)
	}
	return out
}

func statusName(c byte) string {
	switch c {
	case 'A':
		return "added"
	case 'D':
		return "deleted"
	case 'M':
		return "modified"
	case 'R':
		return "renamed"
	case 'C':
		return "copied"
	}
	return "changed"
}

// shownPath makes a path safe to show: valid UTF-8, control characters
// replaced, bounded. Odd names are shown, never dropped, so no change can
// hide from the review.
func shownPath(p string) string {
	p = strings.ToValidUTF8(p, "\uFFFD")
	p = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return '\uFFFD'
		}
		return r
	}, p)
	if utf8.RuneCountInString(p) > 1000 {
		p = string([]rune(p)[:1000]) + "…"
	}
	return p
}

type patch struct {
	text string
	cut  bool // the script's output ended inside it
}

// splitPatch splits a unified diff into each file's part, keyed by the new
// path (the old one for a deletion).
func splitPatch(s string, cut bool) (map[string]patch, bool) {
	out := map[string]patch{}
	var starts []int
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], "diff --git ") {
			starts = append(starts, i)
		}
		nl := strings.IndexByte(s[i:], '\n')
		if nl < 0 {
			break
		}
		i += nl + 1
	}
	for k, a := range starts {
		b := len(s)
		if k+1 < len(starts) {
			b = starts[k+1]
		}
		text := s[a:b]
		if p := patchPath(text); p != "" {
			out[p] = patch{text: text, cut: cut && k == len(starts)-1}
		}
	}
	return out, cut
}

// patchPath finds a file's path in its diff header: "+++ b/…", "--- a/…"
// for a deletion, or "rename to …".
func patchPath(text string) string {
	var minus, rename string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "@@") {
			break
		}
		switch {
		case strings.HasPrefix(line, "+++ "):
			if p := headerPath(line[4:], "b/"); p != "" {
				return p
			}
		case strings.HasPrefix(line, "--- "):
			minus = headerPath(line[4:], "a/")
		case strings.HasPrefix(line, "rename to "):
			rename = unquote(line[len("rename to "):])
		}
	}
	if rename != "" {
		return rename
	}
	return minus
}

// headerPath reads "b/path" (perhaps quoted, perhaps tab-terminated).
func headerPath(s, prefix string) string {
	s = strings.TrimSuffix(s, "\t")
	if s == "/dev/null" {
		return ""
	}
	s = unquote(s)
	if !strings.HasPrefix(s, prefix) {
		return ""
	}
	return s[len(prefix):]
}

// unquote undoes git's C-style quoting of unusual paths.
func unquote(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
	}
	return s
}

// parseHunks reads the hunks of one file's diff.
func parseHunks(text string) []Hunk {
	var out []Hunk
	var cur *Hunk
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if strings.HasPrefix(line, "@@") {
			out = append(out, Hunk{Header: clip(line), Lines: []string{}})
			cur = &out[len(out)-1]
			continue
		}
		if cur == nil || line == "" {
			continue
		}
		switch line[0] {
		case '+', '-', ' ', '\\':
			cur.Lines = append(cur.Lines, clip(line))
		}
	}
	return out
}

// clip bounds a line and makes it valid UTF-8 (a file may be in any
// encoding).
func clip(s string) string {
	s = strings.ToValidUTF8(s, "�")
	if utf8.RuneCountInString(s) > diffLineMax {
		s = string([]rune(s)[:diffLineMax]) + "…"
	}
	return s
}

func clipTo(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
