package store

import (
	"context"
	"encoding/json"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// toReviewSQL leaves out a task in review that only answers a question about
// the code (model.TaskQuestion): nobody has to review that one, so it is in no
// review list and no review count.
const toReviewSQL = `NOT (status = 'review' AND question IS NOT NULL)`

func encodeTaskQuestion(q *model.TaskQuestion) (any, error) {
	if q == nil {
		return nil, nil
	}
	b, err := json.Marshal(q)
	return string(b), err
}

// decodeTaskQuestion reads the question column. A value that cannot be read
// still marks a question: the task must not count as ordinary work.
func decodeTaskQuestion(raw string) *model.TaskQuestion {
	if raw == "" {
		return nil
	}
	var q model.TaskQuestion
	if err := json.Unmarshal([]byte(raw), &q); err != nil {
		return &model.TaskQuestion{}
	}
	return &q
}

// TaskQuestionPatch changes what is recorded of a question; nil keeps a field.
type TaskQuestionPatch struct {
	Reads       *string `json:"reads,omitempty"`
	Commit      *string `json:"commit,omitempty"`
	Uncommitted *bool   `json:"uncommitted,omitempty"`
	Pending     *string `json:"pending,omitempty"`
	PendingFrom *string `json:"pending_from,omitempty"`
	TakenOver   *bool   `json:"taken_over,omitempty"`
	Answered    *bool   `json:"answered,omitempty"`
	Held        *string `json:"held,omitempty"`
	Cleaned     *bool   `json:"cleaned,omitempty"`
}

// PatchTaskQuestion changes the question of a task in one statement, so that
// two writers never lose each other's field. It does nothing to a task that is
// no question.
func (s *Store) PatchTaskQuestion(ctx context.Context, id string, p TaskQuestionPatch) error {
	b, err := json.Marshal(p)
	if err != nil {
		return wrapID("change the question of task", id, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE task SET question = json_patch(question, ?)
		WHERE id = ? AND question IS NOT NULL`, string(b), id); err != nil {
		return wrapID("change the question of task", id, err)
	}
	return nil
}

// questionSays reads a field of the question of task k. A value that is no
// JSON says nothing, instead of failing the statement for every task in it.
func questionSays(field, none string) string {
	return `coalesce(CASE WHEN json_valid(k.question) THEN json_extract(k.question, '$.` + field + `') END, ` + none + `)`
}

// CloseTaskQuestion marks a question in review as answered, unless a person
// took it over or a next question waits for it. It reports whether it did. The
// caller marks the task done right after.
func (s *Store) CloseTaskQuestion(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE task AS k SET question = json_patch(k.question, '{"answered":true,"held":""}')
		WHERE k.id = ? AND k.status = 'review' AND k.question IS NOT NULL
		AND `+questionSays("taken_over", "0")+` = 0 AND `+questionSays("pending", "''")+` = ''`, id)
	if err != nil {
		return false, wrapID("close the question of task", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// QuestionAnswered reports whether a run ended its turn with an answer: a reply
// after the last message it got and after the last tool it used. A sentence
// before a tool call is not one, so a turn that was cut off is not either, nor
// is one that a usage limit ended.
func (s *Store) QuestionAnswered(ctx context.Context, runID string) (bool, error) {
	var answered bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM message a WHERE a.run_id = ?1
		AND a.role = 'assistant' AND a.kind = 'text' AND a.partial = 0 AND trim(a.content, char(9, 10, 13, 32)) <> ''
		AND a.seq > (SELECT max(u.seq) FROM message u WHERE u.run_id = ?1 AND u.role = 'user' AND u.kind = 'text')
		AND NOT EXISTS (SELECT 1 FROM message t WHERE t.run_id = ?1 AND t.seq > a.seq
			AND (t.kind = 'tool_use' OR t.kind = 'error' AND t.tool_name = ?2)))`, runID, model.ErrorUsageLimit).Scan(&answered)
	if err != nil {
		return false, wrapID("look for the answer of run", runID, err)
	}
	return answered, nil
}

// EndedQuestions are the questions that ended before a moment and whose
// worktree was not cleaned up yet, the oldest first.
func (s *Store) EndedQuestions(ctx context.Context, before time.Time, limit int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT k.id FROM task k WHERE k.question IS NOT NULL
		AND k.status IN ('done', 'failed', 'stopped') AND k.updated_at < ? AND `+questionSays("cleaned", "0")+` = 0
		AND EXISTS (SELECT 1 FROM run r WHERE r.task_id = k.id AND coalesce(r.worktree_path, '') <> '')
		ORDER BY k.updated_at LIMIT ?`, toMillis(before), limit)
	if err != nil {
		return nil, wrap("list ended questions", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrap("list ended questions", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
