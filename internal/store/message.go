package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
)

const messageColumns = `id, run_id, seq, role, kind, content,
	COALESCE(tool_name, ''), partial, COALESCE(source_key, ''), created_at,
	COALESCE(content_msg, ''), COALESCE(actor_id, ''), COALESCE(actor_name, '')`

// AppendMessage stores a normalized conversation block and returns its
// sequence number. If Seq is zero the next sequence for the run is allocated
// inside the same transaction as the insert. When SourceKey is non-empty and a
// message with that key already exists for the run, the existing row is left
// untouched and its sequence is returned (transcript tailers may re-read
// lines).
func (s *Store) AppendMessage(ctx context.Context, m model.Message) (int64, error) {
	seq, _, err := s.InsertMessage(ctx, m)
	return seq, err
}

// InsertMessage is AppendMessage that also reports whether the row is new:
// inserted is false when a message with the same SourceKey was already
// stored, and seq is then that message's. The tailer uses it to tell a reply
// it reads for the first time from one a restart reads again.
func (s *Store) InsertMessage(ctx context.Context, m model.Message) (seq int64, inserted bool, err error) {
	if m.RunID == "" {
		return 0, false, errors.New("store: append message: run_id is required")
	}
	if m.Seq < 0 {
		return 0, false, fmt.Errorf("store: append message: negative seq %d", m.Seq)
	}
	if m.ID == "" {
		id, err := newID("msg")
		if err != nil {
			return 0, false, fmt.Errorf("store: append message: generate id: %w", err)
		}
		m.ID = id
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	contentMsg, err := encodeContentMsg(m.ContentMsg)
	if err != nil {
		return 0, false, wrapID("append message to run", m.RunID, err)
	}
	// A message a person caused names them: their follow-up, or a status
	// line their request wrote. An agent's reply or tool output never does,
	// whatever context it is stored with, and neither do the words of an agent
	// that acts for them: those came with a name and no person.
	if m.ActorID == "" && m.ActorName == "" && (m.Role == model.RoleUser || m.Role == model.RoleSystem) {
		if a, ok := model.ActorFrom(ctx); ok {
			m.ActorID, m.ActorName = a.ID, a.Name
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, wrapID("append message to run", m.RunID, err)
	}
	defer func() { _ = tx.Rollback() }()

	err = tx.QueryRowContext(ctx, `
		INSERT INTO message (id, run_id, seq, role, kind, content, tool_name,
		                     partial, source_key, created_at, content_msg,
		                     actor_id, actor_name)
		VALUES (?, ?,
		        CASE WHEN ? = 0
		             THEN (SELECT COALESCE(MAX(seq), 0) + 1 FROM message WHERE run_id = ?)
		             ELSE ? END,
		        ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(run_id, source_key) DO NOTHING
		RETURNING seq`,
		m.ID, m.RunID, m.Seq, m.RunID, m.Seq,
		string(m.Role), string(m.Kind), m.Content, nullString(m.ToolName),
		m.Partial, nullString(m.SourceKey), toMillis(m.CreatedAt), contentMsg,
		nullString(m.ActorID), nullString(m.ActorName)).
		Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		// ON CONFLICT skipped the insert: return the deduplicated row's seq.
		if m.SourceKey == "" {
			return 0, false, wrapID("append message to run", m.RunID,
				errors.New("insert returned no row"))
		}
		if err := tx.QueryRowContext(ctx, `
			SELECT seq FROM message WHERE run_id = ? AND source_key = ?`,
			m.RunID, m.SourceKey).Scan(&seq); err != nil {
			return 0, false, wrapID("append deduplicated message to run", m.RunID, err)
		}
		if err := tx.Commit(); err != nil {
			return 0, false, wrapID("append message to run", m.RunID, err)
		}
		return seq, false, nil
	}
	if err != nil {
		return 0, false, wrapID("append message to run", m.RunID, err)
	}
	// message_fts follows the row through its triggers (migration 0077).
	if err := tx.Commit(); err != nil {
		return 0, false, wrapID("append message to run", m.RunID, err)
	}
	return seq, true, nil
}

// ListMessages returns messages with seq > afterSeq in ascending order. The
// returned cursor is the highest seq in the page, or afterSeq when the page is
// empty.
func (s *Store) ListMessages(ctx context.Context, runID string, afterSeq int64, limit int) ([]model.Message, int64, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+messageColumns+`
		FROM message
		WHERE run_id = ? AND seq > ?
		ORDER BY seq ASC
		LIMIT ?`, runID, afterSeq, limit)
	if err != nil {
		return nil, afterSeq, wrapID("list messages for run", runID, err)
	}
	defer rows.Close()

	messages := make([]model.Message, 0)
	cursor := afterSeq
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, afterSeq, wrapID("list messages for run", runID, err)
		}
		if m.Seq > cursor {
			cursor = m.Seq
		}
		messages = append(messages, *m)
	}
	if err := rows.Err(); err != nil {
		return nil, afterSeq, wrapID("list messages for run", runID, err)
	}
	return messages, cursor, nil
}

