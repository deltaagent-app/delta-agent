//go:build unix

package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/tunnel"
	"deltaagent.app/delta-agent/internal/userauth"
)

// finishWorld is a project with a repository, an agent on Autopilot in a
// thread, and a task it started that has everything an agent needs to finish
// it by itself. Each test takes one thing away.
type finishWorld struct {
	t       *testing.T
	o       *Orchestrator
	project *model.Project
	repo    string
	check   *model.Check
	owner   string
	thread  string
	// runner is the runner the task works on, and disconnect takes it away.
	runner     string
	disconnect func()
	// task is the task, dir its worktree on branch, and commit its work.
	task, dir, branch, commit string
	base                      string // the commit of main it started from
}

type finishSetup struct {
	level  model.Autonomy
	owner  string
	rubric []string
	// runner, when set, has the task work on a runner that connects so.
	runner *testRunnerOptions
}

func newFinishWorld(t *testing.T) *finishWorld { return newFinishWorldWith(t, finishSetup{}) }

func newFinishWorldWith(t *testing.T, s finishSetup) *finishWorld {
	t.Helper()
	// The start world leaves only fake agents on the PATH.
	repo, path := newGitRepo(t), os.Getenv("PATH")
	o := newStartWorld(t).o
	if s.level == "" {
		s.level = model.AutonomyAutopilot
	}
	if s.owner == "" {
		s.owner = chatOwner
	}
	w := &finishWorld{t: t, o: o, repo: repo, owner: s.owner}
	w.project = createTestProject(t, o, "Shop", w.repo)
	w.check = createCheck(t, o, w.project.ID, "unit", "test -f a.txt", testCheckTimeoutSeconds, false)
	w.thread = agentThread(t, o, w.owner, s.level, w.project.ID)
	w.task = startedID(t, actingTurn(t, o, w.owner, w.thread, startTaskCall(w.project.ID, "Fix the export", nil))[0])
	t.Setenv("PATH", path)
	if s.runner != nil {
		w.runner, w.disconnect = connectTestRunnerWith(t, o, "box", *s.runner)
		w.exec(`UPDATE task SET runner_id = ? WHERE id = ?`, w.runner, w.task)
	}
	w.settle(s.rubric)
	w.runChecks()
	for i := range s.rubric {
		w.confirm(i, model.RubricStatePass)
	}
	return w
}

// settle gives the started task a run that worked in a worktree and settled.
func (w *finishWorld) settle(rubric []string) {
	w.t.Helper()
	ctx := w.t.Context()
	w.base = strings.TrimSpace(gitOutput(w.t, w.repo, "rev-parse", "main"))
	w.dir, w.branch = filepath.Join(w.t.TempDir(), "wt"), "delta/export"
	gitRun(w.t, w.repo, "worktree", "add", "-q", "-b", w.branch, w.dir)
	w.commit = commitFile(w.t, w.dir, "work.txt", "work\n", "work")
	task := w.now()
	task.Status, task.Rubric, task.Worktree, task.RepoPath = model.TaskReview, rubric, true, w.repo
	if err := w.o.st.UpdateTask(ctx, *task); err != nil {
		w.t.Fatal(err)
	}
	setTask(w.t, w.o, w.task, model.TaskReview)
	now := time.Now().UTC()
	run := model.Run{ID: "run_" + w.task, TaskID: w.task, Attempt: 1, HerdrSession: "s", AgentKind: "claude", Status: model.RunRunning, RunnerID: w.runner,
		StartedAt: now, LastActivityAt: now, PromptDeliveryID: "seq:1", WorktreePath: w.dir, Branch: w.branch, BaseBranch: "main", BaseCommit: w.base}
	if err := w.o.st.CreateRun(ctx, run); err != nil {
		w.t.Fatal(err)
	}
	w.o.timeline(ctx, w.task, run.ID, "task.status", map[string]any{"from": "running", "to": "review"})
	w.o.mu.Lock()
	w.o.active[w.task] = &activeRun{task: *w.now(), run: run, turnID: 1}
	w.o.mu.Unlock()
}

func (w *finishWorld) now() *model.Task {
	w.t.Helper()
	task, err := w.o.st.GetTask(context.WithoutCancel(w.t.Context()), w.task)
	if err != nil || task == nil {
		w.t.Fatalf("task %+v, %v", task, err)
	}
	return task
}

func (w *finishWorld) live(change func(ar *activeRun)) {
	w.o.mu.Lock()
	defer w.o.mu.Unlock()
	change(w.o.active[w.task])
}

// newTurn is a reply that was answered: the task is in review again.
func (w *finishWorld) newTurn() {
	w.live(func(ar *activeRun) { ar.turnID++ })
	w.o.timeline(context.Background(), w.task, "run_"+w.task, "task.status", map[string]any{"from": "running", "to": "review"})
}

func (w *finishWorld) runChecks() {
	w.t.Helper()
	before := time.Now()
	if _, err := w.o.RunChecks(w.t.Context(), w.task, RunChecksInput{}); err != nil {
		w.t.Fatal(err)
	}
	w.checksEnd()
	if time.Since(before) > testWaitBound(w.t) {
		w.t.Fatal("the checks took too long")
	}
}

func (w *finishWorld) checksEnd() {
	w.t.Helper()
	waitChecks(w.t, w.o.st, w.task, func(runs []model.CheckRun) bool {
		for _, r := range runs {
			if r.Status.Pending() {
				return false
			}
		}
		return len(runs) > 0 && !w.o.checks.running(w.task)
	})
}

