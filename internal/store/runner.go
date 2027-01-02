package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// ErrRunnerInUse reports a runner that live tasks still run on.
var ErrRunnerInUse = errors.New("runner has live tasks")

// RunnerRecord is one remote runner as stored. The token is kept only as its
// SHA-256.
type RunnerRecord struct {
	ID            string
	Name          string
	TokenSHA256   string
	MaxConcurrent int
	// Labels are the words a runner pool asks for, lowercase and sorted.
	Labels []string
	// OwnMachine: the runner is a machine of the person whose Claude account
	// is stored here, so it may get a stored token.
	OwnMachine bool
	Hostname   string
	OS         string
	Version    string
	Backend    string
	Agents     []string
	LastSeenAt time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

const runnerColumns = `id, name, token_sha256, max_concurrent, hostname, os, version,
	backend, agents, last_seen_at, created_at, updated_at, labels, own_machine`

func scanRunner(row rowScanner) (*RunnerRecord, error) {
	var (
		r                      RunnerRecord
		agents, labels         string
		seen, created, updated int64
	)
	if err := row.Scan(&r.ID, &r.Name, &r.TokenSHA256, &r.MaxConcurrent, &r.Hostname, &r.OS,
		&r.Version, &r.Backend, &agents, &seen, &created, &updated, &labels, &r.OwnMachine); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(agents), &r.Agents)
	_ = json.Unmarshal([]byte(labels), &r.Labels)
	r.Labels = nonNilStrings(r.Labels)
	if seen > 0 {
		r.LastSeenAt = fromMillis(seen)
	}
	r.CreatedAt = fromMillis(created)
	r.UpdatedAt = fromMillis(updated)
	return &r, nil
}

// CreateRunner inserts a runner. A missing id is generated; a taken name is
// ErrDuplicate.
func (s *Store) CreateRunner(ctx context.Context, r RunnerRecord) (*RunnerRecord, error) {
	if r.ID == "" {
		id, err := newID("rnr")
		if err != nil {
			return nil, wrap("create runner", err)
		}
		r.ID = id
	}
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" || r.TokenSHA256 == "" {
		return nil, errors.New("store: create runner: name and token are required")
	}
	now := time.Now().UTC()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	r.UpdatedAt = r.CreatedAt
	agents, _ := json.Marshal(nonNilStrings(r.Agents))
	labels, _ := json.Marshal(nonNilStrings(r.Labels))
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO runner (id, name, token_sha256, max_concurrent, hostname, os, version,
		                    backend, agents, last_seen_at, created_at, updated_at, labels, own_machine)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Name, r.TokenSHA256, r.MaxConcurrent, r.Hostname, r.OS, r.Version,
		r.Backend, string(agents), millisOrZero(r.LastSeenAt), toMillis(r.CreatedAt), toMillis(r.UpdatedAt),
		string(labels), r.OwnMachine)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("store: create runner %q: %w", r.Name, ErrDuplicate)
		}
		return nil, wrapID("create runner", r.ID, err)
	}
	return s.GetRunner(ctx, r.ID)
}

