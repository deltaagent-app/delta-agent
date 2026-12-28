package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestRubricCRUDAndChecks(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	rubric, err := st.CreateRubric(ctx, model.Rubric{
		Name:        "Release ready",
		Description: "What a shippable change looks like",
		Criteria:    []string{"Tests pass", "Docs updated", "No TODO left"},
	})
	if err != nil {
		t.Fatalf("CreateRubric: %v", err)
	}
	if rubric.ID == "" || len(rubric.Criteria) != 3 || rubric.Criteria[2] != "No TODO left" {
		t.Fatalf("rubric = %+v", rubric)
	}

	got, err := st.GetRubric(ctx, rubric.ID)
	if err != nil {
		t.Fatalf("GetRubric: %v", err)
	}
	if got.Name != "Release ready" || len(got.Criteria) != 3 {
		t.Fatalf("fetched rubric = %+v", got)
	}

	archived, err := st.UpdateRubric(ctx, model.Rubric{
		ID: rubric.ID, Name: "Release ready", Criteria: []string{"Tests pass"},
		Archived: true,
	})
	if err != nil {
		t.Fatalf("UpdateRubric: %v", err)
	}
	if !archived.Archived || len(archived.Criteria) != 1 {
		t.Fatalf("updated rubric = %+v", archived)
	}

	active, err := st.ListRubrics(ctx, RubricFilter{})
	if err != nil {
		t.Fatalf("ListRubrics: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("archived rubric listed as active: %+v", active)
	}
	all, err := st.ListRubrics(ctx, RubricFilter{IncludeArchived: true})
	if err != nil || len(all) != 1 {
		t.Fatalf("ListRubrics include archived = %v, %v", all, err)
	}

	task := model.Task{
		ID: "tsk_rubric", Title: "Ship it", Prompt: "ship", RepoPath: "/tmp/repo",
		AgentKind: "claude", Status: model.TaskQueued, CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(), RubricID: rubric.ID,
		Rubric: []string{"Tests pass", "Docs updated"},
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	loaded, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if loaded.RubricID != rubric.ID || len(loaded.Rubric) != 2 || loaded.Rubric[1] != "Docs updated" {
		t.Fatalf("task rubric = %+v", loaded)
	}

	if err := st.SetRubricCheck(ctx, task.ID, 0, model.RubricStatePass, "go test ./..."); err != nil {
		t.Fatalf("SetRubricCheck: %v", err)
	}
	if err := st.SetRubricCheck(ctx, task.ID, 1, model.RubricStateOpen, ""); err != nil {
		t.Fatalf("SetRubricCheck open: %v", err)
	}
	checks, err := st.ListRubricChecks(ctx, task.ID)
	if err != nil {
		t.Fatalf("ListRubricChecks: %v", err)
	}
	if len(checks) != 2 || checks[0].State != model.RubricStatePass ||
		checks[0].Note != "go test ./..." || checks[1].State != model.RubricStateOpen {
		t.Fatalf("checks = %+v", checks)
	}
	if checks[0].UpdatedAt == nil {
		t.Fatal("check has no timestamp")
	}

	if err := st.ResetRubricChecks(ctx, task.ID); err != nil {
		t.Fatalf("ResetRubricChecks: %v", err)
	}
	checks, err = st.ListRubricChecks(ctx, task.ID)
	if err != nil || len(checks) != 0 {
		t.Fatalf("checks after reset = %v, %v", checks, err)
	}

	if err := st.SetRubricCheck(ctx, task.ID, 0, "maybe", ""); err == nil {
		t.Fatal("invalid check state was accepted")
	}

	if err := st.DeleteRubric(ctx, rubric.ID); err != nil {
		t.Fatalf("DeleteRubric: %v", err)
	}
	if _, err := st.GetRubric(ctx, rubric.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted rubric = %v", err)
	}
	// The task snapshot survives a deleted library row.
	loaded, err = st.GetTask(ctx, task.ID)
	if err != nil || len(loaded.Rubric) != 2 {
		t.Fatalf("task after rubric delete = %+v, %v", loaded, err)
	}
}

func TestRubricValidationAndKeptUse(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	if _, err := st.CreateRubric(ctx, model.Rubric{Name: "No criteria"}); err == nil {
		t.Fatal("rubric without criteria was accepted")
	}
	kept := model.KeptFrom(model.AgentProfile{Name: "Reviewer", RubricID: "rbc_kept"})
	if _, err := st.CreateSchedule(ctx, model.Schedule{
		Name: "Nightly", Prompt: "p", IntervalMinutes: 60, KeptSettings: kept,
	}); err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	for id, want := range map[string]int{"rbc_kept": 1, "rbc_other": 0} {
		if count, err := st.CountRubricKept(ctx, id); err != nil || count != want {
			t.Fatalf("CountRubricKept(%s) = %d, %v, want %d", id, count, err, want)
		}
	}
}

func TestLearningDedupeAndStatus(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	row := model.Learning{
		TaskID: "tsk_l", RunID: "run_l", Kind: model.LearningKindMemory,
		Content: "Always run the race detector", Category: "convention",
		Importance: 5, Tags: []string{"go"}, Fingerprint: "fp-1",
	}
	created, isNew, err := st.CreateLearning(ctx, row)
	if err != nil {
		t.Fatalf("CreateLearning: %v", err)
	}
	if !isNew || created.ID == "" || created.Status != model.LearningStatusProposed {
		t.Fatalf("created = %+v new=%v", created, isNew)
	}
	again, isNew, err := st.CreateLearning(ctx, row)
	if err != nil {
		t.Fatalf("CreateLearning duplicate: %v", err)
	}
	if isNew || again.ID != created.ID {
		t.Fatalf("duplicate = %+v new=%v, want %s", again, isNew, created.ID)
	}

	if _, _, err := st.CreateLearning(ctx, model.Learning{
		TaskID: "tsk_l", RunID: "run_l", Kind: "nope", Content: "x", Fingerprint: "fp-2",
	}); err == nil {
		t.Fatal("unknown learning kind was accepted")
	}

	proposed, err := st.ListLearnings(ctx, LearningFilter{Status: model.LearningStatusProposed})
	if err != nil || len(proposed) != 1 {
		t.Fatalf("proposed = %+v, %v", proposed, err)
	}
	if n, err := st.CountLearnings(ctx, "", model.LearningStatusProposed); err != nil || n != 1 {
		t.Fatalf("CountLearnings proposed = %d, %v", n, err)
	}
	if _, err := st.SetLearningStatus(ctx, created.ID, model.LearningStatusAccepted, ""); err == nil {
		t.Fatal("accepted without a library id was allowed")
	}
	accepted, err := st.SetLearningStatus(ctx, created.ID, model.LearningStatusAccepted, "mem_1")
	if err != nil {
		t.Fatalf("SetLearningStatus: %v", err)
	}
	if accepted.Status != model.LearningStatusAccepted || accepted.AcceptedID != "mem_1" {
		t.Fatalf("accepted = %+v", accepted)
	}
	if got, err := st.ListLearnings(ctx, LearningFilter{Status: model.LearningStatusProposed}); err != nil || len(got) != 0 {
		t.Fatalf("proposed after accept = %+v, %v", got, err)
	}
}

func TestMigrationV5ToV6AddsReviewSchema(t *testing.T) {
	path := t.TempDir() + "/v5.db"
	writeTestSchema(t, path, 5)
	st := migrateSchema(t, path, 6)

	for _, table := range []string{"rubric", "rubric_check", "learning"} {
		var count int
		if err := st.db.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`,
			table).Scan(&count); err != nil {
			t.Fatalf("check table %s: %v", table, err)
		}
		if count != 1 {
			t.Errorf("table %s was not created", table)
		}
	}
	var profileCol int
	if err := st.db.QueryRow(
		`SELECT COUNT(*) FROM pragma_table_info('agent_profile') WHERE name = 'rubric_id'`).
		Scan(&profileCol); err != nil {
		t.Fatalf("pragma agent_profile: %v", err)
	}
	if profileCol != 1 {
		t.Error("agent_profile.rubric_id was not added")
	}
}

func TestListChecksKeepsInsertionOrderWithinAMillisecond(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	at := time.UnixMilli(1_700_000_000_000).UTC()
	// The ids sort opposite to insertion order, as random ids may.
	for _, c := range []model.Check{
		{ID: "chk_z", ProjectID: "prj_1", Name: "first", Command: "true", CreatedAt: at},
		{ID: "chk_a", ProjectID: "prj_1", Name: "second", Command: "true", CreatedAt: at},
	} {
		if _, err := st.CreateCheck(ctx, c); err != nil {
			t.Fatalf("CreateCheck %s: %v", c.Name, err)
		}
	}
	checks, err := st.ListChecks(ctx, CheckFilter{ProjectID: "prj_1"})
	if err != nil {
		t.Fatalf("ListChecks: %v", err)
	}
	if len(checks) != 2 || checks[0].Name != "first" || checks[1].Name != "second" {
		t.Fatalf("checks = %+v, want first then second", checks)
	}
}
