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

// Push devices, the VAPID key and held notifications (migration 0058).

const pushDeviceColumns = `id, user_id, endpoint, p256dh, auth, label, origin, events, projects,
	digest, ignore_quiet_hours, created_at, updated_at, last_success_at, last_error, last_error_at`

// ListPushDevices returns every push device, oldest first.
func (s *Store) ListPushDevices(ctx context.Context) ([]model.PushDevice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pushDeviceColumns+` FROM push_device ORDER BY created_at, id`)
	if err != nil {
		return nil, wrap("list push devices", err)
	}
	defer rows.Close()
	out := make([]model.PushDevice, 0)
	for rows.Next() {
		d, err := scanPushDevice(rows)
		if err != nil {
			return nil, wrap("list push devices", err)
		}
		out = append(out, *d)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list push devices", err)
	}
	return out, nil
}

// GetPushDevice returns one push device.
func (s *Store) GetPushDevice(ctx context.Context, id string) (*model.PushDevice, error) {
	d, err := scanPushDevice(s.db.QueryRowContext(ctx,
		`SELECT `+pushDeviceColumns+` FROM push_device WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get push device", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get push device", id, err)
	}
	return d, nil
}

// UpsertPushDevice stores a subscription. A new endpoint is inserted with
// d's id, owner and routing, and reports true; a known endpoint keeps its id
// and creation time and takes d's owner, keys, label, origin and routing.
func (s *Store) UpsertPushDevice(ctx context.Context, d model.PushDevice) (*model.PushDevice, bool, error) {
	if strings.TrimSpace(d.ID) == "" || strings.TrimSpace(d.Endpoint) == "" || d.P256DH == "" || d.Auth == "" {
		return nil, false, errors.New("store: upsert push device: id, endpoint and keys are required")
	}
	events, err := json.Marshal(nonNil(d.Events))
	if err != nil {
		return nil, false, wrap("upsert push device", err)
	}
	projects, err := json.Marshal(nonNil(d.Projects))
	if err != nil {
		return nil, false, wrap("upsert push device", err)
	}
	now := toMillis(time.Now().UTC())
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, wrap("upsert push device", err)
	}
	defer tx.Rollback()
	var existing string
	err = tx.QueryRowContext(ctx, `SELECT id FROM push_device WHERE endpoint = ?`, d.Endpoint).Scan(&existing)
	created := errors.Is(err, sql.ErrNoRows)
	if err != nil && !created {
		return nil, false, wrap("upsert push device", err)
	}
	if created {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO push_device (id, user_id, endpoint, p256dh, auth, label, origin, events, projects,
			  digest, ignore_quiet_hours, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			d.ID, d.UserID, d.Endpoint, d.P256DH, d.Auth, d.Label, d.Origin, string(events), string(projects),
			d.Digest, boolInt(d.IgnoreQuietHours), now, now)
	} else {
		d.ID = existing
		_, err = tx.ExecContext(ctx, `
			UPDATE push_device SET user_id = ?, p256dh = ?, auth = ?, label = ?, origin = ?, events = ?,
			  projects = ?, digest = ?, ignore_quiet_hours = ?, updated_at = ?, last_error = '',
			  last_error_at = NULL
			WHERE id = ?`,
			d.UserID, d.P256DH, d.Auth, d.Label, d.Origin, string(events), string(projects),
			d.Digest, boolInt(d.IgnoreQuietHours), now, d.ID)
	}
	if err != nil {
		return nil, false, wrapID("upsert push device", d.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, wrap("upsert push device", err)
	}
	got, err := s.GetPushDevice(ctx, d.ID)
	return got, created, err
}

// UpdatePushDevice writes a device's label and routing.
func (s *Store) UpdatePushDevice(ctx context.Context, d model.PushDevice) (*model.PushDevice, error) {
	events, err := json.Marshal(nonNil(d.Events))
	if err != nil {
		return nil, wrap("update push device", err)
	}
	projects, err := json.Marshal(nonNil(d.Projects))
	if err != nil {
		return nil, wrap("update push device", err)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE push_device SET label = ?, events = ?, projects = ?, digest = ?, ignore_quiet_hours = ?,
		  updated_at = ?
		WHERE id = ?`,
		d.Label, string(events), string(projects), d.Digest, boolInt(d.IgnoreQuietHours),
		toMillis(time.Now().UTC()), d.ID)
	if err != nil {
		return nil, wrapID("update push device", d.ID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, wrapID("update push device", d.ID, ErrNotFound)
	}
	return s.GetPushDevice(ctx, d.ID)
}

// RecordPushResult notes a device's last push: a success clears the error.
func (s *Store) RecordPushResult(ctx context.Context, id string, at time.Time, errText string) error {
	var err error
	if errText == "" {
		_, err = s.db.ExecContext(ctx,
			`UPDATE push_device SET last_success_at = ?, last_error = '', last_error_at = NULL WHERE id = ?`,
			toMillis(at), id)
	} else {
		_, err = s.db.ExecContext(ctx,
			`UPDATE push_device SET last_error = ?, last_error_at = ? WHERE id = ?`, errText, toMillis(at), id)
	}
	if err != nil {
		return wrapID("record push result", id, err)
	}
	return nil
}

// DeletePushDevice removes a device and anything held for it. It reports
// whether the device existed.
func (s *Store) DeletePushDevice(ctx context.Context, id string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, wrap("delete push device", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM push_device WHERE id = ?`, id)
	if err != nil {
		return false, wrapID("delete push device", id, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM notification_hold WHERE channel = ?`, id); err != nil {
		return false, wrapID("delete push device", id, err)
	}
	if err := tx.Commit(); err != nil {
		return false, wrap("delete push device", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func scanPushDevice(sc rowScanner) (*model.PushDevice, error) {
	var (
		d                        model.PushDevice
		events, projects         string
		ignoreQuiet              int
		created, updated         int64
		lastSuccess, lastErrorAt sql.NullInt64
	)
	if err := sc.Scan(&d.ID, &d.UserID, &d.Endpoint, &d.P256DH, &d.Auth, &d.Label, &d.Origin, &events, &projects,
		&d.Digest, &ignoreQuiet, &created, &updated, &lastSuccess, &d.LastError, &lastErrorAt); err != nil {
		return nil, err
	}
	d.Events = decodeStringList(events)
	d.Projects = decodeStringList(projects)
	d.IgnoreQuietHours = ignoreQuiet != 0
	d.CreatedAt, d.UpdatedAt = fromMillis(created), fromMillis(updated)
	d.LastSuccessAt, d.LastErrorAt = timePtrFromNull(lastSuccess), timePtrFromNull(lastErrorAt)
	return &d, nil
}

func decodeStringList(raw string) []string {
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []string{}
	}
	return out
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// GetPushKey returns the VAPID key, or ErrNotFound before one is stored.
func (s *Store) GetPushKey(ctx context.Context) (*model.PushKey, error) {
	var (
		k       model.PushKey
		created int64
	)
	err := s.db.QueryRowContext(ctx, `SELECT private_key, public_key, created_at FROM push_key WHERE id = 1`).
		Scan(&k.PrivateKey, &k.PublicKey, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrap("get push key", ErrNotFound)
	}
	if err != nil {
		return nil, wrap("get push key", err)
	}
	k.CreatedAt = fromMillis(created)
	return &k, nil
}

// EnsurePushKey stores k unless a key exists, and returns the stored key: the
// first writer wins, so two callers never end up with different keys.
func (s *Store) EnsurePushKey(ctx context.Context, k model.PushKey) (*model.PushKey, error) {
	if k.CreatedAt.IsZero() {
		k.CreatedAt = time.Now().UTC()
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO push_key (id, private_key, public_key, created_at) VALUES (1, ?, ?, ?)
		ON CONFLICT(id) DO NOTHING`, k.PrivateKey, k.PublicKey, toMillis(k.CreatedAt)); err != nil {
		return nil, wrap("ensure push key", err)
	}
	return s.GetPushKey(ctx)
}

// HoldNotification stores one held notification.
func (s *Store) HoldNotification(ctx context.Context, h model.NotificationHold) error {
	if h.ID == "" {
		id, err := newID("nho")
		if err != nil {
			return wrap("hold notification", err)
		}
		h.ID = id
	}
	if strings.TrimSpace(h.Channel) == "" || strings.TrimSpace(h.Event) == "" || h.Reason == "" {
		return errors.New("store: hold notification: channel, event and reason are required")
	}
	if h.CreatedAt.IsZero() {
		h.CreatedAt = time.Now().UTC()
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO notification_hold (id, channel, project_id, event, task_id, run_id, title, summary,
		  path, reason, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		h.ID, h.Channel, nullString(h.ProjectID), h.Event, h.TaskID, h.RunID, h.Title, h.Summary,
		h.Path, h.Reason, toMillis(h.CreatedAt)); err != nil {
		return wrapID("hold notification", h.ID, err)
	}
	return nil
}

// HeldChannels sums up what is held, per channel, oldest first.
func (s *Store) HeldChannels(ctx context.Context) ([]model.HeldChannel, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT channel, COUNT(*), MIN(created_at), MAX(reason = ?)
		FROM notification_hold GROUP BY channel ORDER BY MIN(created_at), channel`, model.HoldQuietHours)
	if err != nil {
		return nil, wrap("held channels", err)
	}
	defer rows.Close()
	out := make([]model.HeldChannel, 0)
	for rows.Next() {
		var (
			c      model.HeldChannel
			oldest int64
			quiet  int
		)
		if err := rows.Scan(&c.Channel, &c.Count, &oldest, &quiet); err != nil {
			return nil, wrap("held channels", err)
		}
		c.Oldest, c.Quiet = fromMillis(oldest), quiet != 0
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("held channels", err)
	}
	return out, nil
}

// ListHolds returns a channel's held notifications, oldest first.
func (s *Store) ListHolds(ctx context.Context, channel string) ([]model.NotificationHold, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, channel, COALESCE(project_id, ''), event, task_id, run_id, title, summary, path,
		  reason, created_at
		FROM notification_hold WHERE channel = ? ORDER BY created_at, rowid`, channel)
	if err != nil {
		return nil, wrap("list holds", err)
	}
	defer rows.Close()
	out := make([]model.NotificationHold, 0)
	for rows.Next() {
		var (
			h       model.NotificationHold
			created int64
		)
		if err := rows.Scan(&h.ID, &h.Channel, &h.ProjectID, &h.Event, &h.TaskID, &h.RunID, &h.Title,
			&h.Summary, &h.Path, &h.Reason, &created); err != nil {
			return nil, wrap("list holds", err)
		}
		h.CreatedAt = fromMillis(created)
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list holds", err)
	}
	return out, nil
}

// ReleaseHolds records the digest delivery that replaces the given holds and
// deletes them, in one transaction, so a digest is neither lost nor sent
// twice. A nil delivery only deletes them (a channel that is gone).
func (s *Store) ReleaseHolds(ctx context.Context, ids []string, d *model.WebhookDelivery) (*model.WebhookDelivery, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrap("release holds", err)
	}
	defer tx.Rollback()
	if d != nil {
		if err := insertWebhookDelivery(ctx, tx, d); err != nil {
			return nil, wrapID("release holds", d.ID, err)
		}
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `DELETE FROM notification_hold WHERE id = ?`, id); err != nil {
			return nil, wrapID("release holds", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, wrap("release holds", err)
	}
	if d == nil {
		return nil, nil
	}
	return s.GetWebhookDelivery(ctx, d.ID)
}

// DeleteHoldsExcept removes the holds of every channel not in keep: a
// destination or device that is gone holds nothing. It returns how many rows
// it deleted.
func (s *Store) DeleteHoldsExcept(ctx context.Context, keep []string) (int, error) {
	query := `DELETE FROM notification_hold`
	args := make([]any, 0, len(keep))
	if len(keep) > 0 {
		query += ` WHERE channel NOT IN (?` + strings.Repeat(`, ?`, len(keep)-1) + `)`
		for _, c := range keep {
			args = append(args, c)
		}
	}
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, wrap("delete holds", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
