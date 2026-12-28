package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// TestMigration0025UpgradesExistingDatabase builds a database with every
// migration before 0025, reopens it through Open and checks that the override
// table exists and starts empty, that a change stores its overrides and its
// task-less audit event together, and that both survive a reopen.
func TestMigration0025UpgradesExistingDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre-settings.db")

	db := openSchema(t, path, 24)
	if err := db.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open after upgrade: %v", err)
	}
	list, err := s.ListSettingOverrides(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("overrides after upgrade = %v %v", list, err)
	}
	if err := s.ApplySettingsChange(ctx, SettingsChange{
		Set: []model.SettingOverride{
			{Key: "queue.max_concurrent", Value: json.RawMessage(`6`), UpdatedAt: testBase},
			{Key: "notifications.webhooks.ops", Value: json.RawMessage(`{"removed":true}`), UpdatedAt: testBase},
		},
		Events: []model.TimelineEvent{{
			Type:      SettingsChangedEvent,
			Payload:   map[string]any{"key": "queue.max_concurrent", "from": 4, "to": 6},
			CreatedAt: testBase,
		}},
	}); err != nil {
		t.Fatalf("ApplySettingsChange: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if err := reopened.migrate(ctx); err != nil {
		t.Fatalf("migrate after reopen: %v", err)
	}
	list, err = reopened.ListSettingOverrides(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("overrides after reopen = %+v %v", list, err)
	}
	if list[0].Key != "notifications.webhooks.ops" || string(list[0].Value) != `{"removed":true}` ||
		list[1].Key != "queue.max_concurrent" || string(list[1].Value) != `6` ||
		!list[1].UpdatedAt.Equal(testBase) {
		t.Fatalf("overrides = %+v", list)
	}
	events, err := reopened.ListSettingsEvents(ctx, 0)
	if err != nil || len(events) != 1 || events[0].TaskID != "" ||
		events[0].Payload["key"] != "queue.max_concurrent" {
		t.Fatalf("settings events = %+v %v", events, err)
	}
}

func TestApplySettingsChangeUpsertsDeletesAndRollsBack(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	if err := s.ApplySettingsChange(ctx, SettingsChange{Set: []model.SettingOverride{
		{Key: "queue.max_per_repo", Value: json.RawMessage(`3`)},
		{Key: "git.worktrees", Value: json.RawMessage(`true`)},
	}}); err != nil {
		t.Fatalf("first change: %v", err)
	}
	if err := s.ApplySettingsChange(ctx, SettingsChange{
		Set:    []model.SettingOverride{{Key: "queue.max_per_repo", Value: json.RawMessage(`5`)}},
		Delete: []string{"git.worktrees"},
	}); err != nil {
		t.Fatalf("second change: %v", err)
	}
	list, err := s.ListSettingOverrides(ctx)
	if err != nil || len(list) != 1 || list[0].Key != "queue.max_per_repo" || string(list[0].Value) != "5" {
		t.Fatalf("overrides = %+v %v", list, err)
	}

	// Invalid JSON is refused before anything is written.
	if err := s.ApplySettingsChange(ctx, SettingsChange{
		Set:    []model.SettingOverride{{Key: "ui.notifications", Value: json.RawMessage(`{`)}},
		Delete: []string{"queue.max_per_repo"},
	}); err == nil {
		t.Fatal("invalid JSON was accepted")
	}
	list, _ = s.ListSettingOverrides(ctx)
	if len(list) != 1 {
		t.Fatalf("a refused change wrote rows: %+v", list)
	}

	// Task timelines never list settings events, and settings history never
	// lists task events.
	if err := s.AppendEvent(ctx, model.TimelineEvent{TaskID: "tsk_x", Type: SettingsChangedEvent}); err != nil {
		t.Fatal(err)
	}
	events, err := s.ListSettingsEvents(ctx, 10)
	if err != nil || len(events) != 0 {
		t.Fatalf("settings events = %+v %v", events, err)
	}
}
