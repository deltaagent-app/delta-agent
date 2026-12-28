package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// testBase is a fixed millisecond-precision instant so round-trips are exact.
var testBase = time.UnixMilli(1_700_000_000_000).UTC()

// Running every migration on a fresh database costs about ten seconds of CPU
// under -race, and cloning a migrated store with VACUUM INTO (Backup) still
// costs over a second per test there. The suite migrates one database, a
// version at a time through the migrate path Open uses, and keeps its bytes
// after every version. newTestStore writes the newest to each test's own
// file, as internal/store/storetest does for the packages above this one; an
// upgrade test writes the version before the migration it tests (openSchema)
// instead of replaying the older migrations. Tests of Backup call it on their
// own paths.
//
// A failed build is not cached: it fails only the test that ran it, and the
// next test builds again.
var (
	testSchemaMu        sync.Mutex
	testSchemaSnapshots map[int][]byte // schema version -> database bytes
	testSchemaNewest    int
)

// newTestStore opens a migrated store at <t.TempDir()>/data/delta-agent.db,
// cloned from the suite's template, and closes it when the test ends.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data", "delta-agent.db")
	writeTestStore(t, path)
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}

// writeTestStore writes a fully migrated, empty database to path, for a test
// that opens (and possibly reopens) the store itself.
func writeTestStore(t *testing.T, path string) {
	t.Helper()
	writeTestSchema(t, path, 0)
}

// writeTestSchema writes an empty database at schema version (the newest
// when version is 0) to path, creating its directory.
func writeTestSchema(t *testing.T, path string, version int) {
	t.Helper()
	data, err := testSchema(version)
	if err != nil {
		t.Fatalf("create store template: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create store directory: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("clone store template: %v", err)
	}
}

// testSchema returns the bytes of the database at schema version (the newest
// when version is 0), building every version under the lock when no earlier
// build succeeded.
func testSchema(version int) ([]byte, error) {
	testSchemaMu.Lock()
	defer testSchemaMu.Unlock()
	if testSchemaSnapshots == nil {
		snapshots, newest, err := buildTestSchemas()
		if err != nil {
			return nil, err
		}
		testSchemaSnapshots, testSchemaNewest = snapshots, newest
	}
	if version == 0 {
		version = testSchemaNewest
	}
	data, ok := testSchemaSnapshots[version]
	if !ok {
		return nil, fmt.Errorf("no migration %d", version)
	}
	return data, nil
}

// buildTestSchemas applies the migrations one version at a time and copies
// the database file after each. A TRUNCATE checkpoint moves every committed
// page into the main file first, so the file alone is a complete database.
func buildTestSchemas() (map[int][]byte, int, error) {
	ctx := context.Background()
	migrations, err := loadMigrations()
	if err != nil {
		return nil, 0, err
	}
	if len(migrations) == 0 {
		return nil, 0, errors.New("no migrations")
	}
	dir, err := os.MkdirTemp("", "platform-store-template-*")
	if err != nil {
		return nil, 0, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "template.db")
	s, err := openDB(ctx, path)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = s.Close() }()

	snapshots := make(map[int][]byte, len(migrations))
	for _, m := range migrations {
		if err := s.migrateTo(ctx, m.version); err != nil {
			return nil, 0, err
		}
		var busy, logFrames, checkpointed int
		if err := s.db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).
			Scan(&busy, &logFrames, &checkpointed); err != nil {
			return nil, 0, fmt.Errorf("checkpoint version %d: %w", m.version, err)
		}
		if busy != 0 {
			return nil, 0, fmt.Errorf("checkpoint version %d: blocked", m.version)
		}
		if info, err := os.Stat(path + "-wal"); err == nil && info.Size() > 0 {
			return nil, 0, fmt.Errorf("version %d: WAL not checkpointed (%d bytes)", m.version, info.Size())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, 0, err
		}
		snapshots[m.version] = data
	}
	return snapshots, migrations[len(migrations)-1].version, nil
}

func mustCreateTask(t *testing.T, s *Store, id, repo string, status model.TaskStatus, updated time.Time) {
	t.Helper()
	err := s.CreateTask(context.Background(), model.Task{
		ID:        id,
		Title:     "Task " + id,
		Prompt:    "do " + id,
		RepoPath:  repo,
		AgentKind: "claude",
		Status:    status,
		CreatedAt: updated.Add(-time.Hour),
		UpdatedAt: updated,
	})
	if err != nil {
		t.Fatalf("CreateTask(%s): %v", id, err)
	}
}

