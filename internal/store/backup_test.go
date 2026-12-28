package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestBackupCreatesConsistentCopy(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	mustCreateTask(t, st, "tsk_backup", "/repo/backup", model.TaskQueued, testBase)

	path := filepath.Join(t.TempDir(), "nested", "backups", "platform-test.db")
	if err := st.Backup(ctx, path); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat backup: %v", err)
	}
	if fi.Size() == 0 {
		t.Fatal("backup is empty")
	}

	copyStore, err := Open(path)
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer func() { _ = copyStore.Close() }()
	task, err := copyStore.GetTask(ctx, "tsk_backup")
	if err != nil {
		t.Fatalf("backup GetTask: %v", err)
	}
	if task.Title != "Task tsk_backup" || task.RepoPath != "/repo/backup" {
		t.Fatalf("backup task = %+v", task)
	}

	// A second backup replaces the existing file rather than failing.
	if err := st.Backup(ctx, path); err != nil {
		t.Fatalf("second Backup: %v", err)
	}
}

func TestCompressedBackupRoundTripAndList(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	mustCreateTask(t, st, "tsk_gz", "/repo/gz", model.TaskQueued, testBase)
	dir := t.TempDir()
	path := filepath.Join(dir, "delta-agent-20261201-100000.db.gz")
	if err := st.Backup(ctx, path); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 2 || raw[0] != 0x1f || raw[1] != 0x8b {
		t.Fatalf("compressed backup does not start with the gzip magic: % x", raw[:min(len(raw), 4)])
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
	if v, err := FileSchemaVersion(ctx, path); err != nil || v != SchemaVersion() {
		t.Fatalf("compressed schema = %d, %v; want %d", v, err, SchemaVersion())
	}
	list, err := ListBackups(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != filepath.Base(path) || list[0].Kind != model.BackupManual ||
		list[0].Bytes != int64(len(raw)) || list[0].SchemaVersion != SchemaVersion() || !list[0].Restorable {
		t.Fatalf("list = %+v", list)
	}
	copied, err := OpenReadOnlyBackup(ctx, path)
	if err != nil {
		t.Fatalf("open compressed backup: %v", err)
	}
	if _, err := copied.GetTask(ctx, "tsk_gz"); err != nil {
		t.Fatalf("compressed backup task: %v", err)
	}
	if err := copied.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range backupNames(t, dir) {
		if name != filepath.Base(path) {
			t.Errorf("compressed backup left %s behind", name)
		}
	}
	if err := st.Backup(ctx, path); err != nil {
		t.Fatalf("replacing compressed backup: %v", err)
	}
}

func TestPruneManualBackupsKeepsNewestOnly(t *testing.T) {
	dir := t.TempDir()
	files := []string{
		"delta-agent-20261201-000000.db",
		"delta-agent-20261202-000000.db.gz",
		"delta-agent-20261203-000000.db.gz",
		"delta-agent-20261204-000000.db",
		"delta-agent-20261205-000000.db.gz",
		"delta-agent-20261206-000000-migrate-v48-to-v49.db.gz",
		"delta-agent-20261207-000000-before-restore.db.gz",
		"delta-agent-20261208-000000-before-fix-usage.db",
		"mine.db",
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := PruneManualBackups(dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := files[:3]; !slices.Equal(removed, want) {
		t.Fatalf("removed = %v, want %v", removed, want)
	}
	left := backupNames(t, dir)
	for _, f := range files[3:] {
		if !slices.Contains(left, f) {
			t.Errorf("%s was removed", f)
		}
	}
	if removed, err := PruneManualBackups(dir, 0); err != nil || len(removed) != 0 {
		t.Fatalf("keep 0 removed %v, %v", removed, err)
	}
	if removed, err := PruneManualBackups(filepath.Join(dir, "absent"), 2); err != nil || len(removed) != 0 {
		t.Fatalf("missing dir = %v, %v", removed, err)
	}
}

func TestBackupRefusesLiveDatabasePath(t *testing.T) {
	st := newTestStore(t)
	path := st.Path()

	if err := st.Backup(context.Background(), path); err == nil {
		t.Fatal("backup over the live database succeeded")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("live database disappeared: %v", err)
	}
}

func TestExportContainsAllRows(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	task := model.Task{
		ID: "tsk_export", Title: "Export me", Prompt: "body",
		RepoPath: "/repo/export", AgentKind: "claude", Status: model.TaskRunning,
		CreatedAt: testBase, UpdatedAt: testBase,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	mustCreateRun(t, st, "run_export", "tsk_export", 1, model.RunRunning, testBase)
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: "run_export", Role: model.RoleAssistant, Kind: model.KindText,
		Content: "exported message", CreatedAt: testBase,
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if _, err := st.CreateTemplate(ctx, model.Template{
		ID: "tpl_export", Name: "Export template", Prompt: "prompt", Worktree: true,
		CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	if err := st.AppendEvent(ctx, model.TimelineEvent{
		TaskID: "tsk_export", RunID: "run_export", Type: "task.created",
		Payload: map[string]any{"agent": "claude"}, CreatedAt: testBase,
	}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	skill, err := st.CreateSkill(ctx, model.Skill{
		ID: "skl_export", Name: "Export skill", Instructions: "ship it",
	})
	if err != nil {
		t.Fatalf("CreateSkill: %v", err)
	}
	profile, err := st.CreateProfile(ctx, model.AgentProfile{
		ID: "prf_export", Name: "Export agent", Role: "Reviewer",
	})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	if err := st.SetProfileSkills(ctx, profile.ID, []string{skill.ID}); err != nil {
		t.Fatalf("SetProfileSkills: %v", err)
	}
	if _, err := st.CreateMemory(ctx, model.Memory{
		ID: "mem_export", Content: "Export memory", Scope: model.MemoryScopeGlobal,
	}); err != nil {
		t.Fatalf("CreateMemory: %v", err)
	}
	if _, err := st.CreateSchedule(ctx, model.Schedule{
		ID: "sch_export", Name: "Export schedule", Prompt: "run it",
		IntervalMinutes: 15, Enabled: true, KeptSettings: model.KeptFrom(*profile),
	}); err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}

	doc, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if doc.Version != ExportVersion {
		t.Fatalf("version = %d, want %d", doc.Version, ExportVersion)
	}
	if doc.ExportedAt.IsZero() {
		t.Fatal("exported_at is zero")
	}
	if len(doc.Tasks) != 1 || doc.Tasks[0].ID != "tsk_export" {
		t.Fatalf("tasks = %+v", doc.Tasks)
	}
	if len(doc.Runs) != 1 || doc.Runs[0].ID != "run_export" {
		t.Fatalf("runs = %+v", doc.Runs)
	}
	if len(doc.Messages) != 1 || doc.Messages[0].Content != "exported message" {
		t.Fatalf("messages = %+v", doc.Messages)
	}
	if len(doc.Templates) != 1 || doc.Templates[0].ID != "tpl_export" {
		t.Fatalf("templates = %+v", doc.Templates)
	}
	if len(doc.Profiles) != 1 || doc.Profiles[0].ID != "prf_export" ||
		len(doc.Profiles[0].SkillIDs) != 1 || doc.Profiles[0].SkillIDs[0] != "skl_export" {
		t.Fatalf("profiles = %+v", doc.Profiles)
	}
	if len(doc.Skills) != 1 || doc.Skills[0].ID != "skl_export" {
		t.Fatalf("skills = %+v", doc.Skills)
	}
	if len(doc.Memories) != 1 || doc.Memories[0].ID != "mem_export" {
		t.Fatalf("memories = %+v", doc.Memories)
	}
	if len(doc.Schedules) != 1 || doc.Schedules[0].ID != "sch_export" ||
		doc.Schedules[0].NextRunAt == nil {
		t.Fatalf("schedules = %+v", doc.Schedules)
	}
	if len(doc.Events) != 1 || doc.Events[0].Type != "task.created" {
		t.Fatalf("events = %+v", doc.Events)
	}

	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal export: %v", err)
	}
	for _, key := range []string{`"version"`, `"exported_at"`, `"projects"`, `"tasks"`, `"runs"`,
		`"messages"`, `"templates"`, `"events"`, `"profiles"`, `"skills"`,
		`"memories"`, `"schedules"`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("export JSON missing %s: %s", key, raw)
		}
	}
}

func TestExportProjectsJSONRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	want := []model.Project{
		{
			ID: "prj_a_cleanup_on", Name: "Cleanup on", Path: "/repo/cleanup-on",
			Description: "Keeps Claude scratchpads until cleanup", CleanupClaudeScratchpads: true,
			CreatedAt: testBase, UpdatedAt: testBase,
		},
		{
			ID: "prj_b_cleanup_off", Name: "Cleanup off", Path: "/repo/cleanup-off",
			Description: "Opts out of Claude scratchpad cleanup", Archived: true,
			CleanupClaudeScratchpads: false,
			CreatedAt:                testBase.Add(time.Minute), UpdatedAt: testBase.Add(time.Minute),
		},
	}
	for i := range want {
		if _, err := st.CreateProject(ctx, want[i]); err != nil {
			t.Fatalf("CreateProject(%s): %v", want[i].ID, err)
		}
	}

	doc, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal export: %v", err)
	}
	var decoded Export
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal export: %v", err)
	}
	if len(decoded.Projects) != len(want) {
		t.Fatalf("projects = %+v, want %+v", decoded.Projects, want)
	}
	for i, got := range decoded.Projects {
		p := want[i]
		if got.ID != p.ID || got.Name != p.Name || got.Path != p.Path ||
			got.Description != p.Description || got.Archived != p.Archived ||
			got.CleanupClaudeScratchpads != p.CleanupClaudeScratchpads ||
			!got.CreatedAt.Equal(p.CreatedAt) || !got.UpdatedAt.Equal(p.UpdatedAt) {
			t.Errorf("project %d = %+v, want %+v", i, got, p)
		}
	}
}

// seedRetentionTask inserts one task with a run, a message, an event and the
// matching FTS rows so deletion can be asserted across every table.
func seedRetentionTask(t *testing.T, st *Store, id string, status model.TaskStatus, finished *time.Time, needle string) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Task " + id, Prompt: "prompt " + needle,
		RepoPath: "/repo/retention", AgentKind: "claude", Status: status,
		CreatedAt: testBase, UpdatedAt: testBase, FinishedAt: finished,
	}); err != nil {
		t.Fatalf("CreateTask(%s): %v", id, err)
	}
	runID := "run_" + id
	mustCreateRun(t, st, runID, id, 1, model.RunEnded, testBase)
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: runID, Role: model.RoleAssistant, Kind: model.KindText,
		Content: "message " + needle, CreatedAt: testBase,
	}); err != nil {
		t.Fatalf("AppendMessage(%s): %v", id, err)
	}
	if err := st.AppendEvent(ctx, model.TimelineEvent{
		TaskID: id, RunID: runID, Type: "task.done", CreatedAt: testBase,
	}); err != nil {
		t.Fatalf("AppendEvent(%s): %v", id, err)
	}
}

