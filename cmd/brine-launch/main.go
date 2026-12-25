// brine-launch runs inside every Brine session container. It owns the tmux
// server that keeps the CLI alive while no one is connected, and is the only
// way secrets enter a container: on stdin, never on a command line.
//
//	brine-launch init                       container main process; waits for SIGTERM
//	brine-launch start --cli NAME           start the CLI in tmux session "main" (idempotent)
//	brine-launch wait-output [--timeout D]  wait until the CLI has drawn something
//	brine-launch capture [--lines N] [--history] [--escapes]
//	                                        print the screen and/or scrollback as text
//	brine-launch send [--enter] [--key K]...  paste stdin into the CLI, then press keys
//	brine-launch event SOURCE [JSON]        called by CLI hooks: record whether the
//	                                        CLI is working, waiting or done
//	brine-launch mcp                        Brine's MCP server on stdin and stdout, for the
//	                                        Antigravity CLI (antigravity.go)
//	brine-launch protocol                   print the protocol this launcher speaks
//	brine-launch ports                      list the ports a web server listens on (JSON)
//	brine-launch dial --port N              join stdin/stdout to a port on loopback
//	brine-launch app start|status|stop --name vicent   run an app (app.go)
//
// Only the Go standard library is used, so the binary is static and tiny.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// protocol is what this launcher understands of the daemon's calls. Raise it
// whenever the daemon starts passing something an older launcher rejects, so
// the daemon replaces a container whose launcher is older (it is part of the
// session image, and Brine's machine outlives updates). Must match
// session.LauncherProtocol.
//
//	1  chat --file (attachments), chat --cli local --llm-url --model
//	2  chat --cli antigravity; Codex may use Brine's tools in the chat
//	   app start takes OPENAI_API_KEY and GEMINI_API_KEY (Vicent's CLIs)
//	3  start takes BRINE_MCP_TOKEN and BRINE_MEMORY_BRIEF for a coding
//	   session (memory.go); a session whose launcher is older starts
//	   without memory (session.MemoryLauncherProtocol)
//	4  start takes BRINE_GUNTER_TOKEN and BRINE_GUNTER_MCP (gunter.go);
//	   mcp --gunter NAME; app start --name gunter
//	5  chat --web and --effort (the chat's Tools menu)
const protocol = 5

const (
	tmuxConf = "/etc/brine/tmux.conf"
	session  = "main"
	workdir  = "/workspace"
)

// clis maps a CLI id to its argv. Must match session.CLIs in the daemon.
var clis = map[string][]string{
	"claude": {"claude"},
	"codex":  {"codex"},
	"gemini": {"gemini"},
	// Antigravity CLI (Google). It starts in /workspace like the others.
	"antigravity": {"agy"},
	"shell":       {"bash", "-l"},
	// Claude Code with a local model through Brine's proxy (local.go).
	"local": {"claude"},
}

// secretNames are the only variables accepted on stdin.
var secretNames = map[string]bool{
	"CLAUDE_CODE_OAUTH_TOKEN":   true,
	"ANTHROPIC_API_KEY":         true,
	"OPENAI_API_KEY":            true,
	"GEMINI_API_KEY":            true,
	"GOOGLE_API_KEY":            true,
	"GOOGLE_GENAI_USE_VERTEXAI": true,
	"BRINE_MCP_TOKEN":           true, // the Brine agent's own token (agent.go), or a session's memory token (memory.go)
	"BRINE_MEMORY_BRIEF":        true, // a session's project brief, base64 (memory.go): not a secret, never in the CLI's environment
	"BRINE_LLM_TOKEN":           true, // a local session's proxy token (local.go)
	"BRINE_GUNTER_TOKEN":        true, // a session's token for the servers Gunter guards (gunter.go)
	"BRINE_GUNTER_MCP":          true, // their names: not a secret, never in the CLI's environment
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "init":
		err = initCmd()
	case "start":
		err = startCmd(os.Args[2:])
	case "wait-output":
		err = waitCmd(os.Args[2:])
	case "capture":
		err = captureCmd(os.Args[2:])
	case "send":
		err = sendCmd(os.Args[2:], os.Stdin)
	case "chat":
		err = chatCmd(os.Args[2:])
	case "chat-stop":
		err = chatStopCmd(os.Args[2:])
	case "mcp":
		if len(os.Args) == 4 && os.Args[2] == "--gunter" {
			err = gunterMCPCmd(os.Args[3], os.Stdin, os.Stdout)
		} else {
			err = mcpCmd(os.Stdin, os.Stdout)
		}
	case "protocol":
		fmt.Println(protocol)
		return
	case "ports":
		err = portsCmd(os.Stdout)
	case "dial":
		err = dialCmd(os.Args[2:], os.Stdin, os.Stdout)
	case "app":
		err = appCmd(os.Args[2:])
	case "event":
		// Hooks must never break the CLI: always exit 0, print nothing.
		eventCmd(os.Args[2:], os.Stdin)
		return
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "brine-launch:", err)
		var ee *exitError
		if errors.As(err, &ee) {
			os.Exit(ee.code)
		}
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: brine-launch init | start --cli NAME | wait-output [--timeout D] | capture [--lines N] | chat --cli NAME --thread ID [--file PATH]... | chat-stop --thread ID | mcp [--gunter NAME] | protocol | ports | dial --port N | app start|status|stop --name NAME")
	os.Exit(2)
}

