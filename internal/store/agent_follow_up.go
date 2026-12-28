package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Follow-ups of Agent mode (migration 0116): news about a task for the thread
// that started it, and the automatic turns that told it. Both tables are
// private.

// maxFollowUpTries is how many turns one piece of news gets when they are cut
// off. It ends a turn that takes the server down with it each time.
const maxFollowUpTries = 5

// RestingTask is a task that an agent of Agent mode set to work and that is in
// review, failed or waits for an answer, or a question that Delta Agent marked
// done because it was answered.
type RestingTask struct {
	TaskID, RunID string
	Status        model.TaskStatus
	// StatusEvent is the timeline event of its latest change of status: it
	// tells one review of a run from the next.
	StatusEvent int64
	// StatusAt is when that was.
	StatusAt time.Time
	// Action is the latest one that started it, in Thread of Owner.
	Action, Thread, Owner string
	ThreadArchived        bool
	// Asked: it only answers a question about the code, Question.
	Asked    bool
	Question model.TaskQuestion
}

// statusAt is when the status of task k last changed.
const statusAt = `coalesce((SELECT e.created_at FROM event e WHERE e.task_id = k.id AND e.type = 'task.status'
	ORDER BY e.id DESC LIMIT 1), k.updated_at)`

// latestRun is the id of the latest run of task k.
const latestRun = `coalesce((SELECT r.id FROM run r WHERE r.task_id = k.id ORDER BY r.attempt DESC, r.started_at DESC, r.id DESC LIMIT 1), '')`