func mustCreateRun(t *testing.T, s *Store, id, taskID string, attempt int, status model.RunStatus, started time.Time) {
	t.Helper()
	err := s.CreateRun(context.Background(), model.Run{
		ID:             id,
		TaskID:         taskID,
		Attempt:        attempt,
		HerdrSession:   "session-" + taskID,
		WorkspaceID:    "ws-" + id,
		PaneID:         "pane-" + id,
		AgentName:      "agent-" + id,
		AgentKind:      "claude",
		AgentSessionID: "agent-session-" + id,
		TranscriptPath: "/tmp/" + id + ".jsonl",
		Status:         status,
		StartedAt:      started,
		LastActivityAt: started.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateRun(%s): %v", id, err)
	}
}

func assertTime(t *testing.T, label string, want, got time.Time) {
	t.Helper()
	if !want.Equal(got) {
		t.Errorf("%s = %s, want %s", label, got.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
}

func assertTimePtr(t *testing.T, label string, want *time.Time, got *time.Time) {
	t.Helper()
	if want == nil || got == nil {
		if want != nil || got != nil {
			t.Errorf("%s = %v, want %v", label, got, want)
		}
		return
	}
	assertTime(t, label, *want, *got)
}

// TestOpenCreatesParentDirectory opens a path under missing directories with
// a cancelled context: Open creates the directories before its first
// connection, which the cancelled context then refuses, so the test skips the
// migrations (seconds under -race) that a fresh database would need.
func TestOpenCreatesParentDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "deeper", "delta-agent.db")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if s, err := OpenContext(ctx, path); !errors.Is(err, context.Canceled) {
		if s != nil {
			_ = s.Close()
		}
		t.Fatalf("OpenContext(cancelled) = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); err != nil {
		t.Fatalf("parent directory was not created: %v", err)
	}
}

// TestMigrationsIdempotentAndReopen starts from the suite's template, which
// the migrate path built from an empty file, so every migration is recorded
// once before Open and the extra migrate calls run.
func TestMigrationsIdempotentAndReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "delta-agent.db")
	writeTestStore(t, path)

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Running migrations again on the same store must be a no-op.
	if err := s.migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatalf("third migrate: %v", err)
	}

	var versions int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&versions); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	if versions != len(migrations) {
		t.Errorf("schema_migrations rows = %d, want %d", versions, len(migrations))
	}

	var journalMode string
	if err := s.db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatalf("journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Errorf("journal_mode = %q, want wal", journalMode)
	}
	var foreignKeys int
	if err := s.db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		t.Fatalf("foreign_keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Errorf("foreign_keys = %d, want 1", foreignKeys)
	}

	want := model.Task{
		ID:         "tsk_reopen",
		Title:      "Survives a reopen",
		Prompt:     "prompt",
		RepoPath:   "/repo/persist",
		AgentKind:  "codex",
		TemplateID: "tpl_reopen",
		Status:     model.TaskRunning,
		CreatedAt:  testBase,
		UpdatedAt:  testBase.Add(time.Minute),
	}
	if err := s.CreateTask(ctx, want); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("close reopened: %v", err)
		}
	}()
	if err := reopened.migrate(ctx); err != nil {
		t.Fatalf("migrate after reopen: %v", err)
	}

	got, err := reopened.GetTask(ctx, want.ID)
	if err != nil {
		t.Fatalf("GetTask after reopen: %v", err)
	}
	if got.Title != want.Title || got.Prompt != want.Prompt || got.Status != want.Status ||
		got.TemplateID != want.TemplateID {
		t.Errorf("task after reopen = %+v, want %+v", got, want)
	}
	assertTime(t, "CreatedAt", want.CreatedAt, got.CreatedAt)
	assertTime(t, "UpdatedAt", want.UpdatedAt, got.UpdatedAt)
}