// GetRunner returns one runner, or ErrNotFound.
func (s *Store) GetRunner(ctx context.Context, id string) (*RunnerRecord, error) {
	r, err := scanRunner(s.db.QueryRowContext(ctx, `SELECT `+runnerColumns+` FROM runner WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get runner", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get runner", id, err)
	}
	return r, nil
}

// RunnerByTokenHash returns the runner whose token hashes to sum, or
// ErrNotFound.
func (s *Store) RunnerByTokenHash(ctx context.Context, sum string) (*RunnerRecord, error) {
	if sum == "" {
		return nil, wrap("runner by token", ErrNotFound)
	}
	r, err := scanRunner(s.db.QueryRowContext(ctx, `SELECT `+runnerColumns+` FROM runner WHERE token_sha256 = ?`, sum))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrap("runner by token", ErrNotFound)
	}
	if err != nil {
		return nil, wrap("runner by token", err)
	}
	return r, nil
}

// ListRunners returns every runner by name.
func (s *Store) ListRunners(ctx context.Context) ([]RunnerRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+runnerColumns+` FROM runner ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, wrap("list runners", err)
	}
	defer rows.Close()
	out := make([]RunnerRecord, 0)
	for rows.Next() {
		r, err := scanRunner(rows)
		if err != nil {
			return nil, wrap("list runners", err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list runners", err)
	}
	return out, nil
}

// UpdateRunner changes a runner's name, queue limit, labels and whether it is
// the person's own machine. A taken name is ErrDuplicate.
func (s *Store) UpdateRunner(ctx context.Context, id, name string, maxConcurrent int, labels []string, ownMachine bool) (*RunnerRecord, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("store: update runner: name is required")
	}
	data, _ := json.Marshal(nonNilStrings(labels))
	res, err := s.db.ExecContext(ctx,
		`UPDATE runner SET name = ?, max_concurrent = ?, labels = ?, own_machine = ?, updated_at = ? WHERE id = ?`,
		name, maxConcurrent, string(data), ownMachine, toMillis(time.Now().UTC()), id)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("store: update runner %q: %w", name, ErrDuplicate)
		}
		return nil, wrapID("update runner", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, wrapID("update runner", id, ErrNotFound)
	}
	return s.GetRunner(ctx, id)
}

// SetRunnerToken replaces a runner's token hash: the old token stops
// working at once.
func (s *Store) SetRunnerToken(ctx context.Context, id, sum string) error {
	if sum == "" {
		return errors.New("store: set runner token: token is required")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE runner SET token_sha256 = ?, updated_at = ? WHERE id = ?`, sum, toMillis(time.Now().UTC()), id)
	if err != nil {
		return wrapID("set runner token", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return wrapID("set runner token", id, ErrNotFound)
	}
	return nil
}

// RecordRunnerSeen stores what a runner said about itself when it
// connected, and when.
func (s *Store) RecordRunnerSeen(ctx context.Context, id, hostname, osName, version, backend string, agents []string, at time.Time) error {
	data, _ := json.Marshal(nonNilStrings(agents))
	_, err := s.db.ExecContext(ctx, `
		UPDATE runner SET hostname = ?, os = ?, version = ?, backend = ?, agents = ?, last_seen_at = ?
		WHERE id = ?`, hostname, osName, version, backend, string(data), toMillis(at), id)
	if err != nil {
		return wrapID("record runner seen", id, err)
	}
	return nil
}

// TouchRunner moves a connected runner's last_seen_at.
func (s *Store) TouchRunner(ctx context.Context, id string, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE runner SET last_seen_at = ? WHERE id = ?`, toMillis(at), id); err != nil {
		return wrapID("touch runner", id, err)
	}
	return nil
}

// DeleteRunner removes a runner. It refuses while a task that has not ended
// runs on it (ErrRunnerInUse); projects that named it go back to this
// machine. Ended tasks keep the id as history.
func (s *Store) DeleteRunner(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("delete runner", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	var live int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM task
		WHERE runner_id = ? AND status NOT IN (?, ?, ?)`,
		id, string(model.TaskDone), string(model.TaskFailed), string(model.TaskStopped)).Scan(&live); err != nil {
		return wrapID("delete runner", id, err)
	}
	if live > 0 {
		return wrapID("delete runner", id, ErrRunnerInUse)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM runner WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete runner", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return wrapID("delete runner", id, ErrNotFound)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE project SET runner_id = '', runner_path = '' WHERE runner_id = ?`, id); err != nil {
		return wrapID("delete runner", id, err)
	}
	if err := tx.Commit(); err != nil {
		return wrapID("delete runner", id, err)
	}
	return nil
}

// ActiveRunnerRuns returns the runs that have not ended on one runner.
func (s *Store) ActiveRunnerRuns(ctx context.Context, runnerID string) ([]model.Run, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+runColumns+` FROM run WHERE runner_id = ? AND status <> ? ORDER BY started_at, id`,
		runnerID, string(model.RunEnded))
	if err != nil {
		return nil, wrap("active runner runs", err)
	}
	defer rows.Close()
	out := make([]model.Run, 0)
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, wrap("active runner runs", err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("active runner runs", err)
	}
	return out, nil
}

// CountSlotRunsByMachine counts the runs that hold a queue slot (as
// CountSlotRunsByRepo does) per machine and repository: the outer key is the
// task's runner id, "" for this machine.
func (s *Store) CountSlotRunsByMachine(ctx context.Context) (map[string]map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.runner_id, t.repo_path, COUNT(*)
		FROM run r
		JOIN task t ON t.id = r.task_id
		WHERE r.status <> ? AND t.status IN (?, ?, ?)
		GROUP BY t.runner_id, t.repo_path`,
		string(model.RunEnded), string(model.TaskStarting), string(model.TaskRunning), string(model.TaskNeedsInput))
	if err != nil {
		return nil, wrap("count slot runs by machine", err)
	}
	defer rows.Close()
	out := make(map[string]map[string]int)
	for rows.Next() {
		var (
			runner, repo string
			n            int
		)
		if err := rows.Scan(&runner, &repo, &n); err != nil {
			return nil, wrap("count slot runs by machine", err)
		}
		if out[runner] == nil {
			out[runner] = make(map[string]int)
		}
		out[runner][repo] += n
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("count slot runs by machine", err)
	}
	return out, nil
}

func millisOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return toMillis(t)
}

// CountLiveTasksByRunner counts the tasks on each runner that have not
// ended (done, failed or stopped).
func (s *Store) CountLiveTasksByRunner(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT runner_id, COUNT(*) FROM task
		WHERE runner_id <> '' AND status NOT IN (?, ?, ?)
		GROUP BY runner_id`,
		string(model.TaskDone), string(model.TaskFailed), string(model.TaskStopped))
	if err != nil {
		return nil, wrap("count live tasks by runner", err)
	}
	defer rows.Close()
	out := make(map[string]int)
	for rows.Next() {
		var (
			id string
			n  int
		)
		if err := rows.Scan(&id, &n); err != nil {
			return nil, wrap("count live tasks by runner", err)
		}
		out[id] = n
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("count live tasks by runner", err)
	}
	return out, nil
}