func TestDeleteTerminalTasksBefore(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	recent := now.Add(-time.Hour)
	cutoff := now.AddDate(0, 0, -7)

	seedRetentionTask(t, st, "tsk_old_done", model.TaskDone, &old, "olddone")
	seedRetentionTask(t, st, "tsk_old_failed", model.TaskFailed, &old, "oldfailed")
	seedRetentionTask(t, st, "tsk_old_stopped", model.TaskStopped, &old, "oldstopped")
	seedRetentionTask(t, st, "tsk_recent_done", model.TaskDone, &recent, "recentdone")
	seedRetentionTask(t, st, "tsk_old_running", model.TaskRunning, &old, "oldrunning")
	seedRetentionTask(t, st, "tsk_old_queued", model.TaskQueued, nil, "oldqueued")

	// A queued follow-up depends on an old finished task: the dependency must
	// survive even though it is terminal and past the cutoff.
	seedRetentionTask(t, st, "tsk_dep_parent", model.TaskDone, &old, "depparent")
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_dep_child", Title: "child", Prompt: "child",
		RepoPath: "/repo/retention", AgentKind: "claude", Status: model.TaskQueued,
		DependsOn: "tsk_dep_parent", CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatalf("CreateTask child: %v", err)
	}
	// Review and waiting are non-terminal too, even though they hold no agent
	// slot. A dependant in either state must also protect its old dependency.
	seedRetentionTask(t, st, "tsk_review_parent", model.TaskDone, &old, "reviewparent")
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_review_child", Title: "review", Prompt: "review",
		RepoPath: "/repo/retention", AgentKind: "claude", Status: model.TaskReview,
		DependsOn: "tsk_review_parent", CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatal(err)
	}
	seedRetentionTask(t, st, "tsk_waiting_parent", model.TaskDone, &old, "waitingparent")
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_waiting_child", Title: "waiting", Prompt: "waiting",
		RepoPath: "/repo/retention", AgentKind: "claude", Status: model.TaskWaiting,
		DependsOn: "tsk_waiting_parent", CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatal(err)
	}

	// An unfinished child protects its parent just as DELETE does: report-back
	// still needs the parent's run. Cover every non-terminal status, including
	// review and waiting, which hold no active agent slot.
	childParents := make([]string, 0, 6)
	for _, status := range []model.TaskStatus{
		model.TaskQueued, model.TaskStarting, model.TaskRunning,
		model.TaskNeedsInput, model.TaskReview, model.TaskWaiting,
	} {
		parentID := "tsk_child_parent_" + string(status)
		childID := "tsk_unfinished_child_" + string(status)
		seedRetentionTask(t, st, parentID, model.TaskDone, &old, parentID)
		if err := st.CreateTask(ctx, model.Task{
			ID: childID, Title: childID, Prompt: childID,
			RepoPath: "/repo/retention", AgentKind: "claude", Status: status,
			ParentID: parentID, CreatedAt: testBase, UpdatedAt: testBase,
		}); err != nil {
			t.Fatalf("CreateTask(%s): %v", childID, err)
		}
		childParents = append(childParents, parentID, childID)
	}

	tasks, err := st.DeleteTerminalTasksBefore(ctx, cutoff, 100)
	if err != nil {
		t.Fatalf("DeleteTerminalTasksBefore: %v", err)
	}
	if len(tasks) != 3 {
		t.Fatalf("deleted %d tasks, want 3", len(tasks))
	}
	for i, id := range []string{"tsk_old_done", "tsk_old_failed", "tsk_old_stopped"} {
		if tasks[i].ID != id || tasks[i].Title != "Task "+id {
			t.Errorf("deleted task %d = %+v, want %s", i, tasks[i], id)
		}
		if _, err := st.GetTask(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("GetTask(%s) error = %v, want not found", id, err)
		}
		if _, err := st.GetRun(ctx, "run_"+id); !errors.Is(err, ErrNotFound) {
			t.Errorf("GetRun(%s) error = %v, want not found", id, err)
		}
		if count, err := st.CountMessages(ctx, "run_"+id); err != nil || count != 0 {
			t.Errorf("messages for %s = %d, %v, want 0", id, count, err)
		}
		events, err := st.ListEvents(ctx, id, 0)
		if err != nil {
			t.Fatalf("ListEvents(%s): %v", id, err)
		}
		if len(events) != 0 {
			t.Errorf("events for %s = %+v, want none", id, events)
		}
	}

	for _, id := range append([]string{
		"tsk_recent_done", "tsk_old_running", "tsk_old_queued",
		"tsk_dep_parent", "tsk_dep_child",
		"tsk_review_parent", "tsk_review_child", "tsk_waiting_parent", "tsk_waiting_child",
	}, childParents...) {
		if _, err := st.GetTask(ctx, id); err != nil {
			t.Errorf("GetTask(%s): %v, want it to survive", id, err)
		}
	}

	// FTS rows for deleted tasks and messages are gone.
	for _, needle := range []string{"olddone", "oldfailed", "oldstopped"} {
		hits, err := st.Search(ctx, "", needle, 10)
		if err != nil {
			t.Fatalf("Search(%s): %v", needle, err)
		}
		if len(hits.Tasks) != 0 || len(hits.Messages) != 0 {
			t.Errorf("Search(%s) = %+v, want no deleted hits", needle, hits)
		}
	}
	hits, err := st.Search(ctx, "", "recentdone", 10)
	if err != nil {
		t.Fatalf("Search(recentdone): %v", err)
	}
	if len(hits.Tasks) != 1 || len(hits.Messages) != 1 {
		t.Fatalf("Search(recentdone) = %+v, want the retained task and message", hits)
	}
	retainedEvents, err := st.ListEvents(ctx, "tsk_recent_done", 0)
	if err != nil {
		t.Fatalf("ListEvents(recent): %v", err)
	}
	if len(retainedEvents) != 1 {
		t.Fatalf("retained events = %+v, want the recent task's event", retainedEvents)
	}

	// Idempotent: nothing else is old enough.
	tasks, err = st.DeleteTerminalTasksBefore(ctx, cutoff, 100)
	if err != nil {
		t.Fatalf("second DeleteTerminalTasksBefore: %v", err)
	}
	if len(tasks) != 0 {
		t.Fatalf("second call deleted %d tasks, want 0", len(tasks))
	}
}

