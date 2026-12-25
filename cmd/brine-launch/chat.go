package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Brine's chat runs each turn as one non-interactive call of the official CLI
// (claude -p, codex exec, gemini -p, agy) with machine-readable output, which the
// daemon renders as a chat. Every conversation has its own folder under
// chatRoot, so each CLI keeps (and resumes) its own history there.
//
//	brine-launch chat --cli NAME --thread UUID [--resume [ID]] [--file PATH]...
//	    [--web] [--effort high|xhigh|max]  (the tools picked in the chat)
//	    [--llm-url URL --model NAME]  (--cli local: Claude Code with a local model, beta)
//	    stdin: KEY=VALUE secret lines, a line "---", then the message
//	brine-launch chat-stop --thread UUID

// chatRoot holds the conversations, in the machine's home (which survives
// restarts), away from the workspace.
func chatRoot() string {
	home := os.Getenv("HOME")
	if home == "" || home == "/" {
		home = "/home/brine"
	}
	return filepath.Join(home, ".brine-chat")
}

var threadRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// chatPersona is what makes the chat Brine and not a coding agent: it talks,
// and acts only through Brine's own tools.
const chatPersona = `You are Brine, the assistant inside Saltbe Brine. You are talking with the
person in Brine's chat window, not in a terminal.

- Answer in the person's language, briefly, in Markdown.
- You do not write code or touch files yourself. You act only through the
  brine tools: list and create sessions, read their screens, send them
  instructions, wait for them, stop them, publish their branches, look at
  this computer. Coding is the sessions' job; you plan, dispatch and report.
- The person may attach files. When a session needs one, call give_file before
  you answer, then tell the session the path it returned.
- Before a change (starting, stopping, sending input, publishing), say in one
  line what you are about to do. Brine may ask the person to approve it; if a
  tool says it is waiting for approval, tell them and wait.
- When you report on sessions, name them and say what each is doing.`

// chatWebPersona is added when the person turned on web search for the turn.
const chatWebPersona = `
- For this message you may also search the web (WebSearch) and read pages
  (WebFetch). Say where each fact comes from, with its link.`

// chatTurn is what the person picked for one turn in the chat's Tools menu.
type chatTurn struct {
	web    bool   // the CLI may search the web
	effort string // "" or high | xhigh | max: how hard the CLI thinks
}

// codexEffort is Codex's reasoning effort for an effort of the chat.
func codexEffort(effort string) string {
	if effort == "" {
		return ""
	}
	return "high" // Codex has no higher level than high for every model
}

// readChatInput reads the secrets, then "---", then the message.
func readChatInput(r io.Reader) (map[string]string, string, error) {
	br := bufio.NewReader(io.LimitReader(r, 256<<10))
	var head strings.Builder
	for {
		line, err := br.ReadString('\n')
		if strings.TrimRight(line, "\r\n") == "---" {
			break
		}
		head.WriteString(line)
		if err != nil {
			return nil, "", errors.New("chat input has no --- separator")
		}
	}
	secrets, err := readSecrets(strings.NewReader(head.String()))
	if err != nil {
		return nil, "", err
	}
	msg, err := io.ReadAll(br)
	if err != nil {
		return nil, "", err
	}
	text := strings.TrimSpace(string(msg))
	return secrets, text, nil
}