func (w *finishWorld) confirm(position int, state string) {
	w.t.Helper()
	if _, err := w.o.SetRubricCheck(context.Background(), w.task, RubricCheckInput{Position: position, State: state}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *finishWorld) finish() toolAnswer {
	w.t.Helper()
	return actingTurn(w.t, w.o, w.owner, w.thread, taskCall(finishTaskName, w.task))[0]
}

func (w *finishWorld) main() string {
	w.t.Helper()
	return strings.TrimSpace(gitOutput(w.t, w.repo, "rev-parse", "main"))
}

func (w *finishWorld) setLevel(level model.Autonomy) {
	w.t.Helper()
	th, err := w.o.st.GetThreadSummary(context.Background(), w.owner, w.thread)
	if err == nil {
		_, err = w.o.st.UpdateThreadAgent(context.Background(), w.owner, th.AgentID, store.ThreadAgentPatch{Autonomy: &level})
	}
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *finishWorld) pauseAgent() {
	w.t.Helper()
	th, err := w.o.st.GetThreadSummary(context.Background(), w.owner, w.thread)
	if err == nil {
		err = w.o.PauseAgent(context.Background(), w.owner, th.AgentID, true)
	}
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *finishWorld) shown() *model.AgentFinish {
	w.t.Helper()
	view, err := w.o.GetTask(context.WithoutCancel(w.t.Context()), w.task)
	if err != nil {
		w.t.Fatal(err)
	}
	return view.AgentFinish
}

// refused checks that a call changed nothing, says why, and left no card to
// accept. reason "" is a refusal that stays in the thread.
func (w *finishWorld) refused(what string, a toolAnswer, reason string) {
	w.t.Helper()
	if !a.failed {
		w.t.Errorf("%s: finished: %s", what, a.text)
		return
	}
	if w.main() != w.base {
		w.t.Errorf("%s: main moved", what)
	}
	w.held(what, reason)
}

// held is refused for a base that may have moved.
func (w *finishWorld) held(what, reason string) {
	w.t.Helper()
	if task := w.now(); task.Status == model.TaskDone {
		w.t.Errorf("%s: the task is done", what)
	}
	for _, act := range actionsIn(settledTurns(w.t, w.o, w.owner, w.thread)) {
		if act.Name == finishTaskName && act.State != model.ActionFailed {
			w.t.Errorf("%s: the action is %s", what, act.State)
		}
	}
	f := w.shown()
	switch {
	case reason == "" && f != nil:
		w.t.Errorf("%s: the task shows %+v", what, f)
	case reason != "" && (f == nil || f.State != model.AgentFinishRefused || f.Reason != reason || !strings.HasPrefix(f.Agent, "Lead")):
		w.t.Errorf("%s: the task shows %+v, want %s", what, f, reason)
	}
}

// With everything in order the agent merges the checked commit and marks the
// task done, with the evidence on the timeline; asking again does nothing.
func TestAgentFinishesTask(t *testing.T) {
	w := newFinishWorldWith(t, finishSetup{rubric: []string{"It exports", "It is documented"}})
	a := w.finish()
	if a.failed || a.State != model.ActionDone {
		t.Fatalf("answer %s", a.text)
	}
	merge := w.main()
	if got := strings.Fields(gitOutput(t, w.repo, "rev-list", "--parents", "-n1", "main")); len(got) != 3 || got[1] != w.base || got[2] != w.commit {
		t.Fatalf("main is %v", got)
	}
	if _, err := os.Stat(filepath.Join(w.repo, "work.txt")); err != nil {
		t.Errorf("the checkout of main: %v", err)
	}
	if w.now().Status != model.TaskDone {
		t.Fatalf("status %s", w.now().Status)
	}
	merged := eventsOf(t, w.o.st, w.task, "worktree.merged")
	if len(merged) != 1 || merged[0].Payload["commit"] != merge || merged[0].Payload["checked_commit"] != w.commit || merged[0].Payload["base_branch"] != "main" ||
		merged[0].Payload["branch"] != w.branch || merged[0].Payload["by_agent"] != "Lead autopilot" {
		t.Errorf("merged %+v", merged)
	}
	done := eventsOf(t, w.o.st, w.task, "task.done")
	if len(done) != 1 {
		t.Fatalf("done %+v", done)
	}
	p := done[0].Payload
	if p["by"] != doneByAgent || p["by_agent"] != "Lead autopilot" || p["commit"] != w.commit || p["merge_commit"] != merge || p["base_branch"] != "main" ||
		p["criteria"] != float64(2) || p["rubric_forced"] != nil || !strings.Contains(mustJSON(t, p["checks"]), w.commit) {
		t.Errorf("done %+v", p)
	}
	f := w.shown()
	if f == nil || f.State != model.AgentFinished || !f.Merged || f.Commit != w.commit || f.Base != "main" || f.Criteria != 2 || len(f.Checks) != 1 || f.Checks[0] != "unit" {
		t.Errorf("shown %+v", f)
	}
	if strings.Contains(mustJSON(t, eventsAll(t, w)), w.thread) {
		t.Error("the task's timeline names the thread")
	}
	msgs, _, err := w.o.st.ListMessages(t.Context(), "run_"+w.task, 0, 0)
	if err != nil || !strings.Contains(mustJSON(t, msgs), "Lead autopilot marked this task done by itself") {
		t.Errorf("the conversation does not say it: %v", err)
	}

	if again := w.finish(); !again.failed || !strings.Contains(again.text, "done already") {
		t.Errorf("again: %s", again.text)
	}
	if w.main() != merge || len(eventsOf(t, w.o.st, w.task, "task.done")) != 1 || w.shown().State != model.AgentFinished {
		t.Error("asking again changed something")
	}
}

func eventsAll(t *testing.T, w *finishWorld) []model.TimelineEvent {
	t.Helper()
	evs, err := w.o.st.ListEvents(t.Context(), w.task, 0)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// The same call twice in one turn is the same change.
func TestAgentFinishesTaskOnceInATurn(t *testing.T) {
	w := newFinishWorld(t)
	call := taskCall(finishTaskName, w.task)
	got := actingTurn(t, w.o, w.owner, w.thread, call, call)
	if got[0].failed || got[1].failed || got[1].State != model.ActionDone || len(eventsOf(t, w.o.st, w.task, "worktree.merged")) != 1 {
		t.Fatalf("answers %+v", got)
	}
}

// Ask first and Manage never have the tool: not in the list, not advertised,
// and a call they make up is one of a tool that does not exist.
func TestOnlyAutopilotFinishes(t *testing.T) {
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage} {
		w := newFinishWorld(t)
		w.setLevel(level)
		var names []string
		a := w.finish()
		w.refused(string(level), a, "")
		if !strings.Contains(a.text, "there is no tool") {
			t.Errorf("%s: %s", level, a.text)
		}
		if acts := actionsIn(settledTurns(t, w.o, w.owner, w.thread)); acts[len(acts)-1].Name == finishTaskName {
			t.Errorf("%s: an action is stored", level)
		}
		tools, err := w.o.openTurnTools(t.Context(), w.owner, w.thread, 1, turnTaint{})
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range tools.List() {
			names = append(names, tool.Name)
		}
		tools.end()
		if strings.Contains(strings.Join(names, " "), finishTaskName) || len(names) != len(claudeTools().Tools) {
			t.Errorf("%s has %v", level, names)
		}
	}
	if strings.Contains(strings.Join(claudeTools().Tools, " "), finishTaskName) || strings.Contains(actStep.instructions, finishTaskName) {
		t.Error("a turn below Autopilot is told of the tool")
	}
	if !strings.Contains(strings.Join(autopilotTools().Tools, " "), finishTaskName) || !strings.Contains(autopilotStep.instructions, finishTaskName) {
		t.Error("a turn on Autopilot is not told of the tool")
	}
}

// A level that is lowered counts at once: in the turn, before the merge and
// between the merge and marking done.
func TestFinishReadsTheLevelAgain(t *testing.T) {
	w := newFinishWorld(t)
	a := w.inTurn(turnTaint{}, func() { w.setLevel(model.AutonomyManage) })
	w.refused("lowered in the turn", a, "")
	if !strings.Contains(a.text, "not on Autopilot") {
		t.Errorf("answer %s", a.text)
	}

	w = newFinishWorld(t)
	w.o.beforeFinishStep = func(bool) { w.setLevel(model.AutonomyManage) }
	w.refused("lowered before the merge", w.finish(), "")

	w = newFinishWorld(t)
	w.o.beforeFinishStep = func(merged bool) {
		if merged {
			w.setLevel(model.AutonomyAsk)
		}
	}
	a = w.finish()
	w.held("lowered after the merge", model.FinishChanged)
	if f := w.shown(); !a.failed || !strings.Contains(a.text, "NOT marked done") || f == nil || !f.Merged || f.Commit != w.commit || w.main() == w.base {
		t.Errorf("after the merge: %s, %+v", a.text, f)
	}
}

// inTurn calls the tool in a turn that rests on taint, after change happened
// in that turn.
func (w *finishWorld) inTurn(rests turnTaint, change func()) toolAnswer {
	w.t.Helper()
	ctx := context.Background()
	turn, _, err := w.o.st.StartThreadTurn(ctx, w.owner, w.thread, newTestKey(), "Go on.", 0)
	if err != nil {
		w.t.Fatal(err)
	}
	tools, err := w.o.openTurnTools(ctx, w.owner, w.thread, turn.Seq, rests)
	if err != nil {
		w.t.Fatal(err)
	}
	change()
	a := callTool(w.t, tools, taskCall(finishTaskName, w.task))
	tools.end()
	if _, _, err := w.o.st.FinishThreadTurn(ctx, w.owner, w.thread, turn.Seq, model.TurnCompleted, "Reply."); err != nil {
		w.t.Fatal(err)
	}
	return a
}

// Each condition on its own, before anything is merged.
func TestFinishConditions(t *testing.T) {
	ctx := context.Background()
	two := []string{"It exports", "It is documented"}
	for _, c := range []struct {
		what   string
		rubric []string
		spoil  func(w *finishWorld)
		reason string
	}{
		{what: "still running", spoil: func(w *finishWorld) {
			setTask(w.t, w.o, w.task, model.TaskRunning)
			w.live(func(ar *activeRun) { ar.task.Status = model.TaskRunning })
		}, reason: ""},
		{what: "background work", spoil: func(w *finishWorld) {
			w.live(func(ar *activeRun) { ar.background = []model.BackgroundJob{{ID: "b1"}} })
		}, reason: model.FinishWorking},
		{what: "an open question", spoil: func(w *finishWorld) {
			w.live(func(ar *activeRun) { ar.dialog = &model.Dialog{ID: "d1"} })
		}, reason: model.FinishWorking},
		{what: "a prompt on its way", spoil: func(w *finishWorld) {
			w.live(func(ar *activeRun) { ar.deliveringTurn = 2 })
		}, reason: model.FinishWorking},
		{what: "no live run", spoil: func(w *finishWorld) {
			w.o.mu.Lock()
			defer w.o.mu.Unlock()
			delete(w.o.active, w.task)
		}, reason: model.FinishWorking},
		{what: "a secret it asked for", spoil: func(w *finishWorld) {
			if _, err := w.o.st.CreateSecretRequest(ctx, model.SecretRequest{TaskID: w.task, RunID: "run_" + w.task, ProjectID: w.project.ID, SecretID: "sec_1", SecretName: "KEY", Status: model.SecretRequestPending}); err != nil {
				w.t.Fatal(err)
			}
		}, reason: model.FinishWorking},
		{what: "an unfinished subtask", spoil: func(w *finishWorld) {
			now := time.Now().UTC()
			if err := w.o.st.CreateTask(ctx, model.Task{ID: "tsk_sub", ProjectID: w.project.ID, Title: "sub", Prompt: "p", RepoPath: w.repo, AgentKind: "claude",
				Status: model.TaskReview, ParentID: w.task, SubtaskKey: "a", CreatedByTaskID: w.task, CreatedAt: now, UpdatedAt: now}); err != nil {
				w.t.Fatal(err)
			}
		}, reason: model.FinishSubtasks},
		{what: "one of several attempts", spoil: func(w *finishWorld) {
			w.exec(`UPDATE task SET bake_off_id = 'bko_1' WHERE id = ?`, w.task)
		}, reason: model.FinishCompared},
		{what: "a project without checks", spoil: func(w *finishWorld) {
			if err := w.o.DeleteCheck(ctx, w.check.ID); err != nil {
				w.t.Fatal(err)
			}
		}, reason: model.FinishNoChecks},
		{what: "only checks that are off", spoil: func(w *finishWorld) {
			if _, err := w.o.UpdateCheck(ctx, w.check.ID, CheckInput{Enabled: boolp(false)}); err != nil {
				w.t.Fatal(err)
			}
		}, reason: model.FinishNoChecks},
		{what: "a failed check", spoil: func(w *finishWorld) {
			createCheck(w.t, w.o, w.project.ID, "lint", "exit 1", testCheckTimeoutSeconds, false)
			w.runChecks()
		}, reason: model.FinishCheckFailed},
		{what: "a check added later", spoil: func(w *finishWorld) {
			createCheck(w.t, w.o, w.project.ID, "lint", "true", testCheckTimeoutSeconds, false)
		}, reason: model.FinishCheckMissing},
		{what: "a check changed later", spoil: func(w *finishWorld) {
			if _, err := w.o.UpdateCheck(ctx, w.check.ID, CheckInput{Command: strp("exit 1")}); err != nil {
				w.t.Fatal(err)
			}
		}, reason: model.FinishCheckMissing},
		{what: "a check of an earlier run", spoil: func(w *finishWorld) {
			w.exec(`UPDATE check_run SET run_id = NULL WHERE task_id = ?`, w.task)
		}, reason: model.FinishCheckMissing},
		{what: "a check that runs again", spoil: func(w *finishWorld) {
			w.exec(`UPDATE check_run SET status = 'running' WHERE task_id = ?`, w.task)
		}, reason: model.FinishCheckMissing},
		{what: "a check from before commits were recorded", spoil: func(w *finishWorld) {
			w.exec(`UPDATE check_run SET commit_id = '', tree = '' WHERE task_id = ?`, w.task)
		}, reason: model.FinishCheckUnproven},
		{what: "a check that began with something uncommitted", spoil: func(w *finishWorld) {
			writeTestFile(w.t, filepath.Join(w.dir, "new.txt"), "x")
			w.runChecks()
			if err := os.Remove(filepath.Join(w.dir, "new.txt")); err != nil {
				w.t.Fatal(err)
			}
		}, reason: model.FinishCheckUnproven},
		{what: "a check that left something behind", spoil: func(w *finishWorld) {
			if _, err := w.o.UpdateCheck(ctx, w.check.ID, CheckInput{Command: strp("touch left.txt")}); err != nil {
				w.t.Fatal(err)
			}
			w.runChecks()
			if err := os.Remove(filepath.Join(w.dir, "left.txt")); err != nil {
				w.t.Fatal(err)
			}
		}, reason: model.FinishCheckUnproven},
		{what: "a commit since the checks", spoil: func(w *finishWorld) {
			commitFile(w.t, w.dir, "late.txt", "late\n", "late")
		}, reason: model.FinishCheckUnproven},
		{what: "a check in another folder", spoil: func(w *finishWorld) {
			w.exec(`UPDATE check_run SET dir = ? WHERE task_id = ?`, w.repo, w.task)
		}, reason: model.FinishCheckUnproven},
		{what: "a criterion that is open", rubric: two, spoil: func(w *finishWorld) {
			w.confirm(1, model.RubricStateOpen)
		}, reason: model.FinishRubric},
		{what: "criteria confirmed before the last turn", rubric: two, spoil: func(w *finishWorld) {
			w.newTurn()
			w.confirm(0, model.RubricStatePass)
		}, reason: model.FinishRubric},
		{what: "something uncommitted", spoil: func(w *finishWorld) {
			writeTestFile(w.t, filepath.Join(w.dir, "new.txt"), "x")
		}, reason: model.FinishUncommitted},
		{what: "another branch in its folder", spoil: func(w *finishWorld) {
			gitRun(w.t, w.dir, "checkout", "-q", "-b", "elsewhere")
		}, reason: model.FinishUncommitted},
		{what: "a folder that is gone", spoil: func(w *finishWorld) {
			if err := os.RemoveAll(w.dir); err != nil {
				w.t.Fatal(err)
			}
		}, reason: model.FinishUnreadable},
		{what: "no worktree of its own", spoil: func(w *finishWorld) {
			w.exec(`UPDATE run SET worktree_path = '', branch = '' WHERE task_id = ?`, w.task)
		}, reason: model.FinishNoWorktree},
		{what: "no known base branch", spoil: func(w *finishWorld) {
			w.exec(`UPDATE run SET base_branch = 'HEAD' WHERE task_id = ?`, w.task)
		}, reason: model.FinishNoWorktree},
		{what: "a protected branch", spoil: func(w *finishWorld) {
			w.protect("release/*", "MAIN")
		}, reason: model.FinishProtected},
		{what: "a protected pattern", spoil: func(w *finishWorld) { w.protect("ma*") }, reason: model.FinishProtected},
		{what: "a list of protected branches that cannot be read", spoil: func(w *finishWorld) {
			w.exec(`UPDATE project SET protected_branches = 'main' WHERE id = ?`, w.project.ID)
		}, reason: model.FinishProtected},
		{what: "uncommitted work in the way in the base's folder", spoil: func(w *finishWorld) {
			writeTestFile(w.t, filepath.Join(w.repo, "work.txt"), "mine\n")
		}, reason: model.FinishMergeRefused},
		{what: "another task at work in the base's folder", spoil: func(w *finishWorld) {
			liveTask(w.t, w.o, w.project.ID, "", "tsk_live", w.repo)
		}, reason: model.FinishMergeRefused},
		{what: "everything paused", spoil: func(w *finishWorld) { mustPause(w.t, w.o, PauseInput{}) }},
		{what: "the project paused", spoil: func(w *finishWorld) {
			mustPause(w.t, w.o, PauseInput{ProjectID: w.project.ID})
		}},
		{what: "the agent paused", spoil: (*finishWorld).pauseAgent},
		{what: "an archived project", spoil: func(w *finishWorld) {
			w.exec(`UPDATE project SET archived = 1 WHERE id = ?`, w.project.ID)
		}},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newFinishWorldWith(t, finishSetup{rubric: c.rubric})
			a := w.inTurn(turnTaint{}, func() { c.spoil(w) })
			if c.what == "still running" {
				if !a.failed || w.now().Status != model.TaskRunning || w.main() != w.base {
					t.Fatalf("answer %s", a.text)
				}
				return
			}
			w.refused(c.what, a, c.reason)
			if strings.Contains(a.text, w.dir) || strings.Contains(a.text, w.repo) {
				t.Errorf("the answer holds a path: %s", a.text)
			}
		})
	}
}

