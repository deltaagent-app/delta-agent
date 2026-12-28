package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Notes of Agent mode (migration 0112): what an agent remembers for one
// person. Every query names the person and the agent, "" for the built-in
// one, so nobody reads or counts those of another. The tables are private:
// written with secure_delete on, and a note is deleted through erase.
//
// The text of a saved note is kept here alone. The action that saved it holds
// it only while it waits (SaveAgentNote), so deleting the note, wherever that
// starts, leaves no copy behind.

var (
	// ErrNotesOff refuses a note while the person has them switched off.
	ErrNotesOff = errors.New("notes are switched off for this agent")
	// ErrNotesFull refuses a note over the limit.
	ErrNotesFull = errors.New("the agent holds as many notes as it can")
	// ErrNoteExists refuses a text the agent has a note of already.
	ErrNoteExists = errors.New("this note exists already")
)

const agentNoteCols = "n.id, n.text, n.project_id, coalesce(n.thread_id, ''), n.created_at, n.updated_at"

func scanAgentNote(row rowScanner) (model.AgentNote, error) {
	var n model.AgentNote
	var created, updated int64
	err := row.Scan(&n.ID, &n.Text, &n.ProjectID, &n.ThreadID, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return n, ErrNotFound
	}
	n.CreatedAt, n.UpdatedAt = fromMillis(created), fromMillis(updated)
	return n, err
}

// noteAgent is how the note tables name an agent: NULL is the built-in one.
func noteAgent(id string) any {
	if id == "" {
		return nil
	}
	return id
}

func notesOff(ctx context.Context, tx *sql.Tx, owner, agent string) (bool, error) {
	var off bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agent_note_off WHERE owner_user_id IS ? AND agent_id IS ?)`,
		threadUser(owner), noteAgent(agent)).Scan(&off)
	return off, err
}

// noteIsThere refuses a text another note of the same person, agent and
// project holds.
func noteIsThere(ctx context.Context, tx *sql.Tx, owner, agent string, n model.AgentNote) error {
	var there bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agent_note WHERE owner_user_id IS ? AND agent_id IS ?
		AND project_id = ? AND text = ? AND id <> ?)`, threadUser(owner), noteAgent(agent), n.ProjectID, n.Text, n.ID).Scan(&there)
	if err == nil && there {
		err = ErrNoteExists
	}
	return err
}

// AgentNotes reads a person's notes with an agent, newest first, and whether
// they are switched on.
func (s *Store) AgentNotes(ctx context.Context, owner, agent string) (notes []model.AgentNote, on bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	off, err := notesOff(ctx, tx, owner, agent)
	if err != nil {
		return nil, false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+agentNoteCols+` FROM agent_note n
		WHERE n.owner_user_id IS ? AND n.agent_id IS ? ORDER BY n.updated_at DESC, n.id`, threadUser(owner), noteAgent(agent))
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	notes = []model.AgentNote{}
	for rows.Next() {
		n, err := scanAgentNote(rows)
		if err != nil {
			return nil, false, err
		}
		notes = append(notes, n)
	}
	return notes, !off, rows.Err()
}