func TestDeleteTerminalTasksBeforeWithRunsCarriesSessionSnapshots(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	seedRetentionTask(t, st, "tsk_snapshot", model.TaskDone, &old, "snapshot")
	run, err := st.GetRun(ctx, "run_tsk_snapshot")
	if err != nil {
		t.Fatal(err)
	}
	run.AgentSessionID = "3054167c-1cd9-4aac-88e3-427fc1e6255f"
	run.WorktreePath = filepath.Join(t.TempDir(), "already-cleaned")
	if err := st.UpdateRun(ctx, *run); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_tsk_snapshot_2", TaskID: "tsk_snapshot", Attempt: 2,
		HerdrSession: "test", AgentKind: "claude", AgentSessionID: run.AgentSessionID,
		Status: model.RunEnded, StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	deleted, err := st.DeleteTerminalTasksBeforeWithRuns(ctx, now.AddDate(0, 0, -7), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 1 || deleted[0].Task.ID != "tsk_snapshot" {
		t.Fatalf("deleted = %+v", deleted)
	}
	if len(deleted[0].Runs) != 2 || deleted[0].Runs[0].AgentSessionID != run.AgentSessionID ||
		deleted[0].Runs[0].WorktreePath != run.WorktreePath {
		t.Fatalf("run snapshots = %+v", deleted[0].Runs)
	}
	if _, err := st.GetRun(ctx, run.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted run still exists: %v", err)
	}
}

func TestDeleteTerminalTasksBeforeSkipsExistingWorktrees(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	cutoff := now.AddDate(0, 0, -7)
	worktreePath := t.TempDir()
	missingPath := filepath.Join(t.TempDir(), "already-cleaned")

	for _, id := range []string{"tsk_a_worktree", "tsk_b_missing", "tsk_c_no_worktree"} {
		seedRetentionTask(t, st, id, model.TaskDone, &old, id)
	}
	first, err := st.GetRun(ctx, "run_tsk_a_worktree")
	if err != nil {
		t.Fatal(err)
	}
	first.WorktreePath = worktreePath
	first.Branch = "platform/kept"
	if err := st.UpdateRun(ctx, *first); err != nil {
		t.Fatal(err)
	}
	// The newest attempt has no checkout, but an older attempt still does. Any
	// surviving path must keep the task and both run records.
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_tsk_a_worktree_2", TaskID: "tsk_a_worktree", Attempt: 2,
		HerdrSession: "test", AgentKind: "claude", Status: model.RunEnded,
		WorktreePath: missingPath, Branch: "platform/kept-retry", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	second, err := st.GetRun(ctx, "run_tsk_b_missing")
	if err != nil {
		t.Fatal(err)
	}
	second.WorktreePath = missingPath
	if err := st.UpdateRun(ctx, *second); err != nil {
		t.Fatal(err)
	}

	// If the check ran while a transaction or open result set held the store's
	// single connection, GetTask inside it would wait for that connection
	// forever. The deadline turns such a hang into a failure. It starts after
	// setup and is generous, because a deadlock never resolves while a loaded
	// -race run is merely slow.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var checkErr error
	checked := make([]string, 0)
	check := RetentionWorktreeCheck(func(taskID string, run model.Run) bool {
		// A read here also proves the check runs without a transaction or an
		// open result set holding the store's single connection.
		if _, err := st.GetTask(ctx, taskID); err != nil {
			checkErr = err
		}
		checked = append(checked, run.ID)
		info, err := os.Stat(run.WorktreePath)
		return err == nil && info.IsDir()
	})

	// The oldest candidate is kept; the bounded batch must still reach the next
	// deletable task instead of starving behind it.
	tasks, err := st.DeleteTerminalTasksBefore(ctx, cutoff, 1, check)
	if err != nil {
		t.Fatalf("DeleteTerminalTasksBefore: %v", err)
	}
	if checkErr != nil {
		t.Fatalf("worktree check could not read the store: %v", checkErr)
	}
	if len(tasks) != 1 || tasks[0].ID != "tsk_b_missing" {
		t.Fatalf("first batch = %+v, want tsk_b_missing", tasks)
	}
	if !slices.Contains(checked, "run_tsk_a_worktree_2") || !slices.Contains(checked, "run_tsk_a_worktree") {
		t.Fatalf("checked runs = %v, want both attempts of the kept task", checked)
	}
	if _, err := st.GetTask(ctx, "tsk_a_worktree"); err != nil {
		t.Fatalf("task with an existing worktree was removed: %v", err)
	}
	if _, err := st.GetRun(ctx, "run_tsk_a_worktree"); err != nil {
		t.Fatalf("kept task's older run was removed: %v", err)
	}

	tasks, err = st.DeleteTerminalTasksBefore(ctx, cutoff, 1, check)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].ID != "tsk_c_no_worktree" {
		t.Fatalf("second batch = %+v, want tsk_c_no_worktree", tasks)
	}

	// Once every recorded path is gone, the retained task becomes eligible.
	if err := os.RemoveAll(worktreePath); err != nil {
		t.Fatal(err)
	}
	tasks, err = st.DeleteTerminalTasksBefore(ctx, cutoff, 1, check)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].ID != "tsk_a_worktree" {
		t.Fatalf("third batch = %+v, want tsk_a_worktree", tasks)
	}
	if _, err := st.GetRun(ctx, "run_tsk_a_worktree"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("run after worktree cleanup = %v, want not found", err)
	}
}

