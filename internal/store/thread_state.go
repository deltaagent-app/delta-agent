package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// What the state of an Agent thread follows from (migration 0122), read
// together so that a list, its counts and one thread cannot disagree.

// threadActive records activity in a thread: a new message, or news of a task
// it started. Nothing else calls it, so a rename or an archive never moves a
// thread up.
func threadActive(ctx context.Context, tx *sql.Tx, id string, at int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE agent_thread SET active_at = max(active_at, ?) WHERE id = ?`, at, id)
	return err
}

// ThreadFacts is what the state of one thread follows from.
type ThreadFacts struct {
	// Pending: a turn runs.
	Pending bool
	// Reply is the last full reply, nil once the person wrote after it, and
	// Failed the failed turn after it that nobody wrote after either.
	Reply  *ThreadReply
	Failed *ThreadFailure
	// Actions wait or run; Plan is a draft or is being created.
	Actions []OpenAction
	Plan    *OpenPlan
	// Tasks are those the thread started, or started again last, that are not
	// done or stopped.
	Tasks []OpenTask
	// Handled are the items the person marked as handled.
	Handled map[string]bool
}

type ThreadReply struct {
	Seq     int64
	Content string
	At      time.Time
}

type ThreadFailure struct {
	Turn int64
	At   time.Time
}

type OpenAction struct {
	ID, Name, ProjectID, TaskID string
	Waiting                     bool
	At                          time.Time
}

type OpenPlan struct {
	ID, ProjectID string
	// Draft: it waits for approval; else its project is being made.
	Draft bool
	At    time.Time
}

type OpenTask struct {
	ID, Title, ProjectID string
	Status               model.TaskStatus
	// Question is set for a task that only answers a question about the code.
	Question *model.TaskQuestion
	// StatusEvent is the timeline event of its latest change of status, and At
	// when that was.
	StatusEvent int64
	At          time.Time
	// Limited: a usage limit may be why it does not go on. Limit says that one
	// is; the orchestrator decides that and fills it in.
	Limited bool
	Limit   *model.LimitStop
}

// ThreadFacts reads the facts of the owner's threads by thread, or of one
// thread of theirs. A thread without any is left out.
func (s *Store) ThreadFacts(ctx context.Context, owner, thread string) (map[string]*ThreadFacts, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	out := map[string]*ThreadFacts{}
	of := func(id string) *ThreadFacts {
		if out[id] == nil {
			out[id] = &ThreadFacts{Handled: map[string]bool{}}
		}
		return out[id]
	}
	mine, args := `t.owner_user_id IS ?`, []any{threadUser(owner)}
	started := ""
	if thread != "" {
		mine, args = mine+` AND t.id = ?`, append(args, thread)
		started = ` AND k.id IN (SELECT task_id FROM agent_action WHERE thread_id = ? AND task_id <> '')`
	}
	read := func(query string, args []any, scan func(*sql.Rows) error) error {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	err = errors.Join(
		read(threadTurnsSQL+mine+`) SELECT `+threadTurnsCols, args, func(rows *sql.Rows) error {
			var id string
			var pending bool
			var reply, replyAt, failed, failedAt int64
			var content string
			if err := rows.Scan(&id, &pending, &reply, &content, &replyAt, &failed, &failedAt); err != nil {
				return err
			}
			f := of(id)
			f.Pending = pending
			if reply > 0 {
				f.Reply = &ThreadReply{Seq: reply, Content: content, At: fromMillis(replyAt)}
			}
			if failed > 0 {
				f.Failed = &ThreadFailure{Turn: failed, At: fromMillis(failedAt)}
			}
			return nil
		}),
		read(`SELECT a.thread_id, a.id, a.name, a.project_id, a.task_id, a.state = 'waiting', a.created_at
			FROM agent_action a JOIN agent_thread t ON t.id = a.thread_id
			WHERE a.state IN ('waiting', 'running') AND `+mine+` ORDER BY a.created_at, a.rowid`, args, func(rows *sql.Rows) error {
			var id string
			var a OpenAction
			var at int64
			if err := rows.Scan(&id, &a.ID, &a.Name, &a.ProjectID, &a.TaskID, &a.Waiting, &at); err != nil {
				return err
			}
			a.At = fromMillis(at)
			of(id).Actions = append(of(id).Actions, a)
			return nil
		}),
		// A draft waits since the turn that last wrote it, not since an edit.
		read(`SELECT p.thread_id, p.id, p.project_id, p.state = 'draft', max(p.created_at, coalesce(m.created_at, 0))
			FROM agent_plan p JOIN agent_thread t ON t.id = p.thread_id
			LEFT JOIN agent_message m ON m.thread_id = p.thread_id AND m.seq = p.turn
			WHERE p.state <> 'created' AND `+mine, args, func(rows *sql.Rows) error {
			var id string
			var p OpenPlan
			var at int64
			if err := rows.Scan(&id, &p.ID, &p.ProjectID, &p.Draft, &at); err != nil {
				return err
			}
			p.At = fromMillis(at)
			of(id).Plan = &p
			return nil
		}),
		read(`SELECT t.id, k.id, k.title, coalesce(k.project_id, ''), k.status, coalesce(k.question, ''),
			coalesce((SELECT max(e.id) FROM event e WHERE e.task_id = k.id AND e.type = 'task.status'), 0), `+statusAt+`,
			k.usage_limited = 1 OR coalesce(k.queue_hold, '') <> ''
			FROM task k
			JOIN agent_action a ON a.rowid = (SELECT c.rowid FROM agent_action c WHERE c.task_id = k.id AND c.task_id <> ''
				AND `+startsTask+` AND c.state IN ('running', 'done') ORDER BY c.updated_at DESC, c.rowid DESC LIMIT 1)
			JOIN agent_thread t ON t.id = a.thread_id
			WHERE k.status IN ('queued', 'starting', 'running', 'needs_input', 'waiting', 'review', 'failed') AND `+mine+started+`
			ORDER BY k.id`, append(args[:len(args):len(args)], args[1:]...), func(rows *sql.Rows) error {
			var id, question string
			var k OpenTask
			var at int64
			if err := rows.Scan(&id, &k.ID, &k.Title, &k.ProjectID, &k.Status, &question, &k.StatusEvent, &at, &k.Limited); err != nil {
				return err
			}
			k.Question, k.At = decodeTaskQuestion(question), fromMillis(at)
			of(id).Tasks = append(of(id).Tasks, k)
			return nil
		}),
		read(`SELECT h.thread_id, h.item FROM agent_thread_handled h JOIN agent_thread t ON t.id = h.thread_id
			WHERE `+mine, args, func(rows *sql.Rows) error {
			var id, item string
			if err := rows.Scan(&id, &item); err != nil {
				return err
			}
			of(id).Handled[item] = true
			return nil
		}),
	)
	return out, err
}

// ofPerson are the openers m the person wrote: no schedule and no news of a
// task did.
const ofPerson = `m.role = 'user'
	AND NOT EXISTS (SELECT 1 FROM agent_turn_follow_up f WHERE f.thread_id = m.thread_id AND f.turn = m.seq)
	AND NOT EXISTS (SELECT 1 FROM agent_turn_schedule r WHERE r.thread_id = m.thread_id AND r.turn = m.seq)`

// isFailure are the failed turns m that say something went wrong: no scheduled
// run that was skipped for something that passes, and no automatic turn that
// was cut off and is done over.
var isFailure = `NOT (m.failure IN ('` + strings.Join(model.AgentSkipsPassing, "', '") + `')
		AND EXISTS (SELECT 1 FROM agent_turn_schedule r WHERE r.thread_id = m.thread_id AND r.turn = m.seq))
	AND NOT EXISTS (SELECT 1 FROM agent_turn_follow_up f WHERE f.thread_id = m.thread_id AND f.turn = m.seq AND f.again = 1)`

// threadTurnsSQL finds the end of each conversation: the last full reply (a
// stopped one is only part of one), and the last failed turn after it. Both
// count until the person writes. It looks only at the messages from there on.
// The text comes along only when it can ask something.
const threadTurnsSQL = `WITH reply AS MATERIALIZED (SELECT t.id, coalesce((SELECT a.seq FROM agent_message a
		JOIN agent_message q ON q.thread_id = a.thread_id AND q.seq = a.turn AND q.state = 'completed'
		WHERE a.thread_id = t.id AND a.role = 'assistant' ORDER BY a.seq DESC LIMIT 1), 0) AS seq
	FROM agent_thread t WHERE `

var threadTurnsCols = `l.id,
		EXISTS (SELECT 1 FROM agent_message m WHERE m.thread_id = l.id AND m.seq > l.seq AND m.state = 'pending'),
		coalesce(a.seq, 0), CASE WHEN instr(a.content, '?') > 0 THEN a.content ELSE '' END, coalesce(a.created_at, 0),
		coalesce(x.seq, 0),
		max(coalesce(x.created_at, 0), coalesce((SELECT e.created_at FROM agent_thread_event e
			WHERE x.seq IS NOT NULL AND e.thread_id = l.id AND e.kind = 'turn.failed' ORDER BY e.id DESC LIMIT 1), 0))
	FROM reply l
	LEFT JOIN agent_message a ON a.thread_id = l.id AND a.seq = l.seq
		AND NOT EXISTS (SELECT 1 FROM agent_message m WHERE m.thread_id = l.id AND m.seq > l.seq AND ` + ofPerson + `)
	LEFT JOIN agent_message x ON x.thread_id = l.id AND x.seq = (SELECT max(m.seq) FROM agent_message m
			WHERE m.thread_id = l.id AND m.seq > l.seq AND m.state = 'failed' AND ` + isFailure + `)
		AND NOT EXISTS (SELECT 1 FROM agent_message m WHERE m.thread_id = l.id AND m.seq > x.seq AND ` + ofPerson + `)`

// HandleThreadItem records that the owner of a thread marked item as handled.
// It is no activity. changed is false when it was handled before.
func (s *Store) HandleThreadItem(ctx context.Context, owner, thread, item string) (changed bool, err error) {
	_, changed, err = s.changeThread(ctx, owner, thread, "handled", func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO agent_thread_handled(thread_id, item, created_at) VALUES (?, ?, ?)`,
			thread, item, time.Now().UnixMilli())
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		return n > 0, err
	})
	return changed, err
}

// TaskThread is a thread that started a task.
type TaskThread struct{ TaskID, ThreadID, Owner string }

// ThreadsOfTasks are the threads that started any of the tasks, or started one
// again, also of tasks that are deleted.
func (s *Store) ThreadsOfTasks(ctx context.Context, ids ...string) ([]TaskThread, error) {
	var out []TaskThread
	for len(ids) > 0 {
		chunk := ids[:min(len(ids), readChunk)]
		ids = ids[len(chunk):]
		args := []any{model.ActorOperator}
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT c.task_id, t.id, coalesce(t.owner_user_id, ?)
			FROM agent_action c JOIN agent_thread t ON t.id = c.thread_id
			WHERE c.task_id <> '' AND c.task_id IN (`+placeholders(len(chunk))+`) AND `+startsTask+` AND c.state IN ('running', 'done')`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var t TaskThread
			if err := rows.Scan(&t.TaskID, &t.ThreadID, &t.Owner); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, t)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
	}
	return out, nil
}
