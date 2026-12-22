package chipvault

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func ref(i uint32, g uint64) Ref { return Ref{Index: i, Gen: g} }

func TestStoreKeepsTheLastCommit(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if m, err := s.Manifest(); err != nil || m != nil {
		t.Fatal(m, err)
	}
	must := func(rep Reply) Reply {
		t.Helper()
		if rep.Error != "" {
			t.Fatal(rep.Error)
		}
		return rep
	}
	must(s.Handle(Request{Op: OpPut, Blobs: []Blob{{Ref: ref(0, 1), Data: []byte("a1")}, {Ref: ref(1, 1), Data: []byte("b1")}}}))
	must(s.Handle(Request{Op: OpCommit, Manifest: []byte("m1"), Keep: []Ref{ref(0, 1), ref(1, 1)}}))

	// Generation 2 writes chunk 1 but never commits (a crash): the first
	// commit stays whole.
	must(s.Handle(Request{Op: OpPut, Blobs: []Blob{{Ref: ref(1, 2), Data: []byte("b2")}}}))
	if rep := must(s.Handle(Request{Op: OpManifest})); string(rep.Manifest) != "m1" {
		t.Fatal(string(rep.Manifest))
	}
	rep := must(s.Handle(Request{Op: OpGet, Refs: []Ref{ref(0, 1), ref(1, 1)}}))
	if string(rep.Blobs[0]) != "a1" || string(rep.Blobs[1]) != "b1" {
		t.Fatal(rep.Blobs)
	}

	// Generation 3 keeps chunk 0 and writes chunk 1: the rest go.
	must(s.Handle(Request{Op: OpPut, Blobs: []Blob{{Ref: ref(1, 3), Data: []byte("b3")}}}))
	must(s.Handle(Request{Op: OpCommit, Manifest: []byte("m3"), Keep: []Ref{ref(0, 1), ref(1, 3)}}))
	if names, _ := filepath.Glob(filepath.Join(s.Dir(), "chunks", "*")); len(names) != 2 {
		t.Fatal(names)
	}
	// A commit naming a chunk that is not there is refused, and changes nothing.
	if rep := s.Handle(Request{Op: OpCommit, Manifest: []byte("m4"), Keep: []Ref{ref(5, 4)}}); rep.Error == "" {
		t.Fatal("committed a missing chunk")
	}
	if m, _ := s.Manifest(); string(m) != "m3" {
		t.Fatal(string(m))
	}
	// Files are the owner's only.
	for _, p := range []string{filepath.Join(s.Dir(), "manifest"), filepath.Join(s.Dir(), "chunks", ref(1, 3).Name())} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatal(p, fi, err)
		}
	}
	// Reset forgets everything.
	must(s.Handle(Request{Op: OpReset}))
	if m, _ := s.Manifest(); m != nil {
		t.Fatal("manifest after reset")
	}
	if names, _ := filepath.Glob(filepath.Join(s.Dir(), "chunks", "*")); len(names) != 0 {
		t.Fatal(names)
	}
	if fi, err := os.Stat(filepath.Join(s.Dir(), "chunks")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatal(fi, err)
	}
}

func TestStoreRefusesBadBlobs(t *testing.T) {
	s, _ := OpenStore(t.TempDir())
	for _, b := range []Blob{{Ref: ref(0, 1)}, {Ref: ref(0, 1), Data: make([]byte, MaxBlob+1)}} {
		if rep := s.Handle(Request{Op: OpPut, Blobs: []Blob{b}}); rep.Error == "" {
			t.Fatal("kept a bad blob")
		}
	}
	if rep := s.Handle(Request{Op: "exec"}); rep.Error == "" {
		t.Fatal("ran an unknown operation")
	}
	if rep := s.Handle(Request{Op: OpCommit}); rep.Error == "" {
		t.Fatal("committed no manifest")
	}
}

// No request can name a path: chunk files are named from two numbers, and
// only such names are ever removed.
func TestNoPathTricks(t *testing.T) {
	dir := t.TempDir()
	s, _ := OpenStore(filepath.Join(dir, "vault"))
	outside := filepath.Join(dir, "outside")
	if err := os.WriteFile(outside, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A request trying to smuggle a name in JSON only has numbers to give.
	var req Request
	if err := json.Unmarshal([]byte(`{"op":"put","blobs":[{"i":"../../outside","g":1,"d":"eA=="}]}`), &req); err == nil {
		t.Fatal("a name instead of an index")
	}
	if err := os.WriteFile(filepath.Join(s.Dir(), "chunks", "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rep := s.Handle(Request{Op: OpReset}); rep.Error != "" {
		t.Fatal(rep.Error)
	}
	if _, err := os.Stat(filepath.Join(s.Dir(), "chunks", "notes.txt")); err != nil {
		t.Fatal("removed a file that is not a chunk")
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "mine" {
		t.Fatal("touched a file outside the vault")
	}
	for _, n := range []string{"", "manifest", "c-1-2", "c-00000001-", "c-00000001-01", "c-0000000a-1", "c-00000001-1/x", "../c-00000001-1", "c-00000001--1"} {
		if _, ok := ParseName(n); ok {
			t.Errorf("%q is not a chunk", n)
		}
	}
	for _, r := range []Ref{{0, 0}, {7, 1}, {99999999, 1<<64 - 1}} {
		if back, ok := ParseName(r.Name()); !ok || back != r {
			t.Fatal(r, back, ok)
		}
	}
}
