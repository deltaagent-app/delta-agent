package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const sandboxQuestionColumns = `id, project_id, task_id, run_id, kind, host, port, private, own_machine,
	address, branch, commit_id, commits, reason, doing, status, scope, decided_by, outcome,
	created_at, decided_at, told_at, connection_id, connection, tool, input, input_cut, fingerprint`

func scanSandboxQuestion(row rowScanner) (*model.SandboxQuestion, error) {
	var (
		q             model.SandboxQuestion
		kind, status  string
		created       int64
		decided, told sql.NullInt64
	)
	if err := row.Scan(&q.ID, &q.ProjectID, &q.TaskID, &q.RunID, &kind, &q.Host, &q.Port, &q.Private, &q.Own,
		&q.Address, &q.Branch, &q.Commit, &q.Commits, &q.Reason, &q.Doing, &status, &q.Scope, &q.DecidedBy, &q.Outcome,
		&created, &decided, &told, &q.ConnectionID, &q.Connection, &q.Tool, &q.Input, &q.InputCut, &q.Fingerprint); err != nil {
		return nil, err
	}
	q.Kind, q.Status = model.SandboxQuestionKind(kind), model.SandboxQuestionStatus(status)
	q.CreatedAt = fromMillis(created)
	q.DecidedAt, q.ToldAt = timePtrFromNull(decided), timePtrFromNull(told)
	return &q, nil
}

func (s *Store) querySandboxQuestions(ctx context.Context, op, where string, args ...any) ([]model.SandboxQuestion, error) {
	// The row inserted last is the newest: a clock can step backwards.
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+sandboxQuestionColumns+` FROM sandbox_question WHERE `+where+` ORDER BY rowid DESC`, args...)
	if err != nil {
		return nil, wrap(op, err)
	}
	defer rows.Close()
	out := []model.SandboxQuestion{}
	for rows.Next() {
		q, err := scanSandboxQuestion(rows)
		if err != nil {
			return nil, wrap(op, err)
		}
		out = append(out, *q)
	}
	return out, wrapNonNil(op, rows.Err())
}