// RestingTasks are those among ids, or all of them without ids. All of them
// leaves out an answered question whose thread knows: those only add up.
func (s *Store) RestingTasks(ctx context.Context, ids ...string) ([]RestingTask, error) {
	query := `SELECT k.id, k.status, coalesce(k.question, ''), ` + latestRun + `,
		coalesce((SELECT max(e.id) FROM event e WHERE e.task_id = k.id AND e.type = 'task.status'), 0),
		` + statusAt + `, a.id, t.id, coalesce(t.owner_user_id, '` + model.ActorOperator + `'), t.archived
		FROM task k
		JOIN agent_action a ON a.rowid = (SELECT c.rowid FROM agent_action c WHERE c.task_id = k.id AND c.task_id <> ''
			AND ` + startsTask + ` AND c.state IN ('running', 'done') ORDER BY c.updated_at DESC, c.rowid DESC LIMIT 1)
		JOIN agent_thread t ON t.id = a.thread_id
		WHERE (k.status IN ('review', 'failed', 'needs_input')
			OR k.id IN (SELECT id FROM task WHERE question IS NOT NULL AND status = 'done') AND ` + questionSays("answered", "0") + ` = 1)`
	if len(ids) == 0 {
		return s.restingTasks(ctx, query+` AND (k.status <> 'done' OR NOT EXISTS (SELECT 1 FROM agent_follow_up f
			WHERE f.task_id = k.id AND f.event = '`+model.FollowUpAnswered+`' AND f.run_id = `+latestRun+`))`)
	}
	var out []RestingTask
	for len(ids) > 0 {
		chunk := ids[:min(len(ids), readChunk)]
		ids = ids[len(chunk):]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		found, err := s.restingTasks(ctx, query+` AND k.id IN (`+placeholders(len(chunk))+`)`, args...)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
}

func (s *Store) restingTasks(ctx context.Context, query string, args ...any) ([]RestingTask, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RestingTask
	for rows.Next() {
		var t RestingTask
		var question string
		var at int64
		if err := rows.Scan(&t.TaskID, &t.Status, &question, &t.RunID, &t.StatusEvent, &at, &t.Action, &t.Thread, &t.Owner, &t.ThreadArchived); err != nil {
			return nil, err
		}
		t.StatusAt = fromMillis(at)
		if q := decodeTaskQuestion(question); q != nil {
			t.Asked, t.Question = true, *q
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// HasFollowUp reports whether a piece of news is known, whatever became of it
// and also when it was told as a usage limit (model.FollowUpLimit).
func (s *Store) HasFollowUp(ctx context.Context, task, run, event string) (bool, error) {
	var known bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agent_follow_up WHERE task_id = ? AND run_id = ? AND event IN (?, ?))`,
		task, run, event, model.FollowUpLimit+":"+event).Scan(&known)
	return known, err
}

// AddFollowUp records a piece of news once, in f.State, as activity of its
// thread at f.At. added is false when it was known, or the thread is
// gone.
func (s *Store) AddFollowUp(ctx context.Context, f model.AgentFollowUp) (added bool, err error) {
	err = s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		now := time.Now().UnixMilli()
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO agent_follow_up
			(task_id, run_id, event, thread_id, action_id, state, created_at, updated_at)
			SELECT ?, ?, ?, id, ?, ?, ?, ? FROM agent_thread WHERE id = ?`,
			f.TaskID, f.RunID, f.Event, f.ActionID, f.State, now, now, f.ThreadID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if added = n > 0; err != nil || !added {
			return err
		}
		return threadActive(ctx, tx, f.ThreadID, toMillis(f.At))
	})
	return added, err
}

const followUpCols = "f.task_id, f.run_id, f.event, f.thread_id, f.action_id, f.state, f.held, f.turn, f.tries, f.created_at"

func scanFollowUp(row rowScanner, more ...any) (model.AgentFollowUp, error) {
	var f model.AgentFollowUp
	var created int64
	err := row.Scan(append([]any{&f.TaskID, &f.RunID, &f.Event, &f.ThreadID, &f.ActionID, &f.State, &f.Held, &f.Turn, &f.Tries, &created}, more...)...)
	f.CreatedAt = fromMillis(created)
	return f, err
}

// PendingFollowUp is news that waits, with the thread it is for.
type PendingFollowUp struct {
	model.AgentFollowUp
	Owner    string
	Archived bool
}

// PendingFollowUps is everyone's news that waits, thread by thread and oldest
// first. Only the follow-up loop reads across owners.
func (s *Store) PendingFollowUps(ctx context.Context) ([]PendingFollowUp, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+followUpCols+`, coalesce(t.owner_user_id, ?), t.archived
		FROM agent_follow_up f JOIN agent_thread t ON t.id = f.thread_id WHERE f.state = 'pending'
		ORDER BY f.thread_id, f.created_at, f.rowid`, model.ActorOperator)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingFollowUp
	for rows.Next() {
		var p PendingFollowUp
		if p.AgentFollowUp, err = scanFollowUp(rows, &p.Owner, &p.Archived); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ThreadFollowUps is all news the owner's thread had or waits for, oldest
// first, and which of its turns are automatic.
func (s *Store) ThreadFollowUps(ctx context.Context, owner, thread string) (news []model.AgentFollowUp, turns map[int64]bool, err error) {
	if turns, err = s.markedTurns(ctx, "agent_turn_follow_up", owner, thread); err != nil {
		return nil, nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+followUpCols+` FROM agent_follow_up f JOIN agent_thread t ON t.id = f.thread_id
		WHERE t.owner_user_id IS ? AND t.id = ? ORDER BY f.created_at, f.rowid`, threadUser(owner), thread)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		f, err := scanFollowUp(rows)
		if err != nil {
			return nil, nil, err
		}
		news = append(news, f)
	}
	return news, turns, rows.Err()
}

// DropFollowUps gives up news that waits: nobody has to hear it any more. Why
// it was held stays, for HoldFollowUps.
func (s *Store) DropFollowUps(ctx context.Context, news ...model.AgentFollowUp) error {
	if len(news) == 0 {
		return nil
	}
	return s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		for _, f := range news {
			if _, err := tx.ExecContext(ctx, `UPDATE agent_follow_up SET state = 'dropped', updated_at = ?
				WHERE task_id = ? AND run_id = ? AND event = ? AND state = 'pending'`,
				time.Now().UnixMilli(), f.TaskID, f.RunID, f.Event); err != nil {
				return err
			}
		}
		return nil
	})
}

