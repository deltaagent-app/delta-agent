package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const testTriggerHash = "4b227777d4dd1fc61c6f884f48641d02b4d121d3fd328cb08b5531fcacdabf8a"

func mustCreateTrigger(t *testing.T, s *Store, trg model.Trigger) *model.Trigger {
	t.Helper()
	if trg.SecretHash == "" {
		trg.SecretHash = testTriggerHash
	}
	created, err := s.CreateTrigger(context.Background(), trg)
	if err != nil {
		t.Fatalf("CreateTrigger: %v", err)
	}
	return created
}

func TestTriggerCRUDAndNarrowUpdates(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	if _, err := s.CreateTrigger(ctx, model.Trigger{Name: "x", Prompt: "p"}); err == nil {
		t.Fatal("CreateTrigger without a secret hash succeeded")
	}
	if _, err := s.CreateTrigger(ctx, model.Trigger{Name: " ", Prompt: "p", SecretHash: testTriggerHash}); err == nil {
		t.Fatal("CreateTrigger without a name succeeded")
	}

	a := mustCreateTrigger(t, s, model.Trigger{
		ProjectID: "prj_a", Name: "Zeta", Prompt: "p1", AgentKind: "claude",
		AgentModel: "opus", Worktree: true, Enabled: true, MinIntervalSeconds: 60,
	})
	if !strings.HasPrefix(a.ID, "trg_") || a.FireCount != 0 || a.LastFiredAt != nil {
		t.Fatalf("created trigger = %+v", a)
	}
	b := mustCreateTrigger(t, s, model.Trigger{ProjectID: "prj_a", Name: "Alpha", Prompt: "p2"})
	mustCreateTrigger(t, s, model.Trigger{ProjectID: "prj_b", Name: "Other", Prompt: "p3"})

	list, err := s.ListTriggers(ctx, "prj_a")
	if err != nil || len(list) != 2 || list[0].ID != b.ID || list[1].ID != a.ID {
		t.Fatalf("ListTriggers(prj_a) = %+v, %v", list, err)
	}
	all, err := s.ListTriggers(ctx, "")
	if err != nil || len(all) != 3 {
		t.Fatalf("ListTriggers(all) = %d, %v", len(all), err)
	}

	fired := testBase.Add(time.Hour)
	if err := s.RecordTriggerFire(ctx, a.ID, fired, "tsk_1", "key-1", fired.Add(-24*time.Hour)); err != nil {
		t.Fatalf("RecordTriggerFire: %v", err)
	}

	// A configuration update keeps the secret and the fire state.
	a.Name = "Zeta renamed"
	a.Enabled = false
	a.SkipWhileActive = false
	a.MinIntervalSeconds = 0
	a.SecretHash = "ignored"
	a.FireCount = 99
	updated, err := s.UpdateTrigger(ctx, *a)
	if err != nil {
		t.Fatalf("UpdateTrigger: %v", err)
	}
	if updated.Name != "Zeta renamed" || updated.Enabled || updated.SkipWhileActive ||
		updated.MinIntervalSeconds != 0 || updated.SecretHash != testTriggerHash ||
		updated.FireCount != 1 || updated.LastTaskID != "tsk_1" {
		t.Fatalf("updated trigger = %+v", updated)
	}
	assertTimePtr(t, "LastFiredAt", &fired, updated.LastFiredAt)

	if err := s.SetTriggerSecret(ctx, a.ID, "newhash"); err != nil {
		t.Fatalf("SetTriggerSecret: %v", err)
	}
	if got, _ := s.GetTrigger(ctx, a.ID); got.SecretHash != "newhash" || got.FireCount != 1 {
		t.Fatalf("after rotate = %+v", got)
	}
	if err := s.SetTriggerSecret(ctx, "trg_missing", "h"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetTriggerSecret(missing) = %v", err)
	}
	if _, err := s.UpdateTrigger(ctx, model.Trigger{ID: "trg_missing", Name: "n", Prompt: "p"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateTrigger(missing) = %v", err)
	}
}

func TestTriggerIdempotencyKeys(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	trg := mustCreateTrigger(t, s, model.Trigger{ProjectID: "prj_a", Name: "Hook", Prompt: "p"})
	other := mustCreateTrigger(t, s, model.Trigger{ProjectID: "prj_a", Name: "Other", Prompt: "p"})

	first := testBase
	if err := s.RecordTriggerFire(ctx, trg.ID, first, "tsk_first", "build-42", first.Add(-24*time.Hour)); err != nil {
		t.Fatalf("RecordTriggerFire: %v", err)
	}
	if got, err := s.TriggerFireByKey(ctx, trg.ID, "build-42", first.Add(-time.Minute)); err != nil || got != "tsk_first" {
		t.Fatalf("TriggerFireByKey = %q, %v", got, err)
	}
	// Keys are scoped to their trigger, and expire with the window.
	if got, _ := s.TriggerFireByKey(ctx, other.ID, "build-42", first.Add(-time.Minute)); got != "" {
		t.Fatalf("key leaked to another trigger: %q", got)
	}
	if got, _ := s.TriggerFireByKey(ctx, trg.ID, "build-42", first.Add(time.Minute)); got != "" {
		t.Fatalf("expired key still matched: %q", got)
	}
	// A fire without a key still counts but stores no key.
	later := first.Add(25 * time.Hour)
	if err := s.RecordTriggerFire(ctx, trg.ID, later, "tsk_second", "", later.Add(-24*time.Hour)); err != nil {
		t.Fatalf("RecordTriggerFire without key: %v", err)
	}
	var rows int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_trigger_fire`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("expired key was not pruned: %d rows", rows)
	}
	// The same key after expiry is accepted again.
	if err := s.RecordTriggerFire(ctx, trg.ID, later, "tsk_third", "build-42", later.Add(-24*time.Hour)); err != nil {
		t.Fatalf("reuse expired key: %v", err)
	}
	got, _ := s.GetTrigger(ctx, trg.ID)
	if got.FireCount != 3 || got.LastTaskID != "tsk_third" {
		t.Fatalf("fire state = %+v", got)
	}

	if err := s.DeleteTrigger(ctx, trg.ID); err != nil {
		t.Fatalf("DeleteTrigger: %v", err)
	}
	if _, err := s.GetTrigger(ctx, trg.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetTrigger after delete = %v", err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_trigger_fire`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("delete left %d idempotency rows", rows)
	}
	if err := s.DeleteTrigger(ctx, trg.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteTrigger twice = %v", err)
	}
	if err := s.RecordTriggerFire(ctx, trg.ID, later, "tsk_x", "", later); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RecordTriggerFire(deleted) = %v", err)
	}
}