// initCmd is the container's main process (under --init, which reaps
// zombies). It only waits; tmux is started by `start`.
func initCmd() error {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
	if err := startRelay(); err != nil {
		return err
	}
	<-ch
	_ = exec.Command("tmux", "kill-server").Run()
	return nil
}

func tmux(args ...string) *exec.Cmd {
	return exec.Command("tmux", append([]string{"-f", tmuxConf}, args...)...)
}

func hasSession() bool { return tmux("has-session", "-t", session).Run() == nil }

var secretLine = regexp.MustCompile(`^([A-Z_][A-Z0-9_]*)=(.*)$`)

// readSecrets reads KEY=VALUE lines from r (at most 64 KiB). Values are never
// printed, including in errors.
func readSecrets(r io.Reader) (map[string]string, error) { return readNamed(r, secretNames) }

// readNamed is readSecrets for the names in allowed.
func readNamed(r io.Reader, allowed map[string]bool) (map[string]string, error) {
	return readMatching(r, func(n string) bool { return allowed[n] })
}

// readMatching is readSecrets for the names allowed accepts.
func readMatching(r io.Reader, allowed func(string) bool) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(io.LimitReader(r, 64<<10))
	sc.Buffer(make([]byte, 0, 4096), 64<<10)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			continue
		}
		m := secretLine.FindStringSubmatch(line)
		if m == nil {
			return nil, errors.New("malformed secret line on stdin")
		}
		if !allowed(m[1]) {
			return nil, fmt.Errorf("secret name %q is not accepted", m[1])
		}
		out[m[1]] = m[2]
	}
	return out, sc.Err()
}

func startCmd(args []string) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	cli := fs.String("cli", "", "claude | codex | gemini | antigravity | local | shell")
	cols := fs.Int("cols", 160, "initial width")
	rows := fs.Int("rows", 48, "initial height")
	full := fs.Bool("full", false, "let the CLI act without asking first")
	if err := fs.Parse(args); err != nil {
		return err
	}
	argv, ok := clis[*cli]
	if !ok {
		return fmt.Errorf("unknown cli %q", *cli)
	}
	secrets, err := readSecrets(os.Stdin)
	if err != nil {
		return err
	}
	if hasSession() {
		return nil
	}
	env := append(os.Environ(), "BRINE_CLI="+*cli)
	clearAttention()
	// Codex ignores OPENAI_API_KEY in its interactive mode; it needs its own
	// login. That login goes to a Codex home in /tmp (memory only), so the
	// key never reaches a disk.
	if key, ok := secrets["OPENAI_API_KEY"]; ok && *cli == "codex" {
		delete(secrets, "OPENAI_API_KEY")
		home, err := codexAPILogin(key)
		if err != nil {
			return err
		}
		linkCodexSetup(home)
		env = append(env, "CODEX_HOME="+home)
	}
	if _, ok := secrets["GEMINI_API_KEY"]; ok && *cli == "gemini" {
		_ = geminiAPIKey()
	}
	if _, ok := secrets["GEMINI_API_KEY"]; ok && *cli == "antigravity" {
		_ = agyAPIKey()
	}
	// What the CLI is, for the settings below: a local session runs Claude Code.
	kind := *cli
	if *cli == "local" {
		kind = "claude"
		token := secrets["BRINE_LLM_TOKEN"]
		delete(secrets, "BRINE_LLM_TOKEN")
		model := os.Getenv("BRINE_LLM_MODEL")
		if env, err = localEnv(env, os.Getenv("BRINE_LLM_URL"), model, token); err != nil {
			return err
		}
		for _, k := range localVars { // nothing else may sign Claude Code in
			delete(secrets, k)
		}
		env = append(env, "BRINE_NOTE="+localBanner(model, directOllama(net.DialTimeout)))
	}
	if *cli == "antigravity" {
		// Its Google sign-in lives in the system keyring (mounted from the
		// account's folder); brine-keyring starts one for it.
		argv = append([]string{"brine-keyring"}, argv...)
	}
	addBrowserMCP()
	brief := takeBrief(secrets)
	// The Brine agent, or a coding session while memory is on: both come
	// with a token (without one, the CLI would show a server it cannot use).
	memory := false
	if url := os.Getenv("BRINE_MCP_URL"); url != "" && secrets["BRINE_MCP_TOKEN"] != "" {
		argv = withMCP(kind, url, argv)
		memory = true
		if kind == "claude" {
			env = append(env, claudeMemoryOff)
		}
	} else {
		argv = trustWorkspace(kind, argv)
	}
	argv = withBrief(kind, brief, memory, argv)
	guarded := takeGunter(secrets)
	if secrets["BRINE_GUNTER_TOKEN"] == "" {
		guarded = nil
	}
	argv = withGunter(kind, os.Getenv("BRINE_MCP_URL"), guarded, argv)
	if *full {
		argv = fullAccess(kind, argv)
	}
	// When the CLI exits, drop to a login shell so the session stays usable.
	// BRINE_NOTE (local sessions) is printed first.
	script := `[ -n "$BRINE_NOTE" ] && printf '%s\n' "$BRINE_NOTE"; unset BRINE_NOTE; "$@"; code=$?; printf '\n[brine] %s exited (code %s). Shell below.\n' "$1" "$code"; exec bash -l`
	cmdArgs := []string{"new-session", "-d", "-s", session, "-x", strconv.Itoa(*cols), "-y", strconv.Itoa(*rows), "-c", workdir,
		"--", "sh", "-c", script, "sh"}
	cmdArgs = append(cmdArgs, argv...)
	cmd := tmux(cmdArgs...)
	// Secrets go into the environment of the tmux server this call starts,
	// not into any argv.
	cmd.Env = env
	for k, v := range secrets {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdin = nil
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("tmux new-session: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// codexAPILogin runs `codex login --with-api-key` with the key on stdin.
func codexAPILogin(key string) (string, error) { return codexAPILoginAt("/tmp/brine-codex", key) }

// codexAPILoginAt does it with home as CODEX_HOME.
func codexAPILoginAt(home, key string) (string, error) {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", err
	}
	cmd := exec.Command("codex", "login", "--with-api-key")
	cmd.Env = append(os.Environ(), "CODEX_HOME="+home)
	cmd.Stdin = strings.NewReader(key + "\n")
	// Its output is not shown: it could echo part of the key.
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("codex login with the API key failed (%v)", err)
	}
	return home, nil
}

