package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Approval statuses.
const (
	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalDenied   = "denied"
	ApprovalExpired  = "expired"
)

// Approval is one action the orchestrator asked the user to allow.
type Approval struct {
	ID        string     `json:"id"`
	Actor     string     `json:"actor"`
	Action    string     `json:"action"`
	Target    string     `json:"target"`
	Summary   string     `json:"summary"`
	ArgsHash  string     `json:"-"`
	Status    string     `json:"status"`
	CreatedAt time.Time  `json:"created_at"`
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	DecidedBy string     `json:"decided_by,omitempty"`
	UsedAt    *time.Time `json:"used_at,omitempty"`
	// ExpiresAt is when an outside request (Gunter's) stops waiting: no
	// answer by then is a denial. Nil for the orchestrator's own.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// Untrusted is text from outside Brine (an MCP server's tool, its
	// arguments): shown as plain text only, never as markup or links.
	Untrusted string `json:"untrusted,omitempty"`
}

func ms(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}

func fromMs(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.UnixMilli(v.Int64)
	return &t
}

const approvalCols = `id,actor,action,target,summary,args_hash,status,created_at,decided_at,decided_by,used_at,expires_at,untrusted`

func scanApproval(sc interface{ Scan(...any) error }) (Approval, error) {
	var a Approval
	var created int64
	var decided, used, expires sql.NullInt64
	err := sc.Scan(&a.ID, &a.Actor, &a.Action, &a.Target, &a.Summary, &a.ArgsHash, &a.Status, &created, &decided, &a.DecidedBy, &used, &expires, &a.Untrusted)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	a.CreatedAt, a.DecidedAt, a.UsedAt, a.ExpiresAt = time.UnixMilli(created), fromMs(decided), fromMs(used), fromMs(expires)
	return a, err
}

// AddApproval inserts a pending approval.
func (s *Store) AddApproval(ctx context.Context, a Approval) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO approvals(`+approvalCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.ID, a.Actor, a.Action, a.Target, a.Summary, a.ArgsHash, a.Status, a.CreatedAt.UnixMilli(), ms(a.DecidedAt), a.DecidedBy, ms(a.UsedAt),
		ms(a.ExpiresAt), a.Untrusted)
	return err
}

// Approval reads one approval.
func (s *Store) Approval(ctx context.Context, id string) (Approval, error) {
	return scanApproval(s.db.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM approvals WHERE id=?`, id))
}

// OpenApproval finds the newest approval for these exact arguments that is
// pending, or approved and not used yet.
func (s *Store) OpenApproval(ctx context.Context, argsHash string) (Approval, error) {
	return scanApproval(s.db.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM approvals
		WHERE args_hash=? AND (status='pending' OR (status='approved' AND used_at IS NULL))
		ORDER BY created_at DESC LIMIT 1`, argsHash))
}

// LastApproval finds the newest approval for these arguments, any status.
func (s *Store) LastApproval(ctx context.Context, argsHash string) (Approval, error) {
	return scanApproval(s.db.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM approvals
		WHERE args_hash=? ORDER BY created_at DESC LIMIT 1`, argsHash))
}