func TestTaskCRUDAndFilters(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	tasks := []model.Task{
		{
			ID: "tsk_1", Title: "Fix login flow", Prompt: "p1", RepoPath: "/repo/a",
			AgentKind: "claude", Status: model.TaskRunning,
			CreatedAt: testBase.Add(-5 * time.Hour), UpdatedAt: testBase.Add(-1 * time.Hour),
		},
		{
			ID: "tsk_2", Title: "Add LOGIN audit log", Prompt: "p2", RepoPath: "/repo/a",
			AgentKind: "codex", Status: model.TaskDone,
			CreatedAt: testBase.Add(-4 * time.Hour), UpdatedAt: testBase.Add(-2 * time.Hour),
		},
		{
			ID: "tsk_3", Title: "Refactor parser", Prompt: "p3", RepoPath: "/repo/b",
			AgentKind: "opencode", Status: model.TaskFailed,
			CreatedAt: testBase.Add(-3 * time.Hour), UpdatedAt: testBase.Add(-3 * time.Hour),
		},
		{
			ID: "tsk_4", Title: "100% coverage", Prompt: "p4", RepoPath: "/repo/b",
			AgentKind: "claude", Status: model.TaskDone,
			CreatedAt: testBase.Add(-2 * time.Hour), UpdatedAt: testBase.Add(-4 * time.Hour),
		},
	}
	for _, task := range tasks {
		if err := s.CreateTask(ctx, task); err != nil {
			t.Fatalf("CreateTask(%s): %v", task.ID, err)
		}
	}

	got, err := s.GetTask(ctx, "tsk_1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.ID != "tsk_1" || got.Title != "Fix login flow" || got.Status != model.TaskRunning {
		t.Errorf("GetTask = %+v", got)
	}
	assertTime(t, "CreatedAt", tasks[0].CreatedAt, got.CreatedAt)
	assertTime(t, "UpdatedAt", tasks[0].UpdatedAt, got.UpdatedAt)
	if got.FinishedAt != nil {
		t.Errorf("FinishedAt = %v, want nil", got.FinishedAt)
	}

	if _, err := s.GetTask(ctx, "tsk_missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetTask(missing) error = %v, want ErrNotFound", err)
	}

	ids := func(list []model.Task) []string {
		out := make([]string, len(list))
		for i, task := range list {
			out[i] = task.ID
		}
		return out
	}
	checkTasks := func(label string, filter TaskFilter, want ...string) {
		t.Helper()
		list, err := s.ListTasks(ctx, filter)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		gotIDs := ids(list)
		if len(gotIDs) != len(want) {
			t.Fatalf("%s ids = %v, want %v", label, gotIDs, want)
		}
		for i := range want {
			if gotIDs[i] != want[i] {
				t.Errorf("%s ids = %v, want %v", label, gotIDs, want)
				break
			}
		}
	}

	checkTasks("all", TaskFilter{}, "tsk_1", "tsk_2", "tsk_3", "tsk_4")
	checkTasks("status done", TaskFilter{Statuses: []model.TaskStatus{model.TaskDone}}, "tsk_2", "tsk_4")
	checkTasks("statuses", TaskFilter{Statuses: []model.TaskStatus{model.TaskRunning, model.TaskFailed}}, "tsk_1", "tsk_3")
	checkTasks("repo", TaskFilter{RepoPath: "/repo/b"}, "tsk_3", "tsk_4")
	checkTasks("query lower", TaskFilter{Query: "login"}, "tsk_1", "tsk_2")
	checkTasks("query upper", TaskFilter{Query: "LOGIN"}, "tsk_1", "tsk_2")
	checkTasks("query escaped percent", TaskFilter{Query: "100%"}, "tsk_4")
	checkTasks("query escaped underscore", TaskFilter{Query: "_"})
	checkTasks("limit", TaskFilter{Limit: 2}, "tsk_1", "tsk_2")
	checkTasks("limit offset", TaskFilter{Limit: 2, Offset: 1}, "tsk_2", "tsk_3")
	checkTasks("offset only", TaskFilter{Offset: 3}, "tsk_4")
	checkTasks("combined", TaskFilter{Statuses: []model.TaskStatus{model.TaskDone}, RepoPath: "/repo/b"}, "tsk_4")

	counts, err := s.CountTasksByStatus(ctx)
	if err != nil {
		t.Fatalf("CountTasksByStatus: %v", err)
	}
	wantCounts := map[string]int{
		string(model.TaskQueued): 0, string(model.TaskStarting): 0,
		string(model.TaskRunning): 1, string(model.TaskNeedsInput): 0,
		string(model.TaskReview): 0, string(model.TaskDone): 2,
		string(model.TaskFailed): 1, string(model.TaskStopped): 0,
	}
	for status, want := range wantCounts {
		if counts[status] != want {
			t.Errorf("count[%s] = %d, want %d", status, counts[status], want)
		}
	}

	// UpdateTask replaces mutable fields but never created_at.
	updated := *got
	updated.Title = "Fix login flow (updated)"
	updated.Status = model.TaskDone
	finished := testBase.Add(-30 * time.Minute)
	updated.FinishedAt = &finished
	updated.UpdatedAt = testBase
	if err := s.UpdateTask(ctx, updated); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	got, err = s.GetTask(ctx, "tsk_1")
	if err != nil {
		t.Fatalf("GetTask after update: %v", err)
	}
	if got.Title != "Fix login flow (updated)" || got.Status != model.TaskDone {
		t.Errorf("updated task = %+v", got)
	}
	assertTime(t, "CreatedAt after UpdateTask", tasks[0].CreatedAt, got.CreatedAt)
	assertTimePtr(t, "FinishedAt after UpdateTask", &finished, got.FinishedAt)

	// SetTaskStatus touches only status columns and preserves created_at.
	if err := s.SetTaskStatus(ctx, "tsk_1", model.TaskRunning, ""); err != nil {
		t.Fatalf("SetTaskStatus(running): %v", err)
	}
	got, err = s.GetTask(ctx, "tsk_1")
	if err != nil {
		t.Fatalf("GetTask after status: %v", err)
	}
	if got.Status != model.TaskRunning || got.Error != "" || got.FinishedAt != nil {
		t.Errorf("task after running status = %+v", got)
	}
	assertTime(t, "CreatedAt after SetTaskStatus", tasks[0].CreatedAt, got.CreatedAt)

	if err := s.SetTaskStatus(ctx, "tsk_1", model.TaskFailed, "boom"); err != nil {
		t.Fatalf("SetTaskStatus(failed): %v", err)
	}
	got, err = s.GetTask(ctx, "tsk_1")
	if err != nil {
		t.Fatalf("GetTask after failure: %v", err)
	}
	if got.Status != model.TaskFailed || got.Error != "boom" {
		t.Errorf("task after failed status = %+v", got)
	}
	if got.FinishedAt == nil {
		t.Error("FinishedAt = nil, want a timestamp for a terminal status")
	}
	assertTime(t, "CreatedAt after failure", tasks[0].CreatedAt, got.CreatedAt)

	if err := s.SetTaskStatus(ctx, "tsk_missing", model.TaskDone, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetTaskStatus(missing) error = %v, want ErrNotFound", err)
	}
	if err := s.UpdateTask(ctx, model.Task{ID: "tsk_missing"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateTask(missing) error = %v, want ErrNotFound", err)
	}
}