func (w *finishWorld) exec(query string, args ...any) {
	w.t.Helper()
	execDB(w.t, w.o, query, args...)
}

func (w *finishWorld) protect(names ...string) {
	w.t.Helper()
	if _, err := w.o.UpdateProject(context.Background(), w.project.ID, ProjectInput{ProtectedBranches: &names}); err != nil {
		w.t.Fatal(err)
	}
}

// A turn that rests on a page, a file or what a task's agent wrote refuses,
// also when it read that in the turn itself. Nothing shows on the task.
func TestFinishRefusesAfterUntrustedText(t *testing.T) {
	for what, rests := range map[string]turnTaint{"a page": {untrusted: true}, "a task's output": {taskOutput: true}} {
		w := newFinishWorld(t)
		a := w.inTurn(rests, func() {})
		w.refused(what, a, "")
		if act := lastAction(t, w.o, w.owner, w.thread); act.Name != finishTaskName || act.State != model.ActionFailed || act.Approval != "" || !strings.Contains(act.Error, "the person decides") {
			t.Errorf("%s: the card %+v", what, act)
		}
	}
	w := newFinishWorld(t)
	read := toolCall{"get_task", map[string]any{"task_id": w.task, "result": true}}
	got := actingTurn(t, w.o, w.owner, w.thread, read, taskCall(finishTaskName, w.task))
	w.refused("read in the turn", got[1], "")
	w.refused("read in an earlier turn", w.finish(), "")
}

