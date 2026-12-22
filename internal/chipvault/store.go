package chipvault

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Store is the vault's folder of sealed blobs:
//
//	manifest            the current manifest
//	chunks/c-IIIIIIII-G chunk I as generation G wrote it
//
// Chunks of a new generation are written first, the manifest last, and the
// chunks it does not name are removed only after: a crash leaves the last
// manifest and every chunk it names.
type Store struct {
	dir string
}

// OpenStore opens (or makes, mode 0700) the vault's folder.
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(dir, "chunks"), 0o700); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

// Dir is where the blobs are.
func (s *Store) Dir() string { return s.dir }

func (s *Store) chunk(r Ref) string { return filepath.Join(s.dir, "chunks", r.Name()) }

// write writes a file whole: a temporary file, synced, then renamed.
func write(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, 0o600)
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// Manifest is the current manifest (nil: none yet).
func (s *Store) Manifest() ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(s.dir, "manifest"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// Get reads chunks.
func (s *Store) Get(refs []Ref) ([][]byte, error) {
	out := make([][]byte, 0, len(refs))
	for _, r := range refs {
		b, err := os.ReadFile(s.chunk(r))
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("chunk %d of generation %d is missing", r.Index, r.Gen)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// Put keeps chunks; they count once a manifest names them.
func (s *Store) Put(blobs []Blob) error {
	add := 0
	for _, b := range blobs {
		if len(b.Data) == 0 || len(b.Data) > MaxBlob {
			return fmt.Errorf("chunk %d: %d bytes is not a chunk", b.Index, len(b.Data))
		}
		add += len(b.Data)
	}
	if s.Size()+int64(add) > MaxStore {
		return errors.New("the vault is full")
	}
	for _, b := range blobs {
		if err := write(s.chunk(b.Ref), b.Data); err != nil {
			return err
		}
	}
	syncDir(filepath.Join(s.dir, "chunks"))
	return nil
}

// Commit makes manifest current, then removes the chunks keep does not
// name. Every chunk in keep must be there.
func (s *Store) Commit(manifest []byte, keep []Ref) error {
	if len(manifest) == 0 || len(manifest) > MaxManifest {
		return errors.New("not a manifest")
	}
	names := make(map[string]bool, len(keep))
	for _, r := range keep {
		if _, err := os.Stat(s.chunk(r)); err != nil {
			return fmt.Errorf("chunk %d of generation %d is missing", r.Index, r.Gen)
		}
		names[r.Name()] = true
	}
	if err := write(filepath.Join(s.dir, "manifest"), manifest); err != nil {
		return err
	}
	syncDir(s.dir)
	s.sweep(names)
	return nil
}

// sweep removes chunks (and leftovers of interrupted writes) not in keep.
func (s *Store) sweep(keep map[string]bool) {
	dir := filepath.Join(s.dir, "chunks")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		name := e.Name()
		_, chunk := ParseName(name)
		if (chunk && !keep[name]) || strings.HasPrefix(name, ".tmp-") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// Reset forgets everything: the manifest first, then every chunk.
func (s *Store) Reset() error {
	if err := os.Remove(filepath.Join(s.dir, "manifest")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	syncDir(s.dir)
	s.sweep(nil)
	return nil
}

// Size is what the blobs take, in bytes.
func (s *Store) Size() int64 {
	var n int64
	if fi, err := os.Stat(filepath.Join(s.dir, "manifest")); err == nil {
		n += fi.Size()
	}
	ents, _ := os.ReadDir(filepath.Join(s.dir, "chunks"))
	for _, e := range ents {
		if fi, err := e.Info(); err == nil {
			n += fi.Size()
		}
	}
	return n
}

// Handle answers one request.
func (s *Store) Handle(req Request) Reply {
	rep := Reply{ID: req.ID}
	var err error
	switch req.Op {
	case OpManifest:
		rep.Manifest, err = s.Manifest()
	case OpGet:
		rep.Blobs, err = s.Get(req.Refs)
	case OpPut:
		err = s.Put(req.Blobs)
	case OpCommit:
		err = s.Commit(req.Manifest, req.Keep)
	case OpReset:
		err = s.Reset()
	default:
		err = fmt.Errorf("unknown operation %q", req.Op)
	}
	if err != nil {
		rep = Reply{ID: req.ID, Error: err.Error()}
	}
	return rep
}
