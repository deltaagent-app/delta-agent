package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// SandboxFacts are the stored values a project's move into or out of the
// sandbox depends on. The preview reads them, and the move reads them again in
// its own transaction.
type SandboxFacts struct {
	Project model.Project
	// Rows are the project's templates, agent profiles, schedules and
	// triggers, in that order and each oldest first.
	Rows  []SandboxRow
	Rules []model.DialogRule
	// Trust holds the folders people trusted for an agent in the project.
	Trust []SandboxTrust
	// Tools are what the project knows and decided about its connections' tools.
	Tools []model.ConnectionTool
	// Notices are the agents' warnings accepted for the server, by id.
	Notices map[string]model.AgentNotice
	// Last is the move that brought the project into the sandbox, which a move
	// to the host undoes; nil on the host and for a project made there.
	Last *model.SandboxMove
	// Queued and Live count tasks.
	Queued, Live int
}

// SandboxRow is a row that gives the tasks made from it a permission mode.
type SandboxRow struct {
	// Kind is a model.SandboxChange… kind.
	Kind, ID, Name, Agent, Mode string
	Off                         bool
	CreatedAt                   int64
}

// SandboxTrust is one agent's remembered trust in a folder.
type SandboxTrust struct{ Agent, Path string }

// SandboxWrite is all that a move stores. Modes are written only over the
// values the move was planned from.
type SandboxWrite struct {
	Sandbox  bool
	Note     *model.HostNote
	Settings model.SandboxSettings
	// Changes with another To than From are written for the kinds that hold a
	// permission mode.
	Changes []model.SandboxChange
	// Trust is added and Untrust removed.
	Trust, Untrust []SandboxTrust
	// Allow are tools nobody decided about; Unset those that only a move
	// allowed.
	Allow, Unset []model.SandboxTool
	Accept       []model.AgentNotice
	// Undo is the move this one takes back. Move is its own record.
	Undo string
	Move model.SandboxMove
	// Event goes on the server's timeline with it.
	Event model.TimelineEvent
}

// sandboxModeTables are where each kind of row keeps its permission mode.
var sandboxModeTables = map[string]struct{ table, column string }{
	model.SandboxChangeDefault:    {"project", "permission_mode"},
	model.SandboxChangeUnattended: {"project", "unattended_permission_mode"},
	model.SandboxChangeTemplate:   {"template", "permission_mode"},
	model.SandboxChangeProfile:    {"agent_profile", "permission_mode"},
	model.SandboxChangeSchedule:   {"schedule", "permission_mode"},
	model.SandboxChangeTrigger:    {"task_trigger", "permission_mode"},
}

// SandboxFacts reads what a move of the project would depend on.
func (s *Store) SandboxFacts(ctx context.Context, projectID string) (*SandboxFacts, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, wrapID("read sandbox facts", projectID, err)
	}
	defer func() { _ = tx.Rollback() }()
	f, err := sandboxFacts(ctx, tx, projectID)
	if err != nil {
		return nil, wrapID("read sandbox facts", projectID, err)
	}
	return f, nil
}

func sandboxFacts(ctx context.Context, tx *sql.Tx, projectID string) (*SandboxFacts, error) {
	p, err := scanProject(tx.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM project WHERE id = ?`, projectID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	f := &SandboxFacts{Project: *p, Notices: map[string]model.AgentNotice{}}
	if err := f.readRows(ctx, tx); err != nil {
		return nil, err
	}
	if f.Rules, err = queryDialogRules(ctx, tx,
		`SELECT `+dialogRuleColumns+` FROM dialog_rule WHERE project_id = ? ORDER BY created_at ASC, rowid ASC`, projectID); err != nil {
		return nil, err
	}
	if err := eachRow(ctx, tx, `SELECT agent_kind, repo_path FROM folder_trust WHERE project_id = ? ORDER BY agent_kind, repo_path`, func(sc *sql.Rows) error {
		var t SandboxTrust
		if err := sc.Scan(&t.Agent, &t.Path); err != nil {
			return err
		}
		f.Trust = append(f.Trust, t)
		return nil
	}, projectID); err != nil {
		return nil, err
	}
	if err := eachRow(ctx, tx, `SELECT id, accepted_by_id, accepted_by, accepted_at FROM agent_notice`, func(sc *sql.Rows) error {
		var n model.AgentNotice
		var at int64
		if err := sc.Scan(&n.ID, &n.AcceptedByID, &n.AcceptedBy, &at); err != nil {
			return err
		}
		t := fromMillis(at)
		n.AcceptedAt = &t
		f.Notices[n.ID] = n
		return nil
	}); err != nil {
		return nil, err
	}
	if f.Tools, err = connectionTools(ctx, tx, projectID, ""); err != nil {
		return nil, err
	}
	moves, err := sandboxMoves(ctx, tx, projectID, 0)
	if err != nil {
		return nil, err
	}
	for i := range moves {
		m := &moves[i]
		if p.Sandbox && m.To == model.SandboxStateOn && m.UndoneAt == nil && m.From != "" {
			f.Last = m
			break
		}
	}
	err = tx.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(status = ?), 0), COALESCE(SUM(status IN (?, ?, ?, ?, ?)), 0)
		FROM task WHERE project_id = ?`,
		model.TaskQueued, model.TaskStarting, model.TaskRunning, model.TaskNeedsInput, model.TaskWaiting, model.TaskReview,
		projectID).Scan(&f.Queued, &f.Live)
	return f, err
}