// Only the agent that started a task, for the person it started it for.
func TestOnlyItsAgentFinishesATask(t *testing.T) {
	w := newFinishWorld(t)
	other := agentThread(t, w.o, w.owner, model.AutonomyAutopilot, w.project.ID)
	a := actingTurn(t, w.o, w.owner, other, taskCall(finishTaskName, w.task))[0]
	w.refused("another agent", a, "")
	if !strings.Contains(a.text, "did not start") {
		t.Errorf("another agent: %s", a.text)
	}

	// Taking a person's task up again is not starting it.
	w.exec(`UPDATE agent_action SET name = 'retry_task' WHERE task_id = ?`, w.task)
	a = w.finish()
	w.refused("a task of a person that it retried", a, "")
	if !strings.Contains(a.text, "did not start") {
		t.Errorf("retried: %s", a.text)
	}

	// Somebody else's thread, with the same agent.
	w = newFinishWorld(t)
	ada, bob := twoPeople(t, w.o)
	w.exec(`UPDATE agent_thread SET owner_user_id = ? WHERE id = ?`, ada.UserID, w.thread)
	th, err := w.o.st.GetThreadSummary(t.Context(), ada.UserID, w.thread)
	if err != nil {
		t.Fatal(err)
	}
	for who, want := range map[string]bool{ada.UserID: true, bob.UserID: false, chatOwner: false} {
		if got, err := w.o.st.StartedByAgent(t.Context(), who, th.AgentID, w.task); err != nil || got != want {
			t.Errorf("%s: %v, %v", who, got, err)
		}
	}
}