// MessageBySource returns the message a run stored under a source key, or
// (nil, nil) when there is none.
func (s *Store) MessageBySource(ctx context.Context, runID, sourceKey string) (*model.Message, error) {
	if sourceKey == "" {
		return nil, nil
	}
	row := s.db.QueryRowContext(ctx, `
		SELECT `+messageColumns+`
		FROM message
		WHERE run_id = ? AND source_key = ?`, runID, sourceKey)
	m, err := scanMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapID("message by source for run", runID, err)
	}
	return m, nil
}

// LastMessage returns the highest-seq message of a run, or (nil, nil) when the
// run has no messages.
func (s *Store) LastMessage(ctx context.Context, runID string) (*model.Message, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT `+messageColumns+`
		FROM message
		WHERE run_id = ?
		ORDER BY seq DESC
		LIMIT 1`, runID)
	m, err := scanMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapID("last message for run", runID, err)
	}
	return m, nil
}

// CountMessages returns the number of stored messages for a run.
func (s *Store) CountMessages(ctx context.Context, runID string) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM message WHERE run_id = ?`, runID).Scan(&count); err != nil {
		return 0, wrapID("count messages for run", runID, err)
	}
	return count, nil
}

// RunHasUserText reports whether a run already contains a user-authored text
// message. The orchestrator uses it to decide whether an attached run still
// needs its task's initial prompt: a run with a durable user prompt but no
// delivery marker (legacy runs) must not be seeded again.
func (s *Store) RunHasUserText(ctx context.Context, runID string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM message
			WHERE run_id = ? AND role = ? AND kind = ?
		)`, runID, string(model.RoleUser), string(model.KindText)).Scan(&exists)
	if err != nil {
		return false, wrapID("check user text for run", runID, err)
	}
	return exists, nil
}

// CountUserText returns the number of user-authored text messages in a run. The
// orchestrator seeds activeRun.turnID from it when reattaching, so follow-up
// prompts after a restart keep allocating fresh source keys instead of reusing
// user:1 and being deduplicated away.
func (s *Store) CountUserText(ctx context.Context, runID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM message
		WHERE run_id = ? AND role = ? AND kind = ?`,
		runID, string(model.RoleUser), string(model.KindText)).Scan(&count)
	if err != nil {
		return 0, wrapID("count user text for run", runID, err)
	}
	return count, nil
}