// CreateSandboxQuestion stores a pending question.
func (s *Store) CreateSandboxQuestion(ctx context.Context, q model.SandboxQuestion) (*model.SandboxQuestion, error) {
	id, err := newID("sbq")
	if err != nil {
		return nil, wrap("create sandbox question", err)
	}
	q.ID, q.Status = id, model.SandboxQuestionPending
	if q.CreatedAt.IsZero() {
		q.CreatedAt = time.Now().UTC()
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO sandbox_question (`+sandboxQuestionColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', '', ?, NULL, NULL, ?, ?, ?, ?, ?, ?)`,
		q.ID, q.ProjectID, q.TaskID, q.RunID, string(q.Kind), q.Host, q.Port, q.Private, q.Own,
		q.Address, q.Branch, q.Commit, q.Commits, q.Reason, q.Doing, string(q.Status), toMillis(q.CreatedAt),
		q.ConnectionID, q.Connection, q.Tool, q.Input, q.InputCut, q.Fingerprint); err != nil {
		return nil, wrapID("create sandbox question", q.ID, err)
	}
	return s.GetSandboxQuestion(ctx, q.ID)
}

// GetSandboxQuestion returns one question.
func (s *Store) GetSandboxQuestion(ctx context.Context, id string) (*model.SandboxQuestion, error) {
	q, err := scanSandboxQuestion(s.db.QueryRowContext(ctx,
		`SELECT `+sandboxQuestionColumns+` FROM sandbox_question WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return nil, wrapID("get sandbox question", id, err)
	}
	return q, nil
}

// ListTaskSandboxQuestions returns a task's questions, newest first.
func (s *Store) ListTaskSandboxQuestions(ctx context.Context, taskID string) ([]model.SandboxQuestion, error) {
	return s.querySandboxQuestions(ctx, "list sandbox questions", `task_id = ?`, taskID)
}

// ListRunSandboxQuestions returns a run's questions, newest first.
func (s *Store) ListRunSandboxQuestions(ctx context.Context, runID string) ([]model.SandboxQuestion, error) {
	return s.querySandboxQuestions(ctx, "list sandbox questions", `run_id = ?`, runID)
}

// DecideSandboxQuestion answers a pending question. It reports false when it
// no longer waits, so two answers cannot both win. outcome is what the question
// says while the yes is carried out (SetSandboxQuestionOutcome).
func (s *Store) DecideSandboxQuestion(ctx context.Context, id string, status model.SandboxQuestionStatus, scope, by, outcome string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE sandbox_question
		SET status = ?, scope = ?, decided_by = ?, outcome = ?, decided_at = ? WHERE id = ? AND status = ?`,
		string(status), scope, by, outcome, toMillis(time.Now().UTC()), id, string(model.SandboxQuestionPending))
	if err != nil {
		return false, wrapID("decide sandbox question", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, wrapErr("decide sandbox question", id, err)
}

// SetSandboxQuestionOutcome stores what went wrong after a yes.
func (s *Store) SetSandboxQuestionOutcome(ctx context.Context, id, outcome string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sandbox_question SET outcome = ? WHERE id = ?`, outcome, id)
	return wrapErr("sandbox question outcome", id, err)
}

// MarkSandboxQuestionsTold records that the agent heard the answers.
func (s *Store) MarkSandboxQuestionsTold(ctx context.Context, ids ...string) error {
	return s.markTold(ctx, "sandbox_question", ids)
}

// MarkSecretRequestsTold is MarkSandboxQuestionsTold for consent to secrets.
func (s *Store) MarkSecretRequestsTold(ctx context.Context, ids ...string) error {
	return s.markTold(ctx, "secret_request", ids)
}

func (s *Store) markTold(ctx context.Context, table string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	args := []any{toMillis(time.Now().UTC())}
	for _, id := range ids {
		args = append(args, id)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE `+table+` SET told_at = ? WHERE told_at IS NULL AND id IN (`+
		strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", ")+`)`, args...)
	return wrapNonNil("mark answers told", err)
}

// PendingSandboxQuestions are the questions that wait for a person, per task and
// newest first. One of a run that ended waits for nobody.
func (s *Store) PendingSandboxQuestions(ctx context.Context) (map[string][]model.SandboxQuestion, error) {
	asked, err := s.querySandboxQuestions(ctx, "pending sandbox questions",
		`status = ? AND EXISTS (SELECT 1 FROM run r WHERE r.id = run_id AND r.ended_at IS NULL)`, string(model.SandboxQuestionPending))
	out := map[string][]model.SandboxQuestion{}
	for _, q := range asked {
		out[q.TaskID] = append(out[q.TaskID], q)
	}
	return out, err
}

// UntoldSecretRequests are the decided requests of a run that its agent has
// not heard of, newest first.
func (s *Store) UntoldSecretRequests(ctx context.Context, runID string) ([]model.SecretRequest, error) {
	return s.querySecretRequests(ctx, "untold secret requests", `run_id = ? AND told_at IS NULL AND status IN (?, ?)`,
		runID, string(model.SecretRequestApproved), string(model.SecretRequestDenied))
}

// UntoldAnswerTasks are the tasks with a live run whose agent has not heard an
// answer yet: to a question of its sandbox, or about a secret.
func (s *Store) UntoldAnswerTasks(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT q.task_id FROM sandbox_question q JOIN run r ON r.id = q.run_id AND r.ended_at IS NULL
		WHERE q.told_at IS NULL AND q.status != ?
		UNION
		SELECT q.task_id FROM secret_request q JOIN run r ON r.id = q.run_id AND r.ended_at IS NULL
		WHERE q.told_at IS NULL AND q.status IN (?, ?)`,
		string(model.SandboxQuestionPending), string(model.SecretRequestApproved), string(model.SecretRequestDenied))
	if err != nil {
		return nil, wrap("untold answers", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrap("untold answers", err)
		}
		out = append(out, id)
	}
	return out, wrapNonNil("untold answers", rows.Err())
}
