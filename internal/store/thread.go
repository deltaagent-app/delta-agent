package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

var ErrThreadConflict = errors.New("thread is archived, turn is not current or retry differs")

// Only the explicit operator identity maps to SQL NULL. In particular a
// missing owner must never turn a lookup into an operator or global read.
func threadUser(owner string) any {
	if owner == model.ActorOperator {
		return nil
	}
	return owner
}

// choiceCols are the columns of a model.ChatChoice, the same in every table
// that has one (migration 0111).
const choiceCols = "chat_kind, chat_account, chat_model, chat_effort"

func choiceFields(c *model.ChatChoice) []any {
	return []any{&c.Kind, &c.Account, &c.Model, &c.Effort}
}

// threadCols reads a thread. One whose agent was deleted keeps that agent's ID
// in AgentID: only a thread that never had one may read as the built-in Agent.
const threadCols = `id, title, archived, research, coalesce(agent_id, former_agent_id, ''),
	agent_name, CASE WHEN former_agent_id IS NULL THEN '' ELSE '` + model.AgentOffDeleted + `' END, ` + choiceCols + `, created_at, updated_at, active_at,
	unread_seq > 0 OR marked_unread = 1`

func scanThread(row rowScanner) (model.AgentThread, error) {
	var t model.AgentThread
	var created, updated, active int64
	err := row.Scan(append(append([]any{&t.ID, &t.Title, &t.Archived, &t.Research, &t.AgentID, &t.AgentName, &t.AgentOff},
		choiceFields(&t.Choice)...), &created, &updated, &active, &t.Unread)...)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	t.CreatedAt, t.UpdatedAt, t.LastActivityAt = fromMillis(created), fromMillis(updated), fromMillis(active)
	return t, err
}