// LastSaid is the last message of a run that is not one of Delta Agent's status
// lines, nil when there is none.
func (s *Store) LastSaid(ctx context.Context, runID string) (*model.Message, error) {
	m, err := scanMessage(s.db.QueryRowContext(ctx, `
		SELECT `+messageColumns+`
		FROM message
		WHERE run_id = ? AND kind <> ?
		ORDER BY seq DESC
		LIMIT 1`, runID, string(model.KindStatus)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapID("last message of run", runID, err)
	}
	return m, nil
}

// LastToolUse returns the tool name of the most recent tool_use message in a
// run, or "" when the run has no tool calls. It backs DashboardRun.CurrentTool.
func (s *Store) LastToolUse(ctx context.Context, runID string) (string, error) {
	var tool string
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(tool_name, '')
		FROM message
		WHERE run_id = ? AND kind = ? AND COALESCE(tool_name, '') <> ''
		ORDER BY seq DESC
		LIMIT 1`, runID, string(model.KindToolUse)).Scan(&tool)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", wrapID("last tool use for run", runID, err)
	}
	return tool, nil
}

// LastToolCall returns the most recent tool_use message of a run, nil when it
// has none.
func (s *Store) LastToolCall(ctx context.Context, runID string) (*model.Message, error) {
	m, err := scanMessage(s.db.QueryRowContext(ctx, `
		SELECT `+messageColumns+`
		FROM message
		WHERE run_id = ? AND kind = ? AND COALESCE(tool_name, '') <> ''
		ORDER BY seq DESC
		LIMIT 1`, runID, string(model.KindToolUse)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapID("last tool call of run", runID, err)
	}
	return m, nil
}

func scanMessage(sc rowScanner) (*model.Message, error) {
	var (
		m          model.Message
		role       string
		kind       string
		created    int64
		contentMsg string
	)
	if err := sc.Scan(&m.ID, &m.RunID, &m.Seq, &role, &kind, &m.Content,
		&m.ToolName, &m.Partial, &m.SourceKey, &created, &contentMsg,
		&m.ActorID, &m.ActorName); err != nil {
		return nil, err
	}
	m.Role = model.MessageRole(role)
	m.Kind = model.MessageKind(kind)
	m.CreatedAt = fromMillis(created)
	m.ContentMsg = decodeContentMsg(contentMsg)
	return &m, nil
}

// encodeContentMsg is the content_msg column of a message: its Msg as JSON,
// or NULL for none.
func encodeContentMsg(msg *i18n.Msg) (any, error) {
	if msg == nil || msg.Code == "" {
		return nil, nil
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("encode content_msg: %w", err)
	}
	return string(data), nil
}

// decodeContentMsg reads a content_msg column. One that does not parse is
// dropped: the row's English content still says it.
func decodeContentMsg(raw string) *i18n.Msg {
	if raw == "" {
		return nil
	}
	var msg i18n.Msg
	if err := json.Unmarshal([]byte(raw), &msg); err != nil || msg.Code == "" {
		return nil
	}
	return &msg
}

func newID(prefix string) (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + "_" + hex.EncodeToString(b[:]), nil
}

// ReplaceTerminalCapture swaps a run's terminal capture for its recovered
// native transcript in one transaction. It deletes the captured terminal rows,
// their "terminal output reset" notices, and every user text row except the
// run's first (the brief Delta Agent recorded): the native log carries those
// follow-ups itself, in the right order relative to the replies. Then msgs are
// appended in order, deduplicated by source key. It returns how many rows were
// inserted.
func (s *Store) ReplaceTerminalCapture(ctx context.Context, runID string, msgs []model.Message) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, wrapID("replace terminal capture of run", runID, err)
	}
	defer func() { _ = tx.Rollback() }()

	const doomed = `
		SELECT rowid FROM message WHERE run_id = ?1 AND (
			kind = 'terminal'
			OR (kind = 'status' AND content = 'terminal output reset')
			OR (role = 'user' AND kind = 'text' AND seq > (
				SELECT MIN(seq) FROM message WHERE run_id = ?1 AND role = 'user' AND kind = 'text')))`
	if _, err := tx.ExecContext(ctx, `DELETE FROM message WHERE rowid IN (`+doomed+`)`, runID); err != nil {
		return 0, wrapID("replace terminal capture of run", runID, err)
	}

	inserted := 0
	for _, m := range msgs {
		id, err := newID("msg")
		if err != nil {
			return 0, fmt.Errorf("store: replace terminal capture: generate id: %w", err)
		}
		if m.CreatedAt.IsZero() {
			m.CreatedAt = time.Now().UTC()
		}
		contentMsg, err := encodeContentMsg(m.ContentMsg)
		if err != nil {
			return 0, wrapID("replace terminal capture of run", runID, err)
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO message (id, run_id, seq, role, kind, content, tool_name,
			                     partial, source_key, created_at, content_msg)
			VALUES (?, ?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM message WHERE run_id = ?),
			        ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(run_id, source_key) DO NOTHING`,
			id, runID, runID, string(m.Role), string(m.Kind), m.Content,
			nullString(m.ToolName), m.Partial, nullString(m.SourceKey), toMillis(m.CreatedAt), contentMsg)
		if err != nil {
			return 0, wrapID("replace terminal capture of run", runID, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		inserted++
	}
	if err := tx.Commit(); err != nil {
		return 0, wrapID("replace terminal capture of run", runID, err)
	}
	return inserted, nil
}

// RecoverableEndedRuns lists ended runs of kind whose conversation may be
// recoverable from the agent's own log: those that still hold terminal
// capture, and those with no agent reply at all (no session id was learned, or
// the log was never read, as with OpenCode 2.3 sessions before Delta Agent read
// session_v2). A run that really ended without a reply is listed on every
// boot; finding its log again is cheap and imports nothing.
func (s *Store) RecoverableEndedRuns(ctx context.Context, kind string) ([]model.Run, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+runColumns+` FROM run
		WHERE agent_kind = ? AND status = 'ended'
		  AND (EXISTS (SELECT 1 FROM message m WHERE m.run_id = run.id AND m.kind = 'terminal')
		       OR NOT EXISTS (SELECT 1 FROM message m WHERE m.run_id = run.id
		                      AND m.role = 'assistant' AND m.kind <> 'terminal'))
		ORDER BY started_at`, kind)
	if err != nil {
		return nil, fmt.Errorf("store: recoverable ended runs: %w", err)
	}
	defer rows.Close()
	var out []model.Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, fmt.Errorf("store: recoverable ended runs: %w", err)
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// TaskToolInputs returns the tool_use messages of every run of a task whose
// tool name, compared case-insensitively, is one of tools. Only ToolName and
// Content are set, and Content is cut at maxContent bytes so a large write
// cannot make the query expensive. At most limit rows are returned.
func (s *Store) TaskToolInputs(ctx context.Context, taskID string, tools []string, maxContent, limit int) ([]model.Message, error) {
	if taskID == "" || len(tools) == 0 {
		return []model.Message{}, nil
	}
	if maxContent <= 0 {
		maxContent = 1 << 16
	}
	if limit <= 0 {
		limit = -1
	}
	args := make([]any, 0, len(tools)+5)
	args = append(args, maxContent, taskID, string(model.KindToolUse))
	marks := make([]string, len(tools))
	for i, tool := range tools {
		marks[i] = "?"
		args = append(args, strings.ToLower(tool))
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, `
		SELECT COALESCE(m.tool_name, ''), substr(m.content, 1, ?)
		FROM message m
		JOIN run r ON r.id = m.run_id
		WHERE r.task_id = ? AND m.kind = ?
		  AND lower(COALESCE(m.tool_name, '')) IN (`+strings.Join(marks, ", ")+`)
		ORDER BY r.attempt ASC, m.seq ASC
		LIMIT ?`, args...)
	if err != nil {
		return nil, wrapID("list tool inputs for task", taskID, err)
	}
	defer rows.Close()
	out := make([]model.Message, 0)
	for rows.Next() {
		var m model.Message
		if err := rows.Scan(&m.ToolName, &m.Content); err != nil {
			return nil, wrapID("list tool inputs for task", taskID, err)
		}
		m.Kind = model.KindToolUse
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list tool inputs for task", taskID, err)
	}
	return out, nil
}
