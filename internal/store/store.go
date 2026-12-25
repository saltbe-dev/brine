// Package store keeps Brine's state in a local SQLite database (pure Go
// driver, so the daemon stays a single static binary).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// Store wraps the database.
type Store struct{ db *sql.DB }

var migrations = []string{
	`CREATE TABLE projects (
		id         TEXT PRIMARY KEY,
		name       TEXT NOT NULL UNIQUE,
		host_path  TEXT NOT NULL UNIQUE,
		created_at INTEGER NOT NULL
	);
	CREATE TABLE sessions (
		id             TEXT PRIMARY KEY,
		project_id     TEXT NOT NULL REFERENCES projects(id),
		name           TEXT NOT NULL,
		cli            TEXT NOT NULL,
		auth_mode      TEXT NOT NULL DEFAULT 'none',
		status         TEXT NOT NULL,
		container_name TEXT NOT NULL,
		clone_path     TEXT NOT NULL,
		branch         TEXT NOT NULL,
		created_by     TEXT NOT NULL DEFAULT 'user',
		error          TEXT NOT NULL DEFAULT '',
		created_at     INTEGER NOT NULL,
		updated_at     INTEGER NOT NULL
	);
	CREATE UNIQUE INDEX sessions_live_name ON sessions(name) WHERE status != 'deleted';`,

	// Phase 3: folders, trash, settings, paired devices.
	`CREATE TABLE folders (
		id         TEXT PRIMARY KEY,
		name       TEXT NOT NULL,
		parent_id  TEXT REFERENCES folders(id) ON DELETE CASCADE,
		position   INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL
	);
	ALTER TABLE projects ADD COLUMN folder_id TEXT REFERENCES folders(id) ON DELETE SET NULL;
	ALTER TABLE sessions ADD COLUMN folder_id TEXT REFERENCES folders(id) ON DELETE SET NULL;
	ALTER TABLE sessions ADD COLUMN trashed_at INTEGER;
	CREATE TABLE settings (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);
	CREATE TABLE devices (
		id           TEXT PRIMARY KEY,
		name         TEXT NOT NULL,
		token_sha256 BLOB NOT NULL UNIQUE,
		created_at   INTEGER NOT NULL,
		last_seen_at INTEGER NOT NULL,
		revoked_at   INTEGER
	);
	CREATE TABLE pairing_codes (
		code_hmac  BLOB PRIMARY KEY,
		expires_at INTEGER NOT NULL,
		used_at    INTEGER
	);
	CREATE TABLE secrets (
		name        TEXT PRIMARY KEY,
		key_version INTEGER NOT NULL,
		nonce       BLOB NOT NULL,
		ciphertext  BLOB NOT NULL,
		updated_at  INTEGER NOT NULL
	);`,

	// Phase 4: orchestrator approvals and the audit log.
	`CREATE TABLE approvals (
		id          TEXT PRIMARY KEY,
		actor       TEXT NOT NULL,
		action      TEXT NOT NULL,
		target      TEXT NOT NULL,
		summary     TEXT NOT NULL,
		args_hash   TEXT NOT NULL,
		status      TEXT NOT NULL,
		created_at  INTEGER NOT NULL,
		decided_at  INTEGER,
		decided_by  TEXT NOT NULL DEFAULT '',
		used_at     INTEGER
	);
	CREATE INDEX approvals_hash ON approvals(args_hash, status);
	CREATE TABLE audit (
		id      INTEGER PRIMARY KEY AUTOINCREMENT,
		at      INTEGER NOT NULL,
		actor   TEXT NOT NULL,
		action  TEXT NOT NULL,
		target  TEXT NOT NULL,
		detail  TEXT NOT NULL,
		outcome TEXT NOT NULL
	);`,

	// Phase 5: view-only devices, Web Push subscriptions.
	`ALTER TABLE devices ADD COLUMN role TEXT NOT NULL DEFAULT 'full';
	ALTER TABLE pairing_codes ADD COLUMN role TEXT NOT NULL DEFAULT 'full';
	CREATE TABLE push_subs (
		endpoint   TEXT PRIMARY KEY,
		device_id  TEXT NOT NULL,
		p256dh     TEXT NOT NULL,
		auth       TEXT NOT NULL,
		mutes      TEXT NOT NULL DEFAULT '[]',
		created_at INTEGER NOT NULL
	);`,

	// Brine's chat: conversations with Brine itself (not a coding session).
	`CREATE TABLE chat_threads (
		id          TEXT PRIMARY KEY,
		title       TEXT NOT NULL DEFAULT '',
		cli         TEXT NOT NULL,
		cli_session TEXT NOT NULL DEFAULT '',
		created_at  INTEGER NOT NULL,
		updated_at  INTEGER NOT NULL
	);
	CREATE TABLE chat_messages (
		id         TEXT PRIMARY KEY,
		thread_id  TEXT NOT NULL REFERENCES chat_threads(id) ON DELETE CASCADE,
		role       TEXT NOT NULL,
		parts      TEXT NOT NULL DEFAULT '[]',
		error      TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL
	);
	CREATE INDEX chat_messages_thread ON chat_messages(thread_id, created_at);`,

	// Autopilot: the plan, and what the audit log needs for the digest and Undo.
	`CREATE TABLE plans (
		id         TEXT PRIMARY KEY,
		title      TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		active     INTEGER NOT NULL DEFAULT 1
	);
	CREATE TABLE plan_steps (
		plan_id    TEXT NOT NULL REFERENCES plans(id) ON DELETE CASCADE,
		position   INTEGER NOT NULL,
		text       TEXT NOT NULL,
		session    TEXT NOT NULL DEFAULT '',
		state      TEXT NOT NULL DEFAULT 'todo',
		note       TEXT NOT NULL DEFAULT '',
		updated_at INTEGER NOT NULL,
		PRIMARY KEY (plan_id, position)
	);
	ALTER TABLE audit ADD COLUMN kind TEXT NOT NULL DEFAULT '';
	ALTER TABLE audit ADD COLUMN step INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE audit ADD COLUMN session_id TEXT NOT NULL DEFAULT '';
	ALTER TABLE audit ADD COLUMN checkpoint TEXT NOT NULL DEFAULT '';
	ALTER TABLE audit ADD COLUMN prompt TEXT NOT NULL DEFAULT '';
	ALTER TABLE audit ADD COLUMN answer TEXT NOT NULL DEFAULT '';
	CREATE INDEX audit_kind ON audit(kind, at);
	CREATE INDEX audit_session ON audit(session_id, kind);`,
	// A session in the trash no longer holds its name: a new session can
	// take it, and restoring the old one is refused while the name is taken.
	`DROP INDEX sessions_live_name;
	CREATE UNIQUE INDEX sessions_live_name ON sessions(name) WHERE status NOT IN ('deleted','trashed');`,

	// 0.2: tasks, a prompt run in a sealed session that comes back for review.
	`CREATE TABLE tasks (
		id          TEXT PRIMARY KEY,
		project_id  TEXT NOT NULL REFERENCES projects(id),
		title       TEXT NOT NULL,
		prompt      TEXT NOT NULL,
		cli         TEXT NOT NULL,
		status      TEXT NOT NULL,
		session_id  TEXT NOT NULL DEFAULT '',
		timeout_min INTEGER NOT NULL DEFAULT 60,
		pr_url      TEXT NOT NULL DEFAULT '',
		summary     TEXT NOT NULL DEFAULT '',
		error       TEXT NOT NULL DEFAULT '',
		created_at  INTEGER NOT NULL,
		started_at  INTEGER,
		finished_at INTEGER,
		updated_at  INTEGER NOT NULL
	);
	CREATE INDEX tasks_status ON tasks(status, created_at);`,

	// Tasks that bring branches together, land on the default branch and tag
	// a release when approved.
	`ALTER TABLE tasks ADD COLUMN branches TEXT NOT NULL DEFAULT '';
	ALTER TABLE tasks ADD COLUMN to_default INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE tasks ADD COLUMN release TEXT NOT NULL DEFAULT '';`,

	// Local AI (beta): the model a "local" session runs.
	`ALTER TABLE sessions ADD COLUMN model TEXT NOT NULL DEFAULT '';
	ALTER TABLE chat_threads ADD COLUMN model TEXT NOT NULL DEFAULT '';`,

	// CLIs on other computers connected over OAuth (internal/mcpauth). Kept
	// apart from devices: these tokens open /mcp and nothing else.
	`CREATE TABLE mcp_clients (
		id            TEXT PRIMARY KEY,
		name          TEXT NOT NULL,
		redirect_uris TEXT NOT NULL,
		created_at    INTEGER NOT NULL
	);
	CREATE TABLE mcp_grants (
		id           TEXT PRIMARY KEY,
		client_id    TEXT NOT NULL,
		name         TEXT NOT NULL,
		approved_by  TEXT NOT NULL,
		created_at   INTEGER NOT NULL,
		last_used_at INTEGER NOT NULL,
		revoked_at   INTEGER
	);
	CREATE TABLE mcp_tokens (
		token_sha256 BLOB PRIMARY KEY,
		grant_id     TEXT NOT NULL REFERENCES mcp_grants(id) ON DELETE CASCADE,
		kind         TEXT NOT NULL,
		expires_at   INTEGER NOT NULL,
		used_at      INTEGER
	);
	CREATE INDEX mcp_tokens_grant ON mcp_tokens(grant_id);`,

	// A conversation can go on with another CLI, for instance when the first
	// one reached its usage limit.
	`ALTER TABLE chat_threads ADD COLUMN run TEXT NOT NULL DEFAULT '';
	ALTER TABLE chat_messages ADD COLUMN cli TEXT NOT NULL DEFAULT '';
	ALTER TABLE chat_messages ADD COLUMN limited INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE chat_messages ADD COLUMN resets_at INTEGER NOT NULL DEFAULT 0;`,
	// Gunter's approvals: their deadline and the text from outside Brine.
	`ALTER TABLE approvals ADD COLUMN expires_at INTEGER;
	ALTER TABLE approvals ADD COLUMN untrusted TEXT NOT NULL DEFAULT '';`,
}

