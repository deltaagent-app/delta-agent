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

const webhookDeliveryColumns = `id, COALESCE(project_id, ''), destination, event,
	task_id, COALESCE(run_id, ''), task_title, format, payload, state, attempts,
	max_attempts, last_status, last_error, next_attempt_at,
	COALESCE(redelivery_of, ''), created_at, updated_at, delivered_at`

// WebhookDeliveryFilter narrows ListWebhookDeliveries. Zero values match
// everything; Limit <= 0 means 50.
type WebhookDeliveryFilter struct {
	Destination string
	State       model.WebhookDeliveryState
	TaskID      string
	Limit       int
}

// WebhookAttempt is the outcome of one delivery attempt, or a give-up without
// an attempt (a destination that is no longer configured).
type WebhookAttempt struct {
	ID            string
	State         model.WebhookDeliveryState
	Attempts      int
	LastStatus    int
	LastError     string
	NextAttemptAt *time.Time
	DeliveredAt   *time.Time
	At            time.Time
}

// CreateWebhookDelivery records a delivery before its first attempt. A pending
// row with no next_attempt_at is due at once.
func (s *Store) CreateWebhookDelivery(ctx context.Context, d model.WebhookDelivery) (*model.WebhookDelivery, error) {
	if err := insertWebhookDelivery(ctx, s.db, &d); err != nil {
		if d.ID == "" {
			return nil, wrap("create webhook delivery", err)
		}
		return nil, wrapID("create webhook delivery", d.ID, err)
	}
	return s.GetWebhookDelivery(ctx, d.ID)
}

// insertWebhookDelivery checks d, fills its defaults (an id, pending, due at
// once) and inserts it.
func insertWebhookDelivery(ctx context.Context, db sqlExecer, d *model.WebhookDelivery) error {
	if d.ID == "" {
		id, err := newID("whd")
		if err != nil {
			return err
		}
		d.ID = id
	}
	// task_id is empty for a delivery about no task: the pause event.
	if strings.TrimSpace(d.Destination) == "" || strings.TrimSpace(d.Event) == "" ||
		strings.TrimSpace(d.Format) == "" {
		return errors.New("destination, event and format are required")
	}
	if len(d.Payload) == 0 || !json.Valid(d.Payload) {
		return errors.New("payload must be JSON")
	}
	if d.State == "" {
		d.State = model.WebhookPending
	}
	if !d.State.Valid() {
		return errors.New("unknown state " + string(d.State))
	}
	if d.MaxAttempts <= 0 {
		d.MaxAttempts = 1
	}
	now := time.Now().UTC()
	if d.CreatedAt.IsZero() {
		d.CreatedAt = now
	}
	if d.UpdatedAt.IsZero() {
		d.UpdatedAt = d.CreatedAt
	}
	if d.State == model.WebhookPending && d.NextAttemptAt == nil {
		at := d.CreatedAt
		d.NextAttemptAt = &at
	}
	var lastStatus any
	if d.LastStatus != 0 {
		lastStatus = d.LastStatus
	}
	_, err := db.ExecContext(ctx, `
		INSERT INTO webhook_delivery (id, project_id, destination, event, task_id,
		  run_id, task_title, format, payload, state, attempts, max_attempts,
		  last_status, last_error, next_attempt_at, redelivery_of, created_at,
		  updated_at, delivered_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, nullString(d.ProjectID), d.Destination, d.Event, d.TaskID,
		nullString(d.RunID), d.TaskTitle, d.Format, string(d.Payload), string(d.State),
		d.Attempts, d.MaxAttempts, lastStatus, d.LastError, millisPtr(d.NextAttemptAt),
		nullString(d.RedeliveryOf), toMillis(d.CreatedAt), toMillis(d.UpdatedAt),
		millisPtr(d.DeliveredAt))
	return err
}

// GetWebhookDelivery returns one delivery.
func (s *Store) GetWebhookDelivery(ctx context.Context, id string) (*model.WebhookDelivery, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+webhookDeliveryColumns+` FROM webhook_delivery WHERE id = ?`, id)
	d, err := scanWebhookDelivery(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get webhook delivery", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get webhook delivery", id, err)
	}
	return d, nil
}

// ListWebhookDeliveries returns the newest deliveries first.
func (s *Store) ListWebhookDeliveries(ctx context.Context, f WebhookDeliveryFilter) ([]model.WebhookDelivery, error) {
	var (
		where []string
		args  []any
	)
	if f.Destination != "" {
		where = append(where, "destination = ?")
		args = append(args, f.Destination)
	}
	if f.State != "" {
		where = append(where, "state = ?")
		args = append(args, string(f.State))
	}
	if f.TaskID != "" {
		where = append(where, "task_id = ?")
		args = append(args, f.TaskID)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	query := `SELECT ` + webhookDeliveryColumns + ` FROM webhook_delivery`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY created_at DESC, id DESC LIMIT ?"
	args = append(args, limit)
	return s.queryWebhookDeliveries(ctx, "list webhook deliveries", query, args...)
}

// DueWebhookDeliveries returns pending deliveries whose next attempt is at or
// before now, oldest first.
func (s *Store) DueWebhookDeliveries(ctx context.Context, now time.Time, limit int) ([]model.WebhookDelivery, error) {
	if limit <= 0 {
		limit = 50
	}
	return s.queryWebhookDeliveries(ctx, "due webhook deliveries", `
		SELECT `+webhookDeliveryColumns+` FROM webhook_delivery
		WHERE state = ? AND COALESCE(next_attempt_at, 0) <= ?
		ORDER BY COALESCE(next_attempt_at, 0) ASC, id ASC
		LIMIT ?`, string(model.WebhookPending), toMillis(now), limit)
}

// NextWebhookAttemptAt returns the earliest next_attempt_at of a pending
// delivery that is later than after. ok is false when none is scheduled.
func (s *Store) NextWebhookAttemptAt(ctx context.Context, after time.Time) (time.Time, bool, error) {
	var next sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `
		SELECT MIN(next_attempt_at) FROM webhook_delivery
		WHERE state = ? AND next_attempt_at > ?`,
		string(model.WebhookPending), toMillis(after)).Scan(&next); err != nil {
		return time.Time{}, false, wrap("next webhook attempt", err)
	}
	if !next.Valid {
		return time.Time{}, false, nil
	}
	return fromMillis(next.Int64), true, nil
}

// RecordWebhookAttempt stores an attempt's outcome on a delivery that is
// still pending. It reports false when the row had already settled, so a late
// writer can never overwrite a delivered or failed result.
func (s *Store) RecordWebhookAttempt(ctx context.Context, a WebhookAttempt) (bool, error) {
	if a.ID == "" {
		return false, errors.New("store: record webhook attempt: id is required")
	}
	if !a.State.Valid() {
		return false, errors.New("store: record webhook attempt: unknown state " + string(a.State))
	}
	at := a.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	var lastStatus any
	if a.LastStatus != 0 {
		lastStatus = a.LastStatus
	}
	next := a.NextAttemptAt
	if a.State != model.WebhookPending {
		next = nil
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE webhook_delivery
		SET state = ?, attempts = ?, last_status = ?, last_error = ?,
		    next_attempt_at = ?, delivered_at = ?, updated_at = ?
		WHERE id = ? AND state = ?`,
		string(a.State), a.Attempts, lastStatus, a.LastError, millisPtr(next),
		millisPtr(a.DeliveredAt), toMillis(at), a.ID, string(model.WebhookPending))
	if err != nil {
		return false, wrapID("record webhook attempt", a.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("record webhook attempt", a.ID, err)
	}
	return n == 1, nil
}

// PruneWebhookDeliveries caps the log: it deletes settled deliveries created
// before cutoff and settled deliveries beyond the keep rows inserted last.
// Pending rows are never pruned. It returns how many rows were deleted.
//
// The keep-set is chosen by rowid, the insertion order, never by created_at:
// that is the wall clock, which can step backwards between two deliveries
// (WSL2 time sync steps it back about 0.1 s every 30 s), and ordering by it
// would prune a delivery just inserted in place of an older one.
func (s *Store) PruneWebhookDeliveries(ctx context.Context, cutoff time.Time, keep int) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, wrap("prune webhook deliveries", err)
	}
	defer func() { _ = tx.Rollback() }()
	total := 0
	if !cutoff.IsZero() {
		res, err := tx.ExecContext(ctx, `
			DELETE FROM webhook_delivery WHERE state != ? AND created_at < ?`,
			string(model.WebhookPending), toMillis(cutoff))
		if err != nil {
			return 0, wrap("prune webhook deliveries by age", err)
		}
		n, _ := res.RowsAffected()
		total += int(n)
	}
	if keep > 0 {
		res, err := tx.ExecContext(ctx, `
			DELETE FROM webhook_delivery
			WHERE state != ? AND id NOT IN (
				SELECT id FROM webhook_delivery ORDER BY rowid DESC LIMIT ?)`,
			string(model.WebhookPending), keep)
		if err != nil {
			return 0, wrap("prune webhook deliveries by count", err)
		}
		n, _ := res.RowsAffected()
		total += int(n)
	}
	if err := tx.Commit(); err != nil {
		return 0, wrap("prune webhook deliveries", err)
	}
	return total, nil
}