// ListThreads are the owner's threads, the latest activity first.
func (s *Store) ListThreads(ctx context.Context, owner, q string, archived bool) ([]model.AgentThread, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+threadCols+` FROM agent_thread t
		WHERE owner_user_id IS ? AND archived = ? AND
		(? = '' OR instr(lower(title), lower(?)) > 0 OR EXISTS (
			SELECT 1 FROM agent_message WHERE thread_id = t.id AND instr(lower(content), lower(?)) > 0))
		ORDER BY active_at DESC, id`, threadUser(owner), archived, q, q, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.AgentThread{}
	for rows.Next() {
		t, err := scanThread(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func ownedThread(ctx context.Context, tx *sql.Tx, owner, id string) (model.AgentThread, error) {
	return scanThread(tx.QueryRowContext(ctx, `SELECT `+threadCols+` FROM agent_thread
		WHERE owner_user_id IS ? AND id = ?`, threadUser(owner), id))
}

const messageCols = "seq, turn, role, coalesce(client_id,''), content, coalesce(state,''), created_at, failure, coalesce(usage_json,''), coalesce(research_json,''), continued, coalesce(run_json,'')"

func scanAgentMessage(row rowScanner) (model.AgentMessage, error) {
	var m model.AgentMessage
	var created int64
	var usage, research, run string
	err := row.Scan(&m.Seq, &m.Turn, &m.Role, &m.ClientID, &m.Content, &m.State, &created, &m.Failure, &usage, &research, &m.Continued, &run)
	if err == nil && usage != "" {
		err = json.Unmarshal([]byte(usage), &m.Usage)
	}
	if err == nil && research != "" {
		err = json.Unmarshal([]byte(research), &m.Research)
	}
	if err == nil && run != "" {
		err = json.Unmarshal([]byte(run), &m.Run)
	}
	m.CreatedAt = fromMillis(created)
	return m, err
}

// GetThread reads the metadata and the entire transcript at one snapshot.
func (s *Store) GetThread(ctx context.Context, owner, id string) (*model.AgentThreadView, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	t, err := ownedThread(ctx, tx, owner, id)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+messageCols+` FROM agent_message WHERE thread_id = ? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	view := &model.AgentThreadView{AgentThread: t, Messages: []model.AgentMessage{}}
	for rows.Next() {
		m, err := scanAgentMessage(rows)
		if err != nil {
			return nil, err
		}
		if n := len(view.Messages); n > 0 && m.Role == "assistant" {
			m.Stopped = view.Messages[n-1].State == model.TurnCancelled
		}
		view.Messages = append(view.Messages, m)
	}
	return view, rows.Err()
}

// privateTables hold the rows that live and die with a private thread, the
// agents a person made for them with the groups they put those in, what
// people chose for an agent shared with them, the notes an agent keeps for a
// person, what a person answered and was proposed to set up agents, how much
// each person lets an agent do, the plans an agent drafted, what an agent
// recommended for a permission request, and what a person
// marked as handled.
// Every write to them runs with secure_delete on (withSecureDelete), and
// every deletion of their rows through erase, which also clears the unused
// space of their pages and empties the write-ahead log: deleted text leaves
// no copy in the database file (see erase.go).
var privateTables = []string{"agent_thread", "agent_message", "agent_thread_event", "agent_proposal",
	"agent_thread_source", "agent_turn_source", "agent_file", "agent_report", "agent_report_revision",
	"agent_schedule", "agent_turn_schedule", "thread_agent", "thread_agent_project", "thread_agent_notice",
	"agent_builtin", "agent_action", "agent_untrusted_turn", "thread_agent_group", "thread_agent_group_member",
	"model_preference", "thread_agent_choice", "agent_note", "agent_note_off", "agent_turn_note", "agent_task_output_turn", "agent_work_text_turn",
	"agent_follow_up", "agent_turn_follow_up", "thread_agent_setup", "agent_limit", "agent_plan", "agent_thread_handled",
	"agent_request_advice"}

func threadEvent(ctx context.Context, tx *sql.Tx, t model.AgentThread, kind string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO agent_thread_event(thread_id, kind, created_at)
		VALUES (?, ?, ?)`, t.ID, kind, toMillis(t.UpdatedAt))
	return err
}

// CreateThread opens a thread with the built-in Agent.
func (s *Store) CreateThread(ctx context.Context, owner, title string) (*model.AgentThread, error) {
	return s.CreateThreadFor(ctx, owner, title, "", nil)
}

// changeThread gates every message lookup and mutation on ownership in
// the same transaction. An exact retry is a read and emits no event.
func (s *Store) changeThread(ctx context.Context, owner, id, kind string,
	change func(*sql.Tx, *model.AgentThread) (bool, error)) (*model.AgentThread, bool, error) {
	return s.writeThread(ctx, s.withSecureDelete, owner, id, kind, change)
}

// writeThread is changeThread with its transaction run by run:
// withSecureDelete, or erase for a change that deletes text from the
// thread.
func (s *Store) writeThread(ctx context.Context, run func(context.Context, func(*sql.Tx) error) error,
	owner, id, kind string, change func(*sql.Tx, *model.AgentThread) (bool, error)) (*model.AgentThread, bool, error) {
	var t model.AgentThread
	var changed bool
	err := run(ctx, func(tx *sql.Tx) error {
		var err error
		if t, err = ownedThread(ctx, tx, owner, id); err != nil {
			return err
		}
		if changed, err = change(tx, &t); err != nil || !changed {
			return err
		}
		t.UpdatedAt = fromMillis(time.Now().UnixMilli())
		_, err = tx.ExecContext(ctx, `UPDATE agent_thread SET title=?, archived=?, research=?,
			chat_kind=?, chat_account=?, chat_model=?, chat_effort=?, updated_at=? WHERE id=?`,
			t.Title, t.Archived, t.Research,
			t.Choice.Kind, t.Choice.Account, t.Choice.Model, t.Choice.Effort, toMillis(t.UpdatedAt), id)
		if err != nil {
			return err
		}
		return threadEvent(ctx, tx, t, kind)
	})
	if err != nil {
		return nil, false, err
	}
	return &t, changed, nil
}

type ThreadPatch struct {
	Title    *string `json:"title"`
	Archived *bool   `json:"archived"`
	Research *bool   `json:"research"`
	// Choice replaces the thread's choice; the zero value clears it.
	Choice *model.ChatChoice `json:"choice"`
}

func (s *Store) UpdateThread(ctx context.Context, owner, id string, in ThreadPatch) (*model.AgentThread, bool, error) {
	return s.changeThread(ctx, owner, id, "updated", func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		before := *t
		if in.Title != nil {
			t.Title = *in.Title
		}
		if in.Archived != nil {
			t.Archived = *in.Archived
		}
		if in.Research != nil {
			t.Research = *in.Research
		}
		if in.Choice != nil {
			t.Choice = *in.Choice
		}
		return before != *t, nil
	})
}

// DeleteThread erases the owner's thread with its messages, timeline,
// proposal mappings, files, reports and schedules: their cells and pages are
// zeroed and the write-ahead log emptied (erase). Notes made in it stay
// (DeleteThreadAndNotes).
func (s *Store) DeleteThread(ctx context.Context, owner, id string) error {
	return s.erase(ctx, func(tx *sql.Tx) error { return deleteThread(ctx, tx, owner, id) })
}

func deleteThread(ctx context.Context, tx *sql.Tx, owner, id string) error {
	res, err := tx.ExecContext(ctx, "DELETE FROM agent_thread WHERE owner_user_id IS ? AND id = ?", threadUser(owner), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// StartThreadTurn opens a pending turn. continueTurn, unless 0, names a
// stopped turn whose partial reply joins the conversation with it.
func (s *Store) StartThreadTurn(ctx context.Context, owner, id, clientID, content string, continueTurn int64) (model.AgentMessage, bool, error) {
	var m model.AgentMessage
	_, changed, err := s.changeThread(ctx, owner, id, "turn.started", func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		var err error
		m, err = scanAgentMessage(tx.QueryRowContext(ctx, `SELECT `+messageCols+` FROM agent_message
			WHERE thread_id=? AND client_id=?`, id, clientID))
		if err == nil {
			if m.Content != content {
				return false, ErrThreadConflict
			}
			return false, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if t.Archived {
			return false, ErrThreadConflict
		}
		if continueTurn != 0 {
			res, err := tx.ExecContext(ctx, `UPDATE agent_message SET continued=1
				WHERE thread_id=? AND seq=? AND state='cancelled' AND EXISTS
				(SELECT 1 FROM agent_message r WHERE r.thread_id=? AND r.turn=? AND r.role='assistant')`, id, continueTurn, id, continueTurn)
			if err != nil {
				return false, err
			}
			if n, err := res.RowsAffected(); err != nil {
				return false, err
			} else if n == 0 {
				return false, ErrThreadConflict
			}
		}
		m, err = insertOpener(ctx, tx, id, clientID, content, model.TurnPending, "")
		if err != nil {
			return false, err
		}
		// Who writes here has the thread open: their own mark goes.
		_, err = tx.ExecContext(ctx, `UPDATE agent_thread SET marked_unread = 0 WHERE id = ?`, id)
		return err == nil, err
	})
	return m, changed, err
}

// insertOpener adds a turn's opening message at the end of the thread:
// pending, or failed for a run that was skipped. The answer of a pending
// turn takes the next seq, so nothing is added while one runs:
// ErrThreadConflict.
func insertOpener(ctx context.Context, tx *sql.Tx, id, clientID, content, state, failure string) (model.AgentMessage, error) {
	now := time.Now().UnixMilli()
	m, err := scanAgentMessage(tx.QueryRowContext(ctx, `INSERT INTO agent_message
		(thread_id, seq, turn, role, client_id, content, state, failure, created_at)
		SELECT ?, next, next, 'user', ?, ?, ?, ?, ? FROM
		(SELECT coalesce(max(seq), 0)+1 AS next FROM agent_message WHERE thread_id=?)
		WHERE NOT EXISTS (SELECT 1 FROM agent_message WHERE thread_id=? AND state='pending')
		RETURNING `+messageCols, id, clientID, content, state, failure, now, id, id))
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrThreadConflict
	}
	if err != nil {
		return m, err
	}
	return m, threadActive(ctx, tx, id, now)
}

// FinishThreadTurn always addresses a specific opener, never "the latest".
// A delayed answer cannot accidentally complete a later turn.
func (s *Store) FinishThreadTurn(ctx context.Context, owner, id string, turn int64, state, content string) (model.AgentMessage, bool, error) {
	return s.SettleThreadTurn(ctx, owner, id, turn, state, content, "", TurnRecord{})
}

// TurnRecord is what is kept of a turn beside its text: the provider usage,
// its web research and what it ran on. A nil field is not recorded.
type TurnRecord struct {
	Usage    *model.Usage
	Research *model.TurnResearch
	Run      *model.ChatRun
	// Again: it was cut off, so what an automatic turn was about waits for
	// another one.
	Again bool
}

// SettleThreadTurn commits the result and the record of the turn together. A
// cancelled turn's content is the partial reply to keep; blank keeps none. A
// scheduled turn's result also counts for its schedule.
func (s *Store) SettleThreadTurn(ctx context.Context, owner, id string, turn int64, state, content, failure string, rec TurnRecord) (model.AgentMessage, bool, error) {
	return s.settleThreadTurn(ctx, owner, id, turn, state, content, failure, rec, nil)
}

// jsonOrNull is v as a JSON column stores it; a nil v is NULL.
func jsonOrNull[T any](v *T) (any, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	return string(b), err
}

// settleThreadTurn is SettleThreadTurn with what else the settling
// transaction saves, run only when the turn settles now.
func (s *Store) settleThreadTurn(ctx context.Context, owner, id string, turn int64, state, content, failure string,
	rec TurnRecord, save func(*sql.Tx) error) (model.AgentMessage, bool, error) {
	var m model.AgentMessage
	_, changed, err := s.changeThread(ctx, owner, id, "turn."+state, func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		var err error
		m, err = scanAgentMessage(tx.QueryRowContext(ctx, `SELECT `+messageCols+` FROM agent_message
			WHERE thread_id=? AND seq=? AND role='user'`, id, turn))
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrNotFound
		}
		if err != nil {
			return false, err
		}
		if m.State == state {
			if state == model.TurnCompleted {
				var saved string
				err = tx.QueryRowContext(ctx, `SELECT content FROM agent_message WHERE thread_id=? AND turn=? AND role='assistant'`, id, turn).Scan(&saved)
				if err != nil {
					return false, err
				}
				if saved != content {
					return false, ErrThreadConflict
				}
			}
			return false, nil
		}
		if m.State != model.TurnPending {
			return false, ErrThreadConflict
		}
		usageJSON, err := jsonOrNull(rec.Usage)
		if err != nil {
			return false, err
		}
		researchJSON, err := jsonOrNull(rec.Research)
		if err != nil {
			return false, err
		}
		runJSON, err := jsonOrNull(rec.Run)
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE agent_message SET state=?, failure=?, usage_json=?, research_json=?, run_json=? WHERE thread_id=? AND seq=?", state, failure, usageJSON, researchJSON, runJSON, id, turn); err != nil {
			return false, err
		}
		m.State, m.Failure, m.Usage, m.Research, m.Run = state, failure, rec.Usage, rec.Research, rec.Run
		if state == model.TurnCompleted || state == model.TurnCancelled && strings.TrimSpace(content) != "" {
			now := time.Now().UnixMilli()
			_, err = tx.ExecContext(ctx, `INSERT INTO agent_message(thread_id, seq, turn, role, content, created_at)
				VALUES (?, ?, ?, 'assistant', ?, ?)`, id, turn+1, turn, content, now)
			if err != nil {
				return false, err
			}
			if err := threadActive(ctx, tx, id, now); err != nil {
				return false, err
			}
			// The part of a reply the person stopped is not news to them.
			if state == model.TurnCompleted {
				if _, err := tx.ExecContext(ctx, `UPDATE agent_thread SET unread_seq = ? WHERE id = ?`, turn+1, id); err != nil {
					return false, err
				}
			}
		}
		if err := countScheduleRun(ctx, tx, id, turn, state); err != nil {
			return false, err
		}
		if rec.Again {
			if err := tellAgain(ctx, tx, id, turn); err != nil {
				return false, err
			}
		}
		if save != nil {
			err = save(tx)
		}
		return err == nil, err
	})
	return m, changed, err
}

// PendingThreadTurns is read once before admission at boot. Never replay a
// provider request whose billing and completion are unknown.
func (s *Store) PendingThreadTurns(ctx context.Context) ([]PendingThreadTurn, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT coalesce(t.owner_user_id,?), t.id, m.seq
 FROM agent_message m JOIN agent_thread t ON t.id=m.thread_id WHERE m.state='pending'`, model.ActorOperator)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingThreadTurn
	for rows.Next() {
		var p PendingThreadTurn
		if err := rows.Scan(&p.Owner, &p.ID, &p.Turn); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

type PendingThreadTurn struct {
	Owner, ID string
	Turn      int64
}

// ThreadOwners are the people with a thread that is not archived.
func (s *Store) ThreadOwners(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT coalesce(owner_user_id, ?) FROM agent_thread WHERE archived = 0`, model.ActorOperator)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var owner string
		if err := rows.Scan(&owner); err != nil {
			return nil, err
		}
		out = append(out, owner)
	}
	return out, rows.Err()
}