func TestDeleteTerminalTasksBeforeRechecksChildGuardAfterWorktreeCheck(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	cutoff := now.AddDate(0, 0, -7)
	seedRetentionTask(t, st, "tsk_guard_parent", model.TaskDone, &old, "guardparent")
	run, err := st.GetRun(ctx, "run_tsk_guard_parent")
	if err != nil {
		t.Fatal(err)
	}
	run.WorktreePath = filepath.Join(t.TempDir(), "missing")
	if err := st.UpdateRun(ctx, *run); err != nil {
		t.Fatal(err)
	}

	// A child can appear after candidate selection. The delete transaction must
	// apply retentionCutoffSQL again and leave the parent in place. Creating the
	// child from the check also proves no transaction holds the single connection.
	check := RetentionWorktreeCheck(func(string, model.Run) bool {
		if err := st.CreateTask(ctx, model.Task{
			ID: "tsk_guard_child", Title: "child", Prompt: "child",
			RepoPath: "/repo/retention", AgentKind: "claude", Status: model.TaskReview,
			ParentID: "tsk_guard_parent", CreatedAt: testBase, UpdatedAt: testBase,
		}); err != nil {
			t.Fatalf("CreateTask(child): %v", err)
		}
		return false
	})
	tasks, err := st.DeleteTerminalTasksBefore(ctx, cutoff, 100, check)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 0 {
		t.Fatalf("deleted %+v while an unfinished child appeared", tasks)
	}
	if _, err := st.GetTask(ctx, "tsk_guard_parent"); err != nil {
		t.Fatalf("parent was removed: %v", err)
	}

	if err := st.SetTaskStatus(ctx, "tsk_guard_child", model.TaskStopped, ""); err != nil {
		t.Fatal(err)
	}
	tasks, err = st.DeleteTerminalTasksBefore(ctx, cutoff, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].ID != "tsk_guard_parent" {
		t.Fatalf("after the child finished, deleted %+v, want parent", tasks)
	}
}

