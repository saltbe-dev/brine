package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// ChatThread is one conversation in Brine's chat. Each CLI keeps (and resumes)
// its own history, so moving a conversation to another CLI starts a new run
// there, which Brine tells what was said (internal/chat).
type ChatThread struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	CLI   string `json:"cli"`
	// Model is the local model of a "local" conversation (local AI, beta).
	Model      string `json:"model,omitempty"`
	CLISession string `json:"-"` // the CLI's own id to resume (Codex, Antigravity)
	// Run names the CLI's history of this conversation; "" is the thread's
	// own id. It changes each time the conversation moves to another CLI.
	Run       string `json:"-"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

// RunID is the id the CLI keeps this conversation under.
func (t ChatThread) RunID() string {
	if t.Run != "" {
		return t.Run
	}
	return t.ID
}

// ChatPart is a piece of a message: text, or a tool Brine used.
type ChatPart struct {
	Type   string `json:"type"` // text | tool | file (its name only) | mode (a tool picked in the chat's Tools menu, Name)
	Text   string `json:"text,omitempty"`
	ID     string `json:"id,omitempty"`
	Name   string `json:"name,omitempty"`
	Input  string `json:"input,omitempty"`
	Status string `json:"status,omitempty"` // running | done | error
	Output string `json:"output,omitempty"`
}

// ChatMessage is one turn of the person (role user) or of Brine (assistant).
type ChatMessage struct {
	ID       string     `json:"id"`
	ThreadID string     `json:"thread_id"`
	Role     string     `json:"role"`
	Parts    []ChatPart `json:"parts"`
	Error    string     `json:"error,omitempty"`
	// CLI wrote this reply ("" for the person's messages, and replies from
	// before Brine kept it).
	CLI string `json:"cli,omitempty"`
	// Limited: the reply stopped because the CLI's account reached its usage
	// limit, which ends at ResetsAt (unix ms; 0 when the CLI did not say).
	Limited  bool  `json:"limited,omitempty"`
	ResetsAt int64 `json:"resets_at,omitempty"`
	// Retry, only while the reply runs: the CLI is trying again because
	// its account is at a rate limit (Claude Code with an API key retries
	// for minutes before it says so).
	Retry     *ChatRetry `json:"retry,omitempty"`
	CreatedAt int64      `json:"created_at"`
}

// ChatRetry is the CLI's attempt at trying again, of Max (0: unknown).
type ChatRetry struct {
	Attempt int `json:"attempt"`
	Max     int `json:"max,omitempty"`
}

// AddChatThread creates a conversation.
func (s *Store) AddChatThread(ctx context.Context, t ChatThread) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chat_threads(id,title,cli,cli_session,created_at,updated_at,model,run) VALUES(?,?,?,?,?,?,?,?)`,
		t.ID, t.Title, t.CLI, t.CLISession, t.CreatedAt, t.UpdatedAt, t.Model, t.Run)
	return err
}

// ChatThreads lists conversations, most recent first.
func (s *Store) ChatThreads(ctx context.Context, limit int) ([]ChatThread, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,title,cli,cli_session,created_at,updated_at,model,run FROM chat_threads ORDER BY updated_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ChatThread{}
	for rows.Next() {
		var t ChatThread
		if err := rows.Scan(&t.ID, &t.Title, &t.CLI, &t.CLISession, &t.CreatedAt, &t.UpdatedAt, &t.Model, &t.Run); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ChatThread returns one conversation.
func (s *Store) ChatThread(ctx context.Context, id string) (ChatThread, error) {
	var t ChatThread
	err := s.db.QueryRowContext(ctx, `SELECT id,title,cli,cli_session,created_at,updated_at,model,run FROM chat_threads WHERE id=?`, id).
		Scan(&t.ID, &t.Title, &t.CLI, &t.CLISession, &t.CreatedAt, &t.UpdatedAt, &t.Model, &t.Run)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// UpdateChatThread saves a conversation's title, CLI (with its model, run and
// session) and time.
func (s *Store) UpdateChatThread(ctx context.Context, t ChatThread) error {
	return affected(s.db.ExecContext(ctx, `UPDATE chat_threads SET title=?, cli=?, model=?, run=?, cli_session=?, updated_at=? WHERE id=?`,
		t.Title, t.CLI, t.Model, t.Run, t.CLISession, t.UpdatedAt, t.ID))
}

// DeleteChatThread forgets a conversation and its messages.
func (s *Store) DeleteChatThread(ctx context.Context, id string) error {
	return affected(s.db.ExecContext(ctx, `DELETE FROM chat_threads WHERE id=?`, id))
}

// PutChatMessage adds or replaces a message.
func (s *Store) PutChatMessage(ctx context.Context, m ChatMessage) error {
	if m.Parts == nil {
		m.Parts = []ChatPart{}
	}
	parts, err := json.Marshal(m.Parts)
	if err != nil {
		return err
	}
	if m.CreatedAt == 0 {
		m.CreatedAt = time.Now().UnixMilli()
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO chat_messages(id,thread_id,role,parts,error,cli,limited,resets_at,created_at) VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET parts=excluded.parts, error=excluded.error, limited=excluded.limited, resets_at=excluded.resets_at`,
		m.ID, m.ThreadID, m.Role, string(parts), m.Error, m.CLI, m.Limited, m.ResetsAt, m.CreatedAt)
	return err
}

// ChatMessages lists a conversation's messages, oldest first.
func (s *Store) ChatMessages(ctx context.Context, threadID string) ([]ChatMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,thread_id,role,parts,error,cli,limited,resets_at,created_at FROM chat_messages WHERE thread_id=? ORDER BY created_at, rowid`, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ChatMessage{}
	for rows.Next() {
		var m ChatMessage
		var parts string
		if err := rows.Scan(&m.ID, &m.ThreadID, &m.Role, &parts, &m.Error, &m.CLI, &m.Limited, &m.ResetsAt, &m.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(parts), &m.Parts)
		if m.Parts == nil {
			m.Parts = []ChatPart{}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// limitGuess is how long a CLI counts as limited when it did not say until
// when.
const limitGuess = time.Hour

// ChatLimits returns the CLIs whose account is at its usage limit at now, as
// the last reply through each says, and when that ends (unix ms; 0 when the
// CLI did not say). A later reply that worked clears it.
func (s *Store) ChatLimits(ctx context.Context, now time.Time) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT cli, resets_at, created_at FROM chat_messages m
		WHERE limited=1 AND NOT EXISTS (SELECT 1 FROM chat_messages n
			WHERE n.cli=m.cli AND n.error='' AND n.parts!='[]' AND n.created_at>m.created_at)
		ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var cli string
		var resets, created int64
		if err := rows.Scan(&cli, &resets, &created); err != nil {
			return nil, err
		}
		until := resets
		if until == 0 {
			until = created + limitGuess.Milliseconds()
		}
		if until > now.UnixMilli() {
			out[cli] = resets
		} else {
			delete(out, cli)
		}
	}
	return out, rows.Err()
}