func TestTaskTriggerIDIsImmutable(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	task := model.Task{
		ID: "tsk_trg", Title: "t", Prompt: "p", RepoPath: "/repo", AgentKind: "claude",
		Status: model.TaskQueued, TriggerID: "trg_1", CreatedAt: testBase, UpdatedAt: testBase,
	}
	if err := s.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	task.TriggerID = ""
	task.Title = "renamed"
	if err := s.UpdateTask(ctx, task); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	got, err := s.GetTask(ctx, task.ID)
	if err != nil || got.TriggerID != "trg_1" || got.Title != "renamed" {
		t.Fatalf("task after update = %+v, %v", got, err)
	}
	list, err := s.ListTasks(ctx, TaskFilter{})
	if err != nil || len(list) != 1 || list[0].TriggerID != "trg_1" {
		t.Fatalf("ListTasks trigger_id = %+v, %v", list, err)
	}
}

func TestExportIncludesTriggersWithoutSecret(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	mustCreateTrigger(t, s, model.Trigger{ID: "trg_export", ProjectID: "prj_a", Name: "Hook", Prompt: "p"})
	doc, err := s.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(doc.Triggers) != 1 || doc.Triggers[0].ID != "trg_export" {
		t.Fatalf("export triggers = %+v", doc.Triggers)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), testTriggerHash) || strings.Contains(string(raw), "secret") {
		t.Fatal("export contains the trigger secret hash")
	}
}

func TestDeleteProjectRemovesTriggers(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	project, err := s.CreateProject(ctx, model.Project{Name: "P", Path: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	trg := mustCreateTrigger(t, s, model.Trigger{ProjectID: project.ID, Name: "Hook", Prompt: "p"})
	keep := mustCreateTrigger(t, s, model.Trigger{ProjectID: "prj_other", Name: "Keep", Prompt: "p"})
	if err := s.RecordTriggerFire(ctx, trg.ID, time.Now().UTC(), "tsk_gone", "k", time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("RecordTriggerFire: %v", err)
	}
	if err := s.DeleteProject(ctx, project.ID); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if _, err := s.GetTrigger(ctx, trg.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("project trigger survived: %v", err)
	}
	if _, err := s.GetTrigger(ctx, keep.ID); err != nil {
		t.Fatalf("other project's trigger removed: %v", err)
	}
	var rows int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_trigger_fire`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("project delete left %d idempotency rows", rows)
	}
}
