package orch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
)

// Brine's own updates from a private repository (update.Signed). As with
// clones, gh runs in a container of its own and Brine never reads the token.

// latestScript prints the latest release's tag.
const latestScript = `gh api "repos/$1/releases/latest" --jq .tag_name`

// notesScript prints the subjects of the commits from tag $2 to $3.
const notesScript = `gh api "repos/$1/compare/$2...$3" --jq '.commits[].commit.message | split("\n")[0]'`

// assetsScript downloads files ($3 and on) of release $2 into the workspace.
const assetsScript = `set -eu
repo=$1 tag=$2
shift 2
for f in "$@"; do gh release download "$tag" --repo "$repo" --pattern "$f" --dir /workspace; done`

// sizesScript prints "SIZE NAME" for each file of release $2.
const sizesScript = `gh api "repos/$1/releases/tags/$2" --jq '.assets[] | "\(.size) \(.name)"'`

var releaseArgRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)

// script runs a gh script for repo in a container and returns its output.
func (g *GitHubRepos) script(ctx context.Context, mounts []env.Mount, timeout time.Duration, script, repo string, args ...string) (string, error) {
	if !ValidRepo(repo) {
		return "", fmt.Errorf("%q is not an owner/repository name", repo)
	}
	for _, a := range args {
		if !releaseArgRe.MatchString(a) {
			return "", fmt.Errorf("bad release or file name %q", a)
		}
	}
	login, err := g.GitHub.dir(ctx, "", "")
	if err != nil {
		return "", err
	}
	r, err := g.run(ctx, login, mounts, append([]string{"sh", "-c", script, "sh", repo}, args...), timeout)
	if err != nil {
		return "", err
	}
	if r.Code != 0 {
		return "", fmt.Errorf("GitHub: %s", lastLines(strings.TrimSpace(string(r.Stderr)), 3))
	}
	return strings.TrimSpace(string(r.Stdout)), nil
}

// LatestTag returns the tag of repo's latest release.
func (g *GitHubRepos) LatestTag(ctx context.Context, repo string) (string, error) {
	return g.script(ctx, nil, time.Minute, latestScript, repo)
}

// Subjects returns the commit subjects between two tags, oldest first.
func (g *GitHubRepos) Subjects(ctx context.Context, repo, from, to string) ([]string, error) {
	out, err := g.script(ctx, nil, time.Minute, notesScript, repo, from, to)
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

// DownloadRelease puts files of a release in a new folder, which the caller
// removes.
func (g *GitHubRepos) DownloadRelease(ctx context.Context, repo, tag string, files ...string) (string, error) {
	dir, err := g.SignedDir()
	if err != nil {
		return "", err
	}
	if err := g.DownloadReleaseInto(ctx, repo, tag, dir, files...); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// SignedDir makes a folder for DownloadReleaseInto: next to the clones, a
// folder the container runtime can mount, which the system's temp folder is
// not everywhere.
func (g *GitHubRepos) SignedDir() (string, error) {
	if err := os.MkdirAll(g.Dir, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(filepath.Dir(g.Dir), "update-")
}

// DownloadReleaseInto downloads files of a release into dir, which the
// caller made with SignedDir and removes. The caller may watch it fill.
func (g *GitHubRepos) DownloadReleaseInto(ctx context.Context, repo, tag, dir string, files ...string) error {
	_, err := g.script(ctx, []env.Mount{{Source: dir, Target: env.Workdir}}, 10*time.Minute, assetsScript, repo, append([]string{tag}, files...)...)
	return err
}

// AssetSizes returns the size of each file of a release.
func (g *GitHubRepos) AssetSizes(ctx context.Context, repo, tag string) (map[string]int64, error) {
	out, err := g.script(ctx, nil, time.Minute, sizesScript, repo, tag)
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for _, l := range strings.Split(out, "\n") {
		n, name, ok := strings.Cut(strings.TrimSpace(l), " ")
		if v, err := strconv.ParseInt(n, 10, 64); ok && err == nil {
			sizes[name] = v
		}
	}
	return sizes, nil
}