func (f *SandboxFacts) readRows(ctx context.Context, tx *sql.Tx) error {
	for _, q := range []struct{ kind, query string }{
		{model.SandboxChangeTemplate, `SELECT id, name, COALESCE(agent_kind, ''), COALESCE(permission_mode, ''), 0, created_at
			FROM template WHERE project_id = ? ORDER BY created_at, id`},
		{model.SandboxChangeProfile, `SELECT id, name, COALESCE(agent_kind, ''), COALESCE(permission_mode, ''), archived, created_at
			FROM agent_profile WHERE project_id = ? ORDER BY created_at, id`},
		{model.SandboxChangeSchedule, `SELECT id, name, COALESCE(agent_kind, ''), permission_mode, NOT enabled, created_at
			FROM schedule WHERE project_id = ? ORDER BY created_at, id`},
		{model.SandboxChangeTrigger, `SELECT id, name, COALESCE(agent_kind, ''), permission_mode, NOT enabled, created_at
			FROM task_trigger WHERE project_id = ? ORDER BY created_at, id`},
	} {
		if err := eachRow(ctx, tx, q.query, func(sc *sql.Rows) error {
			r := SandboxRow{Kind: q.kind}
			if err := sc.Scan(&r.ID, &r.Name, &r.Agent, &r.Mode, &r.Off, &r.CreatedAt); err != nil {
				return err
			}
			f.Rows = append(f.Rows, r)
			return nil
		}, f.Project.ID); err != nil {
			return err
		}
	}
	return nil
}

// MoveProjectSandbox moves a project in one transaction: it reads the facts,
// has plan say what to store, and stores that with the record of the move. An
// error of plan is returned as it is, and nothing is written.
func (s *Store) MoveProjectSandbox(ctx context.Context, projectID string, plan func(*SandboxFacts) (*SandboxWrite, error)) (*model.SandboxMove, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrapID("move project sandbox", projectID, err)
	}
	defer func() { _ = tx.Rollback() }()
	facts, err := sandboxFacts(ctx, tx, projectID)
	if err != nil {
		return nil, wrapID("move project sandbox", projectID, err)
	}
	w, err := plan(facts)
	if err != nil {
		return nil, err
	}
	w.Move.ProjectID = projectID
	if err := writeSandboxMove(ctx, tx, w); err != nil {
		return nil, wrapID("move project sandbox", projectID, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapID("move project sandbox", projectID, err)
	}
	return &w.Move, nil
}