// TestCountSlotRunsByRepo pins the queue's slot rule: only runs of tasks that
// are starting, running or needs_input hold a slot. A task waiting for review
// keeps a live run but no slot; ended runs never count.
func TestCountSlotRunsByRepo(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	mustCreateTask(t, s, "tsk_start", "/repo/a", model.TaskStarting, testBase)
	mustCreateTask(t, s, "tsk_run", "/repo/a", model.TaskRunning, testBase)
	mustCreateTask(t, s, "tsk_input", "/repo/b", model.TaskNeedsInput, testBase)
	mustCreateTask(t, s, "tsk_review", "/repo/a", model.TaskReview, testBase)
	mustCreateTask(t, s, "tsk_review_b", "/repo/b", model.TaskReview, testBase)
	mustCreateTask(t, s, "tsk_ended", "/repo/b", model.TaskRunning, testBase)

	mustCreateRun(t, s, "run_start", "tsk_start", 1, model.RunStarting, testBase)
	mustCreateRun(t, s, "run_run", "tsk_run", 1, model.RunRunning, testBase)
	mustCreateRun(t, s, "run_input", "tsk_input", 1, model.RunNeedsInput, testBase)
	mustCreateRun(t, s, "run_review", "tsk_review", 1, model.RunRunning, testBase)
	mustCreateRun(t, s, "run_review_b", "tsk_review_b", 1, model.RunRunning, testBase)
	mustCreateRun(t, s, "run_ended", "tsk_ended", 1, model.RunEnded, testBase)

	slots, err := s.CountSlotRunsByRepo(ctx)
	if err != nil {
		t.Fatalf("CountSlotRunsByRepo: %v", err)
	}
	if len(slots) != 2 || slots["/repo/a"] != 2 || slots["/repo/b"] != 1 {
		t.Errorf("CountSlotRunsByRepo = %v, want /repo/a:2 /repo/b:1", slots)
	}

	// Review tasks still have live runs; only the slot count leaves them out.
	live, err := s.CountActiveRunsByRepo(ctx)
	if err != nil {
		t.Fatalf("CountActiveRunsByRepo: %v", err)
	}
	if live["/repo/a"] != 3 || live["/repo/b"] != 2 {
		t.Errorf("CountActiveRunsByRepo = %v, want /repo/a:3 /repo/b:2", live)
	}

	// A follow-up turns a review task active again and it takes a slot back.
	if err := s.SetTaskStatus(ctx, "tsk_review", model.TaskRunning, ""); err != nil {
		t.Fatalf("SetTaskStatus: %v", err)
	}
	slots, err = s.CountSlotRunsByRepo(ctx)
	if err != nil {
		t.Fatalf("CountSlotRunsByRepo after follow-up: %v", err)
	}
	if slots["/repo/a"] != 3 {
		t.Errorf("CountSlotRunsByRepo[/repo/a] after follow-up = %d, want 3", slots["/repo/a"])
	}
}

