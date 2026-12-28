//go:build unix

package orchestrator

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
)

const leftoverFolder = "/platform/tasks"

// leftoverTree is a machine without systemd whose runs get cgroups of
// Delta Agent's own in a fake tree, with real processes in them: the sweep
// really signals what it finds.
type leftoverTree struct {
	t            *testing.T
	proc, cgroot string
	data         string
}

func newLeftoverTest(t *testing.T) (*Orchestrator, *store.Store, *leftoverTree) {
	t.Helper()
	data := t.TempDir()
	o, st, _ := newPhase3Test(t, func(c *config.Config) { c.Storage.DataDir = data })
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	l := &leftoverTree{t: t, cgroot: stubTaskBoundTree(t, "/platform/server", true), proc: t.TempDir(), data: data}
	setVar(t, &agentCgroupRoot, l.cgroot)
	setVar(t, &agentProcRoot, l.proc)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := o.local().WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	// The fake herdr listens in this process.
	if got := o.local().ServerPID(); got != os.Getpid() {
		t.Fatalf("ServerPID = %d, want %d", got, os.Getpid())
	}
	return o, st, l
}

func (l *leftoverTree) dir(unit string) string {
	return filepath.Join(l.cgroot, filepath.FromSlash(leftoverFolder), unit)
}

// join puts pid in the scope unit.
func (l *leftoverTree) join(unit string, pid int) {
	l.t.Helper()
	b, _ := os.ReadFile(filepath.Join(l.dir(unit), "cgroup.procs"))
	writeTestFile(l.t, filepath.Join(l.dir(unit), "cgroup.procs"), string(b)+strconv.Itoa(pid)+"\n")
	writeTestFile(l.t, filepath.Join(l.proc, strconv.Itoa(pid), "cgroup"), "0::"+leftoverFolder+"/"+unit+"\n")
	writeTestFile(l.t, filepath.Join(l.proc, strconv.Itoa(pid), "comm"), "sleep\n")
}

// leave starts a process in the scope unit, which is empty once it ended.
// ended reports whether it has.
func (l *leftoverTree) leave(unit string) (ended func() bool) {
	l.t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		l.t.Fatal(err)
	}
	l.join(unit, cmd.Process.Pid)
	writeTestFile(l.t, filepath.Join(l.dir(unit), "memory.current"), "5690831667\n")
	var over atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cmd.Wait()
		_ = os.WriteFile(filepath.Join(l.dir(unit), "cgroup.procs"), nil, 0o644)
		over.Store(true)
	}()
	l.t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	return over.Load
}

// mark writes the scope's mark in the data directory data.
func (l *leftoverTree) mark(data, taskID, unit string) {
	path := filepath.Join(data, taskScopeRootName, taskID, unit)
	writeTestFile(l.t, path, path+"\n")
}

// addEndedRun records task with one run that ended ago, or is running for 0.
func addEndedRun(t *testing.T, st *store.Store, taskID, runID, runner string, ago time.Duration) {
	t.Helper()
	now := time.Now().UTC()
	status := model.TaskDone
	run := model.Run{ID: runID, TaskID: taskID, Attempt: 1, AgentKind: "claude", RunnerID: runner, HerdrSession: "s",
		Status: model.RunEnded, StartedAt: now.Add(-time.Hour), LastActivityAt: now}
	if ago == 0 {
		status, run.Status = model.TaskRunning, model.RunRunning
	} else {
		at := now.Add(-ago)
		run.EndedAt = &at
	}
	createTestTask(t, st, taskID, status)
	if err := st.CreateRun(context.Background(), run); err != nil {
		t.Fatal(err)
	}
}

