package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// Fetcher reads the releases of one GitHub repository: the latest tag, and
// a release file checked against the release's SHA256SUMS. Brine's own
// updates use it, and so does the install of an app (internal/vicent).
//
// Only HTTPS to GitHub (API and Download change it for tests). Public
// repositories are read without credentials; when GitHub answers 404, the
// repository is private and Signed reads it with the GitHub sign-in, in a
// container of its own: Brine never holds the token, so it cannot reach a
// redirect's target, a log or a browser.
type Fetcher struct {
	Repo string
	// API and Download override https://api.github.com and https://github.com.
	API, Download string
	// UserAgent names the client ("brine/0.6.1").
	UserAgent string
	Signed    Signed
	// Client is the HTTP client (nil: http.DefaultClient).
	Client *http.Client
}

// ErrNoRelease: the repository has no release this computer can read (none
// published, or private without a sign-in that reaches it).
var ErrNoRelease = errors.New("no release available")

// SignedSizes is a Signed that can also tell the size of a release's files
// before downloading them (for progress).
type SignedSizes interface {
	AssetSizes(ctx context.Context, repo, tag string) (map[string]int64, error)
}

// SignedInto is a Signed that downloads into a folder the caller made (with
// SignedDir), so the caller can follow the download as it grows.
type SignedInto interface {
	SignedDir() (string, error)
	DownloadReleaseInto(ctx context.Context, repo, tag, dir string, files ...string) error
}

func (f *Fetcher) apiBase() string {
	if f.API != "" {
		return f.API
	}
	return "https://api.github.com"
}

func (f *Fetcher) downloadBase() string {
	if f.Download != "" {
		return f.Download
	}
	return "https://github.com"
}

func (f *Fetcher) client() *http.Client {
	if f.Client != nil {
		return f.Client
	}
	return http.DefaultClient
}

func (f *Fetcher) get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", f.UserAgent)
	if strings.HasPrefix(url, f.apiBase()) {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	resp, err := f.client().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: %w", url, errNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return resp, nil
}