func TestRunCRUD(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	mustCreateTask(t, s, "tsk_1", "/repo/a", model.TaskRunning, testBase)
	mustCreateTask(t, s, "tsk_2", "/repo/b", model.TaskRunning, testBase)

	mustCreateRun(t, s, "run_1", "tsk_1", 1, model.RunStarting, testBase)
	mustCreateRun(t, s, "run_2", "tsk_1", 2, model.RunRunning, testBase.Add(2*time.Minute))
	mustCreateRun(t, s, "run_3", "tsk_2", 1, model.RunRunning, testBase.Add(3*time.Minute))
	mustCreateRun(t, s, "run_4", "tsk_2", 2, model.RunEnded, testBase.Add(4*time.Minute))

	got, err := s.GetRun(ctx, "run_1")
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.TaskID != "tsk_1" || got.Attempt != 1 || got.Status != model.RunStarting {
		t.Errorf("GetRun = %+v", got)
	}
	if got.HerdrSession != "session-tsk_1" || got.WorkspaceID != "ws-run_1" ||
		got.PaneID != "pane-run_1" || got.AgentName != "agent-run_1" ||
		got.AgentSessionID != "agent-session-run_1" ||
		got.TranscriptPath != "/tmp/run_1.jsonl" {
		t.Errorf("run metadata did not round-trip: %+v", got)
	}
	assertTime(t, "StartedAt", testBase, got.StartedAt)
	assertTime(t, "LastActivityAt", testBase.Add(time.Minute), got.LastActivityAt)
	if got.EndedAt != nil {
		t.Errorf("EndedAt = %v, want nil", got.EndedAt)
	}

	if _, err := s.GetRun(ctx, "run_missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetRun(missing) error = %v, want ErrNotFound", err)
	}

	latest, err := s.LatestRun(ctx, "tsk_1")
	if err != nil {
		t.Fatalf("LatestRun: %v", err)
	}
	if latest == nil || latest.ID != "run_2" {
		t.Errorf("LatestRun(tsk_1) = %+v, want run_2", latest)
	}
	latest, err = s.LatestRun(ctx, "tsk_missing")
	if err != nil {
		t.Fatalf("LatestRun(missing): %v", err)
	}
	if latest != nil {
		t.Errorf("LatestRun(missing) = %+v, want nil", latest)
	}

	runs, err := s.ListRuns(ctx, "tsk_1")
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 2 || runs[0].ID != "run_1" || runs[1].ID != "run_2" {
		t.Errorf("ListRuns(tsk_1) = %+v", runs)
	}

	active, err := s.ActiveRuns(ctx)
	if err != nil {
		t.Fatalf("ActiveRuns: %v", err)
	}
	if len(active) != 3 {
		t.Fatalf("ActiveRuns len = %d, want 3", len(active))
	}
	for _, run := range active {
		if run.Status == model.RunEnded {
			t.Errorf("ActiveRuns contains ended run %s", run.ID)
		}
	}

	repoCounts, err := s.CountActiveRunsByRepo(ctx)
	if err != nil {
		t.Fatalf("CountActiveRunsByRepo: %v", err)
	}
	if repoCounts["/repo/a"] != 2 || repoCounts["/repo/b"] != 1 {
		t.Errorf("CountActiveRunsByRepo = %v, want /repo/a:2 /repo/b:1", repoCounts)
	}

	// UpdateRun must preserve started_at even if the caller supplies another.
	run1 := *mustGetRun(t, s, "run_1")
	originalStarted := run1.StartedAt
	ended := testBase.Add(10 * time.Minute)
	run1.Status = model.RunEnded
	run1.EndedAt = &ended
	run1.ExitReason = "done"
	run1.LastActivityAt = ended
	run1.StartedAt = testBase.Add(99 * time.Hour)
	run1.PromptDeliveryID = "pd_1"
	if err := s.UpdateRun(ctx, run1); err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	run1got, err := s.GetRun(ctx, "run_1")
	if err != nil {
		t.Fatalf("GetRun after update: %v", err)
	}
	assertTime(t, "StartedAt after UpdateRun", originalStarted, run1got.StartedAt)
	assertTimePtr(t, "EndedAt after UpdateRun", &ended, run1got.EndedAt)
	if run1got.Status != model.RunEnded || run1got.ExitReason != "done" ||
		run1got.PromptDeliveryID != "pd_1" {
		t.Errorf("run after update = %+v", run1got)
	}

	active, err = s.ActiveRuns(ctx)
	if err != nil {
		t.Fatalf("ActiveRuns after update: %v", err)
	}
	if len(active) != 2 {
		t.Errorf("ActiveRuns after update len = %d, want 2", len(active))
	}
	repoCounts, err = s.CountActiveRunsByRepo(ctx)
	if err != nil {
		t.Fatalf("CountActiveRunsByRepo after update: %v", err)
	}
	if repoCounts["/repo/a"] != 1 || repoCounts["/repo/b"] != 1 {
		t.Errorf("CountActiveRunsByRepo after update = %v, want 1 each", repoCounts)
	}

	if err := s.UpdateRun(ctx, model.Run{ID: "run_missing"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateRun(missing) error = %v, want ErrNotFound", err)
	}

	// foreign_keys=1 is part of the DSN and must reject orphan runs.
	err = s.CreateRun(ctx, model.Run{
		ID: "run_orphan", TaskID: "tsk_missing", Attempt: 1,
		HerdrSession: "s", AgentKind: "claude", Status: model.RunStarting,
		StartedAt: testBase, LastActivityAt: testBase,
	})
	if err == nil {
		t.Error("CreateRun with a missing task succeeded, want foreign key error")
	}
}

func mustGetRun(t *testing.T, s *Store, id string) *model.Run {
	t.Helper()
	r, err := s.GetRun(context.Background(), id)
	if err != nil {
		t.Fatalf("GetRun(%s): %v", id, err)
	}
	return r
}