func (s *Store) queryWebhookDeliveries(ctx context.Context, op, query string, args ...any) ([]model.WebhookDelivery, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap(op, err)
	}
	defer rows.Close()
	out := make([]model.WebhookDelivery, 0)
	for rows.Next() {
		d, err := scanWebhookDelivery(rows)
		if err != nil {
			return nil, wrap(op, err)
		}
		out = append(out, *d)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap(op, err)
	}
	return out, nil
}

func scanWebhookDelivery(sc rowScanner) (*model.WebhookDelivery, error) {
	var (
		d           model.WebhookDelivery
		payload     string
		state       string
		lastStatus  sql.NullInt64
		nextAttempt sql.NullInt64
		createdAt   int64
		updatedAt   int64
		deliveredAt sql.NullInt64
	)
	if err := sc.Scan(&d.ID, &d.ProjectID, &d.Destination, &d.Event, &d.TaskID,
		&d.RunID, &d.TaskTitle, &d.Format, &payload, &state, &d.Attempts,
		&d.MaxAttempts, &lastStatus, &d.LastError, &nextAttempt, &d.RedeliveryOf,
		&createdAt, &updatedAt, &deliveredAt); err != nil {
		return nil, err
	}
	d.Payload = json.RawMessage(payload)
	d.State = model.WebhookDeliveryState(state)
	if lastStatus.Valid {
		d.LastStatus = int(lastStatus.Int64)
	}
	d.NextAttemptAt = timePtrFromNull(nextAttempt)
	d.CreatedAt = fromMillis(createdAt)
	d.UpdatedAt = fromMillis(updatedAt)
	d.DeliveredAt = timePtrFromNull(deliveredAt)
	return &d, nil
}