// Who may only look in the project by now does not finish anything in it, and
// neither does an agent that no longer works in it.
func TestFinishNeedsTheRoleAndTheLink(t *testing.T) {
	w := newFinishWorld(t)
	other := createTestProject(t, w.o, "Other", t.TempDir())
	w.owner = limitedPerson(t, w.o, userauth.RoleOperator,
		model.ProjectGrant{ProjectID: w.project.ID, Role: userauth.RoleOperator}, model.ProjectGrant{ProjectID: other.ID, Role: userauth.RoleOperator})
	role := func(r string) { w.exec(`UPDATE project_member SET role = ? WHERE user_id = ?`, r, w.owner) }
	w.thread = agentThread(t, w.o, w.owner, model.AutonomyAutopilot, w.project.ID)
	w.exec(`UPDATE agent_action SET thread_id = ? WHERE task_id = ?`, w.thread, w.task)

	w.o.beforeFinishStep = func(bool) { role(userauth.RoleViewer) }
	a := w.finish()
	w.refused("a viewer", a, "")
	if !strings.Contains(a.text, "only look") {
		t.Errorf("a viewer: %s", a.text)
	}
	role(userauth.RoleOperator)

	w.o.beforeFinishStep = func(bool) { relink(t, w.o, w.owner, w.thread, other.ID) }
	w.refused("an agent of another project", w.finish(), "")
	relink(t, w.o, w.owner, w.thread, w.project.ID)

	w.o.beforeFinishStep = nil
	if a := w.finish(); a.failed {
		t.Errorf("an operator: %s", a.text)
	}
}

