package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Files attached to a chat message. They are removed when the turn ends; the
// CLI keeps what it saw in the conversation.

// filesRoot must match session.FilesDir in the daemon.
var filesRoot = "/tmp/brine-files"

var attachedRe = regexp.MustCompile(`^/[0-9a-f]{8}/[A-Za-z0-9_][A-Za-z0-9._-]{0,79}$`)

const (
	maxInline = 200 << 10 // text put in the message itself, for all files
	maxImage  = 5 << 20   // what the model APIs take per image
	maxPDF    = 15 << 20
)

type fileList []string

func (l *fileList) String() string { return strings.Join(*l, ",") }
func (l *fileList) Set(v string) error {
	rel, ok := strings.CutPrefix(v, filesRoot)
	if !ok || !attachedRe.MatchString(rel) {
		return fmt.Errorf("not an attached file: %q", v)
	}
	if len(*l) >= 10 {
		return fmt.Errorf("at most 10 files")
	}
	*l = append(*l, v)
	return nil
}

// remove deletes the files, each with the folder made for it.
func (l fileList) remove() {
	for _, f := range l {
		_ = os.RemoveAll(filepath.Dir(f))
	}
}

// chatInput turns the message and its files into what one CLI takes: its
// stdin, and arguments to add.
type chatInput struct {
	stdin string
	args  []string
}

func buildInput(cli, text string, files []string) (chatInput, error) {
	var in chatInput
	if len(files) == 0 {
		in.stdin = text
		if cli == "antigravity" {
			in.stdin = agyInput(text)
		}
		return in, nil
	}
	var notes, inline strings.Builder
	blocks := []map[string]any{}
	room := maxInline
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return in, fmt.Errorf("the attached file %s is gone; attach it again", filepath.Base(f))
		}
		name := filepath.Base(f)
		kind := strings.Split(http.DetectContentType(b), ";")[0]
		// Gemini CLI (0.73) drops images from a prompt it runs unattended:
		// Brine says so instead of guessing what is in them.
		how := "you cannot see this file here: say so, and offer to hand it to a session"
		switch {
		case isImage(kind) && len(b) > maxImage:
			how = "this image is too big for you to see; a session may read it"
		case isImage(kind) && cli == "claude":
			how = "an image, included in this message"
			blocks = append(blocks, block("image", kind, b))
		case isImage(kind) && cli == "codex":
			how = "an image, included in this message"
			in.args = append(in.args, "--image="+f)
		case kind == "application/pdf" && cli == "claude" && len(b) <= maxPDF:
			how = "a PDF, included in this message"
			blocks = append(blocks, block("document", kind, b))
		case utf8.Valid(b) && !strings.ContainsRune(string(b), 0):
			if len(b) > room {
				how = "text, too long to include here; a session can read it"
				break
			}
			room -= len(b)
			how = "text, included below"
			fence := "```"
			for strings.Contains(string(b), fence) {
				fence += "`"
			}
			fmt.Fprintf(&inline, "\n%s:\n%s\n%s\n%s\n", name, fence, strings.TrimRight(string(b), "\n"), fence)
		}
		fmt.Fprintf(&notes, "- %s (%s)\n", f, how)
	}
	full := strings.TrimSpace(text + "\n\nAttached files, kept only until you answer. To hand one to a session, call give_file with its path:\n" + notes.String() + inline.String())
	switch cli {
	case "claude":
	case "antigravity":
		in.stdin = agyInput(full)
		return in, nil
	default:
		in.stdin = full
		return in, nil
	}
	// Claude Code takes images and PDFs as content blocks on its JSON input.
	blocks = append(blocks, map[string]any{"type": "text", "text": full})
	line, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": blocks}})
	if err != nil {
		return in, err
	}
	in.stdin = string(line) + "\n"
	in.args = []string{"--input-format", "stream-json"}
	return in, nil
}

func isImage(kind string) bool {
	switch kind {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}

func block(typ, media string, b []byte) map[string]any {
	return map[string]any{"type": typ, "source": map[string]string{
		"type": "base64", "media_type": media, "data": base64.StdEncoding.EncodeToString(b)}}
}

// addArgs puts extra options right after the CLI's own command words, before
// any positional argument (Codex ends with "-").
func addArgs(cli string, argv, extra []string) []string {
	if len(extra) == 0 {
		return argv
	}
	at := 1
	if cli == "codex" {
		at = 2 // codex exec
		if len(argv) > 2 && argv[2] == "resume" {
			at = 3
		}
	}
	out := append([]string{}, argv[:at]...)
	out = append(out, extra...)
	return append(out, argv[at:]...)
}