// Open opens (and migrates) the database at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	for i := v; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Project is a git repository registered with Brine.
type Project struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	HostPath  string    `json:"host_path"`
	FolderID  string    `json:"folder_id"`
	CreatedAt time.Time `json:"created_at"`
}

// Session statuses.
const (
	StatusCreating = "creating"
	StatusRunning  = "running"
	StatusPaused   = "paused"
	StatusStopped  = "stopped"
	StatusError    = "error"
	StatusTrashed  = "trashed" // no container; workspace kept until restored or purged
	StatusDeleted  = "deleted"
)

// Session is one isolated agent environment.
type Session struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
	CLI       string `json:"cli"`
	// Model is the local model a "local" session runs (local AI, beta).
	Model         string     `json:"model,omitempty"`
	AuthMode      string     `json:"auth_mode"`
	Status        string     `json:"status"`
	ContainerName string     `json:"container_name"`
	ClonePath     string     `json:"clone_path"`
	Branch        string     `json:"branch"`
	CreatedBy     string     `json:"created_by"`
	Error         string     `json:"error,omitempty"`
	FolderID      string     `json:"folder_id"`
	TrashedAt     *time.Time `json:"trashed_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// AddProject inserts a project.
func (s *Store) AddProject(ctx context.Context, p Project) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO projects(id,name,host_path,created_at) VALUES(?,?,?,?)`,
		p.ID, p.Name, p.HostPath, p.CreatedAt.UnixMilli())
	return err
}

