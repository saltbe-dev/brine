// Package chipvault lets Brine keep a Chip account's notes on this
// computer, sealed (docs/chip.md, "Brine as the vault"). It is the vault
// side only: Chip's server seals the notes with a key only it holds and
// hands Brine blobs (a manifest and chunks); Brine stores them, gives them
// back and forgets them when told. Brine never has a key, never opens a
// blob, and has no part of how Chip works.
//
// The connection is Brine's: it polls Chip's server (POST PollPath, a long
// poll), sends back the answers to the last requests and gets the next
// ones. These are the wire types both sides agree on.
package chipvault

import (
	"fmt"
	"strconv"
	"strings"
)

// PollPath is where the vault polls.
const PollPath = "/vault/poll"

// Limits, as Chip's server sets them.
const (
	// MaxBody bounds a poll's body and the answer to it.
	MaxBody = 32 << 20
	// MaxBlob is the largest chunk (sealed) the vault keeps.
	MaxBlob = 1 << 20
	// MaxManifest is the largest manifest (sealed).
	MaxManifest = 4 << 20
	// MaxStore is the most the vault keeps in all, in bytes.
	MaxStore = 1 << 30
)

// Operations.
const (
	OpManifest = "manifest" // the current manifest, if any
	OpGet      = "get"      // the chunks in Refs
	OpPut      = "put"      // keep Blobs (not current until a commit names them)
	OpCommit   = "commit"   // Manifest becomes current; chunks not in Keep go
	OpReset    = "reset"    // forget everything
)

// Poll is the vault's request.
type Poll struct {
	// Vault is the vault's id, kept in its folder: another id for the same
	// account is another computer.
	Vault string `json:"vault"`
	// Session is random for each run: a new one means the server must not
	// assume what it last sent arrived.
	Session string  `json:"session"`
	Replies []Reply `json:"replies,omitempty"`
	// Proto is the protocol version the vault speaks; missing means 1.
	Proto int `json:"proto,omitempty"`
}

// Version is the protocol version this vault speaks.
const Version = 1

// Batch is the server's answer to a poll: the next requests (none after
// the wait).
type Batch struct {
	Requests []Request `json:"requests"`
	// Mode is ModeExport while the account may only export its notes (it
	// lost Chip, and is in its 30 days): Chip only reads, and this vault
	// refuses writes. ExportUntil is when that ends (unix seconds).
	Mode        string `json:"mode,omitempty"`
	ExportUntil int64  `json:"export_until,omitempty"`
}

// ModeExport is Batch.Mode while the account may only export its notes.
const ModeExport = "export"

// Ref names a chunk: its index and the generation that wrote it.
type Ref struct {
	Index uint32 `json:"i"`
	Gen   uint64 `json:"g"`
}

// Name is the chunk's file name: made from the two numbers only, so no
// request can name a path.
func (r Ref) Name() string { return fmt.Sprintf("c-%08d-%d", r.Index, r.Gen) }

// ParseName reads a chunk's file name back (ok false: not a chunk).
func ParseName(name string) (Ref, bool) {
	rest, ok := strings.CutPrefix(name, "c-")
	if !ok {
		return Ref{}, false
	}
	i, g, ok := strings.Cut(rest, "-")
	if !ok || len(i) != 8 {
		return Ref{}, false
	}
	n, err1 := strconv.ParseUint(i, 10, 32)
	gen, err2 := strconv.ParseUint(g, 10, 64)
	if err1 != nil || err2 != nil || g != strconv.FormatUint(gen, 10) {
		return Ref{}, false
	}
	return Ref{Index: uint32(n), Gen: gen}, true
}

// Blob is a sealed chunk.
type Blob struct {
	Ref
	Data []byte `json:"d"`
}

// Request is one operation for the vault.
type Request struct {
	ID       uint64 `json:"id"`
	Op       string `json:"op"`
	Refs     []Ref  `json:"refs,omitempty"`
	Blobs    []Blob `json:"blobs,omitempty"`
	Manifest []byte `json:"manifest,omitempty"`
	Keep     []Ref  `json:"keep,omitempty"`
}

// Reply is the vault's answer to one request.
type Reply struct {
	ID    uint64 `json:"id"`
	Error string `json:"error,omitempty"`
	// Manifest is the current manifest (OpManifest); empty: none yet.
	Manifest []byte `json:"manifest,omitempty"`
	// Blobs are the chunks asked for, in the order of Refs (OpGet).
	Blobs [][]byte `json:"blobs,omitempty"`
}
