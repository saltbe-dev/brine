// Package chat is Brine's chat: conversations with Brine itself, as opposed
// to the coding sessions it runs. Each turn runs the official CLI the person
// signed in to (claude -p, codex exec, gemini -p, agy) once, non-interactively, on
// Brine's machine (a session of the brine-agent project), with only Brine's
// MCP tools. The CLI's machine-readable output becomes the chat's messages:
// text, and small cards for the tools Brine used. Brine never calls a model
// API itself: the account's credential goes only to the CLI's process.
package chat

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"path"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/events"
	"github.com/LucasUltremare/brine/internal/session"
	"github.com/LucasUltremare/brine/internal/store"
)

// Machine is what the chat needs from the session manager.
type Machine interface {
	BrineMachine(ctx context.Context) (store.Session, error)
	ChatCLI(ctx context.Context, want string) (string, error)
	ChatSecrets(ctx context.Context, x store.Session, cli string) (map[string]string, error)
	Backend() env.Backend
}

// execCommander builds a streaming exec into a container (env.OCI).
type execCommander interface {
	ExecCommand(name string, argv []string) (bin string, args []string, env []string, err error)
}

// Runner starts the command of one turn. Tests replace it.
type Runner func(ctx context.Context, bin string, args, env []string, stdin io.Reader) (stdout io.ReadCloser, wait func() (stderr string, err error), err error)

// TurnTimeout bounds one turn (waiting on sessions can take a while).
const TurnTimeout = 30 * time.Minute

// MaxRunning bounds the turns running at once, across conversations.
const MaxRunning = 3

// MaxFiles bounds the files attached to one message.
const MaxFiles = 10

// Service runs the chat.
type Service struct {
	St  *store.Store
	M   Machine
	Hub events.Publisher
	Log *slog.Logger
	Run Runner // nil: os/exec

	mu    sync.Mutex
	turns map[string]*turn // thread id -> the turn running in it
}

type turn struct {
	msg     store.ChatMessage
	subs    map[chan store.ChatMessage]struct{}
	cancel  context.CancelFunc
	machine string
	run     string   // what the launcher calls it (store.ChatThread.RunID)
	tools   []string // picked in the Tools menu (tools.go)
	stopped bool
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (s *Service) publish(thread string) {
	if s.Hub != nil {
		s.Hub.Publish("chat.changed", map[string]string{"thread": thread})
	}
}

func (s *Service) logf(msg string, args ...any) {
	if s.Log != nil {
		s.Log.Info(msg, args...)
	}
}

// Running lists the conversations with a turn in progress.
func (s *Service) Running() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for id := range s.turns {
		out = append(out, id)
	}
	return out
}

// Thread returns a conversation, its messages (with the reply in progress,
// if any) and whether a turn is running.
func (s *Service) Thread(ctx context.Context, id string) (store.ChatThread, []store.ChatMessage, bool, error) {
	t, err := s.St.ChatThread(ctx, id)
	if err != nil {
		return t, nil, false, err
	}
	msgs, err := s.St.ChatMessages(ctx, id)
	if err != nil {
		return t, nil, false, err
	}
	s.mu.Lock()
	tu, running := s.turns[id]
	if running {
		for i := range msgs {
			if msgs[i].ID == tu.msg.ID {
				msgs[i] = copyMsg(tu.msg)
			}
		}
	}
	s.mu.Unlock()
	return t, msgs, running, nil
}

func copyMsg(m store.ChatMessage) store.ChatMessage {
	m.Parts = append([]store.ChatPart{}, m.Parts...)
	return m
}

func title(text string) string {
	t := strings.Join(strings.FieldsFunc(text, unicode.IsSpace), " ")
	if r := []rune(t); len(r) > 60 {
		t = strings.TrimSpace(string(r[:60])) + "…"
	}
	return t
}

// Sent is what Send returns.
type Sent struct {
	Thread store.ChatThread `json:"thread"`
	// User is the person's message (nil after Continue, which has none).
	User      *store.ChatMessage `json:"user,omitempty"`
	Assistant store.ChatMessage  `json:"assistant"`
}

// Send adds the person's message and starts Brine's reply. threadID "" starts
// a new conversation on cli ("" picks a connected one). files are paths in
// Brine's machine (session.AddFile); they are removed once Brine answered.
func (s *Service) Send(ctx context.Context, threadID, cli, text string, files ...string) (Sent, error) {
	return s.SendModel(ctx, threadID, cli, "", text, files...)
}

// localMachine is what a conversation with a local model (beta) needs from
// the session manager.
type localMachine interface {
	ChatLocal(ctx context.Context, model string) (proxyURL, served string, err error)
	NormalizeModel(model string) (string, error)
}

