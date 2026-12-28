package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

const (
	// These tests exercise check selection, execution and result recording, not
	// deadline enforcement. Keep their command timeout comfortably above the
	// race suite's scheduling delays; TestCheckTimeoutKillsProcessGroup covers
	// the one-second timeout path explicitly.
	testCheckTimeoutSeconds = 60
)

// --- helpers ---------------------------------------------------------------

func createCheckProject(t *testing.T, st *store.Store) string {
	t.Helper()
	p, err := st.CreateProject(context.Background(), model.Project{Name: "checks", Path: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	return p.ID
}

func createCheck(t *testing.T, o *Orchestrator, projectID, name, command string, timeout int, onReview bool) *model.Check {
	t.Helper()
	c, err := o.CreateCheck(context.Background(), projectID, CheckInput{
		Name: strp(name), Command: strp(command), TimeoutSeconds: intp(timeout),
		RunOnReview: boolp(onReview),
	})
	if err != nil {
		t.Fatalf("CreateCheck %s: %v", name, err)
	}
	return c
}

// createCheckTask stores a task of the project with one run, so the checks
// have a working directory (the task's repo) and a run id.
func createCheckTask(t *testing.T, st *store.Store, projectID, id string, status model.TaskStatus, rubric []string) string {
	t.Helper()
	ctx := context.Background()
	repo := t.TempDir()
	if err := st.CreateTask(ctx, model.Task{
		ID: id, ProjectID: projectID, Title: id, Prompt: "p", RepoPath: repo,
		AgentKind: "claude", Status: status, Rubric: rubric,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	now := time.Now().UTC()
	runStatus := model.RunRunning
	if status.Terminal() {
		runStatus = model.RunEnded
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: runStatus, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	return repo
}

// seedLive registers a live run in memory, as attach would.
func seedLive(o *Orchestrator, id string, status model.TaskStatus) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.active[id] = &activeRun{
		task: model.Task{ID: id, Status: status},
		run:  model.Run{ID: "run_" + id, TaskID: id, Status: model.RunRunning},
	}
}

// waitChecks polls the task's latest check results until ok accepts them.
func waitChecks(t *testing.T, st *store.Store, taskID string, ok func([]model.CheckRun) bool) []model.CheckRun {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	var runs []model.CheckRun
	for time.Now().Before(deadline) {
		var err error
		runs, err = st.LatestCheckRuns(context.Background(), taskID)
		if err != nil {
			t.Fatalf("LatestCheckRuns: %v", err)
		}
		if ok(runs) {
			return runs
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("checks of %s never reached the expected state; last: %+v", taskID, runs)
	return nil
}

// waitEvents polls the task's timeline until it has n events of typ. A check's
// result is stored just before its event, so a test that saw the result still
// has to wait for the event.
func waitEvents(t *testing.T, st *store.Store, taskID, typ string, n int) []model.TimelineEvent {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		evs := eventsOf(t, st, taskID, typ)
		if len(evs) >= n {
			return evs
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("%s events of %s = %d, want %d", typ, taskID, len(evs), n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func allStatus(want model.CheckRunStatus, n int) func([]model.CheckRun) bool {
	return func(runs []model.CheckRun) bool {
		if len(runs) != n {
			return false
		}
		for _, r := range runs {
			if r.Status != want {
				return false
			}
		}
		return true
	}
}

func taskStatus(t *testing.T, st *store.Store, id string) model.TaskStatus {
	t.Helper()
	task, err := st.GetTask(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	return task.Status
}

// --- definitions -----------------------------------------------------------

func TestCheckDefinitionValidation(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)

	if _, err := o.CreateCheck(ctx, "", CheckInput{Name: strp("verify"), Command: strp("true")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("check without project: err = %v, want ErrInvalid", err)
	}
	c, err := o.CreateCheck(ctx, project, CheckInput{Name: strp(" verify "), Command: strp("make verify")})
	if err != nil {
		t.Fatalf("CreateCheck: %v", err)
	}
	if c.Name != "verify" || c.TimeoutSeconds != defaultCheckTimeoutSeconds || !c.Enabled || !c.RunOnReview {
		t.Fatalf("defaults = %+v", c)
	}
	for name, in := range map[string]CheckInput{
		"duplicate name": {Name: strp("VERIFY"), Command: strp("true")},
		"no command":     {Name: strp("lint"), Command: strp("  ")},
		"no name":        {Command: strp("true")},
		"timeout":        {Name: strp("slow"), Command: strp("true"), TimeoutSeconds: intp(maxCheckTimeoutSeconds + 1)},
		"negative":       {Name: strp("neg"), Command: strp("true"), TimeoutSeconds: intp(-1)},
	} {
		if _, err := o.CreateCheck(ctx, project, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	updated, err := o.UpdateCheck(ctx, c.ID, CheckInput{Enabled: boolp(false), TimeoutSeconds: intp(30)})
	if err != nil {
		t.Fatalf("UpdateCheck: %v", err)
	}
	if updated.Enabled || updated.TimeoutSeconds != 30 || updated.Command != "make verify" {
		t.Fatalf("updated = %+v", updated)
	}
	if err := o.DeleteCheck(ctx, c.ID); err != nil {
		t.Fatalf("DeleteCheck: %v", err)
	}
	if _, err := o.GetCheck(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted check: err = %v, want ErrNotFound", err)
	}
}

// --- execution -------------------------------------------------------------

func TestChecksRunOnReviewPassAndFail(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	createCheck(t, o, project, "pass", "true", testCheckTimeoutSeconds, true)
	createCheck(t, o, project, "fail", "echo boom >&2; exit 3", testCheckTimeoutSeconds, true)
	createCheck(t, o, project, "manual only", "true", testCheckTimeoutSeconds, false)
	off := createCheck(t, o, project, "off", "true", testCheckTimeoutSeconds, true)
	if _, err := o.UpdateCheck(ctx, off.ID, CheckInput{Enabled: boolp(false)}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	repo := createCheckTask(t, st, project, "tsk_rv", model.TaskRunning, []string{"Tests pass"})
	seedLive(o, "tsk_rv", model.TaskRunning)
	sub, unsubscribe := o.Bus().Subscribe()
	defer unsubscribe()

	if err := o.transition("tsk_rv", model.TaskReview, model.RunRunning, ""); err != nil {
		t.Fatalf("transition: %v", err)
	}
	runs := waitChecks(t, st, "tsk_rv", func(runs []model.CheckRun) bool {
		return len(runs) == 2 && !runs[0].Status.Pending() && !runs[1].Status.Pending()
	})
	byName := make(map[string]model.CheckRun, len(runs))
	for _, run := range runs {
		byName[run.Name] = run
	}
	pass, fail := byName["pass"], byName["fail"]
	if pass.Name != "pass" || pass.Status != model.CheckPassed || pass.ExitCode == nil || *pass.ExitCode != 0 {
		t.Fatalf("pass check = %+v", pass)
	}
	if fail.Name != "fail" || fail.Status != model.CheckFailed || fail.ExitCode == nil || *fail.ExitCode != 3 {
		t.Fatalf("fail check = %+v", fail)
	}
	if !strings.Contains(fail.Output, "boom") || fail.Dir != repo || fail.Source != model.CheckSourceReview {
		t.Fatalf("fail check output/dir/source = %q %q %q", fail.Output, fail.Dir, fail.Source)
	}
	if pass.RunID != "run_tsk_rv" || pass.StartedAt == nil || pass.FinishedAt == nil {
		t.Fatalf("pass check bookkeeping = %+v", pass)
	}

	// A check never moves the task and never ticks the rubric.
	if got := taskStatus(t, st, "tsk_rv"); got != model.TaskReview {
		t.Fatalf("task status = %s, want review", got)
	}
	if checks, _ := st.ListRubricChecks(ctx, "tsk_rv"); len(checks) != 0 {
		t.Fatalf("rubric checks = %+v, want none", checks)
	}

	// The detail view carries both results plus the count of enabled checks
	// (pass, fail, manual only).
	view, err := o.GetTask(ctx, "tsk_rv")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	viewByName := make(map[string]model.CheckRun, len(view.Checks))
	for _, run := range view.Checks {
		viewByName[run.Name] = run
	}
	if len(view.Checks) != 2 || viewByName["pass"].Status != model.CheckPassed ||
		viewByName["fail"].Status != model.CheckFailed || view.ChecksDefined != 3 {
		t.Fatalf("view checks = %+v defined=%d", view.Checks, view.ChecksDefined)
	}

	// Timeline: one passed, one failed.
	passed := waitEvents(t, st, "tsk_rv", "check.passed", 1)
	failed := waitEvents(t, st, "tsk_rv", "check.failed", 1)
	if len(passed) != 1 || len(failed) != 1 {
		t.Fatalf("timeline passed=%d failed=%d, want 1/1", len(passed), len(failed))
	}
	if failed[0].Payload["name"] != "fail" {
		t.Errorf("check.failed payload = %+v", failed[0].Payload)
	}

	// SSE notifications carry the task id.
	sawCheck := false
	for len(sub) > 0 {
		if ev := <-sub; ev.Type == events.CheckUpdated && ev.TaskID == "tsk_rv" {
			sawCheck = true
		}
	}
	if !sawCheck {
		t.Fatal("no check.updated notification")
	}
}

func TestCheckTimeoutKillsProcessGroup(t *testing.T) {
	o, st := newTestOrchestrator(t)
	project := createCheckProject(t, st)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	createCheck(t, o, project, "slow", "sleep 60 & echo $! > "+pidFile+"; sleep 60", 1, true)
	createCheckTask(t, st, project, "tsk_to", model.TaskRunning, nil)
	seedLive(o, "tsk_to", model.TaskRunning)

	start := time.Now()
	if err := o.transition("tsk_to", model.TaskReview, model.RunRunning, ""); err != nil {
		t.Fatalf("transition: %v", err)
	}
	runs := waitChecks(t, st, "tsk_to", allStatus(model.CheckTimeout, 1))
	if elapsed := time.Since(start); elapsed > 8*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
	if !strings.Contains(runs[0].Reason, "timed out") {
		t.Fatalf("reason = %q", runs[0].Reason)
	}
	assertProcessGone(t, pidFile)
	if got := taskStatus(t, st, "tsk_to"); got != model.TaskReview {
		t.Fatalf("task status = %s, want review", got)
	}
}

func TestCheckKillsBackgroundChildrenAfterExit(t *testing.T) {
	o, st := newTestOrchestrator(t)
	project := createCheckProject(t, st)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	createCheck(t, o, project, "stray", "sleep 60 >/dev/null 2>&1 & echo $! > "+pidFile+"; exit 0", testCheckTimeoutSeconds, true)
	createCheckTask(t, st, project, "tsk_bg", model.TaskStopped, nil)

	if _, err := o.RunChecks(context.Background(), "tsk_bg", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	waitChecks(t, st, "tsk_bg", allStatus(model.CheckPassed, 1))
	assertProcessGone(t, pidFile)
}

// assertProcessGone waits for the pid in path to disappear (an orphan is
// reaped by init shortly after it is killed).
func assertProcessGone(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid file: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("pid %q: %v", raw, err)
	}
	deadline := time.Now().Add(testWaitBound(t))
	for time.Now().Before(deadline) {
		if processMissing(pid) {
			return
		}
		// A killed orphan can linger as a zombie until init reaps it.
		if stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")); err == nil &&
			strings.Contains(string(stat), ") Z ") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	killPID(pid)
	t.Fatalf("child process %d survived the check", pid)
}

func TestCheckOutputIsCappedToTail(t *testing.T) {
	o, st := newTestOrchestrator(t)
	project := createCheckProject(t, st)
	createCheck(t, o, project, "loud",
		`head -c 200000 /dev/zero | tr '\0' a; printf '\n\033[31mEND\033[0m\n'`, testCheckTimeoutSeconds, true)
	createCheckTask(t, st, project, "tsk_out", model.TaskFailed, nil)

	if _, err := o.RunChecks(context.Background(), "tsk_out", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	runs := waitChecks(t, st, "tsk_out", allStatus(model.CheckPassed, 1))
	out := runs[0].Output
	if len(out) > maxCheckOutput || len(out) < maxCheckOutput-64 {
		t.Fatalf("output length = %d, want about %d", len(out), maxCheckOutput)
	}
	if !runs[0].OutputTruncated || !strings.HasSuffix(out, "\nEND\n") {
		t.Fatalf("truncated=%v tail=%q", runs[0].OutputTruncated, out[len(out)-20:])
	}
}

func TestChecksCancelledByReplyAndRerunOnSettle(t *testing.T) {
	o, st := newTestOrchestrator(t)
	project := createCheckProject(t, st)
	createCheck(t, o, project, "long", "sleep 30", 60, true)
	createCheckTask(t, st, project, "tsk_reply", model.TaskRunning, nil)
	seedLive(o, "tsk_reply", model.TaskRunning)

	if err := o.transition("tsk_reply", model.TaskReview, model.RunRunning, ""); err != nil {
		t.Fatalf("transition review: %v", err)
	}
	first := waitChecks(t, st, "tsk_reply", allStatus(model.CheckRunning, 1))[0]

	// A reply sends the task back to work: the running check is killed.
	start := time.Now()
	if err := o.transition("tsk_reply", model.TaskRunning, model.RunRunning, ""); err != nil {
		t.Fatalf("transition running: %v", err)
	}
	cancelled := waitChecks(t, st, "tsk_reply", allStatus(model.CheckCancelled, 1))[0]
	if cancelled.ID != first.ID || cancelled.Reason != "the task went back to work" {
		t.Fatalf("cancelled = %+v", cancelled)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("cancel took %s", time.Since(start))
	}

	// The next settle runs them again as a new execution.
	if err := o.transition("tsk_reply", model.TaskReview, model.RunRunning, ""); err != nil {
		t.Fatalf("transition review again: %v", err)
	}
	second := waitChecks(t, st, "tsk_reply", allStatus(model.CheckRunning, 1))[0]
	if second.ID == first.ID {
		t.Fatal("settle did not start a new execution")
	}

	// Stop kills it too.
	if _, err := o.StopTask(context.Background(), "tsk_reply"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	stopped := waitChecks(t, st, "tsk_reply", allStatus(model.CheckCancelled, 1))[0]
	if stopped.ID != second.ID || stopped.Reason != errChecksStopped.Error() {
		t.Fatalf("stopped = %+v", stopped)
	}
	if evs := waitEvents(t, st, "tsk_reply", "check.cancelled", 2); len(evs) != 2 {
		t.Fatalf("check.cancelled events = %d, want 2", len(evs))
	}
}

func TestStopCancelsManualChecksOfStoppedTask(t *testing.T) {
	o, st := newTestOrchestrator(t)
	project := createCheckProject(t, st)
	createCheck(t, o, project, "long", "sleep 30", 60, true)
	createCheck(t, o, project, "after", "true", 60, true)
	createCheckTask(t, st, project, "tsk_ms", model.TaskStopped, nil)

	if _, err := o.RunChecks(context.Background(), "tsk_ms", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	waitChecks(t, st, "tsk_ms", func(runs []model.CheckRun) bool {
		return len(runs) == 2 && runs[0].Status == model.CheckRunning && runs[1].Status == model.CheckQueued
	})
	if _, err := o.StopTask(context.Background(), "tsk_ms"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	runs := waitChecks(t, st, "tsk_ms", allStatus(model.CheckCancelled, 2))
	if runs[1].StartedAt != nil {
		t.Fatalf("queued check started: %+v", runs[1])
	}
}

func TestRunChecksRefusedWhileWorking(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	check := createCheck(t, o, project, "verify", "true", testCheckTimeoutSeconds, true)

	createCheckTask(t, st, project, "tsk_busy", model.TaskRunning, nil)
	seedLive(o, "tsk_busy", model.TaskRunning)
	if _, err := o.RunChecks(ctx, "tsk_busy", RunChecksInput{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("running task: err = %v, want conflict", err)
	}
	createCheckTask(t, st, project, "tsk_q", model.TaskQueued, nil)
	if _, err := o.RunChecks(ctx, "tsk_q", RunChecksInput{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("queued task: err = %v, want conflict", err)
	}
	createCheckTask(t, st, project, "tsk_done", model.TaskDone, nil)
	if _, err := o.RunChecks(ctx, "tsk_done", RunChecksInput{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("done task: err = %v, want conflict", err)
	}
	if _, err := o.RunChecks(ctx, "tsk_missing", RunChecksInput{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing task: err = %v, want not found", err)
	}

	// One check by id, on a task in review.
	createCheckTask(t, st, project, "tsk_one", model.TaskReview, nil)
	view, err := o.RunChecks(ctx, "tsk_one", RunChecksInput{CheckID: check.ID})
	if err != nil {
		t.Fatalf("RunChecks one: %v", err)
	}
	if len(view.Checks) != 1 || view.Checks[0].Source != model.CheckSourceManual {
		t.Fatalf("view checks = %+v", view.Checks)
	}
	waitChecks(t, st, "tsk_one", allStatus(model.CheckPassed, 1))

	// A check of another project is not found.
	other := createCheckProject(t, st)
	foreign := createCheck(t, o, other, "foreign", "true", testCheckTimeoutSeconds, true)
	if _, err := o.RunChecks(ctx, "tsk_one", RunChecksInput{CheckID: foreign.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign check: err = %v, want not found", err)
	}
}

func TestReviewWithoutChecksQueuesNothing(t *testing.T) {
	o, st := newTestOrchestrator(t)
	project := createCheckProject(t, st)
	createCheck(t, o, project, "manual", "true", testCheckTimeoutSeconds, false)
	createCheckTask(t, st, project, "tsk_none", model.TaskRunning, nil)
	seedLive(o, "tsk_none", model.TaskRunning)
	if err := o.transition("tsk_none", model.TaskReview, model.RunRunning, ""); err != nil {
		t.Fatalf("transition: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if runs, _ := st.LatestCheckRuns(context.Background(), "tsk_none"); len(runs) != 0 {
		t.Fatalf("runs = %+v, want none", runs)
	}
}

func TestCheckEnvironmentDropsPlatformToken(t *testing.T) {
	t.Setenv(envPlatformToken, "secret")
	o, st := newTestOrchestrator(t)
	project := createCheckProject(t, st)
	createCheck(t, o, project, "env", `test -z "${DELTA_AGENT_TOKEN:-}" && test -n "$HOME"`, testCheckTimeoutSeconds, true)
	createCheckTask(t, st, project, "tsk_env", model.TaskStopped, nil)
	if _, err := o.RunChecks(context.Background(), "tsk_env", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	waitChecks(t, st, "tsk_env", allStatus(model.CheckPassed, 1))
}

func TestCheckMissingDirectoryIsError(t *testing.T) {
	o, st := newTestOrchestrator(t)
	project := createCheckProject(t, st)
	createCheck(t, o, project, "verify", "true", testCheckTimeoutSeconds, true)
	repo := createCheckTask(t, st, project, "tsk_gone", model.TaskStopped, nil)
	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}
	if _, err := o.RunChecks(context.Background(), "tsk_gone", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	runs := waitChecks(t, st, "tsk_gone", allStatus(model.CheckError, 1))
	if !strings.Contains(runs[0].Reason, "does not exist") {
		t.Fatalf("reason = %q", runs[0].Reason)
	}
}

func TestChecksBoundedAcrossTasks(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	createCheck(t, o, project, "wait", "sleep 1", testCheckTimeoutSeconds, true)
	ids := []string{"tsk_c1", "tsk_c2", "tsk_c3"}
	for _, id := range ids {
		createCheckTask(t, st, project, id, model.TaskStopped, nil)
		if _, err := o.RunChecks(ctx, id, RunChecksInput{}); err != nil {
			t.Fatalf("RunChecks %s: %v", id, err)
		}
	}
	// The peak is read from the recorded intervals, not by polling: tasks
	// read one after another can show a finished check as running next to
	// the one that took its slot. A check's start is taken after its batch
	// holds a slot and its finish before the slot is let go, so the
	// intervals overlap at most as much as the slots allow.
	var spans [][2]time.Time
	for _, id := range ids {
		runs := waitChecks(t, st, id, allStatus(model.CheckPassed, 1))
		for _, r := range runs {
			if r.StartedAt == nil || r.FinishedAt == nil {
				t.Fatalf("check run %s has no start or finish: %+v", r.ID, r)
			}
			spans = append(spans, [2]time.Time{*r.StartedAt, *r.FinishedAt})
		}
	}
	peak := 0
	for _, at := range spans {
		n := 0
		for _, s := range spans {
			if !s[0].After(at[0]) && at[0].Before(s[1]) {
				n++
			}
		}
		peak = max(peak, n)
	}
	if peak > maxConcurrentCheckTasks || peak == 0 {
		t.Fatalf("peak running = %d, want 1..%d (spans %v)", peak, maxConcurrentCheckTasks, spans)
	}
}

func TestInterruptedChecksMarkedAtBoot(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	rows, err := st.QueueCheckRuns(ctx, []model.CheckRun{
		{TaskID: "tsk_boot", CheckID: "chk_a", Name: "a", Command: "true"},
		{TaskID: "tsk_boot", CheckID: "chk_b", Name: "b", Command: "true"},
	})
	if err != nil {
		t.Fatalf("QueueCheckRuns: %v", err)
	}
	if ok, err := st.StartCheckRun(ctx, rows[0].ID, time.Now()); err != nil || !ok {
		t.Fatalf("StartCheckRun: %v %v", ok, err)
	}
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	o := New(Deps{Config: cfg, Store: st, Bus: events.New()})
	t.Cleanup(o.Close)
	latest, err := st.LatestCheckRuns(ctx, "tsk_boot")
	if err != nil {
		t.Fatalf("LatestCheckRuns: %v", err)
	}
	if len(latest) != 2 {
		t.Fatalf("latest = %+v", latest)
	}
	for _, r := range latest {
		if r.Status != model.CheckError || r.Reason != "interrupted" || r.FinishedAt == nil {
			t.Fatalf("row = %+v, want error/interrupted", r)
		}
	}
}

func TestCloseInterruptsRunningChecks(t *testing.T) {
	o, st := newTestOrchestrator(t)
	project := createCheckProject(t, st)
	createCheck(t, o, project, "long", "sleep 30", 60, true)
	createCheckTask(t, st, project, "tsk_close", model.TaskStopped, nil)
	if _, err := o.RunChecks(context.Background(), "tsk_close", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	waitChecks(t, st, "tsk_close", allStatus(model.CheckRunning, 1))
	o.Close()
	o.Close() // safe twice
	runs, _ := st.LatestCheckRuns(context.Background(), "tsk_close")
	if len(runs) != 1 || runs[0].Status != model.CheckError || runs[0].Reason != "interrupted" {
		t.Fatalf("runs after close = %+v", runs)
	}
}

func TestMarkDoneRecordsCheckState(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	createCheck(t, o, project, "fail", "false", testCheckTimeoutSeconds, true)
	createCheckTask(t, st, project, "tsk_dn", model.TaskRunning, nil)
	seedLive(o, "tsk_dn", model.TaskRunning)
	if err := o.transition("tsk_dn", model.TaskReview, model.RunRunning, ""); err != nil {
		t.Fatalf("transition: %v", err)
	}
	waitChecks(t, st, "tsk_dn", allStatus(model.CheckFailed, 1))

	// No server-side gate: done goes through and records the failing check.
	if _, err := o.MarkDone(ctx, "tsk_dn"); err != nil {
		t.Fatalf("MarkDone: %v", err)
	}
	evs, _ := st.ListEvents(ctx, "tsk_dn", 100)
	for _, ev := range evs {
		if ev.Type != "task.done" {
			continue
		}
		checks, ok := ev.Payload["checks"].([]any)
		if !ok || len(checks) != 1 {
			t.Fatalf("task.done payload = %+v", ev.Payload)
		}
		entry, _ := checks[0].(map[string]any)
		if entry["name"] != "fail" || entry["status"] != "failed" {
			t.Fatalf("task.done check entry = %+v", entry)
		}
		return
	}
	t.Fatal("no task.done event")
}

// --- rubric binding --------------------------------------------------------

func TestRubricCriterionBindsCheck(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createCheckProject(t, st)
	verify := createCheck(t, o, project, "verify", "true", testCheckTimeoutSeconds, true)

	if _, err := o.CreateRubric(ctx, project, RubricInput{
		Name: strp("bad"), Criteria: &[]string{"a"}, CheckIDs: &[]string{"chk_missing"},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown check: err = %v, want ErrInvalid", err)
	}
	if _, err := o.CreateRubric(ctx, project, RubricInput{
		Name: strp("long"), Criteria: &[]string{"a"}, CheckIDs: &[]string{"", verify.ID},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("too many bindings: err = %v, want ErrInvalid", err)
	}
	other := createCheckProject(t, st)
	foreign := createCheck(t, o, other, "foreign", "true", testCheckTimeoutSeconds, true)
	if _, err := o.CreateRubric(ctx, project, RubricInput{
		Name: strp("foreign"), Criteria: &[]string{"a"}, CheckIDs: &[]string{foreign.ID},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("foreign check: err = %v, want ErrInvalid", err)
	}

	rubric, err := o.CreateRubric(ctx, project, RubricInput{
		Name:     strp("Ready"),
		Criteria: &[]string{"Docs updated", "make verify passes"},
		CheckIDs: &[]string{"", verify.ID},
	})
	if err != nil {
		t.Fatalf("CreateRubric: %v", err)
	}
	if len(rubric.CheckIDs) != 2 || rubric.CheckIDs[1] != verify.ID {
		t.Fatalf("binding = %+v", rubric.CheckIDs)
	}
	// Reordering criteria without check_ids keeps each binding with its text.
	reordered, err := o.UpdateRubric(ctx, rubric.ID, RubricInput{
		Criteria: &[]string{"make verify passes", "Docs updated", "Changelog"},
	})
	if err != nil {
		t.Fatalf("UpdateRubric: %v", err)
	}
	if len(reordered.CheckIDs) != 3 || reordered.CheckIDs[0] != verify.ID || reordered.CheckIDs[1] != "" {
		t.Fatalf("realigned binding = %+v", reordered.CheckIDs)
	}

	// The task snapshots the binding with the criteria.
	task, err := o.CreateTask(ctx, CreateTaskInput{
		ProjectID: project, Prompt: "ship", RepoPath: t.TempDir(), AgentKind: "claude",
		Autostart: boolp(false), RubricID: rubric.ID,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if len(task.RubricCheckIDs) != 3 || task.RubricCheckIDs[0] != verify.ID {
		t.Fatalf("task binding = %+v", task.RubricCheckIDs)
	}
	// Unbinding in the library does not rewrite the task's snapshot.
	if _, err := o.UpdateRubric(ctx, rubric.ID, RubricInput{CheckIDs: &[]string{}}); err != nil {
		t.Fatalf("unbind: %v", err)
	}
	again, err := o.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if len(again.RubricCheckIDs) != 3 || again.RubricCheckIDs[0] != verify.ID {
		t.Fatalf("snapshot after library edit = %+v", again.RubricCheckIDs)
	}
	lib, _ := o.GetRubric(ctx, rubric.ID)
	if lib.CheckIDs != nil {
		t.Fatalf("library binding after unbind = %+v", lib.CheckIDs)
	}

	// Deleting a bound check unbinds it in the library, so the rubric stays
	// editable; the task's snapshot keeps the binding as history.
	if _, err := o.UpdateRubric(ctx, rubric.ID, RubricInput{CheckIDs: &[]string{"", verify.ID}}); err != nil {
		t.Fatalf("rebind: %v", err)
	}
	if err := o.DeleteCheck(ctx, verify.ID); err != nil {
		t.Fatalf("DeleteCheck: %v", err)
	}
	if lib, _ := o.GetRubric(ctx, rubric.ID); lib.CheckIDs != nil {
		t.Fatalf("binding after check delete = %+v", lib.CheckIDs)
	}
	if _, err := o.UpdateRubric(ctx, rubric.ID, RubricInput{Description: strp("still editable")}); err != nil {
		t.Fatalf("edit after check delete: %v", err)
	}
	if again, _ := o.GetTask(ctx, task.ID); len(again.RubricCheckIDs) != 3 || again.RubricCheckIDs[0] != verify.ID {
		t.Fatalf("snapshot after check delete = %+v", again.RubricCheckIDs)
	}

	// An unbound rubric keeps working exactly as before.
	plain, err := o.CreateRubric(ctx, project, RubricInput{Name: strp("Plain"), Criteria: &[]string{"x"}})
	if err != nil {
		t.Fatalf("CreateRubric plain: %v", err)
	}
	if plain.CheckIDs != nil {
		t.Fatalf("plain binding = %+v", plain.CheckIDs)
	}
	plainTask, err := o.CreateTask(ctx, CreateTaskInput{
		ProjectID: project, Prompt: "p", RepoPath: t.TempDir(), AgentKind: "claude",
		Autostart: boolp(false), RubricID: plain.ID,
	})
	if err != nil {
		t.Fatalf("CreateTask plain: %v", err)
	}
	if plainTask.RubricCheckIDs != nil || len(plainTask.Rubric) != 1 {
		t.Fatalf("plain task = %+v / %+v", plainTask.Rubric, plainTask.RubricCheckIDs)
	}
}
