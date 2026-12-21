package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/execx"
)

// A reference is a repository Vicent may read while it designs: one commit
// of it, its tracked files only, never its settings or keys.

// ErrReferenceTooLarge: the bundle is over the cap.
var ErrReferenceTooLarge = errors.New("the repository is too large to send as a reference")

// secretName reports whether a tracked file is left out of a reference:
// .env files, keys and the files that hold tokens.
func secretName(p string) bool {
	b := strings.ToLower(path.Base(p))
	if strings.HasPrefix(b, ".env") {
		return true
	}
	switch b {
	case ".netrc", ".npmrc", ".pypirc", ".git-credentials", ".htpasswd", "credentials", "credentials.json":
		return true
	}
	for _, s := range []string{".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".ppk", ".asc", ".gpg", ".kdbx"} {
		if strings.HasSuffix(b, s) {
			return true
		}
	}
	for _, s := range []string{"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519"} {
		if strings.HasPrefix(b, s) && !strings.HasSuffix(b, ".pub") {
			return true
		}
	}
	return false
}

// Reference writes to out a bundle of one commit, without parents, of the
// tracked files at rev (HEAD when ""), less secretName's and submodules; its
// branch is refs/heads/main. It answers rev's commit. The repository is
// only read: the work happens in a throwaway one that borrows its objects.
func (g Git) Reference(ctx context.Context, repo, rev, out string, max int64) (string, error) {
	if rev == "" {
		rev = "HEAD"
	}
	if rev != "HEAD" && !strings.HasPrefix(rev, "refs/") {
		return "", fmt.Errorf("invalid ref %q", rev)
	}
	head, err := g.git(ctx, 15*time.Second, "-C", repo, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil || !ValidCommit(head) {
		return "", errors.New("the repository has no commit")
	}
	objects, err := g.git(ctx, 15*time.Second, "-C", repo, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "brine-ref-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	bare := filepath.Join(tmp, "r.git")
	empty := filepath.Join(tmp, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		return "", err
	}
	if _, err := g.git(ctx, 15*time.Second, "init", "-q", "--bare", bare); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(bare, "objects", "info", "alternates"), []byte(objects+"\n"), 0o600); err != nil {
		return "", err
	}
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_INDEX_FILE="+filepath.Join(tmp, "index"),
		"GIT_AUTHOR_NAME=Brine", "GIT_AUTHOR_EMAIL=brine@localhost", "GIT_COMMITTER_NAME=Brine", "GIT_COMMITTER_EMAIL=brine@localhost")
	run := func(timeout time.Duration, stdin []byte, args ...string) (string, error) {
		// An empty work tree: update-index needs one, and nothing writes to it.
		args = append([]string{"--git-dir=" + bare, "--work-tree=" + empty, "-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false"}, args...)
		r, err := g.Run.Run(ctx, g.Bin, args, execx.Opts{Timeout: timeout, Env: env, Stdin: bytes.NewReader(stdin), MaxBytes: 64 << 20})
		if err != nil {
			return "", err
		}
		if r.Code != 0 {
			return "", fmt.Errorf("git %s: %s", args[6], errLine(r.Stderr))
		}
		return string(r.Stdout), nil
	}
	if _, err := run(time.Minute, nil, "read-tree", head); err != nil {
		return "", err
	}
	list, err := run(time.Minute, nil, "ls-files", "-z", "-s")
	if err != nil {
		return "", err
	}
	var drop bytes.Buffer
	for _, e := range strings.Split(list, "\x00") {
		meta, name, ok := strings.Cut(e, "\t")
		if !ok {
			continue
		}
		if strings.HasPrefix(meta, "160000 ") || secretName(name) {
			drop.WriteString(name + "\x00")
		}
	}
	if drop.Len() > 0 {
		if _, err := run(time.Minute, drop.Bytes(), "update-index", "-z", "--force-remove", "--stdin"); err != nil {
			return "", err
		}
	}
	tree, err := run(time.Minute, nil, "write-tree")
	if err != nil {
		return "", err
	}
	c, err := run(time.Minute, nil, "commit-tree", strings.TrimSpace(tree), "-m", "Reference at "+head)
	if err != nil {
		return "", err
	}
	if _, err := run(15*time.Second, nil, "update-ref", "refs/heads/main", strings.TrimSpace(c)); err != nil {
		return "", err
	}
	// HEAD goes too, pointing at main: git before 2.48 clones a bundle
	// without one to an empty checkout ("remote HEAD refers to nonexistent ref").
	if _, err := run(15*time.Second, nil, "symbolic-ref", "HEAD", "refs/heads/main"); err != nil {
		return "", err
	}
	if _, err := run(5*time.Minute, nil, "bundle", "create", "--quiet", out, "HEAD", "refs/heads/main"); err != nil {
		return "", err
	}
	if fi, err := os.Stat(out); err != nil || fi.Size() > max {
		_ = os.Remove(out)
		if err != nil {
			return "", err
		}
		return "", ErrReferenceTooLarge
	}
	return head, nil
}
