package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// countRows counts rows of table matching cond, for orphan checks.
func countRows(t *testing.T, st *Store, table, cond string, args ...any) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE `+cond, args...).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestDeleteTaskRemovesEverythingButArtifacts(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	done := time.Now().UTC().Add(-time.Hour)
	seedRetentionTask(t, st, "tsk_del", model.TaskDone, &done, "deleteme")
	seedRetentionTask(t, st, "tsk_keep", model.TaskDone, &done, "keepme")

	// An event that names only the run must go with it too.
	if err := st.AppendEvent(ctx, model.TimelineEvent{RunID: "run_tsk_del", Type: "run.updated", CreatedAt: testBase}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRubricCheck(ctx, "tsk_del", 0, "pass", "ok"); err != nil {
		t.Fatalf("SetRubricCheck: %v", err)
	}
	if _, _, err := st.CreateLearning(ctx, model.Learning{
		TaskID: "tsk_del", RunID: "run_tsk_del", Kind: model.LearningKindMemory,
		Content: "remember", Category: "convention", Importance: 3, Fingerprint: "fp-del",
	}); err != nil {
		t.Fatalf("CreateLearning: %v", err)
	}
	if _, err := st.CreateImage(ctx, model.Image{ID: "img_del", Name: "a.png", MIME: "image/png"}, []byte("\x89PNG\r\n\x1a\nbody")); err != nil {
		t.Fatal(err)
	}
	if err := st.LinkImages(ctx, "tsk_del", []string{"img_del"}); err != nil {
		t.Fatal(err)
	}
	art, err := st.CreateArtifact(ctx, model.Artifact{
		TaskID: "tsk_del", RunID: "run_tsk_del", Key: "plan", Type: model.ArtifactTypeDoc,
		Title: "Plan", HTML: "<html><body>plan</body></html>", CreatedBy: model.ArtifactByAgent,
	})
	if err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}

	deleted, err := st.DeleteTask(ctx, "tsk_del")
	if err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if deleted.ID != "tsk_del" || deleted.Status != model.TaskDone {
		t.Fatalf("deleted = %+v", deleted)
	}
	if _, err := st.GetTask(ctx, "tsk_del"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetTask after delete: %v", err)
	}
	for table, cond := range map[string]string{
		"task_fts":     "id = 'tsk_del'",
		"run":          "task_id = 'tsk_del'",
		"message":      "run_id = 'run_tsk_del'",
		"event":        "task_id = 'tsk_del' OR run_id = 'run_tsk_del'",
		"rubric_check": "task_id = 'tsk_del'",
		"learning":     "task_id = 'tsk_del'",
		"image":        "task_id = 'tsk_del'",
	} {
		if n := countRows(t, st, table, cond); n != 0 {
			t.Errorf("%s still has %d rows for the deleted task", table, n)
		}
	}
	// Nothing orphaned anywhere, and the other task is untouched.
	if n := countRows(t, st, "task_fts", "id NOT IN (SELECT id FROM task)"); n != 0 {
		t.Errorf("task_fts has %d orphan rows", n)
	}
	if n := countRows(t, st, "message_fts_docsize", "id NOT IN (SELECT rowid FROM message)"); n != 0 {
		t.Errorf("message_fts has %d orphan rows", n)
	}
	assertMessageSearchInStep(t, st)
	if hits, err := st.Search(ctx, "", "keepme", 10); err != nil || len(hits.Tasks) != 1 || len(hits.Messages) != 1 {
		t.Fatalf("Search(keepme) = %+v, %v", hits, err)
	}
	if got, err := st.GetArtifact(ctx, art.ID); err != nil || got == nil {
		t.Fatalf("artifact did not survive: %+v, %v", got, err)
	}
}

func TestDeleteTaskRefusals(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	mustCreateTask(t, st, "tsk_running", "/r", model.TaskRunning, testBase)
	mustCreateTask(t, st, "tsk_review", "/r", model.TaskReview, testBase)
	mustCreateTask(t, st, "tsk_dep", "/r", model.TaskDone, testBase)
	mustCreateTask(t, st, "tsk_parent", "/r", model.TaskFailed, testBase)
	for _, c := range []model.Task{
		{ID: "tsk_waiter", DependsOn: "tsk_dep", Status: model.TaskQueued},
		{ID: "tsk_child", ParentID: "tsk_parent", Status: model.TaskRunning},
	} {
		c.Title, c.Prompt, c.RepoPath, c.AgentKind = c.ID, c.ID, "/r", "claude"
		if err := st.CreateTask(ctx, c); err != nil {
			t.Fatalf("CreateTask(%s): %v", c.ID, err)
		}
	}

	var refused *DeleteRefusedError
	for _, id := range []string{"tsk_running", "tsk_review"} {
		if _, err := st.DeleteTask(ctx, id); !errors.As(err, &refused) || refused.Reason != DeleteRefusedStatus {
			t.Fatalf("DeleteTask(%s) = %v, want a status refusal", id, err)
		}
	}
	if _, err := st.DeleteTask(ctx, "tsk_dep"); !errors.As(err, &refused) ||
		refused.Reason != DeleteRefusedDependants || !reflect.DeepEqual(refused.TaskIDs, []string{"tsk_waiter"}) {
		t.Fatalf("DeleteTask(dep) = %v, want a dependants refusal naming tsk_waiter", err)
	}
	if _, err := st.DeleteTask(ctx, "tsk_parent"); !errors.As(err, &refused) ||
		refused.Reason != DeleteRefusedChildren || !reflect.DeepEqual(refused.TaskIDs, []string{"tsk_child"}) {
		t.Fatalf("DeleteTask(parent) = %v, want a children refusal naming tsk_child", err)
	}
	if _, err := st.DeleteTask(ctx, "tsk_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteTask(missing) = %v, want not found", err)
	}

	// The queued dependant itself may go, and then its dependency may too.
	if _, err := st.DeleteTask(ctx, "tsk_waiter"); err != nil {
		t.Fatalf("DeleteTask(waiter): %v", err)
	}
	if _, err := st.DeleteTask(ctx, "tsk_dep"); err != nil {
		t.Fatalf("DeleteTask(dep) after its dependant left: %v", err)
	}
	// A finished child keeps its dangling parent_id, as retention leaves it.
	if err := st.SetTaskStatus(ctx, "tsk_child", model.TaskStopped, ""); err != nil {
		t.Fatalf("SetTaskStatus: %v", err)
	}
	if _, err := st.DeleteTask(ctx, "tsk_parent"); err != nil {
		t.Fatalf("DeleteTask(parent) after the child stopped: %v", err)
	}
}

func queuedOrder(t *testing.T, st *Store) []string {
	t.Helper()
	tasks, err := st.QueuedTasks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	return ids
}

func TestReorderQueue(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	for i, id := range []string{"tsk_a", "tsk_b", "tsk_c", "tsk_d"} {
		at := testBase.Add(time.Duration(i) * time.Minute)
		if err := st.CreateTask(ctx, model.Task{
			ID: id, Title: id, Prompt: id, RepoPath: "/r", AgentKind: "claude",
			Status: model.TaskQueued, CreatedAt: at, UpdatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	mustCreateTask(t, st, "tsk_done", "/r", model.TaskDone, testBase)

	// A partial list reorders within the slots its tasks hold: c and a swap
	// places, b and d stay where they are.
	if err := st.ReorderQueue(ctx, []string{"tsk_c", "tsk_a"}); err != nil {
		t.Fatalf("ReorderQueue: %v", err)
	}
	if got, want := queuedOrder(t, st), []string{"tsk_c", "tsk_b", "tsk_a", "tsk_d"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	// A task created after a reorder joins at the back.
	// Even with an older timestamp it stays behind the ranked tasks.
	late := testBase.Add(-time.Hour)
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_e", Title: "e", Prompt: "e", RepoPath: "/r", AgentKind: "claude",
		Status: model.TaskQueued, CreatedAt: late, UpdatedAt: late,
	}); err != nil {
		t.Fatal(err)
	}
	got := queuedOrder(t, st)
	if got[len(got)-1] != "tsk_e" {
		t.Fatalf("a task queued after a reorder must join at the back: %v", got)
	}
	// Move d to the front of everything.
	if err := st.ReorderQueue(ctx, append([]string{"tsk_d"}, without(got, "tsk_d")...)); err != nil {
		t.Fatalf("ReorderQueue full: %v", err)
	}
	if got := queuedOrder(t, st); got[0] != "tsk_d" {
		t.Fatalf("order after full reorder = %v, want tsk_d first", got)
	}
	positions, err := st.QueuePositions(ctx)
	if err != nil || positions["tsk_d"] != 1 {
		t.Fatalf("positions = %v, %v", positions, err)
	}

	if err := st.ReorderQueue(ctx, []string{"tsk_a", "tsk_done"}); !errors.Is(err, ErrNotQueued) {
		t.Fatalf("reorder with a done task = %v, want ErrNotQueued", err)
	}
	if err := st.ReorderQueue(ctx, []string{"tsk_a", "tsk_a"}); err == nil {
		t.Fatal("duplicate ids accepted")
	}
}

func without(ids []string, drop string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != drop {
			out = append(out, id)
		}
	}
	return out
}

func TestReorderQueueKeepsPriorityBands(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "Band", Path: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	urgent := mustCreateIssue(t, st, model.Issue{ProjectID: project.ID, Title: "urgent", Priority: 1})
	for i, id := range []string{"tsk_plain", "tsk_urgent"} {
		at := testBase.Add(time.Duration(i) * time.Minute)
		task := model.Task{
			ID: id, Title: id, Prompt: id, RepoPath: "/r", AgentKind: "claude", ProjectID: project.ID,
			Status: model.TaskQueued, CreatedAt: at, UpdatedAt: at,
		}
		if id == "tsk_urgent" {
			task.IssueID = urgent.ID
		}
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	if got := queuedOrder(t, st); got[0] != "tsk_urgent" {
		t.Fatalf("order = %v, want the urgent task first", got)
	}
	// Ranking the plain task first cannot lift it over the urgent band.
	if err := st.ReorderQueue(ctx, []string{"tsk_plain", "tsk_urgent"}); err != nil {
		t.Fatalf("ReorderQueue: %v", err)
	}
	if got := queuedOrder(t, st); got[0] != "tsk_urgent" {
		t.Fatalf("order = %v, the band must still win", got)
	}
}

func TestEditQueuedTaskOnlyWhileQueued(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_q", Title: "old title", Prompt: "old brief alpha", RepoPath: "/r", AgentKind: "claude",
		Status: model.TaskQueued, QueueHold: &model.QueueHold{Reason: "usage_exhausted", Kind: "claude", Since: testBase},
	}); err != nil {
		t.Fatal(err)
	}
	title, prompt, auto := "new title", "new brief bravo", true
	inputs := &model.TaskContextInputs{SkillIDs: []string{"skl_1"}, MemoryIDs: []string{}}
	ctxText := "rendered context"
	applied, prev, err := st.EditQueuedTask(ctx, "tsk_q", TaskEdit{
		Title: &title, Prompt: &prompt, AutoStart: &auto, Context: &ctxText, ContextInputs: inputs,
		ClearHold: true, UpdatedAt: time.Now().UTC(),
	})
	if err != nil || !applied {
		t.Fatalf("EditQueuedTask = %v, %v", applied, err)
	}
	if prev == nil || prev.Reason != "usage_exhausted" {
		t.Fatalf("previous hold = %+v, want the cleared hold", prev)
	}
	got, err := st.GetTask(ctx, "tsk_q")
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != title || got.Prompt != prompt || !got.AutoStart || got.Context != ctxText ||
		got.QueueHold != nil || got.ContextInputs == nil || !reflect.DeepEqual(got.ContextInputs.SkillIDs, []string{"skl_1"}) {
		t.Fatalf("edited task = %+v", got)
	}
	// Search follows the new title and brief.
	if hits, _ := st.Search(ctx, "", "bravo", 10); len(hits.Tasks) != 1 {
		t.Fatalf("search for the new brief = %+v", hits)
	}
	if hits, _ := st.Search(ctx, "", "alpha", 10); len(hits.Tasks) != 0 {
		t.Fatalf("search still finds the old brief: %+v", hits)
	}

	if err := st.SetTaskStatus(ctx, "tsk_q", model.TaskStarting, ""); err != nil {
		t.Fatal(err)
	}
	again := "too late"
	applied, _, err = st.EditQueuedTask(ctx, "tsk_q", TaskEdit{Prompt: &again, UpdatedAt: time.Now().UTC()})
	if err != nil || applied {
		t.Fatalf("edit of a starting task = %v, %v; want not applied", applied, err)
	}
	if got, _ := st.GetTask(ctx, "tsk_q"); got.Prompt != prompt {
		t.Fatalf("prompt changed on a starting task: %q", got.Prompt)
	}
	// A rename works in any status and keeps search in step.
	if err := st.RenameTask(ctx, "tsk_q", "charlie name"); err != nil {
		t.Fatalf("RenameTask: %v", err)
	}
	if hits, _ := st.Search(ctx, "", "charlie", 10); len(hits.Tasks) != 1 {
		t.Fatalf("search for the new title = %+v", hits)
	}
}