// HoldFollowUps records why the news of a thread waits, "" for only a moment.
// first is set when none of its news since then waited for that reason yet, also
// news that was dropped meanwhile.
func (s *Store) HoldFollowUps(ctx context.Context, thread, held string, since time.Time) (changed, first bool, err error) {
	var other, same int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE state = 'pending' AND held <> ?1),
		count(*) FILTER (WHERE held = ?1 AND (state = 'pending' OR state = 'dropped' AND created_at >= ?3))
		FROM agent_follow_up WHERE thread_id = ?2`, held, thread, since.UnixMilli()).Scan(&other, &same); err != nil || other == 0 {
		return false, false, err
	}
	err = s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE agent_follow_up SET held = ?, updated_at = ? WHERE thread_id = ? AND state = 'pending' AND held <> ?`,
			held, time.Now().UnixMilli(), thread, held)
		return err
	})
	return err == nil, same == 0, err
}

// StartFollowUpTurn opens the automatic turn that tells the owner's thread
// news, all of it or none: the news is sent, and the turn marked, in the
// transaction that opens it. ErrThreadConflict means that a turn is running,
// the thread is archived or some of the news waits no more.
func (s *Store) StartFollowUpTurn(ctx context.Context, owner, id, clientID, content string, news []model.AgentFollowUp) (model.AgentMessage, error) {
	var m model.AgentMessage
	_, _, err := s.changeThread(ctx, owner, id, "followup.started", func(tx *sql.Tx, t *model.AgentThread) (bool, error) {
		if t.Archived || len(news) == 0 {
			return false, ErrThreadConflict
		}
		var err error
		if m, err = insertOpener(ctx, tx, id, clientID, content, model.TurnPending, ""); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_turn_follow_up(thread_id, turn) VALUES (?, ?)`, id, m.Seq); err != nil {
			return false, err
		}
		for _, f := range news {
			told := f.Event
			if f.Limited && f.Kind() != model.FollowUpLimit {
				told = model.FollowUpLimit + ":" + f.Event
			}
			res, err := tx.ExecContext(ctx, `UPDATE agent_follow_up SET state = 'sent', held = '', event = ?, turn = ?, updated_at = ?
				WHERE thread_id = ? AND task_id = ? AND run_id = ? AND event = ? AND state = 'pending'`,
				told, m.Seq, time.Now().UnixMilli(), id, f.TaskID, f.RunID, f.Event)
			if err != nil {
				return false, err
			}
			if n, err := res.RowsAffected(); err != nil || n == 0 {
				return false, errors.Join(err, ErrThreadConflict)
			}
		}
		return true, nil
	})
	return m, err
}

// tellAgain makes the news of an automatic turn that was cut off wait for
// another one, maxFollowUpTries times. Such a turn does not count for the
// limits.
func tellAgain(ctx context.Context, tx *sql.Tx, id string, turn int64) error {
	res, err := tx.ExecContext(ctx, `UPDATE agent_follow_up SET state = 'pending', turn = 0, tries = tries + 1, updated_at = ?
		WHERE thread_id = ? AND turn = ? AND state = 'sent' AND tries + 1 < ?`, time.Now().UnixMilli(), id, turn, maxFollowUpTries)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE agent_turn_follow_up SET again = 1 WHERE thread_id = ? AND turn = ?`, id, turn)
	return err
}

// FollowUpCount is how often an agent went on by itself.
type FollowUpCount struct {
	// InRow counts the automatic turns of the thread since Asked, the
	// person's last message in it.
	InRow int
	Asked time.Time
	// Day counts those since a moment in all the person's threads with the agent.
	Day int
}

// askedLast is the person's last message in thread ?1: a user message that
// opened neither an automatic turn nor a scheduled one.
const askedLast = `asked AS (SELECT m.seq, m.created_at FROM agent_message m WHERE m.thread_id = ?1 AND m.role = 'user'
			AND NOT EXISTS (SELECT 1 FROM agent_turn_follow_up a WHERE a.thread_id = m.thread_id AND a.turn = m.seq)
			AND NOT EXISTS (SELECT 1 FROM agent_turn_schedule r WHERE r.thread_id = m.thread_id AND r.turn = m.seq)
			ORDER BY m.seq DESC LIMIT 1)`

// CountFollowUps counts the automatic turns of the owner's thread, and of all
// their threads with an agent ("" is the built-in one) since a moment.
func (s *Store) CountFollowUps(ctx context.Context, owner, thread, agent string, since time.Time) (FollowUpCount, error) {
	var n FollowUpCount
	var asked int64
	err := s.db.QueryRowContext(ctx, `WITH `+askedLast+`
		SELECT coalesce((SELECT created_at FROM asked), 0),
		(SELECT count(*) FROM agent_turn_follow_up f WHERE f.thread_id = ?1 AND f.again = 0 AND f.turn > coalesce((SELECT seq FROM asked), 0)),
		(SELECT count(*) FROM agent_turn_follow_up f JOIN agent_thread t ON t.id = f.thread_id
			JOIN agent_message m ON m.thread_id = f.thread_id AND m.seq = f.turn
			WHERE t.owner_user_id IS ?2 AND t.agent_id IS nullif(?3, '') AND t.former_agent_id IS NULL
			AND f.again = 0 AND m.created_at >= ?4)`,
		thread, threadUser(owner), agent, since.UnixMilli()).Scan(&asked, &n.InRow, &n.Day)
	n.Asked = fromMillis(asked)
	return n, err
}

// FollowUpFacts tells real news from a loop. stale counts the latest automatic
// turns of a thread, back to the person's last message, that told no new fact;
// fresh says whether one of news, which waits, is one.
//
// A fact is that a task came to rest in one way (its kind of news), or that one
// request of it was merged. That checks which the agent ran are finished is one
// fact however often it runs them: an agent could keep itself busy with that. It
// is new until the thread was told, and again once the person wrote in the thread or
// did something in the task themselves. A task that its agent sends back to
// work and that comes to review again is none: two agents that keep each other
// busy look like that. What a person did is known by their name on the timeline
// or on their message, which an installation without accounts does not keep:
// there only their message in the thread counts. A turn whose news is not known
// any more told nothing new.
func (s *Store) FollowUpFacts(ctx context.Context, thread string, news []model.AgentFollowUp) (stale int, fresh bool, err error) {
	acts, err := s.personActs(ctx, thread)
	if err != nil {
		return 0, false, err
	}
	type fact struct{ task, kind string }
	told := map[fact]int64{}
	of := func(f model.AgentFollowUp) fact {
		// What a usage limit stopped is known as such only once it is told.
		f.Event = strings.TrimPrefix(f.Event, model.FollowUpLimit+":")
		if f.Kind() == model.FollowUpMerged {
			return fact{f.TaskID, f.Event}
		}
		return fact{f.TaskID, f.Kind()}
	}
	isNew := func(f fact, at int64) bool {
		last, known := told[f]
		return !known || slices.ContainsFunc(acts[f.task], func(act int64) bool { return act > last && act <= at })
	}

	rows, err := s.db.QueryContext(ctx, `WITH `+askedLast+`
		SELECT a.turn, m.created_at, coalesce(f.task_id, ''), coalesce(f.event, '') FROM agent_turn_follow_up a
		JOIN agent_message m ON m.thread_id = a.thread_id AND m.seq = a.turn
		LEFT JOIN agent_follow_up f ON f.thread_id = a.thread_id AND f.turn = a.turn AND f.state = 'sent'
		WHERE a.thread_id = ?1 AND a.again = 0 AND a.turn > coalesce((SELECT seq FROM asked), 0)
		ORDER BY a.turn`, thread)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	turn, turnNew := int64(0), false
	for rows.Next() {
		var seq, at int64
		var f model.AgentFollowUp
		if err := rows.Scan(&seq, &at, &f.TaskID, &f.Event); err != nil {
			return 0, false, err
		}
		if seq != turn {
			turn, turnNew = seq, false
			stale++
		}
		if f.TaskID == "" {
			continue
		}
		if isNew(of(f), at) {
			turnNew = true
		}
		told[of(f)] = at
		if turnNew {
			stale = 0
		}
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	return stale, slices.ContainsFunc(news, func(f model.AgentFollowUp) bool { return isNew(of(f), math.MaxInt64) }), nil
}

// personActs is when people themselves did something in the tasks that a thread
// was told about, by task: an event or a message in their name, and not in that
// of an agent that acts for them.
func (s *Store) personActs(ctx context.Context, thread string) (map[string][]int64, error) {
	rows, err := s.db.QueryContext(ctx, `WITH `+askedLast+`,
		since(at) AS (SELECT coalesce((SELECT created_at FROM asked), 0)),
		mine(id) AS (SELECT DISTINCT task_id FROM agent_follow_up WHERE thread_id = ?1 AND state = 'sent')
		SELECT e.task_id, e.created_at FROM mine JOIN event e ON e.task_id = mine.id
			WHERE e.actor_id IS NOT NULL AND json_extract(e.payload, '$.by_agent') IS NULL AND e.created_at >= (SELECT at FROM since)
		UNION ALL
		SELECT r.task_id, m.created_at FROM mine JOIN run r ON r.task_id = mine.id JOIN message m ON m.run_id = r.id
			WHERE m.role = 'user' AND m.actor_id IS NOT NULL AND m.created_at >= (SELECT at FROM since)`, thread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	acts := map[string][]int64{}
	for rows.Next() {
		var task string
		var at int64
		if err := rows.Scan(&task, &at); err != nil {
			return nil, err
		}
		acts[task] = append(acts[task], at)
	}
	return acts, rows.Err()
}

// EndedFollowUp is an automatic turn that ended.
type EndedFollowUp struct {
	Owner, ThreadID string
	Turn            int64
	State, Failure  string
	// Waiting counts the actions and the plan of the turn that wait for the
	// person.
	Waiting int
}

// TakeEndedFollowUps returns the automatic turns that ended and were not
// announced yet, and marks them announced: each is returned once. Actions named
// except do not count as waiting.
func (s *Store) TakeEndedFollowUps(ctx context.Context, except string) ([]EndedFollowUp, error) {
	const open = ` FROM agent_turn_follow_up f JOIN agent_thread t ON t.id = f.thread_id
		JOIN agent_message m ON m.thread_id = f.thread_id AND m.seq = f.turn WHERE f.announced = 0 AND m.state <> 'pending'`
	// The common pass finds nothing and writes nothing.
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*)`+open).Scan(&n); err != nil || n == 0 {
		return nil, err
	}
	var out []EndedFollowUp
	err := s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		out = nil
		rows, err := tx.QueryContext(ctx, `SELECT coalesce(t.owner_user_id, ?), f.thread_id, f.turn, m.state, m.failure,
			(SELECT count(*) FROM agent_action a WHERE a.thread_id = f.thread_id AND a.turn = f.turn AND a.state = 'waiting' AND a.name <> ?)
			+ (SELECT count(*) FROM agent_plan p WHERE p.thread_id = f.thread_id AND p.turn = f.turn AND p.state = 'draft')`+
			open+` ORDER BY m.created_at, f.thread_id`, model.ActorOperator, except)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e EndedFollowUp
			if err := rows.Scan(&e.Owner, &e.ThreadID, &e.Turn, &e.State, &e.Failure, &e.Waiting); err != nil {
				return err
			}
			out = append(out, e)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, e := range out {
			if _, err := tx.ExecContext(ctx, `UPDATE agent_turn_follow_up SET announced = 1 WHERE thread_id = ? AND turn = ?`, e.ThreadID, e.Turn); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// AnsweredSince reports whether an agent of Agent mode answered a dialog of a
// task since then.
func (s *Store) AnsweredSince(ctx context.Context, task, dialog string, since time.Time) (bool, error) {
	var answered bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM event WHERE task_id = ? AND type = 'dialog.answer'
		AND created_at >= ? AND json_extract(payload, '$.dialog') = ? AND json_extract(payload, '$.by_agent') IS NOT NULL)`,
		task, since.UnixMilli(), dialog).Scan(&answered)
	return answered, err
}