// SaveAgentNote carries out a running action of the owner's thread: it writes
// the note for the thread's agent and in the same transaction marks the
// action done and takes the text out of it. It returns the note's id.
// ErrActionState when the action is not running, ErrNotFound once the agent
// was deleted. The switch and the limit count as they are at this moment.
func (s *Store) SaveAgentNote(ctx context.Context, owner, thread, action string, n model.AgentNote, limit int) (string, error) {
	id, err := newID("note")
	if err != nil {
		return "", err
	}
	n.ID = id
	_, made, err := s.changeThread(ctx, owner, thread, "action."+model.ActionDone, func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		if t.AgentOff != "" {
			return false, ErrNotFound
		}
		now := time.Now().UnixMilli()
		res, err := tx.ExecContext(ctx, `UPDATE agent_action SET state = 'done', error = '', input_json = '{}', target_id = ?, updated_at = ?
			WHERE thread_id = ? AND id = ? AND state = 'running'`, id, now, thread, action)
		if err != nil {
			return false, err
		}
		if done, err := res.RowsAffected(); err != nil || done == 0 {
			return false, err
		}
		if off, err := notesOff(ctx, tx, owner, t.AgentID); err != nil {
			return false, err
		} else if off {
			return false, ErrNotesOff
		}
		if err := noteIsThere(ctx, tx, owner, t.AgentID, n); err != nil {
			return false, err
		}
		var held int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM agent_note WHERE owner_user_id IS ? AND agent_id IS ?`,
			threadUser(owner), noteAgent(t.AgentID)).Scan(&held); err != nil {
			return false, err
		}
		if held >= limit {
			return false, ErrNotesFull
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_note(id, owner_user_id, agent_id, project_id, text, thread_id, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, threadUser(owner), noteAgent(t.AgentID), n.ProjectID, n.Text, thread, now, now)
		return err == nil, err
	})
	if err == nil && !made {
		err = ErrActionState
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

// UpdateAgentNote gives a note of the person's another text and project. The
// text it had is erased.
func (s *Store) UpdateAgentNote(ctx context.Context, owner, agent string, n model.AgentNote) (model.AgentNote, error) {
	var out model.AgentNote
	err := s.erase(ctx, func(tx *sql.Tx) error {
		if err := noteIsThere(ctx, tx, owner, agent, n); err != nil {
			return err
		}
		var err error
		out, err = scanAgentNote(tx.QueryRowContext(ctx, `UPDATE agent_note AS n SET text = ?, project_id = ?, updated_at = ?
			WHERE n.owner_user_id IS ? AND n.agent_id IS ? AND n.id = ?
			RETURNING id, text, project_id, coalesce(thread_id, ''), created_at, updated_at`,
			n.Text, n.ProjectID, time.Now().UnixMilli(), threadUser(owner), noteAgent(agent), n.ID))
		return err
	})
	return out, err
}

// removeNotes deletes the notes that match where, inside erase. The actions
// that saved them lose the fingerprint of the text, so the same can be noted
// again. It has to run before their agents are deleted: the cascade would
// take the notes and leave those fingerprints.
func removeNotes(ctx context.Context, tx *sql.Tx, where string, args ...any) (int, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE agent_action SET idempotency_key = id
		WHERE target_id IN (SELECT id FROM agent_note WHERE `+where+`)`, args...); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM agent_note WHERE `+where, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// DeleteAgentNote erases one note of the person's.
func (s *Store) DeleteAgentNote(ctx context.Context, owner, agent, id string) error {
	return s.erase(ctx, func(tx *sql.Tx) error {
		n, err := removeNotes(ctx, tx, `owner_user_id IS ? AND agent_id IS ? AND id = ?`, threadUser(owner), noteAgent(agent), id)
		if err == nil && n == 0 {
			err = ErrNotFound
		}
		return err
	})
}

// DeleteAgentNotes erases every note the person has with an agent and returns
// how many there were.
func (s *Store) DeleteAgentNotes(ctx context.Context, owner, agent string) (int, error) {
	var n int
	err := s.erase(ctx, func(tx *sql.Tx) error {
		var err error
		n, err = removeNotes(ctx, tx, `owner_user_id IS ? AND agent_id IS ?`, threadUser(owner), noteAgent(agent))
		return err
	})
	return n, err
}

// DeleteThreadAndNotes is DeleteThread together with the notes that were made
// in the thread, all or nothing.
func (s *Store) DeleteThreadAndNotes(ctx context.Context, owner, id string) error {
	return s.erase(ctx, func(tx *sql.Tx) error {
		if _, err := removeNotes(ctx, tx, `owner_user_id IS ? AND thread_id = ?`, threadUser(owner), id); err != nil {
			return err
		}
		return deleteThread(ctx, tx, owner, id)
	})
}

// SetAgentNotes switches a person's notes with an agent on or off. The notes
// there are stay.
func (s *Store) SetAgentNotes(ctx context.Context, owner, agent string, on bool) error {
	return s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM agent_note_off WHERE owner_user_id IS ? AND agent_id IS ?`,
			threadUser(owner), noteAgent(agent)); err != nil || on {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO agent_note_off(owner_user_id, agent_id, updated_at) VALUES (?, ?, ?)`,
			threadUser(owner), noteAgent(agent), time.Now().UnixMilli())
		return err
	})
}

// ThreadNotes lists the notes made in the owner's thread that still exist.
func (s *Store) ThreadNotes(ctx context.Context, owner, thread string) ([]model.AgentNote, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentNoteCols+` FROM agent_note n
		WHERE n.owner_user_id IS ? AND n.thread_id = ? ORDER BY n.created_at, n.id`, threadUser(owner), thread)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []model.AgentNote
	for rows.Next() {
		n, err := scanAgentNote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// SetTurnNotes records how many notes a turn of the owner's thread was sent.
func (s *Store) SetTurnNotes(ctx context.Context, owner, thread string, turn int64, n model.NotesUsed) error {
	return s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		if _, err := ownedThread(ctx, tx, owner, thread); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO agent_turn_note(thread_id, turn, used, left_out) VALUES (?, ?, ?, ?)`,
			thread, turn, n.Used, n.LeftOut)
		return err
	})
}