// Projects lists projects by name.
func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+projectCols+` FROM projects ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

const projectCols = `id,name,host_path,IFNULL(folder_id,''),created_at`

func scanProject(sc interface{ Scan(...any) error }) (Project, error) {
	var p Project
	var ms int64
	err := sc.Scan(&p.ID, &p.Name, &p.HostPath, &p.FolderID, &ms)
	p.CreatedAt = time.UnixMilli(ms)
	return p, err
}

// Project finds a project by id or name.
func (s *Store) Project(ctx context.Context, idOrName string) (Project, error) {
	p, err := scanProject(s.db.QueryRowContext(ctx, `SELECT `+projectCols+` FROM projects WHERE id=? OR name=?`, idOrName, idOrName))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

const sessionCols = `id,project_id,name,cli,auth_mode,status,container_name,clone_path,branch,created_by,error,created_at,updated_at`
const sessionSelect = sessionCols + `,IFNULL(folder_id,''),trashed_at,model`

func scanSession(sc interface{ Scan(...any) error }) (Session, error) {
	var x Session
	var c, u int64
	var trashed sql.NullInt64
	err := sc.Scan(&x.ID, &x.ProjectID, &x.Name, &x.CLI, &x.AuthMode, &x.Status, &x.ContainerName, &x.ClonePath, &x.Branch, &x.CreatedBy, &x.Error, &c, &u,
		&x.FolderID, &trashed, &x.Model)
	x.CreatedAt, x.UpdatedAt = time.UnixMilli(c), time.UnixMilli(u)
	if trashed.Valid {
		t := time.UnixMilli(trashed.Int64)
		x.TrashedAt = &t
	}
	return x, err
}

// AddSession inserts a session.
func (s *Store) AddSession(ctx context.Context, x Session) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions(`+sessionCols+`,folder_id,model) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,NULLIF(?,''),?)`,
		x.ID, x.ProjectID, x.Name, x.CLI, x.AuthMode, x.Status, x.ContainerName, x.ClonePath, x.Branch, x.CreatedBy, x.Error,
		x.CreatedAt.UnixMilli(), x.UpdatedAt.UnixMilli(), x.FolderID, x.Model)
	return err
}