// fileParts are a message's attached files, as its parts.
func fileParts(files []string) ([]store.ChatPart, error) {
	if len(files) > MaxFiles {
		return nil, fmt.Errorf("%w: at most %d files per message", session.ErrBadRequest, MaxFiles)
	}
	parts := []store.ChatPart{}
	for _, f := range files {
		if !session.ValidFile(f) {
			return nil, fmt.Errorf("%w: not an attached file", session.ErrBadRequest)
		}
		parts = append(parts, store.ChatPart{Type: "file", Name: path.Base(f)})
	}
	return parts, nil
}

// SendModel is Send; a new conversation on the "local" CLI (local AI, beta)
// also names its model, which must be installed and able to call tools.
func (s *Service) SendModel(ctx context.Context, threadID, cli, model, text string, files ...string) (Sent, error) {
	return s.SendTools(ctx, threadID, cli, model, text, nil, files...)
}

// SendTools is SendModel with the tools the person picked for the message in
// the chat's Tools menu (tools.go).
func (s *Service) SendTools(ctx context.Context, threadID, cli, model, text string, tools []string, files ...string) (Sent, error) {
	text = strings.TrimSpace(text)
	tools, err := checkTools(tools)
	if err != nil {
		return Sent{}, err
	}
	parts, err := fileParts(files)
	if err != nil {
		return Sent{}, err
	}
	if text != "" {
		parts = append([]store.ChatPart{{Type: "text", Text: text}}, parts...)
	}
	if len(parts) == 0 {
		return Sent{}, fmt.Errorf("%w: write a message", session.ErrBadRequest)
	}
	if len(text) > 32<<10 {
		return Sent{}, fmt.Errorf("%w: the message is too long", session.ErrBadRequest)
	}
	parts = append(parts, toolParts(tools)...)
	if threadID != "" {
		t, err := s.St.ChatThread(ctx, threadID)
		if err != nil {
			return Sent{}, err
		}
		return s.start(ctx, t, false, parts, text, files, tools...)
	}
	c, model, err := s.pick(ctx, cli, model)
	if err != nil {
		return Sent{}, err
	}
	if text == "" {
		text = path.Base(files[0]) // the conversation's title, and what Brine reads
	}
	now := time.Now().UnixMilli()
	t := store.ChatThread{ID: newID(), Title: title(text), CLI: c, Model: model, CreatedAt: now, UpdatedAt: now}
	return s.start(ctx, t, true, parts, text, files, tools...)
}

// start begins a turn in t (created now if isNew): parts are the person's
// message (none when Brine carries on by itself), text what the CLI is asked,
// tools what the person picked in the Tools menu.
func (s *Service) start(ctx context.Context, t store.ChatThread, isNew bool, parts []store.ChatPart, text string, files []string, tools ...string) (Sent, error) {
	text = withTools(text, tools)
	s.mu.Lock()
	if s.turns == nil {
		s.turns = map[string]*turn{}
	}
	if _, busy := s.turns[t.ID]; busy {
		s.mu.Unlock()
		return Sent{}, fmt.Errorf("%w: Brine is still answering in this conversation", session.ErrConflict)
	}
	if len(s.turns) >= MaxRunning {
		s.mu.Unlock()
		return Sent{}, fmt.Errorf("%w: Brine is answering in %d conversations already; wait for one to finish", session.ErrConflict, MaxRunning)
	}
	tctx, cancel := context.WithTimeout(context.Background(), TurnTimeout)
	tu := &turn{subs: map[chan store.ChatMessage]struct{}{}, cancel: cancel, run: t.RunID(), tools: tools}
	s.turns[t.ID] = tu
	s.mu.Unlock()

	fail := func(err error) (Sent, error) {
		cancel()
		s.mu.Lock()
		delete(s.turns, t.ID)
		s.mu.Unlock()
		return Sent{}, err
	}
	if isNew {
		if err := s.St.AddChatThread(ctx, t); err != nil {
			return fail(err)
		}
	} else if t.CLISession == "" {
		// This CLI knows nothing of the conversation: tell it.
		msgs, err := s.St.ChatMessages(ctx, t.ID)
		if err != nil {
			return fail(err)
		}
		if h := history(msgs); h != "" {
			text = h + "\n\n" + text
		}
	}
	now := time.Now().UnixMilli()
	out := Sent{}
	if len(parts) > 0 {
		out.User = &store.ChatMessage{ID: newID(), ThreadID: t.ID, Role: "user", Parts: parts, CreatedAt: now}
		if err := s.St.PutChatMessage(ctx, *out.User); err != nil {
			return fail(err)
		}
	}
	reply := store.ChatMessage{ID: newID(), ThreadID: t.ID, Role: "assistant", Parts: []store.ChatPart{}, CLI: t.CLI, CreatedAt: now + 1}
	if err := s.St.PutChatMessage(ctx, reply); err != nil {
		return fail(err)
	}
	t.UpdatedAt = now
	if err := s.St.UpdateChatThread(ctx, t); err != nil {
		return fail(err)
	}
	s.mu.Lock()
	tu.msg = reply
	s.mu.Unlock()
	s.publish(t.ID)
	go s.turn(tctx, t, tu, text, files)
	out.Thread, out.Assistant = t, reply
	return out, nil
}