// linkCodexSetup makes the user's Codex instructions visible in a Codex home
// under /tmp (API key sign-in). With "Bring my CLI setup into sessions" on,
// the daemon mounts them read-only at ~/.codex, where Codex reads them
// otherwise; this home is in memory and made just now, so links in it are
// safe. Missing (or empty placeholder) items are left out.
func linkCodexSetup(codexHome string) {
	linkCodexSetupFrom(filepath.Join(homeDir(), ".codex"), codexHome)
}

func linkCodexSetupFrom(src, codexHome string) {
	if fi, err := os.Lstat(filepath.Join(src, "AGENTS.md")); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
		_ = os.Symlink(filepath.Join(src, "AGENTS.md"), filepath.Join(codexHome, "AGENTS.md"))
	}
	if fi, err := os.Lstat(filepath.Join(src, "prompts")); err == nil && fi.IsDir() {
		_ = os.Symlink(filepath.Join(src, "prompts"), filepath.Join(codexHome, "prompts"))
	}
}

func homeDir() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	return "/home/brine"
}

// capture prints the pane as text. lines > 0 adds that much scrollback;
// historyOnly prints only the scrollback above the visible screen; escapes
// keeps colours and attributes (for replay into a terminal).
func capture(lines int, historyOnly, escapes bool) (string, error) {
	args := []string{"capture-pane", "-p", "-J", "-t", session}
	if escapes {
		args = append(args, "-e")
	}
	if lines > 0 {
		args = append(args, "-S", "-"+strconv.Itoa(lines))
	}
	if historyOnly {
		args = append(args, "-E", "-1")
	}
	out, err := tmux(args...).Output()
	return string(out), err
}

func waitCmd(args []string) error {
	fs := flag.NewFlagSet("wait-output", flag.ContinueOnError)
	timeout := fs.Duration("timeout", 20*time.Second, "give up after")
	if err := fs.Parse(args); err != nil {
		return err
	}
	start := time.Now()
	deadline := start.Add(*timeout)
	for time.Now().Before(deadline) {
		if out, err := capture(0, false, false); err == nil && strings.TrimSpace(out) != "" {
			fmt.Println(time.Since(start).Milliseconds())
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("no output after %s", *timeout)
}

func captureCmd(args []string) error {
	fs := flag.NewFlagSet("capture", flag.ContinueOnError)
	lines := fs.Int("lines", 0, "scrollback lines to include")
	history := fs.Bool("history", false, "only the scrollback above the visible screen")
	escapes := fs.Bool("escapes", false, "keep colours and attributes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *history && *lines <= 0 {
		return nil // no scrollback requested
	}
	out, err := capture(*lines, *history, *escapes)
	if err != nil {
		return err
	}
	fmt.Print(out)
	return nil
}
