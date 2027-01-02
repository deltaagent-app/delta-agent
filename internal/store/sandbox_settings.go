package store

import (
	"context"
	"encoding/json"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// SetProjectSandboxSettings replaces a project's own hosts and limits. Like
// the switch (SetProjectSandbox) nothing else writes the column.
func (s *Store) SetProjectSandboxSettings(ctx context.Context, id string, settings model.SandboxSettings) error {
	value, err := encodeSandboxSettings(settings)
	if err != nil {
		return wrapID("set project sandbox settings", id, err)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE project SET sandbox_settings = ?, updated_at = ? WHERE id = ?`,
		value, toMillis(time.Now().UTC()), id)
	if err != nil {
		return wrapID("set project sandbox settings", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return wrapID("set project sandbox settings", id, err)
	} else if n == 0 {
		return wrapID("set project sandbox settings", id, ErrNotFound)
	}
	return nil
}

// SetTaskSandbox stores what a task changes about its project's sandbox, in
// whatever state the task is.
func (s *Store) SetTaskSandbox(ctx context.Context, id string, sandbox *model.TaskSandbox) error {
	value, err := encodeTaskSandbox(sandbox)
	if err != nil {
		return wrapID("set task sandbox", id, err)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE task SET sandbox_settings = ?, updated_at = ? WHERE id = ?`,
		value, toMillis(time.Now().UTC()), id)
	if err != nil {
		return wrapID("set task sandbox", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return wrapID("set task sandbox", id, err)
	} else if n == 0 {
		return wrapID("set task sandbox", id, ErrNotFound)
	}
	return nil
}

func encodeSandboxSettings(settings model.SandboxSettings) (string, error) {
	if settings.IsZero() {
		return "", nil
	}
	b, err := json.Marshal(settings)
	return string(b), err
}

func decodeSandboxSettings(s string) model.SandboxSettings {
	var out model.SandboxSettings
	if s != "" && json.Unmarshal([]byte(s), &out) != nil {
		out = model.SandboxSettings{}
	}
	if out.Hosts == nil {
		out.Hosts = []string{}
	}
	return out
}

func encodeTaskSandbox(t *model.TaskSandbox) (string, error) {
	if t.IsZero() {
		return "", nil
	}
	b, err := json.Marshal(t)
	return string(b), err
}

// decodeTaskSandbox reads what a task changes. One that does not parse could
// have held the task down, so it leaves none of the listed hosts.
func decodeTaskSandbox(s string) *model.TaskSandbox {
	if s == "" {
		return nil
	}
	var out model.TaskSandbox
	if json.Unmarshal([]byte(s), &out) != nil {
		return &model.TaskSandbox{OnlyHosts: &[]string{}}
	}
	return &out
}