// What a run left in its scope is ended once it is over for good, with what
// it was on the task. A live run's scope, one whose agent may still be
// saving its session, and one this data directory did not start are left
// alone.
func TestSweepLeftovers(t *testing.T) {
	o, st, l := newLeftoverTest(t)
	ctx := context.Background()
	add := func(taskID string, ago time.Duration) (unit string, ended func() bool) {
		runID := strings.Replace(taskID, "tsk", "run", 1)
		addEndedRun(t, st, taskID, runID, "", ago)
		unit = taskScopeUnit(taskID, runID)
		return unit, l.leave(unit)
	}
	unit, ended := add("tsk_ended", time.Minute)
	l.mark(l.data, "tsk_ended", unit)
	unit, saving := add("tsk_saving", 20*time.Second)
	l.mark(l.data, "tsk_saving", unit)
	unit, live := add("tsk_live", 0)
	l.mark(l.data, "tsk_live", unit)
	// A server on a copy of the database, or of the whole data directory.
	_, unmarked := add("tsk_unmarked", time.Hour)
	unit, copied := add("tsk_copied", time.Hour)
	other := filepath.Join(t.TempDir(), unit)
	writeTestFile(t, filepath.Join(l.data, taskScopeRootName, "tsk_copied", unit), other+"\n")
	// A run started before there were marks: its wrapper says as much.
	unit, older := add("tsk_older", time.Hour)
	bin := filepath.Join(l.data, taskScopeRootName, "tsk_older", "bin")
	writeTestFile(t, filepath.Join(bin, "claude"), "#!/bin/sh\n"+shellQuote(filepath.Join(bin, taskScopeKeeperName))+" "+shellQuote(unit)+"\n")
	// A wrapper the next attempt has replaced names that one.
	_, replaced := add("tsk_replaced", time.Hour)
	bin = filepath.Join(l.data, taskScopeRootName, "tsk_replaced", "bin")
	writeTestFile(t, filepath.Join(bin, "claude"), "#!/bin/sh\n"+shellQuote(filepath.Join(bin, taskScopeKeeperName))+" "+shellQuote("delta-agent-task-tsk_replaced-run_2.scope")+"\n")
	// Not a run's.
	tmux := l.leave("tmux-spawn-1.scope")

	now := time.Now()
	o.sweepLeftovers(ctx, now)
	for name, c := range map[string]struct {
		ended func() bool
		want  bool
	}{
		"ended": {ended, true}, "older build": {older, true},
		"saving": {saving, false}, "live": {live, false}, "unmarked": {unmarked, false},
		"copied": {copied, false}, "replaced": {replaced, false}, "tmux": {tmux, false},
	} {
		if got := c.ended(); got != c.want {
			t.Errorf("%s: ended %v, want %v", name, got, c.want)
		}
	}
	ev := lastEvent(t, o, "tsk_ended", "run.leftovers")
	if ev == nil || ev.RunID != "run_ended" || ev.Payload["ended"] != true || fmt.Sprint(ev.Payload["memory"]) != "5.690831667e+09" {
		t.Fatalf("run.leftovers = %+v", ev)
	}
	if procs, _ := ev.Payload["processes"].([]any); len(procs) != 1 || procs[0].(map[string]any)["name"] != "sleep" {
		t.Errorf("processes = %v", ev.Payload["processes"])
	}
	lines := runStatusRows(t, o, "run_ended")
	if len(lines) != 1 || lines[0].ContentMsg == nil || lines[0].ContentMsg.Code != "server.status.leftoversEnded" ||
		lines[0].Content != "A process this run had started was still running after it ended: sleep, using 5.3G of memory. Delta Agent ended it." {
		t.Fatalf("status lines = %+v", lines)
	}
	for _, id := range []string{"saving", "live", "unmarked", "copied", "replaced"} {
		if ev := lastEvent(t, o, "tsk_"+id, "run.leftovers"); ev != nil {
			t.Errorf("%s: run.leftovers = %+v", id, ev)
		}
	}

	// The agent has had its time; nothing is said twice.
	o.sweepLeftovers(ctx, now.Add(sweepInterval))
	if saving() {
		t.Error("ended a scope 40 s after its run")
	}
	o.sweepLeftovers(ctx, now.Add(2*sweepInterval))
	o.sweepLeftovers(ctx, now.Add(2*leftoverAgain))
	if !saving() || live() || unmarked() || copied() {
		t.Errorf("later: saving %v, live %v, unmarked %v, copied %v", saving(), live(), unmarked(), copied())
	}
	if lines := runStatusRows(t, o, "run_ended"); len(lines) != 1 {
		t.Errorf("status lines = %+v, want one", lines)
	}
}