func writeSandboxMove(ctx context.Context, tx *sql.Tx, w *SandboxWrite) error {
	m := &w.Move
	if m.At.IsZero() {
		m.At = time.Now().UTC()
	}
	at := toMillis(m.At)
	settings, err := encodeSandboxSettings(w.Settings)
	if err != nil {
		return err
	}
	note, err := encodeHostNote(w.Note)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE project SET sandbox = ?, sandbox_exception = ?, sandbox_settings = ?, updated_at = ? WHERE id = ?`,
		boolInt(w.Sandbox), note, settings, at, m.ProjectID); err != nil {
		return err
	}
	for _, c := range w.Changes {
		t, ok := sandboxModeTables[c.Kind]
		if !ok || c.From == c.To {
			continue
		}
		res, err := tx.ExecContext(ctx, `UPDATE `+t.table+` SET `+t.column+` = ?, updated_at = ? WHERE id = ? AND COALESCE(`+t.column+`, '') = ?`,
			c.To, at, c.ID, c.From)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return fmt.Errorf("%s %s: %w", c.Kind, c.ID, ErrChangedMeanwhile)
		}
	}
	for _, t := range w.Trust {
		if _, err := tx.ExecContext(ctx, `INSERT INTO folder_trust (project_id, agent_kind, repo_path, granted_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (project_id, agent_kind, repo_path) DO NOTHING`, m.ProjectID, t.Agent, t.Path, at); err != nil {
			return err
		}
	}
	for _, t := range w.Untrust {
		if _, err := tx.ExecContext(ctx, `DELETE FROM folder_trust WHERE project_id = ? AND agent_kind = ? AND repo_path = ?`,
			m.ProjectID, t.Agent, t.Path); err != nil {
			return err
		}
	}
	for _, t := range w.Allow {
		if _, err := tx.ExecContext(ctx, `UPDATE connection_tool SET setting = ?, fingerprint = ?, decided_by = ?, decided_at = ?
			WHERE project_id = ? AND connection_id = ? AND tool = ? AND setting = '' AND reads = 0 AND seen_fingerprint = ?`,
			string(model.ToolAllow), t.Fingerprint, m.ByID, at, m.ProjectID, t.ConnectionID, t.Tool, t.Fingerprint); err != nil {
			return err
		}
	}
	for _, t := range w.Unset {
		if _, err := tx.ExecContext(ctx, `UPDATE connection_tool SET setting = '', fingerprint = '', decided_by = '', decided_at = NULL
			WHERE project_id = ? AND connection_id = ? AND tool = ? AND setting = ? AND reads = 0 AND fingerprint = ?`,
			m.ProjectID, t.ConnectionID, t.Tool, string(model.ToolAllow), t.Fingerprint); err != nil {
			return err
		}
	}
	for _, n := range w.Accept {
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_notice (id, accepted_by_id, accepted_by, accepted_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (id) DO NOTHING`, n.ID, n.AcceptedByID, n.AcceptedBy, at); err != nil {
			return err
		}
	}
	if w.Undo != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE sandbox_move SET undone_at = ? WHERE id = ? AND undone_at IS NULL`, at, w.Undo); err != nil {
			return err
		}
	}
	if err := insertSandboxMove(ctx, tx, m); err != nil {
		return err
	}
	if w.Event.Type == "" {
		return nil
	}
	w.Event.CreatedAt = m.At
	return insertEvent(ctx, tx, w.Event)
}

// insertSandboxMove stores the record of a move, with an id of its own.
func insertSandboxMove(ctx context.Context, tx *sql.Tx, m *model.SandboxMove) error {
	id, err := newID("smv")
	if err != nil {
		return err
	}
	m.ID = id
	if m.Changes == nil {
		m.Changes = []model.SandboxChange{}
	}
	changes, err := json.Marshal(m.Changes)
	if err != nil {
		return err
	}
	before, err := encodeHostNote(m.Before)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO sandbox_move (id, project_id, from_state, to_state, reason, exception, changes, undoes, by_id, by_name, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.ProjectID, m.From, m.To, m.Note, before, string(changes), m.Undoes, m.ByID, m.By, toMillis(m.At))
	return err
}

// SandboxMoves lists a project's moves, newest first. A project that was made
// in the sandbox has a first one with an empty From.
func (s *Store) SandboxMoves(ctx context.Context, projectID string, limit int) ([]model.SandboxMove, error) {
	out, err := sandboxMoves(ctx, s.db, projectID, limit)
	if err != nil {
		return nil, wrapID("list sandbox moves", projectID, err)
	}
	return out, nil
}

func sandboxMoves(ctx context.Context, q sqlQueryer, projectID string, limit int) ([]model.SandboxMove, error) {
	if limit <= 0 {
		limit = -1
	}
	out := []model.SandboxMove{}
	err := eachRow(ctx, q, `SELECT id, project_id, from_state, to_state, reason, exception, changes, undoes, by_id, by_name, created_at, undone_at
		FROM sandbox_move WHERE project_id = ? ORDER BY created_at DESC, rowid DESC LIMIT ?`, func(sc *sql.Rows) error {
		var (
			m              model.SandboxMove
			before, change string
			at             int64
			undone         sql.NullInt64
		)
		if err := sc.Scan(&m.ID, &m.ProjectID, &m.From, &m.To, &m.Note, &before, &change, &m.Undoes, &m.ByID, &m.By, &at, &undone); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(change), &m.Changes); err != nil {
			return fmt.Errorf("changes of move %s: %w", m.ID, err)
		}
		m.From, m.To = model.SandboxStateOf(m.From), model.SandboxStateOf(m.To)
		m.Before, m.At, m.UndoneAt = decodeHostNote(before), fromMillis(at), timePtrFromNull(undone)
		out = append(out, m)
		return nil
	}, projectID, limit)
	return out, err
}

// storedHostNote is a note as the sandbox_exception columns hold it. They were
// made when it had to give the reason for an exception, and older rows are
// read the same way.
type storedHostNote struct {
	Note string    `json:"reason"`
	ByID string    `json:"by_id,omitempty"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at"`
}

func encodeHostNote(n *model.HostNote) (string, error) {
	if n == nil || n.Note == "" {
		return "", nil
	}
	b, err := json.Marshal(storedHostNote(*n))
	return string(b), err
}

// decodeHostNote reads a note, nil for none and for one that does not parse.
func decodeHostNote(s string) *model.HostNote {
	var n storedHostNote
	if s == "" || json.Unmarshal([]byte(s), &n) != nil || n.Note == "" {
		return nil
	}
	return new(model.HostNote(n))
}

// Trusts reports whether the facts hold t.
func (f *SandboxFacts) Trusts(t SandboxTrust) bool { return slices.Contains(f.Trust, t) }