// getJSON reads an API answer.
func (f *Fetcher) getJSON(ctx context.Context, url string, v any) error {
	resp, err := f.get(ctx, url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(v)
}

// download fetches url into w, up to max bytes.
func (f *Fetcher) download(ctx context.Context, url string, w io.Writer, max int64) error {
	resp, err := f.get(ctx, url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return copyMax(w, resp.Body, url, max)
}

// Release is a release as Latest finds it.
type Release struct {
	Tag string
	// Signed: read through the GitHub sign-in (the repository is private).
	Signed bool
	// Sizes of its files, when known.
	Sizes map[string]int64
}

// Latest returns the latest release. A repository without one, or private
// and out of reach, is ErrNoRelease.
func (f *Fetcher) Latest(ctx context.Context) (Release, error) {
	var rel struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"assets"`
	}
	err := f.getJSON(ctx, f.apiBase()+"/repos/"+f.Repo+"/releases/latest", &rel)
	if err == nil {
		out := Release{Tag: rel.Tag, Sizes: map[string]int64{}}
		for _, a := range rel.Assets {
			out.Sizes[a.Name] = a.Size
		}
		return out, nil
	}
	if !errors.Is(err, errNotFound) {
		return Release{}, fmt.Errorf("could not reach GitHub: %w", err)
	}
	if f.Signed == nil {
		return Release{}, ErrNoRelease
	}
	tag, err := f.Signed.LatestTag(ctx, f.Repo)
	if err != nil {
		return Release{}, fmt.Errorf("%w: %w", ErrNoRelease, err)
	}
	if tag == "" {
		return Release{}, ErrNoRelease
	}
	out := Release{Tag: tag, Signed: true}
	if s, ok := f.Signed.(SignedSizes); ok {
		out.Sizes, _ = s.AssetSizes(ctx, f.Repo, tag)
	}
	return out, nil
}

// Progress reports bytes of a file downloaded so far, and its size (0 when
// unknown).
type Progress func(done, total int64)

// Fetch writes file of release rel into w, after checking it against the
// release's SHA256SUMS: w gets the whole file, and Fetch returns nil, only
// when the checksum matches. At most max bytes.
func (f *Fetcher) Fetch(ctx context.Context, rel Release, file string, w io.WriteSeeker, max int64, progress Progress) error {
	if progress == nil {
		progress = func(int64, int64) {}
	}
	total := rel.Sizes[file]
	var sums strings.Builder
	var get func(name string, w io.Writer, max int64) error
	if !rel.Signed {
		base := f.downloadBase() + "/" + f.Repo + "/releases/download/" + rel.Tag + "/"
		get = func(name string, w io.Writer, max int64) error { return f.download(ctx, base+name, w, max) }
	} else {
		if f.Signed == nil {
			return ErrNoRelease
		}
		dir, err := f.signedDownload(ctx, rel.Tag, file, total, progress)
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		get = func(name string, w io.Writer, max int64) error {
			fh, err := os.Open(filepath.Join(dir, name))
			if err != nil {
				return err
			}
			defer fh.Close()
			return copyMax(w, fh, name, max)
		}
	}
	if err := get("SHA256SUMS", &sums, 1<<16); err != nil {
		if errors.Is(err, errNotFound) {
			return fmt.Errorf("%w: %s has no SHA256SUMS", ErrNoRelease, rel.Tag)
		}
		return err
	}
	want := ""
	for _, l := range strings.Split(sums.String(), "\n") {
		if fl := strings.Fields(l); len(fl) == 2 && strings.TrimPrefix(strings.TrimPrefix(fl[1], "*"), "./") == file {
			want = strings.ToLower(fl[0])
		}
	}
	if want == "" {
		return fmt.Errorf("SHA256SUMS of %s does not list %s", rel.Tag, file)
	}
	h := sha256.New()
	cw := &countWriter{w: io.MultiWriter(w, h), total: total, progress: progress}
	if err := get(file, cw, max); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%s does not match its checksum: the download is damaged or was changed", file)
	}
	_, err := w.Seek(0, io.SeekStart)
	return err
}

// signedDownload gets SHA256SUMS and file through the GitHub sign-in into a
// new folder, reporting the file's size as it grows when it can.
func (f *Fetcher) signedDownload(ctx context.Context, tag, file string, total int64, progress Progress) (string, error) {
	into, ok := f.Signed.(SignedInto)
	if !ok {
		dir, err := f.Signed.DownloadRelease(ctx, f.Repo, tag, "SHA256SUMS", file)
		if err != nil {
			return "", fmt.Errorf("could not download %s: %w", tag, err)
		}
		return dir, nil
	}
	dir, err := into.SignedDir()
	if err != nil {
		return "", err
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				// gh writes to a temporary name, then renames: either counts.
				var n int64
				if es, err := os.ReadDir(dir); err == nil {
					for _, e := range es {
						if e.Name() == "SHA256SUMS" {
							continue
						}
						if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() {
							n += fi.Size()
						}
					}
				}
				progress(n, total)
			}
		}
	}()
	err = into.DownloadReleaseInto(ctx, f.Repo, tag, dir, "SHA256SUMS", file)
	close(stop)
	<-done
	if err != nil {
		_ = os.RemoveAll(dir)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("could not download %s: %w", tag, err)
	}
	return dir, nil
}

type countWriter struct {
	w        io.Writer
	n, total int64
	last     atomic.Int64
	progress Progress
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	// At most every 256 KiB, and at the end.
	if c.n-c.last.Load() >= 256<<10 || (c.total > 0 && c.n >= c.total) {
		c.last.Store(c.n)
		c.progress(c.n, c.total)
	}
	return n, err
}

// copyMax copies r into w, up to max bytes.
func copyMax(w io.Writer, r io.Reader, name string, max int64) error {
	n, err := io.Copy(w, io.LimitReader(r, max+1))
	if err == nil && n > max {
		err = fmt.Errorf("%s is larger than expected", name)
	}
	return err
}