// A task that reached a terminal state is over for good even when its run
// row was never closed: the task's end time gives the agent its grace, and
// a terminal task keeps no process in its scope. A task that has not ended,
// or one whose end is still within the grace, is left alone.
func TestSweepLeftoversOfATerminalTask(t *testing.T) {
	o, st, l := newLeftoverTest(t)
	ctx := context.Background()
	add := func(taskID, runID string, status model.TaskStatus, runStatus model.RunStatus, endedAgo time.Duration) (ended func() bool) {
		task := model.Task{ID: taskID, Title: "test " + taskID, Prompt: "do the thing", RepoPath: t.TempDir(),
			AgentKind: "claude", Status: status}
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		at := time.Now().UTC().Add(-endedAgo)
		task.Status, task.UpdatedAt, task.FinishedAt = status, at, &at
		if err := st.UpdateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		run := model.Run{ID: runID, TaskID: taskID, Attempt: 1, AgentKind: "claude", HerdrSession: "s",
			Status: runStatus, StartedAt: at, LastActivityAt: at}
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
		unit := taskScopeUnit(taskID, runID)
		l.mark(l.data, taskID, unit)
		return l.leave(unit)
	}
	doneOpen := add("tsk_done_open", "run_done_open", model.TaskDone, model.RunRunning, time.Minute)
	doneUnclosed := add("tsk_done_unclosed", "run_done_unclosed", model.TaskDone, model.RunEnded, time.Minute)
	doneRecent := add("tsk_done_recent", "run_done_recent", model.TaskDone, model.RunRunning, 5*time.Second)
	reviewOpen := add("tsk_review_open", "run_review_open", model.TaskReview, model.RunRunning, time.Hour)

	now := time.Now()
	o.sweepLeftovers(ctx, now)
	for name, c := range map[string]struct {
		ended func() bool
		want  bool
	}{
		"done, run still open":    {doneOpen, true},
		"done, run ended no time": {doneUnclosed, true},
		"done just now":           {doneRecent, false},
		"review task":             {reviewOpen, false},
	} {
		if got := c.ended(); got != c.want {
			t.Errorf("%s: ended %v, want %v", name, got, c.want)
		}
	}
	for _, id := range []string{"tsk_done_open", "tsk_done_unclosed"} {
		if ev := lastEvent(t, o, id, "run.leftovers"); ev == nil || ev.Payload["ended"] != true {
			t.Errorf("%s: run.leftovers = %+v", id, ev)
		}
	}
}