func TestMessageSequencingDedupeAndPagination(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	mustCreateTask(t, s, "tsk_1", "/repo/a", model.TaskRunning, testBase)
	mustCreateRun(t, s, "run_1", "tsk_1", 1, model.RunRunning, testBase)

	appendOne := func(m model.Message) int64 {
		t.Helper()
		seq, err := s.AppendMessage(ctx, m)
		if err != nil {
			t.Fatalf("AppendMessage(%s): %v", m.ID, err)
		}
		return seq
	}

	if seq := appendOne(model.Message{
		ID: "msg_1", RunID: "run_1", Role: model.RoleAssistant, Kind: model.KindToolUse,
		Content: "call", ToolName: "bash", Partial: true, SourceKey: "line-1",
		CreatedAt: testBase,
	}); seq != 1 {
		t.Fatalf("first seq = %d, want 1", seq)
	}
	if seq := appendOne(model.Message{
		ID: "msg_2", RunID: "run_1", Role: model.RoleAssistant, Kind: model.KindText,
		Content: "two", SourceKey: "line-2", CreatedAt: testBase.Add(time.Second),
	}); seq != 2 {
		t.Fatalf("second seq = %d, want 2", seq)
	}
	if seq := appendOne(model.Message{
		ID: "msg_3", RunID: "run_1", Role: model.RoleTool, Kind: model.KindToolResult,
		Content: "three", CreatedAt: testBase.Add(2 * time.Second),
	}); seq != 3 {
		t.Fatalf("third seq = %d, want 3", seq)
	}

	// A re-read transcript line dedupes on (run_id, source_key) and returns
	// the original seq without changing the stored row.
	for _, m := range []model.Message{
		{ID: "msg_2_retry", RunID: "run_1", Seq: 0, Role: model.RoleAssistant,
			Kind: model.KindText, Content: "two changed", SourceKey: "line-2"},
		{ID: "msg_2_retry2", RunID: "run_1", Seq: 9, Role: model.RoleAssistant,
			Kind: model.KindText, Content: "two changed again", SourceKey: "line-2"},
	} {
		seq, err := s.AppendMessage(ctx, m)
		if err != nil {
			t.Fatalf("dedupe append: %v", err)
		}
		if seq != 2 {
			t.Errorf("dedupe seq = %d, want 2", seq)
		}
	}
	if count, err := s.CountMessages(ctx, "run_1"); err != nil || count != 3 {
		t.Fatalf("CountMessages after dedupe = %d, %v; want 3", count, err)
	}

	// Empty source keys never dedupe.
	if seq := appendOne(model.Message{
		ID: "msg_4", RunID: "run_1", Role: model.RoleUser, Kind: model.KindText,
		Content: "four", CreatedAt: testBase.Add(3 * time.Second),
	}); seq != 4 {
		t.Fatalf("fourth seq = %d, want 4", seq)
	}
	if seq := appendOne(model.Message{
		ID: "msg_5", RunID: "run_1", Role: model.RoleUser, Kind: model.KindText,
		Content: "five", CreatedAt: testBase.Add(4 * time.Second),
	}); seq != 5 {
		t.Fatalf("fifth seq = %d, want 5", seq)
	}

	page, cursor, err := s.ListMessages(ctx, "run_1", 0, 2)
	if err != nil {
		t.Fatalf("ListMessages page 1: %v", err)
	}
	if len(page) != 2 || page[0].Seq != 1 || page[1].Seq != 2 || cursor != 2 {
		t.Fatalf("page 1 = %+v cursor %d", page, cursor)
	}
	if page[0].Content != "call" || page[0].ToolName != "bash" || !page[0].Partial {
		t.Errorf("message fields did not round-trip: %+v", page[0])
	}
	assertTime(t, "message CreatedAt", testBase, page[0].CreatedAt)

	page, cursor, err = s.ListMessages(ctx, "run_1", cursor, 2)
	if err != nil {
		t.Fatalf("ListMessages page 2: %v", err)
	}
	if len(page) != 2 || page[0].Seq != 3 || page[1].Seq != 4 || cursor != 4 {
		t.Fatalf("page 2 = %+v cursor %d", page, cursor)
	}

	page, cursor, err = s.ListMessages(ctx, "run_1", cursor, 2)
	if err != nil {
		t.Fatalf("ListMessages page 3: %v", err)
	}
	if len(page) != 1 || page[0].Seq != 5 || cursor != 5 {
		t.Fatalf("page 3 = %+v cursor %d", page, cursor)
	}

	page, cursor, err = s.ListMessages(ctx, "run_1", cursor, 2)
	if err != nil {
		t.Fatalf("ListMessages empty page: %v", err)
	}
	if len(page) != 0 || cursor != 5 {
		t.Fatalf("empty page = %+v cursor %d, want cursor 5", page, cursor)
	}

	all, cursor, err := s.ListMessages(ctx, "run_1", 0, 0)
	if err != nil {
		t.Fatalf("ListMessages no limit: %v", err)
	}
	if len(all) != 5 || cursor != 5 {
		t.Errorf("unlimited page len = %d cursor %d, want 5/5", len(all), cursor)
	}
	if all[2].Content != "three" {
		t.Errorf("dedupe changed content: %q", all[2].Content)
	}

	last, err := s.LastMessage(ctx, "run_1")
	if err != nil {
		t.Fatalf("LastMessage: %v", err)
	}
	if last == nil || last.Seq != 5 || last.Content != "five" {
		t.Errorf("LastMessage = %+v", last)
	}
	last, err = s.LastMessage(ctx, "run_missing")
	if err != nil {
		t.Fatalf("LastMessage(missing): %v", err)
	}
	if last != nil {
		t.Errorf("LastMessage(missing) = %+v, want nil", last)
	}

	if count, err := s.CountMessages(ctx, "run_1"); err != nil || count != 5 {
		t.Errorf("CountMessages = %d, %v; want 5", count, err)
	}

	// Sequence numbers and source-key dedupe are scoped to one run.
	mustCreateRun(t, s, "run_2", "tsk_1", 2, model.RunRunning, testBase.Add(time.Hour))
	seq, err := s.AppendMessage(ctx, model.Message{
		ID: "msg_run2", RunID: "run_2", Role: model.RoleAssistant,
		Kind: model.KindText, Content: "new run", SourceKey: "line-1",
		CreatedAt: testBase,
	})
	if err != nil {
		t.Fatalf("AppendMessage(run_2): %v", err)
	}
	if seq != 1 {
		t.Errorf("run_2 first seq = %d, want 1", seq)
	}
	if count, err := s.CountMessages(ctx, "run_2"); err != nil || count != 1 {
		t.Errorf("CountMessages(run_2) = %d, %v; want 1", count, err)
	}
}