func TestDeleteTerminalTasksBeforeKeepsWorktreeByDefault(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	cutoff := now.AddDate(0, 0, -7)
	seedRetentionTask(t, st, "tsk_default_worktree", model.TaskFailed, &old, "defaultworktree")
	run, err := st.GetRun(ctx, "run_tsk_default_worktree")
	if err != nil {
		t.Fatal(err)
	}
	run.WorktreePath = t.TempDir()
	if err := st.UpdateRun(ctx, *run); err != nil {
		t.Fatal(err)
	}

	tasks, err := st.DeleteTerminalTasksBefore(ctx, cutoff, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 0 {
		t.Fatalf("deleted %+v despite an existing worktree", tasks)
	}
	if _, err := st.GetRun(ctx, run.ID); err != nil {
		t.Fatalf("worktree record was removed: %v", err)
	}
	if err := os.RemoveAll(run.WorktreePath); err != nil {
		t.Fatal(err)
	}
	tasks, err = st.DeleteTerminalTasksBefore(ctx, cutoff, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].ID != "tsk_default_worktree" {
		t.Fatalf("after cleanup deleted %+v, want tsk_default_worktree", tasks)
	}
}

func TestDeleteTerminalTasksBeforeRejectsZeroCutoff(t *testing.T) {
	st := newTestStore(t)
	if _, err := st.DeleteTerminalTasksBefore(context.Background(), time.Time{}, 100); err == nil {
		t.Fatal("expected an error for a zero cutoff")
	}
}

func TestDeleteTerminalTasksBeforeRejectsZeroLimit(t *testing.T) {
	st := newTestStore(t)
	if _, err := st.DeleteTerminalTasksBefore(context.Background(), time.Now().UTC(), 0); err == nil {
		t.Fatal("expected an error for a zero limit")
	}
}

func TestDeleteTerminalTasksBeforeBoundsBatches(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	cutoff := now.AddDate(0, 0, -7)
	for _, id := range []string{"tsk_batch_a", "tsk_batch_b", "tsk_batch_c"} {
		seedRetentionTask(t, st, id, model.TaskDone, &old, id)
	}

	for _, want := range [][]string{{"tsk_batch_a"}, {"tsk_batch_b"}, {"tsk_batch_c"}, nil} {
		tasks, err := st.DeleteTerminalTasksBefore(ctx, cutoff, 1)
		if err != nil {
			t.Fatalf("DeleteTerminalTasksBefore: %v", err)
		}
		got := make([]string, 0, len(tasks))
		for _, task := range tasks {
			got = append(got, task.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("batch = %v, want %v", got, want)
		}
	}
}

func TestExportEmptyDatabase(t *testing.T) {
	st := newTestStore(t)
	doc, err := st.Export(context.Background())
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if doc.Version != ExportVersion || doc.ExportedAt.IsZero() {
		t.Fatalf("export header = %+v", doc)
	}
	if doc.Projects == nil || doc.Tasks == nil || doc.Runs == nil || doc.Messages == nil ||
		doc.Templates == nil || doc.Events == nil {
		t.Fatalf("export slices must be non-nil: %+v", doc)
	}
	if len(doc.Projects)+len(doc.Tasks)+len(doc.Runs)+len(doc.Messages)+len(doc.Templates)+len(doc.Events) != 0 {
		t.Fatalf("empty database export is not empty: %+v", doc)
	}
}
