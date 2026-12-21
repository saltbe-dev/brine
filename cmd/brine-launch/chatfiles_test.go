package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LucasUltremare/brine/internal/chat"
	daemon "github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

const pngHead = "\x89PNG\r\n\x1a\n0000"

func attach(t *testing.T, name, data string) string {
	t.Helper()
	d, err := os.MkdirTemp(filesRoot, "x")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, name)
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBuildInput(t *testing.T) {
	filesRoot = t.TempDir()
	img, log, bin := attach(t, "shot.png", pngHead), attach(t, "a.log", "line ``` one"), attach(t, "x.bin", "\x00\x01\x02")

	if in, err := buildInput("claude", "hi", nil); err != nil || in.stdin != "hi" || in.args != nil {
		t.Fatalf("no files: %+v %v", in, err)
	}

	in, err := buildInput("claude", "look", []string{img, log, bin})
	if err != nil || strings.Join(in.args, " ") != "--input-format stream-json" || strings.Count(in.stdin, "\n") != 1 {
		t.Fatalf("claude: %+v %v", in, err)
	}
	var m struct {
		Type    string
		Message struct {
			Content []struct {
				Type, Text string
				Source     struct {
					MediaType string `json:"media_type"`
					Data      string
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(in.stdin), &m); err != nil {
		t.Fatal(err)
	}
	c := m.Message.Content
	if m.Type != "user" || len(c) != 2 || c[0].Type != "image" || c[0].Source.MediaType != "image/png" || c[0].Source.Data != base64.StdEncoding.EncodeToString([]byte(pngHead)) {
		t.Fatalf("claude: %+v", c)
	}
	if s := c[1].Text; !strings.HasPrefix(s, "look\n") || !strings.Contains(s, "````\nline ``` one\n````") || !strings.Contains(s, bin+" (you cannot see") {
		t.Fatalf("claude text: %s", s)
	}

	in, _ = buildInput("codex", "look", []string{img})
	if len(in.args) != 1 || in.args[0] != "--image="+img || !strings.HasPrefix(in.stdin, "look") {
		t.Fatalf("codex: %+v", in)
	}
	in, _ = buildInput("gemini", "look", []string{img})
	if !strings.Contains(in.stdin, img+" (you cannot see") || in.args != nil {
		t.Fatalf("gemini: %+v", in)
	}
	big := attach(t, "big.txt", strings.Repeat("x", maxInline+1))
	if in, _ = buildInput("codex", "", []string{big}); len(in.stdin) > 1000 || !strings.Contains(in.stdin, "too long") {
		t.Fatalf("long text: %d bytes", len(in.stdin))
	}

	l := fileList{img, log}
	l.remove()
	if _, err := os.Stat(filepath.Dir(img)); err == nil {
		t.Fatal("the files were not removed")
	}
	if _, err := buildInput("claude", "x", []string{img}); err == nil {
		t.Fatal("a file that is gone")
	}
}

func TestFileListTakesOnlyAttachedFiles(t *testing.T) {
	old := filesRoot
	filesRoot = "/tmp/brine-files"
	defer func() { filesRoot = old }()
	var l fileList
	if err := l.Set("/tmp/brine-files/0123abcd/a.png"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"/etc/passwd", "/tmp/brine-files/0123abcd/../../x", "/tmp/brine-files/a.png", "/tmp/brine-files/0123abcd/a b"} {
		if l.Set(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestAddArgs(t *testing.T) {
	for _, c := range []struct{ cli, argv, want string }{
		{"claude", "claude -p", "claude X -p"},
		{"codex", "codex exec --json -", "codex exec X --json -"},
		{"codex", "codex exec resume --json id -", "codex exec resume X --json id -"},
	} {
		if got := strings.Join(addArgs(c.cli, strings.Fields(c.argv), []string{"X"}), " "); got != c.want {
			t.Errorf("%s: %s", c.argv, got)
		}
	}
}

// The daemon's call, with attached files, in the order internal/chat builds
// it: this launcher must take every option (an older one stopped at
// "flag provided but not defined: -file").
func TestChatTakesTheDaemonsCall(t *testing.T) {
	old := filesRoot
	filesRoot = daemon.FilesDir
	defer func() { filesRoot = old }()
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	files := []string{daemon.FilesDir + "/0123abcd/shot.png", daemon.FilesDir + "/89abcdef/notes.txt"}
	for _, c := range []struct {
		th    store.ChatThread
		local []string
	}{
		{store.ChatThread{ID: id, CLI: "claude"}, nil},
		{store.ChatThread{ID: id, CLI: "codex", CLISession: "thr_1"}, nil},
		{store.ChatThread{ID: "another", Run: id, CLI: "antigravity", CLISession: "c-1"}, nil},
		{store.ChatThread{ID: id, CLI: "local", CLISession: "x"}, []string{"--llm-url", "http://127.0.0.1:7434/llm", "--model", "qwen3:14b"}},
	} {
		argv := chat.LaunchArgv(c.th, c.local, files)
		if argv[0] != "brine-launch" || argv[1] != "chat" {
			t.Fatalf("%s: %q", c.th.CLI, argv)
		}
		o, err := parseChat(argv[2:])
		if err != nil {
			t.Fatalf("%s: %q: %v", c.th.CLI, argv, err)
		}
		if o.cli != c.th.CLI || o.thread != id || strings.Join(o.files, " ") != strings.Join(files, " ") {
			t.Fatalf("%s: %+v", c.th.CLI, o)
		}
		if (c.th.CLISession != "") != (o.resume != "") || (c.local != nil) != (o.model == "qwen3:14b") {
			t.Fatalf("%s: resume %q, model %q", c.th.CLI, o.resume, o.model)
		}
	}
	if _, err := parseChat([]string{"--cli", "claude", "--thread", id, "--file", "/etc/passwd"}); err == nil {
		t.Fatal("a file that was not attached")
	}
}

// The daemon replaces Brine's machine when its launcher is older than this.
func TestProtocolMatchesTheDaemon(t *testing.T) {
	if protocol != daemon.LauncherProtocol {
		t.Fatalf("brine-launch speaks %d, the daemon wants %d", protocol, daemon.LauncherProtocol)
	}
}
