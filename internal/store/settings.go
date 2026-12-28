package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// SettingsChangedEvent is the timeline type of a runtime settings change. The
// event has no task: settings are instance-wide.
const SettingsChangedEvent = "settings.changed"

// ListSettingOverrides returns every stored runtime setting, by key.
func (s *Store) ListSettingOverrides(ctx context.Context) ([]model.SettingOverride, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT key, value, updated_at FROM setting_override ORDER BY key`)
	if err != nil {
		return nil, wrap("list setting overrides", err)
	}
	defer rows.Close()
	out := make([]model.SettingOverride, 0)
	for rows.Next() {
		var (
			o       model.SettingOverride
			value   string
			updated int64
		)
		if err := rows.Scan(&o.Key, &value, &updated); err != nil {
			return nil, wrap("list setting overrides", err)
		}
		o.Value = json.RawMessage(value)
		o.UpdatedAt = fromMillis(updated)
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list setting overrides", err)
	}
	return out, nil
}

// SettingsChange is one atomic settings write: the overrides to store, the
// keys to reset to the file value, and the audit events that describe it.
type SettingsChange struct {
	Set    []model.SettingOverride
	Delete []string
	Events []model.TimelineEvent
}

// ApplySettingsChange stores and deletes overrides and appends their audit
// events in one transaction, so a change is never recorded without being
// applied or the other way round.
func (s *Store) ApplySettingsChange(ctx context.Context, ch SettingsChange) error {
	for _, o := range ch.Set {
		if strings.TrimSpace(o.Key) == "" {
			return errors.New("store: apply settings change: key is required")
		}
		if !json.Valid(o.Value) {
			return fmt.Errorf("store: apply settings change: %s: value must be JSON", o.Key)
		}
	}
	for _, e := range ch.Events {
		if e.Type == "" {
			return errors.New("store: apply settings change: event type is required")
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("apply settings change", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	for _, o := range ch.Set {
		at := o.UpdatedAt
		if at.IsZero() {
			at = now
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO setting_override (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			o.Key, string(o.Value), toMillis(at)); err != nil {
			return wrapID("store setting override", o.Key, err)
		}
	}
	for _, key := range ch.Delete {
		if _, err := tx.ExecContext(ctx, `DELETE FROM setting_override WHERE key = ?`, key); err != nil {
			return wrapID("delete setting override", key, err)
		}
	}
	for _, e := range ch.Events {
		if e.CreatedAt.IsZero() {
			e.CreatedAt = now
		}
		if err := insertEvent(ctx, tx, e); err != nil {
			return fmt.Errorf("store: apply settings change: append %q: %w", e.Type, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return wrap("apply settings change", err)
	}
	return nil
}

// ListSettingsEvents returns the most recent settings changes, newest first,
// with the pauses, resumes, stop-alls and sensitive agent actions among them. A non-positive limit
// means 20.
func (s *Store) ListSettingsEvents(ctx context.Context, limit int) ([]model.TimelineEvent, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+eventColumns+` FROM event
		WHERE task_id IS NULL AND type IN (?, ?, ?, ?, ?, ?, ?, ?) ORDER BY id DESC LIMIT ?`,
		SettingsChangedEvent, PausedEvent, ResumedEvent, StoppedAllEvent,
		ActionProposedEvent, ActionAcceptedEvent, ActionRejectedEvent, ActionFailedEvent, limit)
	if err != nil {
		return nil, wrap("list settings events", err)
	}
	defer rows.Close()
	events := make([]model.TimelineEvent, 0)
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, wrap("list settings events", err)
		}
		events = append(events, *e)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list settings events", err)
	}
	return events, nil
}