// TurnNotes is what SetTurnNotes recorded for the owner's thread, by turn.
func (s *Store) TurnNotes(ctx context.Context, owner, thread string) (map[int64]model.NotesUsed, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT n.turn, n.used, n.left_out FROM agent_turn_note n JOIN agent_thread t ON t.id = n.thread_id
		WHERE t.owner_user_id IS ? AND t.id = ?`, threadUser(owner), thread)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]model.NotesUsed{}
	for rows.Next() {
		var turn int64
		var n model.NotesUsed
		if err := rows.Scan(&turn, &n.Used, &n.LeftOut); err != nil {
			return nil, err
		}
		out[turn] = n
	}
	return out, rows.Err()
}

// MarkTurnTaskOutput records that a turn of the owner's thread rests on what
// the agent of a task wrote.
func (s *Store) MarkTurnTaskOutput(ctx context.Context, owner, thread string, turn int64) error {
	return s.markTurn(ctx, "agent_task_output_turn", owner, thread, turn)
}

// TaskOutputTurns are the turns of the owner's thread MarkTurnTaskOutput
// recorded.
func (s *Store) TaskOutputTurns(ctx context.Context, owner, thread string) (map[int64]bool, error) {
	return s.markedTurns(ctx, "agent_task_output_turn", owner, thread)
}

// MarkTurnWorkText records that a turn of the owner's thread rests on text of
// Work that somebody wrote.
func (s *Store) MarkTurnWorkText(ctx context.Context, owner, thread string, turn int64) error {
	return s.markTurn(ctx, "agent_work_text_turn", owner, thread, turn)
}

// WorkTextTurns are the turns of the owner's thread MarkTurnWorkText recorded.
func (s *Store) WorkTextTurns(ctx context.Context, owner, thread string) (map[int64]bool, error) {
	return s.markedTurns(ctx, "agent_work_text_turn", owner, thread)
}

// AgentsWithNotes lists the agents a person has notes with, the built-in one
// left out, under the name their last thread with it gives.
func (s *Store) AgentsWithNotes(ctx context.Context, owner string) ([]model.LostNotes, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT n.agent_id, count(*), coalesce((SELECT t.agent_name FROM agent_thread t
			WHERE t.owner_user_id IS ?1 AND t.agent_id = n.agent_id ORDER BY t.updated_at DESC, t.id LIMIT 1), '')
		FROM agent_note n WHERE n.owner_user_id IS ?1 AND n.agent_id IS NOT NULL GROUP BY n.agent_id ORDER BY n.agent_id`, threadUser(owner))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []model.LostNotes
	for rows.Next() {
		var l model.LostNotes
		if err := rows.Scan(&l.AgentID, &l.Notes, &l.AgentName); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