// update replaces the reply in progress and tells the watchers.
func (s *Service) update(tu *turn, b *builder) {
	s.mu.Lock()
	tu.msg.Parts = append([]store.ChatPart{}, b.parts...)
	tu.msg.Retry = b.retry
	m := copyMsg(tu.msg)
	for ch := range tu.subs {
		select {
		case ch <- m:
		default: // a slow watcher gets the next update (each is complete)
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- m:
			default:
			}
		}
	}
	s.mu.Unlock()
}

func (s *Service) turn(ctx context.Context, t store.ChatThread, tu *turn, text string, files []string) {
	defer tu.cancel()
	b := &builder{}
	err := s.runTurn(ctx, t, tu, text, files, b)

	s.mu.Lock()
	stopped := tu.stopped
	s.mu.Unlock()
	switch {
	case stopped:
		b.fail("Stopped.")
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		b.fail("Brine took too long to answer and was stopped.")
	case err != nil:
		b.fail(err.Error())
	}
	b.finish(b.err != "")
	if b.err == "" && len(b.parts) == 0 {
		b.fail("Brine gave no answer.")
	}

	s.mu.Lock()
	tu.msg.Parts = append([]store.ChatPart{}, b.parts...)
	tu.msg.Retry = nil
	tu.msg.Error = b.err
	if b.limited && t.CLI != session.CLILocal {
		tu.msg.Limited, tu.msg.ResetsAt = true, b.resetsAt
	}
	final := copyMsg(tu.msg)
	delete(s.turns, t.ID)
	for ch := range tu.subs {
		close(ch)
	}
	tu.subs = nil
	s.mu.Unlock()

	bg := context.Background()
	if err := s.St.PutChatMessage(bg, final); err != nil {
		s.logf("chat: saving the reply", "err", err)
	}
	if cur, err := s.St.ChatThread(bg, t.ID); err == nil {
		if b.session != "" && cur.CLISession == "" {
			cur.CLISession = b.session
		}
		cur.UpdatedAt = time.Now().UnixMilli()
		_ = s.St.UpdateChatThread(bg, cur)
	}
	s.publish(t.ID)
	if final.Limited && s.Hub != nil {
		s.Hub.Publish(EventLimit, LimitEvent{Thread: t.ID, CLI: t.CLI, ResetsAt: final.ResetsAt})
	}
}

// EventLimit fires when a reply stopped at its CLI's usage limit, and the
// person has to choose what the conversation goes on with. Data: LimitEvent.
const EventLimit = "chat.limit"

// LimitEvent is the data of EventLimit.
type LimitEvent struct {
	Thread   string `json:"thread"`
	CLI      string `json:"cli"`
	ResetsAt int64  `json:"resets_at,omitempty"`
}

func (s *Service) runTurn(ctx context.Context, t store.ChatThread, tu *turn, text string, files []string, b *builder) error {
	x, err := s.M.BrineMachine(ctx)
	if err != nil {
		return fmt.Errorf("starting Brine's machine: %w", err)
	}
	s.mu.Lock()
	tu.machine = x.ContainerName
	s.mu.Unlock()
	ec, ok := s.M.Backend().(execCommander)
	if !ok {
		return errors.New("this runtime cannot run the chat")
	}
	var local []string
	if t.CLI == session.CLILocal {
		lm, ok := s.M.(localMachine)
		if !ok {
			return errors.New("local models are not available")
		}
		proxy, served, err := lm.ChatLocal(ctx, t.Model)
		if err != nil {
			return err
		}
		// Neither is a secret; the proxy token comes on stdin.
		local = []string{"--llm-url", proxy, "--model", served}
	}
	argv := LaunchArgv(t, local, files, tu.tools...)
	bin, args, envv, err := ec.ExecCommand(x.ContainerName, argv)
	if err != nil {
		return err
	}
	secrets, err := s.M.ChatSecrets(ctx, x, t.CLI)
	if err != nil {
		return err
	}
	var in strings.Builder
	for k, v := range secrets {
		in.WriteString(k + "=" + v + "\n")
	}
	in.WriteString("---\n" + text + "\n")
	run := s.Run
	if run == nil {
		run = execRunner
	}
	out, wait, err := run(ctx, bin, args, envv, strings.NewReader(in.String()))
	in.Reset()
	if err != nil {
		return err
	}
	p := parserFor(t.CLI)
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	last := time.Time{}
	for sc.Scan() {
		p.feed(sc.Bytes(), b)
		if time.Since(last) > 80*time.Millisecond {
			s.update(tu, b)
			last = time.Now()
		}
	}
	_, _ = io.Copy(io.Discard, out)
	if e, ok := p.(ender); ok {
		e.end(b)
	}
	s.update(tu, b)
	stderr, werr := wait()
	if werr != nil && b.err == "" && ctx.Err() == nil {
		if strings.Contains(stderr, "flag provided but not defined") {
			// The machine's launcher is older than this daemon: check it
			// again next turn, so the machine is replaced.
			if f, ok := s.M.(interface{ ForgetMachine(container string) }); ok {
				f.ForgetMachine(x.ContainerName)
			}
			return errOldLauncher
		}
		if msg := lastLines(stderr, 6); msg != "" {
			return errors.New(msg)
		}
		return fmt.Errorf("the %s CLI failed (%v)", t.CLI, werr)
	}
	return nil
}