// Approvals lists approvals, newest first; status "" means all.
func (s *Store) Approvals(ctx context.Context, status string, limit int) ([]Approval, error) {
	q := `SELECT ` + approvalCols + ` FROM approvals`
	args := []any{}
	if status != "" {
		q += ` WHERE status=?`
		args = append(args, status)
	}
	q += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Approval{}
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DecideApproval approves or denies a pending approval.
func (s *Store) DecideApproval(ctx context.Context, id, status, by string, at time.Time) error {
	return affected(s.db.ExecContext(ctx, `UPDATE approvals SET status=?, decided_at=?, decided_by=? WHERE id=? AND status='pending'`,
		status, at.UnixMilli(), by, id))
}

// UseApproval marks an approved approval as spent (each allows one action).
func (s *Store) UseApproval(ctx context.Context, id string, at time.Time) error {
	return affected(s.db.ExecContext(ctx, `UPDATE approvals SET used_at=? WHERE id=? AND status='approved' AND used_at IS NULL`,
		at.UnixMilli(), id))
}

// ExpireApprovals expires pending approvals created before cutoff and
// returns how many.
func (s *Store) ExpireApprovals(ctx context.Context, cutoff time.Time) (int64, error) {
	r, err := s.db.ExecContext(ctx, `UPDATE approvals SET status='expired', decided_at=? WHERE status='pending' AND created_at<?`,
		time.Now().UnixMilli(), cutoff.UnixMilli())
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// Audit kinds: what an entry counts as in the Autopilot digest ("" for the rest).
const (
	KindAnswer  = "answer"  // input sent to a session that waited on a prompt
	KindStart   = "start"   // a session started
	KindStop    = "stop"    // a session stopped or trashed
	KindPublish = "publish" // a branch pushed
	KindPlan    = "plan"    // the plan set, replaced or a step marked
	KindUndo    = "undo"    // an answer undone
)

// AuditEntry is one line of the audit log.
type AuditEntry struct {
	ID      int64     `json:"id"`
	At      time.Time `json:"at"`
	Actor   string    `json:"actor"`
	Action  string    `json:"action"`
	Target  string    `json:"target"`
	Detail  string    `json:"detail"`
	Outcome string    `json:"outcome"`
	// Kind classes the entry for the digest; Step is the plan step it was for.
	Kind string `json:"kind,omitempty"`
	Step int    `json:"step,omitempty"`
	// SessionID is the session an answer or undo was for.
	SessionID string `json:"session_id,omitempty"`
	// Checkpoint is where Undo restores the session's files to ("" = none).
	Checkpoint string `json:"-"`
	// Prompt is the first line of the prompt an answer replied to, and Answer
	// what was typed. Both are short, printable, single lines.
	Prompt string `json:"prompt,omitempty"`
	Answer string `json:"answer,omitempty"`
}

const auditCols = `id,at,actor,action,target,detail,outcome,kind,step,session_id,checkpoint,prompt,answer`

func scanAudit(sc interface{ Scan(...any) error }) (AuditEntry, error) {
	var e AuditEntry
	var at int64
	err := sc.Scan(&e.ID, &at, &e.Actor, &e.Action, &e.Target, &e.Detail, &e.Outcome, &e.Kind, &e.Step, &e.SessionID, &e.Checkpoint, &e.Prompt, &e.Answer)
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNotFound
	}
	e.At = time.UnixMilli(at)
	return e, err
}

// AddAudit appends to the audit log.
func (s *Store) AddAudit(ctx context.Context, e AuditEntry) (int64, error) {
	if e.At.IsZero() {
		e.At = time.Now()
	}
	r, err := s.db.ExecContext(ctx, `INSERT INTO audit(at,actor,action,target,detail,outcome,kind,step,session_id,checkpoint,prompt,answer) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.At.UnixMilli(), e.Actor, e.Action, e.Target, e.Detail, e.Outcome, e.Kind, e.Step, e.SessionID, e.Checkpoint, e.Prompt, e.Answer)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

func (s *Store) queryAudit(ctx context.Context, q string, args ...any) ([]AuditEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+auditCols+` FROM audit `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		e, err := scanAudit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Audit lists the log, newest first, before id (0: from the newest).
func (s *Store) Audit(ctx context.Context, before int64, limit int) ([]AuditEntry, error) {
	if before <= 0 {
		before = 1 << 62
	}
	return s.queryAudit(ctx, `WHERE id<? ORDER BY id DESC LIMIT ?`, before, limit)
}

// AuditEntry reads one entry.
func (s *Store) AuditEntry(ctx context.Context, id int64) (AuditEntry, error) {
	return scanAudit(s.db.QueryRowContext(ctx, `SELECT `+auditCols+` FROM audit WHERE id=?`, id))
}

// AuditKinds lists the entries with a kind from since to until, newest first.
func (s *Store) AuditKinds(ctx context.Context, since, until time.Time, limit int) ([]AuditEntry, error) {
	return s.queryAudit(ctx, `WHERE kind!='' AND at>=? AND at<=? ORDER BY id DESC LIMIT ?`, since.UnixMilli(), until.UnixMilli(), limit)
}

// AuditKindCounts counts the entries of each kind from since to until, those
// that went through only ("…ok").
func (s *Store) AuditKindCounts(ctx context.Context, since, until time.Time) (map[string]int, int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, COUNT(*), SUM(outcome LIKE '%ok') FROM audit WHERE kind!='' AND at>=? AND at<=? GROUP BY kind`,
		since.UnixMilli(), until.UnixMilli())
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out, total := map[string]int{}, 0
	for rows.Next() {
		var k string
		var n, ok int
		if err := rows.Scan(&k, &n, &ok); err != nil {
			return nil, 0, err
		}
		out[k] = ok
		total += n
	}
	return out, total, rows.Err()
}

// LatestAnswer finds the newest answer recorded for a session.
func (s *Store) LatestAnswer(ctx context.Context, sessionID string) (AuditEntry, error) {
	return scanAudit(s.db.QueryRowContext(ctx, `SELECT `+auditCols+` FROM audit WHERE session_id=? AND kind='answer' ORDER BY id DESC LIMIT 1`, sessionID))
}

// Undone reports whether a checkpoint was already restored.
func (s *Store) Undone(ctx context.Context, checkpoint string) (bool, error) {
	if checkpoint == "" {
		return false, nil
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit WHERE kind='undo' AND checkpoint=? AND outcome='ok'`, checkpoint).Scan(&n)
	return n > 0, err
}