// SetAuthMode records how a session's CLI is signed in.
func (s *Store) SetAuthMode(ctx context.Context, id, mode string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET auth_mode=? WHERE id=?`, mode, id)
	return err
}

// SetStatus updates a session's status and error text.
func (s *Store) SetStatus(ctx context.Context, id, status, errText string) error {
	r, err := s.db.ExecContext(ctx, `UPDATE sessions SET status=?, error=?, updated_at=? WHERE id=?`, status, errText, time.Now().UnixMilli(), id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Sessions lists sessions, newest first. Deleted ones are included only if asked.
func (s *Store) Sessions(ctx context.Context, includeDeleted bool) ([]Session, error) {
	q := `SELECT ` + sessionSelect + ` FROM sessions`
	if !includeDeleted {
		q += ` WHERE status != 'deleted'`
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY created_at DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		x, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Session finds a live session by id or name.
func (s *Store) Session(ctx context.Context, idOrName string) (Session, error) {
	// A name can be held by one live session and by sessions in the trash:
	// an exact id wins, then the live session, then the latest trashed one.
	row := s.db.QueryRowContext(ctx, `SELECT `+sessionSelect+` FROM sessions WHERE (id=? OR name=?) AND status != 'deleted'
		ORDER BY id=? DESC, status='trashed', IFNULL(trashed_at,0) DESC LIMIT 1`, idOrName, idOrName, idOrName)
	x, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return x, ErrNotFound
	}
	return x, err
}

// CountActive counts sessions that hold a running or paused container, but
// not those of the project named except (Brine's own machine is not one of
// the person's sessions; "" counts every project).
func (s *Store) CountActive(ctx context.Context, except string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE status IN ('creating','running','paused')
		AND id NOT IN (SELECT session_id FROM tasks WHERE status='review')
		AND project_id NOT IN (SELECT id FROM projects WHERE name = ?)`, except).Scan(&n)
	return n, err
}