// What arrives while the agent finishes the task wins: before the merge
// nothing is merged, and after it the task stays in review and says so.
func TestFinishRaces(t *testing.T) {
	for _, c := range []struct {
		what   string
		change func(w *finishWorld)
		reason string
	}{
		{"a new turn", (*finishWorld).newTurn, model.FinishChanged},
		{"a reply", func(w *finishWorld) {
			w.live(func(ar *activeRun) { ar.turnID++; ar.task.Status = model.TaskRunning })
		}, model.FinishWorking},
		{"a check that runs again and fails", func(w *finishWorld) {
			w.exec(`UPDATE check_run SET status = 'failed' WHERE task_id = ?`, w.task)
		}, model.FinishCheckFailed},
		{"a branch that is protected", func(w *finishWorld) { w.protect("main") }, model.FinishProtected},
		{"a pause of everything", func(w *finishWorld) { mustPause(w.t, w.o, PauseInput{}) }, model.FinishChanged},
		{"a pause of the agent", func(w *finishWorld) { w.pauseAgent() }, model.FinishChanged},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newFinishWorld(t)
			w.o.beforeFinishStep = func(bool) { w.o.beforeFinishStep = nil; c.change(w) }
			before := c.reason
			if strings.HasPrefix(c.what, "a pause") {
				before = "" // about the agent, so it stays in the thread
			}
			w.refused(c.what+" before the merge", w.finish(), before)

			w = newFinishWorld(t)
			w.o.beforeFinishStep = func(merged bool) {
				if merged {
					c.change(w)
				}
			}
			a := w.finish()
			w.held(c.what+" after the merge", c.reason)
			if f := w.shown(); !a.failed || f == nil || !f.Merged || f.Base != "main" || w.main() == w.base {
				t.Errorf("after the merge: %s, %+v", a.text, f)
			}
		})
	}

	// The merge itself takes neither a commit nor a base that is new.
	for what, change := range map[string]func(w *finishWorld){
		"a commit on the branch": func(w *finishWorld) { commitFile(w.t, w.dir, "late.txt", "late\n", "late") },
		"a commit on the base": func(w *finishWorld) {
			w.base = commitFile(w.t, w.repo, "other.txt", "other\n", "other")
		},
	} {
		w := newFinishWorld(t)
		w.o.beforeFinishStep = func(bool) { w.o.beforeFinishStep = nil; change(w) }
		w.refused(what, w.finish(), model.FinishChanged)
	}
	// Nor does marking done: the folder is read again.
	w := newFinishWorld(t)
	merged := false
	w.o.beforeFinishStep = func(m bool) {
		if !m && !merged {
			merged = true
			w.o.beforeFinishStep = nil
			w.o.afterFinishMerge = func() { commitFile(w.t, w.dir, "late.txt", "late\n", "late") }
		}
	}
	a := w.finish()
	w.held("a commit after the merge", model.FinishCheckUnproven)
	if f := w.shown(); !a.failed || f == nil || !f.Merged {
		t.Errorf("a commit after the merge: %s, %+v", a.text, f)
	}
}