func TestCountUserText(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	mustCreateTask(t, s, "tsk_ut", "/repo/ut", model.TaskRunning, testBase)
	mustCreateRun(t, s, "run_ut", "tsk_ut", 1, model.RunRunning, testBase)

	msgs := []model.Message{
		{ID: "msg_ut_1", RunID: "run_ut", Role: model.RoleAssistant, Kind: model.KindText, Content: "assistant"},
		{ID: "msg_ut_2", RunID: "run_ut", Role: model.RoleUser, Kind: model.KindText, Content: "first", SourceKey: "user:1"},
		{ID: "msg_ut_3", RunID: "run_ut", Role: model.RoleUser, Kind: model.KindToolResult, Content: "not text"},
		{ID: "msg_ut_4", RunID: "run_ut", Role: model.RoleUser, Kind: model.KindText, Content: "second", SourceKey: "user:2"},
		{ID: "msg_ut_5", RunID: "run_ut", Role: model.RoleSystem, Kind: model.KindTerminal, Content: "terminal"},
	}
	for _, m := range msgs {
		if _, err := s.AppendMessage(ctx, m); err != nil {
			t.Fatalf("AppendMessage(%s): %v", m.ID, err)
		}
	}

	count, err := s.CountUserText(ctx, "run_ut")
	if err != nil {
		t.Fatalf("CountUserText: %v", err)
	}
	if count != 2 {
		t.Fatalf("CountUserText = %d, want 2 user text messages", count)
	}

	// A run with no messages (or a missing run) counts zero.
	if count, err := s.CountUserText(ctx, "run_missing"); err != nil || count != 0 {
		t.Fatalf("CountUserText(missing) = %d, %v; want 0, nil", count, err)
	}
}

func TestConcurrentAppends(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	mustCreateTask(t, s, "tsk_1", "/repo/a", model.TaskRunning, testBase)
	mustCreateRun(t, s, "run_1", "tsk_1", 1, model.RunRunning, testBase)

	const appends = 20
	var wg sync.WaitGroup
	seqs := make([]int64, appends)
	errs := make(chan error, appends)

	for i := 0; i < appends; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			seq, err := s.AppendMessage(ctx, model.Message{
				ID:        fmt.Sprintf("msg_%02d", i),
				RunID:     "run_1",
				Role:      model.RoleAssistant,
				Kind:      model.KindText,
				Content:   fmt.Sprintf("message %d", i),
				SourceKey: fmt.Sprintf("src-%02d", i),
				CreatedAt: testBase,
			})
			if err != nil {
				errs <- err
				return
			}
			seqs[i] = seq
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent AppendMessage: %v", err)
	}

	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	for i, seq := range seqs {
		if seq != int64(i+1) {
			t.Fatalf("seqs = %v, want 1..%d with no gaps", seqs, appends)
		}
	}

	count, err := s.CountMessages(ctx, "run_1")
	if err != nil {
		t.Fatalf("CountMessages: %v", err)
	}
	if count != appends {
		t.Errorf("CountMessages = %d, want %d", count, appends)
	}
	all, cursor, err := s.ListMessages(ctx, "run_1", 0, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(all) != appends || cursor != appends {
		t.Errorf("ListMessages len = %d cursor = %d, want %d/%d", len(all), cursor, appends, appends)
	}
	for i, m := range all {
		if m.Seq != int64(i+1) {
			t.Errorf("message[%d].Seq = %d, want %d", i, m.Seq, i+1)
		}
	}
}