// Marking a task done leaves nothing running in its scope: the run ends
// with the task, and after its grace the sweep ends what the run left and
// tells the task.
func TestMarkDoneLeftoversAreEnded(t *testing.T) {
	o, st, l := newLeftoverTest(t)
	ctx := context.Background()
	const taskID, runID = "tsk_markdone", "run_markdone"
	createTestTask(t, st, taskID, model.TaskReview)
	now := time.Now().UTC()
	run := model.Run{ID: runID, TaskID: taskID, Attempt: 1, AgentKind: "claude", HerdrSession: "s",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	unit := taskScopeUnit(taskID, runID)
	l.mark(l.data, taskID, unit)
	ended := l.leave(unit)

	if _, err := o.MarkDone(ctx, taskID); err != nil {
		t.Fatalf("MarkDone: %v", err)
	}
	// The agent has 45 s to save its session before the scope is ended.
	o.sweepLeftovers(ctx, time.Now().Add(leftoverAfter-time.Second))
	if ended() {
		t.Fatal("ended the scope within the grace period")
	}
	o.sweepLeftovers(ctx, time.Now().Add(leftoverAfter+time.Second))
	if !ended() {
		t.Fatal("the scope still runs after its task was marked done")
	}
	ev := lastEvent(t, o, taskID, "run.leftovers")
	if ev == nil || ev.RunID != runID || ev.Payload["ended"] != true {
		t.Fatalf("run.leftovers = %+v", ev)
	}
}

// Task scopes switched off: no scope is looked for.
func TestSweepLeftoversWithScopesOff(t *testing.T) {
	o, st, l := newLeftoverTest(t)
	addEndedRun(t, st, "tsk_off", "run_off", "", time.Hour)
	unit := taskScopeUnit("tsk_off", "run_off")
	l.mark(l.data, "tsk_off", unit)
	ended := l.leave(unit)
	setConfig(o, func(c *config.Config) { c.TaskScope.Enabled = boolp(false) })
	o.sweepLeftovers(context.Background(), time.Now())
	if ended() {
		t.Error("ended a scope with task scopes off")
	}
}

// A scope this server or its terminal runtime runs in is kept, and the task
// says so once, also after a restart of the server.
func TestSweepLeftoversKeepsPlatform(t *testing.T) {
	o, st, l := newLeftoverTest(t)
	ctx := context.Background()
	addEndedRun(t, st, "tsk_kept", "run_kept", "", time.Hour)
	unit := taskScopeUnit("tsk_kept", "run_kept")
	l.mark(l.data, "tsk_kept", unit)
	ended := l.leave(unit)
	l.join(unit, os.Getpid())

	now := time.Now()
	for i := range 3 {
		o.sweepLeftovers(ctx, now.Add(time.Duration(i)*2*leftoverAgain))
	}
	o.leftovers.again = nil
	o.sweepLeftovers(ctx, now)
	if ended() {
		t.Fatal("ended a process of the scope this server runs in")
	}
	ev := lastEvent(t, o, "tsk_kept", "run.leftovers")
	if ev == nil || ev.Payload["ended"] != false || ev.Payload["kept"] != true {
		t.Fatalf("run.leftovers = %+v", ev)
	}
	lines := runStatusRows(t, o, "run_kept")
	if len(lines) != 1 || lines[0].ContentMsg.Code != "server.status.leftoversKept" ||
		!strings.HasPrefix(lines[0].Content, "2 processes this run had started are still running: sleep ×2, using 5.3G of memory. Delta Agent did not end them,") {
		t.Fatalf("status lines = %+v", lines)
	}

	// Delta Agent was started elsewhere since.
	if err := os.RemoveAll(filepath.Join(l.proc, strconv.Itoa(os.Getpid()))); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(l.dir(unit), "cgroup.procs"))
	writeTestFile(t, filepath.Join(l.dir(unit), "cgroup.procs"), strings.ReplaceAll(string(b), strconv.Itoa(os.Getpid())+"\n", ""))
	o.sweepLeftovers(ctx, now.Add(2*leftoverAgain))
	if !ended() || len(runStatusRows(t, o, "run_kept")) != 2 {
		t.Errorf("ended %v, status lines %+v", ended(), runStatusRows(t, o, "run_kept"))
	}
}

// Without a terminal runtime whose process is known, nothing is ended: the
// agents under it might be in the scope.
func TestSweepLeftoversNeedsTheRuntime(t *testing.T) {
	o, st, l := newLeftoverTest(t)
	addEndedRun(t, st, "tsk_rt", "run_rt", "", time.Hour)
	unit := taskScopeUnit("tsk_rt", "run_rt")
	l.mark(l.data, "tsk_rt", unit)
	ended := l.leave(unit)
	client := o.h.Swap(nil)
	o.sweepLeftovers(context.Background(), time.Now())
	if ended() {
		t.Fatal("ended a scope without a known runtime")
	}
	o.h.Store(client)
	o.sweepLeftovers(context.Background(), time.Now())
	if !ended() {
		t.Error("not ended once the runtime was known")
	}
}