// A base that moved on keeps the task in review, with a conflict or without
// one, until the task has it and its checks ran again.
func TestFinishAfterTheBaseMoved(t *testing.T) {
	w := newFinishWorld(t)
	w.base = commitFile(t, w.repo, "work.txt", "other\n", "conflicts")
	a := w.finish()
	w.refused("a conflict", a, model.FinishBaseMoved)
	if !strings.Contains(a.text, "main has commits") {
		t.Errorf("answer %s", a.text)
	}

	w = newFinishWorld(t)
	w.base = commitFile(t, w.repo, "other.txt", "other\n", "other")
	w.refused("no conflict", w.finish(), model.FinishBaseMoved)
	gitRun(t, w.dir, "merge", "-q", "--no-edit", "main")
	w.newTurn()
	w.refused("before the checks ran again", w.finish(), model.FinishCheckUnproven)
	w.runChecks()
	if a := w.finish(); a.failed || w.now().Status != model.TaskDone {
		t.Fatalf("up to date: %s", a.text)
	}
}

// A person who merged a tested state leaves only the marking; one who merged
// into a base that had moved on leaves a result nobody tested.
func TestFinishAfterAPersonMerged(t *testing.T) {
	w := newFinishWorld(t)
	gitRun(t, w.repo, "merge", "-q", "--no-ff", "--no-edit", w.branch)
	merge := w.main()
	if a := w.finish(); a.failed || w.now().Status != model.TaskDone || w.main() != merge || len(eventsOf(t, w.o.st, w.task, "worktree.merged")) != 0 {
		t.Fatalf("answer %s", a.text)
	}

	w = newFinishWorld(t)
	commitFile(t, w.repo, "other.txt", "other\n", "other")
	gitRun(t, w.repo, "merge", "-q", "--no-ff", "--no-edit", w.branch)
	w.base = w.main()
	w.refused("merged into a moved base", w.finish(), model.FinishBaseMoved)
}

// A server that stopped between the merge and marking done says so once, and
// the next call merges nothing again, also when the base moved on since.
func TestFinishAfterARestart(t *testing.T) {
	w := newFinishWorld(t)
	w.o.afterFinishMerge = func() { panic("stopped") }
	func() {
		defer func() { _ = recover() }()
		turn, _, err := w.o.st.StartThreadTurn(t.Context(), w.owner, w.thread, newTestKey(), "Go on.", 0)
		if err != nil {
			t.Fatal(err)
		}
		tools, err := w.o.openTurnTools(t.Context(), w.owner, w.thread, turn.Seq, turnTaint{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, _, err := w.o.st.FinishThreadTurn(t.Context(), w.owner, w.thread, turn.Seq, model.TurnFailed, ""); err != nil {
				t.Error(err)
			}
		}()
		callTool(t, tools, taskCall(finishTaskName, w.task))
	}()
	w.o.afterFinishMerge = nil
	if act := lastAction(t, w.o, w.owner, w.thread); act.State != model.ActionRunning {
		t.Fatalf("the action is %s", act.State)
	}
	w.o.recoverAgentActions(t.Context())
	w.o.recoverAgentActions(t.Context())
	w.held("stopped", model.FinishStopped)
	if f := w.shown(); f == nil || !f.Merged || f.Commit != w.commit || len(eventsOf(t, w.o.st, w.task, eventFinishRefused)) != 1 {
		t.Fatalf("shown %+v", f)
	}
	commitFile(t, w.repo, "other.txt", "other\n", "other")
	merge := w.main()
	if a := w.finish(); a.failed || w.now().Status != model.TaskDone || w.main() != merge || len(eventsOf(t, w.o.st, w.task, "worktree.merged")) != 1 {
		t.Fatalf("again: %s", a.text)
	}

	// One that stopped after marking done has happened.
	w = newFinishWorld(t)
	if a := w.finish(); a.failed {
		t.Fatal(a.text)
	}
	w.exec(`UPDATE agent_action SET state = 'running' WHERE name = ?`, finishTaskName)
	w.o.recoverAgentActions(t.Context())
	if act := lastAction(t, w.o, w.owner, w.thread); act.State != model.ActionDone {
		t.Errorf("the action is %s", act.State)
	}
}

// The person is asked once for each state of a task.
func TestFinishAsksOnce(t *testing.T) {
	w := newFinishWorld(t)
	w.protect("main")
	w.finish()
	w.finish()
	if n := len(eventsOf(t, w.o.st, w.task, eventFinishRefused)); n != 1 {
		t.Errorf("%d refusals for one state", n)
	}
	w.newTurn()
	if w.shown() != nil {
		t.Error("a refusal of the last turn is still shown")
	}
	w.finish()
	if n := len(eventsOf(t, w.o.st, w.task, eventFinishRefused)); n != 2 {
		t.Errorf("%d refusals for two states", n)
	}
}

// A rubric that was forced earlier is not confirmed.
func TestFinishAfterAForcedRubric(t *testing.T) {
	w := newFinishWorldWith(t, finishSetup{rubric: []string{"It exports"}})
	w.confirm(0, model.RubricStateOpen)
	if _, err := w.o.MarkDoneWithOptions(t.Context(), w.task, MarkDoneOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	run, err := w.o.st.LatestRun(t.Context(), w.task)
	if err != nil {
		t.Fatal(err)
	}
	setTask(t, w.o, w.task, model.TaskReview)
	w.o.mu.Lock()
	w.o.active[w.task] = &activeRun{task: *w.now(), run: *run, turnID: 2}
	w.o.mu.Unlock()
	w.refused("forced before", w.finish(), model.FinishRubric)
}

// No card ever waits, so there is none to accept, a made-up one included.
func TestFinishIsNeverAccepted(t *testing.T) {
	w := newFinishWorld(t)
	w.protect("main")
	w.finish()
	w.protect()
	act := lastAction(t, w.o, w.owner, w.thread)
	w.exec(`UPDATE agent_action SET state = 'waiting', approval = 'untrusted' WHERE id = ?`, act.ID)
	if _, err := decide(t, w.o, w.owner, w.thread, act.ID, "accept"); err == nil {
		t.Error("accepted")
	}
	if w.main() != w.base || w.now().Status == model.TaskDone {
		t.Error("it was carried out")
	}
}

func TestProtectedBranchesSetting(t *testing.T) {
	w := newFinishWorld(t)
	w.protect(" main ", "release/*", "main", "", "refs/heads/prod")
	p, err := w.o.st.GetProject(t.Context(), w.project.ID)
	if err != nil || strings.Join(p.ProtectedBranches, ",") != "main,release/*,prod" {
		t.Fatalf("%v, %v", p.ProtectedBranches, err)
	}
	for _, bad := range [][]string{{"two words"}, {"a?"}, {"[ab]"}, {"a\nb"}, {strings.Repeat("x", maxProtectedBranchName+1)}} {
		if _, err := w.o.UpdateProject(t.Context(), w.project.ID, ProjectInput{ProtectedBranches: &bad}); err == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
	w.protect()
	if p, err = w.o.st.GetProject(t.Context(), w.project.ID); err != nil || len(p.ProtectedBranches) != 0 {
		t.Fatalf("%v, %v", p.ProtectedBranches, err)
	}
}

// On a runner it is the same, as long as the runner says which commit a check
// was about and can merge exactly that one.
func TestFinishOnARunner(t *testing.T) {
	w := newFinishWorldWith(t, finishSetup{runner: &testRunnerOptions{}})
	if a := w.finish(); a.failed || w.now().Status != model.TaskDone || w.main() == w.base {
		t.Fatalf("answer %s", a.text)
	}

	// editing changes what the runner answers about a check.
	editing := func(edit func(out map[string]any)) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				if req.URL.Path != runnerapi.PathCheckRun {
					next.ServeHTTP(rw, req)
					return
				}
				rec := httptest.NewRecorder()
				next.ServeHTTP(rec, req)
				var out map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					t.Error(err)
				}
				edit(out)
				runnerapi.WriteJSON(rw, rec.Code, out)
			})
		}
	}
	for _, c := range []struct {
		what   string
		runner testRunnerOptions
		reason string
	}{
		{"reports no commit", testRunnerOptions{wrap: editing(func(out map[string]any) { delete(out, "commit"); delete(out, "tree") })}, model.FinishCheckUnproven},
		{"reports no state of the folder", testRunnerOptions{wrap: editing(func(out map[string]any) { delete(out, "tree") })}, model.FinishCheckUnproven},
		{"reports half a commit", testRunnerOptions{wrap: editing(func(out map[string]any) { out["commit"] = out["commit"].(string)[:12] })}, model.FinishCheckUnproven},
		{"cannot merge a commit", testRunnerOptions{hello: func(h *tunnel.Hello) {
			h.Features = slices.DeleteFunc(h.Features, func(f string) bool { return f == runnerapi.FeatureExactMerge })
		}}, model.FinishUnreadable},
	} {
		w := newFinishWorldWith(t, finishSetup{runner: &c.runner})
		w.refused("a runner that "+c.what, w.finish(), c.reason)
	}

	w = newFinishWorldWith(t, finishSetup{runner: &testRunnerOptions{}})
	w.disconnect()
	w.refused("a runner that is away", w.finish(), model.FinishUnreadable)
}

