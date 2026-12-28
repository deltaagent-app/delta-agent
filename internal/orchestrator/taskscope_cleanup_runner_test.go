//go:build unix

// The runner cases of the task-scope cleanup: connectMachineRunner, the
// in-process runner they need, is unix-only.

package orchestrator

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// createEndedRunnerRun records an ended run of task on runner.
func createEndedRunnerRun(t *testing.T, o *Orchestrator, id, taskID, runner string) {
	t.Helper()
	now := time.Now().UTC()
	if err := o.st.CreateRun(context.Background(), model.Run{ID: id, TaskID: taskID, Attempt: 1, AgentKind: "claude",
		RunnerID: runner, HerdrSession: runnerSession(runner),
		Status: model.RunEnded, StartedAt: now, LastActivityAt: now, EndedAt: &now}); err != nil {
		t.Fatal(err)
	}
}

// Deleting a task removes its wrapper folder on the runner its runs went
// on, also when the task has since moved off that runner, and no other.
func TestDeleteRunnerTaskRemovesItsWrapperFolder(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_scope_del", nil)
	ctx := context.Background()
	now := time.Now()
	createRunnerTask(t, st, "tsk_rscope_gone", fm.id, "/srv/repo", model.TaskDone, now)
	createEndedRunnerRun(t, o, "run_rscope_gone", "tsk_rscope_gone", fm.id)
	// Moved back to this server after a run on the runner.
	createRunnerTask(t, st, "tsk_rscope_moved", "", t.TempDir(), model.TaskDone, now)
	createEndedRunnerRun(t, o, "run_rscope_moved", "tsk_rscope_moved", fm.id)
	createRunnerTask(t, st, "tsk_rscope_kept", fm.id, "/srv/repo", model.TaskDone, now)
	gone := writeScopeDir(t, fm.m.DataDir, "tsk_rscope_gone")
	moved := writeScopeDir(t, fm.m.DataDir, "tsk_rscope_moved")
	kept := writeScopeDir(t, fm.m.DataDir, "tsk_rscope_kept")

	for _, id := range []string{"tsk_rscope_gone", "tsk_rscope_moved"} {
		if _, err := o.DeleteTask(ctx, id); err != nil {
			t.Fatalf("DeleteTask(%s): %v", id, err)
		}
	}
	requireGone(t, gone)
	requireGone(t, moved)
	requireKept(t, kept)
	requireKept(t, filepath.Join(fm.m.DataDir, taskScopeRootName))
}

// Retention removes the wrapper folder on the runner of each task it
// deletes and keeps those of the tasks it keeps.
func TestRetentionRemovesRunnerWrapperFolders(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_scope_ret", nil)
	ctx := context.Background()
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	recent := now.Add(-time.Hour)
	for _, task := range []model.Task{
		{ID: "tsk_rscope_old", Title: "old", Prompt: "old", RepoPath: "/srv/repo", AgentKind: "claude", RunnerID: fm.id,
			Status: model.TaskDone, CreatedAt: old, UpdatedAt: old, FinishedAt: &old},
		{ID: "tsk_rscope_recent", Title: "recent", Prompt: "recent", RepoPath: "/srv/repo", AgentKind: "claude", RunnerID: fm.id,
			Status: model.TaskDone, CreatedAt: recent, UpdatedAt: recent, FinishedAt: &recent},
	} {
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatalf("CreateTask(%s): %v", task.ID, err)
		}
	}
	createEndedRunnerRun(t, o, "run_rscope_old", "tsk_rscope_old", fm.id)
	oldDir := writeScopeDir(t, fm.m.DataDir, "tsk_rscope_old")
	recentDir := writeScopeDir(t, fm.m.DataDir, "tsk_rscope_recent")

	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	o.runRetention(ctx)

	if task, _ := st.GetTask(ctx, "tsk_rscope_old"); task != nil {
		t.Fatal("retention kept the old task")
	}
	requireGone(t, oldDir)
	requireKept(t, recentDir)
}

// A runner that is away keeps the wrapper folder of a task deleted
// meanwhile, and loses it once it connects again; the daily sweep covers
// every connected runner. Folders a task owns, files and names no task id
// maps to stay.
func TestRunnerWrapperFoldersSweptOnConnect(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_scope_away", nil)
	ctx := context.Background()
	now := time.Now()
	createRunnerTask(t, st, "tsk_rscope_away", fm.id, "/srv/repo", model.TaskDone, now)
	createEndedRunnerRun(t, o, "run_rscope_away", "tsk_rscope_away", fm.id)
	createRunnerTask(t, st, "tsk_rscope_live", fm.id, "/srv/repo", model.TaskReview, now)
	away := writeScopeDir(t, fm.m.DataDir, "tsk_rscope_away")
	live := writeScopeDir(t, fm.m.DataDir, "tsk_rscope_live")
	odd := writeScopeDir(t, fm.m.DataDir, "not a task")
	notes := filepath.Join(fm.m.DataDir, taskScopeRootName, "notes.txt")
	if err := os.WriteFile(notes, []byte("not a task\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	o.runnersMu.Lock()
	delete(o.runnerConns, fm.id)
	o.runnersMu.Unlock()
	if _, err := o.DeleteTask(ctx, "tsk_rscope_away"); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	requireKept(t, away)
	// The server's own sweep does not reach a runner that is away.
	o.sweepTaskScopeDirs(ctx)
	requireKept(t, away)

	o.runnersMu.Lock()
	o.runnerConns[fm.id] = fm.rc
	o.runnersMu.Unlock()
	o.sweepConnectedRunnerTaskScope(fm.rc)
	requireGone(t, away)
	requireKept(t, live)
	requireKept(t, odd)
	requireKept(t, notes)

	orphan := writeScopeDir(t, fm.m.DataDir, "tsk_rscope_orphan")
	o.sweepTaskScopeDirs(ctx)
	requireGone(t, orphan)
	requireKept(t, live)
}

// A runner whose removal fails is asked once per pass, not once per task,
// and its sweep ends at the first failure.
func TestRunnerWrapperRemovalFailureAskedOnce(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_scope_fail", nil)
	removes := 0
	refusing := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == runnerapi.PathSysRemove {
			removes++
			runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "refused")
			return
		}
		fm.mux.ServeHTTP(w, r)
	})
	fm.rc.api = runnerapi.Client{HTTP: &http.Client{Transport: handlerTransport{refusing}}}
	ctx := context.Background()

	failed := map[string]bool{}
	o.removeRunnerTaskScopeDirs(ctx, "tsk_rscope_a", []string{fm.id}, failed)
	o.removeRunnerTaskScopeDirs(ctx, "tsk_rscope_b", []string{fm.id}, failed)
	if removes != 1 || !failed[fm.id] {
		t.Fatalf("removes = %d, failed = %v; want one removal and the runner marked", removes, failed)
	}

	createRunnerTask(t, st, "tsk_rscope_owner", fm.id, "/srv/repo", model.TaskReview, time.Now())
	writeScopeDir(t, fm.m.DataDir, "tsk_rscope_one")
	writeScopeDir(t, fm.m.DataDir, "tsk_rscope_two")
	removes = 0
	o.sweepTaskScopeDirs(ctx)
	if removes != 1 {
		t.Fatalf("the sweep asked %d removals of a refusing runner; want 1", removes)
	}
}