// cliSessionRe is an id a CLI gave its own conversation.
var cliSessionRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,79}$`)

// chatArgv builds the CLI call for one turn. resume is "" for the first turn;
// for Codex and Antigravity it is the id they reported, for the others any
// non-empty value.
func chatArgv(cli, thread, resume, mcpURL string, tt ...chatTurn) ([]string, error) {
	var t chatTurn
	if len(tt) > 0 {
		t = tt[0]
	}
	switch cli {
	case "claude":
		tools, allowed, persona := "", []string{}, chatPersona
		if t.web {
			tools, allowed, persona = "WebSearch,WebFetch", append(allowed, "WebSearch", "WebFetch"), chatPersona+chatWebPersona
		}
		a := []string{"claude", "-p", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
			"--tools", tools, "--permission-prompts", "none", "--append-system-prompt", persona}
		if t.effort != "" {
			a = append(a, "--effort", t.effort)
		}
		if mcpURL != "" {
			cfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"brine": map[string]any{
				"type": "http", "url": mcpURL,
				"headers": map[string]string{"Authorization": "Bearer ${BRINE_MCP_TOKEN}"},
			}}})
			a = append(a, "--strict-mcp-config", "--mcp-config", string(cfg))
			allowed = append([]string{"mcp__brine"}, allowed...)
		}
		if len(allowed) > 0 {
			a = append(a, "--allowedTools", strings.Join(allowed, ","))
		}
		if resume != "" {
			return append(a, "--resume", thread), nil
		}
		return append(a, "--session-id", thread), nil
	case "codex":
		opts := []string{"--json", "--skip-git-repo-check",
			"-c", `sandbox_mode="read-only"`,
			"-c", `approval_policy="never"`,
			// The image's config gives every session a browser; the chat
			// only talks and works through Brine's own tools.
			"-c", "mcp_servers." + browserServer + ".enabled=false"}
		if t.web {
			opts = append(opts, "-c", `web_search="live"`)
		}
		if e := codexEffort(t.effort); e != "" {
			opts = append(opts, "-c", `model_reasoning_effort="`+e+`"`)
		}
		if mcpURL != "" {
			opts = append(opts, codexMCP(mcpURL)...)
		}
		if resume != "" {
			if !cliSessionRe.MatchString(resume) {
				return nil, errors.New("bad codex thread id")
			}
			return append(append([]string{"codex", "exec", "resume"}, opts...), resume, "-"), nil
		}
		return append(append([]string{"codex", "exec"}, opts...), "-"), nil
	case "gemini":
		a := []string{"gemini", "-p", "", "-o", "stream-json", "--skip-trust"}
		if mcpURL != "" {
			a = append(a, "--allowed-mcp-server-names", "brine")
		}
		if resume != "" {
			return append(a, "--resume", "latest"), nil // this conversation's folder holds only its own history
		}
		return append(a, "--session-id", thread), nil
	case "antigravity":
		a := []string{"agy", "--input-format", "stream-json", "--output-format", "stream-json"}
		if resume != "" {
			if !cliSessionRe.MatchString(resume) {
				return nil, errors.New("bad antigravity conversation id")
			}
			a = append(a, "--conversation", resume)
		}
		return a, nil
	}
	return nil, fmt.Errorf("the chat runs claude, codex, gemini or antigravity, not %q", cli)
}

func chatPIDFile(thread string) string { return "/tmp/brine-chat-" + thread + ".pid" }

// chatFlags are the options of `brine-launch chat`.
type chatFlags struct {
	cli, thread, llmURL, model, resume string
	files                              fileList
	web                                bool
	effort                             string
}

// parseChat reads the options of `brine-launch chat`, as internal/chat
// passes them (chat.LaunchArgv).
func parseChat(args []string) (chatFlags, error) {
	var o chatFlags
	fs := flag.NewFlagSet("chat", flag.ContinueOnError)
	fs.StringVar(&o.cli, "cli", "", "claude | codex | gemini | antigravity | local")
	fs.StringVar(&o.thread, "thread", "", "conversation id (UUID)")
	fs.StringVar(&o.llmURL, "llm-url", "", "--cli local: Brine's model proxy")
	fs.StringVar(&o.model, "model", "", "--cli local: the model")
	fs.StringVar(&o.resume, "resume", "", "continue the conversation (Codex, Antigravity: their id for it)")
	fs.Var(&o.files, "file", "a file attached to the message (repeatable); removed when the turn ends")
	fs.BoolVar(&o.web, "web", false, "the CLI may search the web for this turn")
	fs.StringVar(&o.effort, "effort", "", "how hard the CLI thinks: high | xhigh | max")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	switch o.effort {
	case "", "high", "xhigh", "max":
	default:
		return o, fmt.Errorf("bad --effort %q", o.effort)
	}
	if fs.NArg() > 0 {
		return o, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if !threadRe.MatchString(o.thread) {
		return o, errors.New("bad --thread")
	}
	return o, nil
}

func chatCmd(args []string) error {
	o, err := parseChat(args)
	if err != nil {
		return err
	}
	cli, thread, llmURL, model, resume, files := &o.cli, &o.thread, &o.llmURL, &o.model, &o.resume, o.files
	remove := []string{}
	cleanup := func() {
		files.remove()
		for _, p := range remove {
			_ = os.RemoveAll(p)
		}
	}
	defer cleanup()
	secrets, text, err := readChatInput(os.Stdin)
	if err != nil {
		return err
	}
	if text == "" && len(files) == 0 {
		return errors.New("empty message")
	}
	// A local conversation is Claude Code with other settings (local.go).
	kind := *cli
	if kind == "local" {
		kind = "claude"
	}
	argv, err := chatArgv(kind, *thread, *resume, os.Getenv("BRINE_MCP_URL"), chatTurn{web: o.web, effort: o.effort})
	if err != nil {
		return err
	}
	dir := filepath.Join(chatRoot(), *thread)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	in, err := buildInput(kind, text, files)
	if err != nil {
		return err
	}
	argv = addArgs(kind, argv, in.args)
	// The persona also lives where each CLI reads project instructions, for
	// the CLIs that have no system-prompt flag.
	persona := chatPersona
	if o.web {
		persona += chatWebPersona
	}
	for _, f := range []string{"AGENTS.md", "GEMINI.md"} {
		_ = os.WriteFile(filepath.Join(dir, f), []byte(persona+"\n"), 0o600)
	}
	env := append(os.Environ(), "BRINE_CLI="+*cli, "BRINE_CHAT=1", "NO_COLOR=1",
		// Brine's tools hold a call open while they wait for a session or
		// for the person's approval; Claude Code's own limit is shorter.
		"MCP_TOOL_TIMEOUT=900000")
	if *cli == "local" {
		token := secrets["BRINE_LLM_TOKEN"]
		delete(secrets, "BRINE_LLM_TOKEN")
		if env, err = localEnv(env, *llmURL, *model, token); err != nil {
			return err
		}
		for _, k := range localVars {
			delete(secrets, k)
		}
	} else if *llmURL != "" || *model != "" {
		return errors.New("--llm-url and --model are for --cli local")
	}
	if key, ok := secrets["OPENAI_API_KEY"]; ok && *cli == "codex" {
		delete(secrets, "OPENAI_API_KEY")
		// In the machine's home, so the conversation can be resumed after
		// a restart.
		home, err := codexAPILoginAt(filepath.Join(chatRoot(), ".codex"), key)
		if err != nil {
			return err
		}
		env = append(env, "CODEX_HOME="+home)
	}
	if _, ok := secrets["GEMINI_API_KEY"]; ok && *cli == "gemini" {
		_ = geminiAPIKey()
	}
	if url := os.Getenv("BRINE_MCP_URL"); url != "" && *cli == "gemini" {
		_ = geminiMCP(url)
	}
	for k, v := range secrets {
		env = append(env, k+"="+v)
	}
	agyLog := ""
	if *cli == "antigravity" {
		_, apiKey := secrets["GEMINI_API_KEY"]
		if os.Getenv("BRINE_MCP_URL") != "" {
			if err := agyMCP(); err != nil {
				return err
			}
		}
		agyLog = filepath.Join(os.TempDir(), "brine-agy-"+*thread+".log")
		_ = os.Remove(agyLog)
		remove = append(remove, agyLog)
		argv = append(argv, "--settings", agySettings(apiKey), "--log-file", agyLog)
		if !apiKey {
			var xdg string
			if argv, xdg, err = agyKeyring(*thread, argv); err != nil {
				return err
			}
			remove = append(remove, xdg)
			env = append(env, "XDG_RUNTIME_DIR="+xdg)
		}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = strings.NewReader(in.stdin)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // chat-stop ends the whole group
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = os.WriteFile(chatPIDFile(*thread), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	done := make(chan struct{})
	if agyLog != "" {
		pid := cmd.Process.Pid
		go watchAgyQuota(agyLog, 2*time.Second, done, func() {
			fmt.Println(agyQuotaResult)
			_ = syscall.Kill(-pid, syscall.SIGTERM)
		})
	}
	err = cmd.Wait()
	close(done)
	_ = os.Remove(chatPIDFile(*thread))
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		cleanup() // os.Exit skips the deferred one
		os.Exit(ee.ExitCode())
	}
	return err
}

func chatStopCmd(args []string) error {
	fs := flag.NewFlagSet("chat-stop", flag.ContinueOnError)
	thread := fs.String("thread", "", "conversation id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !threadRe.MatchString(*thread) {
		return errors.New("bad --thread")
	}
	b, err := os.ReadFile(chatPIDFile(*thread))
	if err != nil {
		return nil // not running
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return nil
	}
	return syscall.Kill(-pid, syscall.SIGTERM)
}