// errOldLauncher is a turn refused by a brine-launch older than this daemon.
var errOldLauncher = errors.New("Brine's machine runs an older brine-launch than this Brine, which cannot take this message " +
	"(attached files and the Tools menu need a newer one). Send it again: Brine replaces its machine first. If this keeps happening, " +
	"the session image is out of date: update Brine, or rebuild the image from image/Dockerfile (or pull it)")

// LaunchArgv is the call of `brine-launch chat` for one turn of t, in Brine's
// machine. local are the options of a local conversation; files are the
// attached files (session.AddFile paths), tools the Tools menu's picks.
// cmd/brine-launch parses exactly this.
func LaunchArgv(t store.ChatThread, local, files []string, tools ...string) []string {
	argv := []string{"brine-launch", "chat", "--cli", t.CLI, "--thread", t.RunID()}
	argv = append(argv, local...)
	if t.CLISession != "" {
		resume := "1"
		if t.CLI == "codex" || t.CLI == "antigravity" {
			resume = t.CLISession
		}
		argv = append(argv, "--resume", resume)
	}
	for _, f := range files {
		argv = append(argv, "--file", f)
	}
	return append(argv, toolFlags(tools)...)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return clip(strings.Join(lines, "\n"), 1000)
}

// execRunner runs the turn on this computer (docker/podman exec -i).
func execRunner(ctx context.Context, bin string, args, envv []string, stdin io.Reader) (io.ReadCloser, func() (string, error), error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = envv
	cmd.Stdin = stdin
	var stderr tailBuffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return out, func() (string, error) { err := cmd.Wait(); return stderr.String(), err }, nil
}

// tailBuffer keeps the last 8 KiB written.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 8<<10 {
		t.buf = t.buf[len(t.buf)-8<<10:]
	}
	t.mu.Unlock()
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// Watch follows the reply in progress in a conversation: each value is the
// whole reply so far; the channel closes when the turn ends. ok is false when
// no turn is running.
func (s *Service) Watch(thread string) (first store.ChatMessage, ch <-chan store.ChatMessage, cancel func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tu, running := s.turns[thread]
	if !running {
		return store.ChatMessage{}, nil, func() {}, false
	}
	c := make(chan store.ChatMessage, 1)
	tu.subs[c] = struct{}{}
	return copyMsg(tu.msg), c, func() {
		s.mu.Lock()
		if _, still := tu.subs[c]; still {
			delete(tu.subs, c)
			close(c)
		}
		s.mu.Unlock()
	}, true
}

// Stop ends the turn running in a conversation.
func (s *Service) Stop(ctx context.Context, thread string) error {
	s.mu.Lock()
	tu, running := s.turns[thread]
	if running {
		tu.stopped = true
	}
	machine, run := "", ""
	if running {
		machine, run = tu.machine, tu.run
	}
	s.mu.Unlock()
	if !running {
		return nil
	}
	if machine != "" {
		// Ending the local exec client does not end the CLI in the container.
		_, _ = s.M.Backend().Exec(ctx, machine, []string{"brine-launch", "chat-stop", "--thread", run}, env.ExecOpts{Timeout: 10 * time.Second})
	}
	tu.cancel()
	return nil
}

// Delete forgets a conversation (stopping its turn first).
func (s *Service) Delete(ctx context.Context, thread string) error {
	_ = s.Stop(ctx, thread)
	if err := s.St.DeleteChatThread(ctx, thread); err != nil {
		return err
	}
	s.publish(thread)
	return nil
}