// A check run keeps the commit it was about and whether its folder had
// anything else in it, here and on a runner.
func TestCheckRunsKeepTheirCommit(t *testing.T) {
	for where, runner := range map[string]*testRunnerOptions{"here": nil, "on a runner": {}} {
		w := newFinishWorldWith(t, finishSetup{runner: runner})
		check := func(command string) model.CheckRun {
			t.Helper()
			if _, err := w.o.UpdateCheck(t.Context(), w.check.ID, CheckInput{Command: &command}); err != nil {
				t.Fatal(err)
			}
			w.runChecks()
			runs, err := w.o.st.LatestCheckRuns(t.Context(), w.task)
			if err != nil || len(runs) != 1 || runs[0].Command != command {
				t.Fatalf("runs %+v, %v", runs, err)
			}
			return runs[0]
		}
		for _, c := range []struct{ command, tree string }{
			{"true", model.TreeClean},
			{"exit 3", model.TreeClean},
			{"git -c user.name=x -c user.email=x@example.com commit -q --allow-empty -m more", model.TreeMoved},
			{"touch left.txt", model.TreeDirty},
			{"rm left.txt", model.TreeDirty},
		} {
			before := strings.TrimSpace(gitOutput(t, w.dir, "rev-parse", "HEAD"))
			if r := check(c.command); r.Commit != before || r.Tree != c.tree {
				t.Errorf("%s, %q: commit %q, tree %q; want %q, %q", where, c.command, r.Commit, r.Tree, before, c.tree)
			}
		}
		if evs := eventsOf(t, w.o.st, w.task, "check.passed"); len(evs) == 0 || evs[0].Payload["commit"] == nil || evs[0].Payload["tree"] == nil {
			t.Errorf("%s: the timeline %+v", where, evs)
		}
	}
}