// A deleted task's wrapper folder, which holds the mark of its scope, stays
// until what its run left has been ended, and goes with the next sweep.
func TestDeletedTaskLeftovers(t *testing.T) {
	o, st, l := newLeftoverTest(t)
	ctx := context.Background()
	addEndedRun(t, st, "tsk_del", "run_del", "", time.Hour)
	addEndedRun(t, st, "tsk_clean", "run_clean", "", time.Hour)
	unit := taskScopeUnit("tsk_del", "run_del")
	l.mark(l.data, "tsk_del", unit)
	l.mark(l.data, "tsk_clean", taskScopeUnit("tsk_clean", "run_clean"))
	ended := l.leave(unit)
	for _, id := range []string{"tsk_del", "tsk_clean"} {
		if _, err := o.DeleteTask(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	folder := filepath.Join(l.data, taskScopeRootName, "tsk_del")
	requireGone(t, filepath.Join(l.data, taskScopeRootName, "tsk_clean"))
	requireKept(t, folder)
	o.sweepLocalTaskScopeDirs(ctx)
	requireKept(t, folder)

	now := time.Now()
	o.sweepLeftovers(ctx, now)
	if ended() {
		t.Fatal("ended at the first look: when the run ended is not known")
	}
	o.sweepLeftovers(ctx, now.Add(leftoverAfter+time.Second))
	if !ended() {
		t.Fatal("a deleted task's leftovers were not ended")
	}
	// The kernel's scope goes with its last process.
	if err := os.RemoveAll(l.dir(unit)); err != nil {
		t.Fatal(err)
	}
	o.sweepLocalTaskScopeDirs(ctx)
	requireGone(t, folder)
}

// A runner's runs are looked after there, with the marks in its data
// directory; a runner of an older build is left alone.
func TestSweepLeftoversOnARunner(t *testing.T) {
	for _, c := range []struct {
		name     string
		features []string
		want     bool
	}{
		{"ends", []string{runnerapi.FeatureScopeEnd}, true},
		{"older build", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			o, st, l := newLeftoverTest(t)
			fm := connectMachineRunner(t, o, "rnr_left", map[string]string{}, c.features...)
			asked := 0
			fm.mux.HandleFunc("POST "+runnerapi.PathScopeEnd, func(w http.ResponseWriter, r *http.Request) {
				var in runnerapi.ScopeEndRequest
				if !runnerapi.Decode(w, r, &in) {
					return
				}
				asked++
				end, err := agentproc.EndScope(r.Context(), l.proc, l.cgroot, in.Unit, in.Path, nil)
				if err != nil {
					t.Errorf("EndScope: %v", err)
				}
				out := runnerapi.ScopeEndResponse{Memory: end.Memory}
				for _, p := range end.Processes {
					out.Processes = append(out.Processes, runnerapi.ScopeProcess(p))
				}
				runnerapi.WriteJSON(w, http.StatusOK, out)
			})
			addEndedRun(t, st, "tsk_left", "run_left", fm.id, time.Hour)
			unit := taskScopeUnit("tsk_left", "run_left")
			l.mark(fm.m.DataDir, "tsk_left", unit)
			ended := l.leave(unit)

			// This server was started from the runner's task.
			self := filepath.Join(l.proc, strconv.Itoa(os.Getpid()), "cgroup")
			writeTestFile(t, self, "0::"+leftoverFolder+"/"+unit+"\n")
			o.sweepLeftovers(context.Background(), time.Now())
			if ended() || asked > 0 {
				t.Fatal("asked to end the scope this server runs in")
			}
			writeTestFile(t, self, "0::/user.slice\n")

			o.sweepLeftovers(context.Background(), time.Now())
			if ended() != c.want || (asked > 0) != c.want {
				t.Fatalf("ended %v, asked %d times; want %v", ended(), asked, c.want)
			}
			if lines := runStatusRows(t, o, "run_left"); (len(lines) == 1) != c.want {
				t.Errorf("status lines = %+v", lines)
			}
		})
	}
}

// Every run's scope is marked as it is prepared, and stays marked when the
// next attempt replaces the wrapper.
func TestPrepareTaskScopeMarksTheScope(t *testing.T) {
	o, _, l := newLeftoverTest(t)
	ctx := context.Background()
	task := model.Task{ID: "tsk_mark"}
	for _, id := range []string{"run_1", "run_2"} {
		if scope, err := o.prepareTaskScope(ctx, task, model.Run{ID: id, AgentKind: "claude"}); err != nil || scope == nil || scope.Unit == "" {
			t.Fatalf("prepareTaskScope = %+v, %v", scope, err)
		}
	}
	for id, want := range map[string]bool{"run_1": true, "run_2": true, "run_3": false} {
		if got := o.ownsScope(ctx, o.localHost(), task.ID, taskScopeUnit(task.ID, id)); got != want {
			t.Errorf("%s: owned %v, want %v", id, got, want)
		}
	}
	// The build before marks wrote the wrapper alone.
	if err := os.Remove(filepath.Join(l.data, taskScopeRootName, task.ID, taskScopeUnit(task.ID, "run_2"))); err != nil {
		t.Fatal(err)
	}
	if !o.ownsScope(ctx, o.localHost(), task.ID, taskScopeUnit(task.ID, "run_2")) {
		t.Error("the wrapper does not say whose the scope is")
	}
}

// With a systemd user manager the scopes are in the tasks' slice, wherever
// systemd has it; a slice it has not made yet is asked for again later.
func TestScopeFolderWithSystemd(t *testing.T) {
	o, _, _ := newLeftoverTest(t)
	runtimeDir, systemdRun := fakeUserManager(t)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	answer := filepath.Join(t.TempDir(), "answer")
	writeTestFile(t, answer, "\n")
	systemctl := filepath.Join(filepath.Dir(systemdRun), "systemctl")
	writeTestFile(t, systemctl, "#!/bin/sh\n[ \"$*\" = '--user show --property=ControlGroup --value -- deltaagent-tasks.slice' ] && cat "+shellQuote(answer)+"\n")
	if err := os.Chmod(systemctl, 0o755); err != nil {
		t.Fatal(err)
	}
	const slice = "/user.slice/user@1000.service/deltaagent.slice/deltaagent-tasks.slice"
	ctx, now := context.Background(), time.Now()
	folder := func(at time.Time) string { return o.scopeFolderOn(ctx, o.localHost(), at) }
	if got := folder(now); got != "" {
		t.Errorf("no slice yet: %q", got)
	}
	writeTestFile(t, answer, slice+"\n")
	if got := folder(now.Add(time.Minute)); got != "" {
		t.Errorf("asked again after a minute: %q", got)
	}
	if got := folder(now.Add(scopeFolderAgain)); got != slice {
		t.Errorf("folder = %q, want %q", got, slice)
	}
	writeTestFile(t, answer, "/elsewhere\n")
	if got := folder(now.Add(time.Hour)); got != slice {
		t.Errorf("folder = %q, want it kept", got)
	}
}

func TestParseTaskScopeUnit(t *testing.T) {
	for unit, want := range map[string][2]string{
		taskScopeUnit("tsk_a", "run_b"):        {"tsk_a", "run_b"},
		"delta-agent-check-tsk_a-chr_b.scope":  {},
		"delta-agent-task-tsk_a.scope":         {},
		"delta-agent-task--run_b.scope":        {},
		"delta-agent-task-tsk_a-run_b.service": {},
		"tmux-spawn-1-2.scope":                 {},
	} {
		task, run, ok := parseTaskScopeUnit(unit)
		if ok != (want[0] != "") || (ok && (task != want[0] || run != want[1])) {
			t.Errorf("parseTaskScopeUnit(%q) = %q %q %v", unit, task, run, ok)
		}
	}
}

func TestLeftoverWords(t *testing.T) {
	var procs []agentproc.ScopeProcess
	for _, name := range []string{"node", "brave", "brave", "sh", "codex", "python3"} {
		procs = append(procs, agentproc.ScopeProcess{Name: name})
	}
	if got := leftoverNames(procs[:4]); got != "node, brave ×2, sh" {
		t.Errorf("names = %q", got)
	}
	if got := leftoverNames(procs); got != "node, brave ×2, sh, codex, …" {
		t.Errorf("names = %q", got)
	}
	for n, want := range map[int64]string{5690831667: "5.3G", 1 << 30: "1.0G", 48 << 20: "48M", 4096: "1M", 0: "1M"} {
		if got := leftoverSize(n); got != want {
			t.Errorf("leftoverSize(%d) = %q, want %q", n, got, want)
		}
	}
}