func TestEventsOrderingAndRepos(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	mustCreateTask(t, s, "tsk_1", "/repo/a", model.TaskRunning, testBase)
	mustCreateTask(t, s, "tsk_2", "/repo/b", model.TaskRunning, testBase)

	events := []model.TimelineEvent{
		{TaskID: "tsk_1", Type: "created", Payload: map[string]any{"task": "tsk_1"}, CreatedAt: testBase},
		{TaskID: "tsk_1", Type: "started", Payload: map[string]any{"run": "run_1"}, CreatedAt: testBase.Add(time.Second)},
		{TaskID: "tsk_1", Type: "message", Payload: map[string]any{"n": 2}, CreatedAt: testBase.Add(2 * time.Second)},
		{TaskID: "tsk_2", Type: "created", Payload: map[string]any{"task": "tsk_2"}, CreatedAt: testBase.Add(3 * time.Second)},
		{TaskID: "tsk_1", Type: "empty", CreatedAt: testBase.Add(4 * time.Second)},
	}
	for _, e := range events {
		if err := s.AppendEvent(ctx, e); err != nil {
			t.Fatalf("AppendEvent(%s): %v", e.Type, err)
		}
	}
	if err := s.AppendEvent(ctx, model.TimelineEvent{TaskID: "tsk_1"}); err == nil {
		t.Error("AppendEvent without type succeeded, want error")
	}

	got, err := s.ListEvents(ctx, "tsk_1", 2)
	if err != nil {
		t.Fatalf("ListEvents limited: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ListEvents limited len = %d, want 2", len(got))
	}
	if got[0].Type != "message" || got[1].Type != "empty" {
		t.Errorf("limited events = [%s %s], want chronological [message empty]", got[0].Type, got[1].Type)
	}
	if got[0].Payload["n"] != float64(2) {
		t.Errorf("event payload n = %v (%T), want float64(2)", got[0].Payload["n"], got[0].Payload["n"])
	}
	assertTime(t, "event CreatedAt", testBase.Add(2*time.Second), got[0].CreatedAt)

	got, err = s.ListEvents(ctx, "tsk_1", 0)
	if err != nil {
		t.Fatalf("ListEvents all for task: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("ListEvents all len = %d, want 4", len(got))
	}
	wantTypes := []string{"created", "started", "message", "empty"}
	for i, want := range wantTypes {
		if got[i].Type != want {
			t.Errorf("event[%d].Type = %q, want %q", i, got[i].Type, want)
		}
	}
	for i := 1; i < len(got); i++ {
		if got[i].ID <= got[i-1].ID {
			t.Errorf("events are not chronological: %d then %d", got[i-1].ID, got[i].ID)
		}
	}

	allEvents, err := s.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatalf("ListEvents all tasks: %v", err)
	}
	if len(allEvents) != 5 {
		t.Errorf("ListEvents all tasks len = %d, want 5", len(allEvents))
	}

	// Repos: upsert refreshes last_used_at, empty names preserve the old name.
	if err := s.UpsertRepo(ctx, "/repo/a", "Alpha"); err != nil {
		t.Fatalf("UpsertRepo a: %v", err)
	}
	if err := s.UpsertRepo(ctx, "/repo/b", "Beta"); err != nil {
		t.Fatalf("UpsertRepo b: %v", err)
	}
	if err := s.UpsertRepo(ctx, "/repo/a", "Alpha Renamed"); err != nil {
		t.Fatalf("UpsertRepo a again: %v", err)
	}

	repos, err := s.ListRepos(ctx)
	if err != nil {
		t.Fatalf("ListRepos: %v", err)
	}
	if len(repos) != 2 || repos[0].Path != "/repo/a" || repos[1].Path != "/repo/b" {
		t.Fatalf("ListRepos = %+v, want /repo/a then /repo/b", repos)
	}
	if repos[0].Name != "Alpha Renamed" {
		t.Errorf("repo name = %q, want Alpha Renamed", repos[0].Name)
	}

	if err := s.UpsertRepo(ctx, "/repo/a", ""); err != nil {
		t.Fatalf("UpsertRepo empty name: %v", err)
	}
	repo, err := s.GetRepo(ctx, "/repo/a")
	if err != nil {
		t.Fatalf("GetRepo: %v", err)
	}
	if repo.Name != "Alpha Renamed" {
		t.Errorf("name after empty upsert = %q, want preserved", repo.Name)
	}
	if repo.LastUsedAt.IsZero() {
		t.Error("LastUsedAt is zero")
	}
	if _, err := s.GetRepo(ctx, "/repo/missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetRepo(missing) error = %v, want ErrNotFound", err)
	}

	if err := s.RemoveRepo(ctx, "/repo/b"); err != nil {
		t.Fatalf("RemoveRepo: %v", err)
	}
	if err := s.RemoveRepo(ctx, "/repo/b"); err != nil {
		t.Fatalf("RemoveRepo twice: %v", err)
	}
	repos, err = s.ListRepos(ctx)
	if err != nil {
		t.Fatalf("ListRepos after remove: %v", err)
	}
	if len(repos) != 1 || repos[0].Path != "/repo/a" {
		t.Errorf("ListRepos after remove = %+v", repos)
	}
}

func TestRecoverableEndedRuns(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	mustCreateTask(t, s, "t1", "/repo", model.TaskReview, now)
	add := func(runID string, role model.MessageRole, kind model.MessageKind, key string) {
		t.Helper()
		if _, err := s.AppendMessage(ctx, model.Message{
			RunID: runID, Role: role, Kind: kind, Content: "x", SourceKey: key, CreatedAt: now,
		}); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}
	mustCreateRun(t, s, "r_replied", "t1", 1, model.RunEnded, now)
	add("r_replied", model.RoleUser, model.KindText, "u")
	add("r_replied", model.RoleAssistant, model.KindText, "a")
	mustCreateRun(t, s, "r_terminal", "t1", 2, model.RunEnded, now.Add(time.Second))
	add("r_terminal", model.RoleAssistant, model.KindTerminal, "term")
	mustCreateRun(t, s, "r_silent", "t1", 3, model.RunEnded, now.Add(2*time.Second))
	add("r_silent", model.RoleUser, model.KindText, "u")
	mustCreateRun(t, s, "r_live", "t1", 4, model.RunRunning, now.Add(3*time.Second))

	runs, err := s.RecoverableEndedRuns(ctx, "claude")
	if err != nil {
		t.Fatalf("RecoverableEndedRuns: %v", err)
	}
	var ids []string
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, ",") != "r_terminal,r_silent" {
		t.Fatalf("recoverable runs = %v, want r_terminal and r_silent", ids)
	}
	if runs, _ := s.RecoverableEndedRuns(ctx, "opencode"); len(runs) != 0 {
		t.Fatalf("opencode runs = %v, want none", runs)
	}
}

// A new database is private from its first open, not from the second start.
func TestOpenCreatesPrivateDatabase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no file modes")
	}
	path := filepath.Join(t.TempDir(), "new.db")
	st, err := openDB(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.db.Exec("CREATE TABLE t (x)"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("%s is %04o, want 0600", filepath.Base(f), perm)
		}
	}
}
