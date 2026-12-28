package orchestrator

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// planWorld is a project in a real repository with a thread whose plan was
// approved to start its work.
type planWorld struct {
	*startWorld
	t       *testing.T
	owner   string
	thread  string
	repo    string
	project *model.Project
	plan    *model.AgentPlan
	now     time.Time
}

func newPlanWorld(t *testing.T, items ...map[string]any) *planWorld {
	t.Helper()
	w := &planWorld{startWorld: newStartWorld(t), t: t, owner: chatOwner, now: time.Now()}
	w.repo = newGitRepo(t)
	w.project = createTestProject(t, w.o, "Shop", w.repo)
	w.thread = agentThread(t, w.o, w.owner, model.AutonomyManage, w.project.ID)
	if len(items) > 0 {
		w.approve(items...)
	}
	return w
}

func (w *planWorld) approve(items ...map[string]any) { w.t.Helper(); w.approveWith(true, items...) }

func (w *planWorld) approveWith(start bool, items ...map[string]any) {
	w.t.Helper()
	call := draftCall(w.project.ID, items...)
	call.input["parent"].(map[string]any)["title"] = "Launch " + newTestKey()
	w.plan = approved(w.t, w.o, w.owner, w.thread, drafted(w.t, w.o, w.owner, w.thread, call), start)
}

// pass is one look at every plan, later than what the last one held back.
func (w *planWorld) pass() time.Duration {
	w.t.Helper()
	w.now = w.now.Add(2 * planScan)
	return w.o.SyncPlans(w.t.Context(), w.now)
}

func (w *planWorld) look() *model.AgentPlan { w.t.Helper(); return planIn(w.t, w.o, w.owner, w.thread) }

func (w *planWorld) item(id string) model.PlanItem {
	w.t.Helper()
	p := w.look()
	i := slices.IndexFunc(p.Items, func(i model.PlanItem) bool { return i.ID == id })
	return p.Items[i]
}

// started are the items whose work has started, in outline order.
func (w *planWorld) started() (ids []string) {
	w.t.Helper()
	for _, i := range w.look().Items {
		if i.Start != nil && i.Start.State == model.ActionDone {
			ids = append(ids, i.ID)
		}
	}
	return ids
}

func (w *planWorld) wantStarted(ids ...string) {
	w.t.Helper()
	if got := w.started(); !slices.Equal(got, ids) {
		w.t.Fatalf("started %v, want %v; %s", got, ids, mustJSON(w.t, w.look().Items))
	}
	if n := len(tasksIn(w.t, w.o, w.project.ID)); n != len(ids) {
		w.t.Fatalf("%d tasks for %v", n, ids)
	}
}

func (w *planWorld) wantWait(id, why string, issues ...string) {
	w.t.Helper()
	item := w.item(id)
	if item.Wait == nil || item.Wait.Why != why {
		w.t.Fatalf("%s waits for %+v, want %s", id, item.Wait, why)
	}
	var on []string
	for _, ref := range item.Wait.Issues {
		on = append(on, ref.Title)
	}
	if issues != nil && !slices.Equal(on, issues) {
		w.t.Fatalf("%s waits for %v, want %v", id, on, issues)
	}
}

func (w *planWorld) wantHold(why string) {
	w.t.Helper()
	w.pass()
	if h := w.look().Hold; h == nil || h.Why != why {
		w.t.Fatalf("held by %+v, want %s", h, why)
	}
	w.wantStarted()
}

func (w *planWorld) setIssue(id string, status model.IssueStatus) {
	w.t.Helper()
	if _, err := w.o.UpdateIssue(w.t.Context(), w.project.ID, w.item(id).IssueID, IssueInput{Status: issueStatusp(status)}); err != nil {
		w.t.Fatal(err)
	}
}

// work gives the task of an item a run in a worktree of its own with a commit,
// and returns the branch and the worktree.
func (w *planWorld) work(id string) (branch, dir string) {
	w.t.Helper()
	task := w.item(id).Start.TaskID
	branch, dir = "work-"+id, filepath.Join(w.t.TempDir(), id)
	gitRun(w.t, w.repo, "worktree", "add", "-b", branch, dir)
	w.write(dir, id+".txt")
	gitRun(w.t, dir, "add", ".")
	gitRun(w.t, dir, "commit", "-m", "the work of "+id)
	now := time.Now().UTC()
	if err := w.o.st.CreateRun(w.t.Context(), model.Run{ID: "run_" + id, TaskID: task, Attempt: 1, AgentKind: "claude", HerdrSession: "test", Status: model.RunEnded,
		WorktreePath: dir, Branch: branch, BaseBranch: "main", StartedAt: now, LastActivityAt: now}); err != nil {
		w.t.Fatal(err)
	}
	return branch, dir
}

func (w *planWorld) write(dir, name string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

func (w *planWorld) setTask(id string, status model.TaskStatus) {
	w.t.Helper()
	task := w.item(id).Start.TaskID
	setTask(w.t, w.o, task, status)
	w.o.notePlanTask(task)
}

// The next work starts once what it waits for is done and merged, and not on
// less: not in review, not done on a branch of its own.
func TestPlanStartsAsBlockersFinish(t *testing.T) {
	w := newPlanWorld(t, planItemOf("one", "One"), planItemOf("two", "Two", "one"), planItemOf("three", "Three", "two"))
	w.pass()
	w.wantStarted("one")
	w.wantWait("two", model.PlanWaitBlocked, "One")
	w.wantWait("three", model.PlanWaitBlocked, "Two")
	task := tasksIn(t, w.o, w.project.ID)[0]
	start := w.item("one").Start
	if task.ID != start.TaskID || task.ID != taskIDFor(planStartID(w.plan.ID, "one")) || task.IssueID != w.plan.Items[0].IssueID || task.AgentModel == "" {
		t.Fatalf("the task %+v of %+v", task, start)
	}
	if evs := must(w.o.st.ListEvents(t.Context(), task.ID, 0))(t); !slices.ContainsFunc(evs, func(e model.TimelineEvent) bool { return e.Payload["by_agent"] == "Lead manage" }) {
		t.Fatalf("the task's timeline does not name the agent: %+v", evs)
	}
	if acts := actionsIn(settledTurns(t, w.o, w.owner, w.thread)); len(acts) != 1 {
		t.Fatalf("actions %+v", acts)
	}

	branch, dir := w.work("one")
	w.setTask("one", model.TaskReview)
	w.setIssue("one", model.IssueInReview)
	w.pass()
	w.wantStarted("one")
	w.wantWait("two", model.PlanWaitBlocked, "One")

	w.setTask("one", model.TaskDone)
	w.setIssue("one", model.IssueDone)
	if next := w.pass(); next != planRetry {
		t.Fatalf("looks again after %s: a merge outside Delta Agent tells nothing", next)
	}
	w.wantStarted("one")
	w.wantWait("two", model.PlanWaitUnmerged, "One")

	gitRun(t, w.repo, "merge", "--no-ff", "-m", "merge", branch)
	w.write(dir, "forgotten.txt")
	w.pass()
	w.wantWait("two", model.PlanWaitUncommitted, "One")
	if err := os.Remove(filepath.Join(dir, "forgotten.txt")); err != nil {
		t.Fatal(err)
	}
	w.pass()
	w.wantStarted("one", "two")
	for range 3 {
		w.pass()
	}
	w.wantStarted("one", "two")

	// Somebody finishes the second without its task: its branch counts all the
	// same, and one that made nothing has nothing to merge.
	w.setTask("two", model.TaskStopped)
	w.setIssue("two", model.IssueDone)
	w.pass()
	w.wantStarted("one", "two", "three")
	if s := w.look().Starts; s != model.PlanStartsOn {
		t.Fatalf("starts %q", s)
	}
	w.pass()
	if s := w.look().Starts; s != model.PlanStartsDone {
		t.Fatalf("starts %q once there is nothing left", s)
	}
}

// Without the choice nothing starts, and it can be made later.
func TestPlanStartsOnlyWhenChosen(t *testing.T) {
	w := newPlanWorld(t)
	w.approveWith(false, planItemOf("a", "A"))
	w.pass()
	w.wantStarted()
	if on, err := w.o.SetThreadPlanStarts(t.Context(), w.owner, w.thread, w.plan.ID, true, everyProject); err != nil || on.Starts != model.PlanStartsOn {
		t.Fatalf("chosen later: %+v, %v", on, err)
	}
	w.pass()
	w.wantStarted("a")
}

// An issue finished by a person, without any task, lets the next one start.
// One that was cancelled or deleted leaves it to the person.
func TestPlanBlockersOfPeople(t *testing.T) {
	w := newPlanWorld(t, planItemOf("hand", "By hand"), planItemOf("next", "Next", "hand"),
		planItemOf("off", "Not needed"), planItemOf("after", "After", "off"), planItemOf("lost", "Lost"), planItemOf("last", "Last", "lost"))
	for id, status := range map[string]model.IssueStatus{"hand": model.IssueDone, "off": model.IssueCancelled} {
		w.setIssue(id, status)
	}
	if _, err := w.o.DeleteIssue(t.Context(), w.project.ID, w.item("lost").IssueID); err != nil {
		t.Fatal(err)
	}
	w.pass()
	w.wantStarted("next")
	w.wantWait("after", model.PlanWaitCancelled, "Not needed")
	w.wantWait("last", model.PlanWaitGone, "Lost")
	// The person takes the cancelled one off the blockers in Work.
	if _, err := w.o.UpdateIssue(t.Context(), w.project.ID, w.item("after").IssueID, IssueInput{BlockedBy: &[]string{}}); err != nil {
		t.Fatal(err)
	}
	w.pass()
	w.wantStarted("next", "after")
}

// What people do with an issue themselves is left alone.
func TestPlanLeavesOthersWorkAlone(t *testing.T) {
	w := newPlanWorld(t, planItemOf("mine", "Mine"), planItemOf("later", "Later"), planItemOf("tried", "Tried"), planItemOf("closed", "Closed"))
	w.setIssue("mine", model.IssueInProgress)
	w.setIssue("later", model.IssueBacklog)
	w.setIssue("closed", model.IssueDone)
	now := time.Now().UTC()
	if err := w.o.st.CreateTask(t.Context(), model.Task{ID: "tsk_theirs", ProjectID: w.project.ID, IssueID: w.item("tried").IssueID, Title: "Tried", Prompt: "x",
		RepoPath: w.repo, AgentKind: "claude", Status: model.TaskFailed, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	w.pass()
	if got := w.started(); len(got) != 0 {
		t.Fatalf("started %v", got)
	}
	if wait := w.item("mine").Wait; wait != nil {
		t.Fatalf("somebody works on it: %+v", wait)
	}
	w.wantWait("later", model.PlanWaitParked)
	w.wantWait("tried", model.PlanWaitTask)
}

// Never more at once than the agent may have open, and the limits of a day
// count too; what waits starts when there is room.
func TestPlanStartsWithinTheLimits(t *testing.T) {
	w := newPlanWorld(t, planItemOf("a", "A"), planItemOf("b", "B"), planItemOf("c", "C"), planItemOf("d", "D"))
	two, three := 2, 3
	setLimits(t, w.o, w.owner, w.thread, model.AgentLimits{TasksBeforeAsking: &two, TasksPerDay: &three})
	w.pass()
	w.wantStarted("a", "b")
	w.wantWait("c", model.PlanWaitRoom)
	w.wantWait("d", model.PlanWaitRoom)
	if p := w.look(); p.AtOnce != two {
		t.Fatalf("at once %d", p.AtOnce)
	}
	w.setTask("a", model.TaskDone)
	w.pass()
	w.wantStarted("a", "b", "c")
	w.setTask("b", model.TaskDone)
	w.pass()
	w.wantWait("d", model.PlanWaitTasksToday)

	many := 50
	setLimits(t, w.o, w.owner, w.thread, model.AgentLimits{TasksBeforeAsking: &many, TasksPerDay: &many, SpendPerDayCents: new(int64(0))})
	w.pass()
	w.wantWait("d", model.PlanWaitSpentToday)
	w.wantStarted("a", "b", "c")
	setLimits(t, w.o, w.owner, w.thread, model.AgentLimits{})
	w.pass()
	w.wantStarted("a", "b", "c", "d")
}

// What the person keeps free of their subscriptions, and a subscription that
// is used up, make the work wait without a failed start; it goes on by itself.
func TestPlanWaitsForASubscription(t *testing.T) {
	w := newPlanWorld(t, planItemOf("a", "A"))
	w.usage.set(claudeUsage("default", sessionAt(95)), claudeUsage(w.startWorld.work, sessionAt(95)))
	expireUsageCache(w.o)
	w.pass()
	w.wantWait("a", model.PlanWaitUsage)
	if item := w.item("a"); item.Wait.Text == "" || item.Start != nil {
		t.Fatalf("waits as %+v, %+v", item.Wait, item.Start)
	}
	w.usage.set(claudeUsage("default", sessionAt(10)), claudeUsage(w.startWorld.work, sessionAt(10)))
	expireUsageCache(w.o)
	w.pass()
	w.wantStarted("a")
}

// Everything that can change between the choice and a start holds the plan and
// says why; when it is as before, the work starts.
func TestPlanStartsCheckEverythingAgain(t *testing.T) {
	w := newPlanWorld(t, planItemOf("a", "A"))
	o, ctx := w.o, t.Context()
	th, err := o.st.GetThread(ctx, w.owner, w.thread)
	if err != nil {
		t.Fatal(err)
	}
	level := func(l model.Autonomy) {
		t.Helper()
		if _, err := o.st.UpdateThreadAgent(ctx, w.owner, th.AgentID, store.ThreadAgentPatch{Autonomy: &l}); err != nil {
			t.Fatal(err)
		}
	}
	archived := func(on bool) {
		t.Helper()
		if _, err := o.UpdateProject(ctx, w.project.ID, ProjectInput{Archived: &on}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		why      string
		take, by func()
	}{
		{model.PlanHoldPaused, func() { must(o.Pause(ctx, PauseInput{ProjectID: w.project.ID}))(t) }, func() { must(o.Resume(ctx, PauseInput{ProjectID: w.project.ID}))(t) }},
		{model.PlanHoldPaused, func() { must(o.Pause(ctx, PauseInput{}))(t) }, func() { must(o.Resume(ctx, PauseInput{}))(t) }},
		{model.PlanHoldAgentPaused, func() { _ = o.PauseAgent(ctx, w.owner, th.AgentID, true) }, func() { _ = o.PauseAgent(ctx, w.owner, th.AgentID, false) }},
		{model.PlanHoldLevel, func() { level(model.AutonomyAsk) }, func() { level(model.AutonomyAutopilot) }},
		{model.PlanHoldLink, func() { relink(t, o, w.owner, w.thread) }, func() { relink(t, o, w.owner, w.thread, w.project.ID) }},
		{model.PlanHoldArchived, func() { archived(true) }, func() { archived(false) }},
		{model.PlanHoldParent, func() { w.setParent(model.IssueDone) }, func() { w.setParent(model.IssueTodo) }},
	} {
		c.take()
		w.wantHold(c.why)
		c.by()
	}
	w.pass()
	w.wantStarted("a")
	if h := w.look().Hold; h != nil {
		t.Fatalf("still held by %+v", h)
	}
}

func (w *planWorld) setParent(status model.IssueStatus) {
	w.t.Helper()
	if _, err := w.o.UpdateIssue(w.t.Context(), w.project.ID, w.plan.Parent.IssueID, IssueInput{Status: issueStatusp(status)}); err != nil {
		w.t.Fatal(err)
	}
}

// A person who lost the project, or may only read it, starts nothing in it.
func TestPlanStartsNeedThePerson(t *testing.T) {
	w := newPlanWorld(t)
	grant := func(role string) []model.ProjectGrant {
		return []model.ProjectGrant{{ProjectID: w.project.ID, Role: role}}
	}
	w.owner = limitedPerson(t, w.o, "operator", grant("operator")...)
	w.thread = agentThread(t, w.o, w.owner, model.AutonomyManage, w.project.ID)
	w.approve(planItemOf("a", "A"))
	give := func(p []model.ProjectGrant) {
		t.Helper()
		if _, err := w.o.UpdateUser(t.Context(), w.owner, UpdateUserInput{Projects: &p}); err != nil {
			t.Fatal(err)
		}
	}
	give(grant("viewer"))
	w.wantHold(model.PlanHoldProject)
	give([]model.ProjectGrant{})
	w.pass()
	if n := len(tasksIn(t, w.o, w.project.ID)); n != 0 {
		t.Fatalf("%d tasks for somebody without the project", n)
	}
	give(grant("operator"))
	w.pass()
	w.wantStarted("a")
	if task := tasksIn(t, w.o, w.project.ID)[0]; task.CreatedByUserID != w.owner {
		t.Fatalf("started as %q", task.CreatedByUserID)
	}
}

// The person stops further starts at any time; what has started goes on.
func TestPlanStopped(t *testing.T) {
	w := newPlanWorld(t, planItemOf("a", "A"), planItemOf("b", "B", "a"))
	w.pass()
	stopped, err := w.o.SetThreadPlanStarts(t.Context(), w.owner, w.thread, w.plan.ID, false, everyProject)
	if err != nil || stopped.Starts != model.PlanStartsStopped {
		t.Fatalf("stopped %+v, %v", stopped, err)
	}
	w.setTask("a", model.TaskDone)
	w.setIssue("a", model.IssueDone)
	w.pass()
	w.wantStarted("a")
	if wait := w.item("b").Wait; wait != nil {
		t.Fatalf("a stopped plan waits for %+v", wait)
	}
	if _, err := w.o.SetThreadPlanStarts(t.Context(), w.owner, w.thread, w.plan.ID, true, everyProject); err != nil {
		t.Fatal(err)
	}
	w.pass()
	w.wantStarted("a", "b")
}

// A start that fails for good is not tried again by itself.
func TestPlanStartThatFails(t *testing.T) {
	w := newPlanWorld(t, planItemOf("a", "A"))
	writeDB(t, w.o, `CREATE TRIGGER break_task BEFORE INSERT ON task BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
	w.pass()
	w.wantWait("a", model.PlanWaitFailed)
	writeDB(t, w.o, `DROP TRIGGER break_task`)
	w.pass()
	w.wantStarted()
	w.wantWait("a", model.PlanWaitFailed)
	if _, err := w.o.SetThreadPlanStarts(t.Context(), w.owner, w.thread, w.plan.ID, true, everyProject); err != nil {
		t.Fatal(err)
	}
	w.pass()
	w.wantStarted("a")
}

// A server that stopped, between two items or in the middle of a start: the
// next one goes on and starts nothing twice. It finds what was merged while no
// server ran.
func TestPlanStartsAfterARestart(t *testing.T) {
	w := newPlanWorld(t, planItemOf("a", "A"), planItemOf("b", "B", "a"), planItemOf("c", "C"))
	one := 1
	setLimits(t, w.o, w.owner, w.thread, model.AgentLimits{TasksBeforeAsking: &one})
	w.pass()
	w.wantStarted("a")
	branch, _ := w.work("a")
	w.setTask("a", model.TaskDone)
	w.setIssue("a", model.IssueDone)
	// It had stored the start of c and stopped before the task was there; that
	// of a was stored and its end was not.
	if _, begun, err := w.o.st.BeginPlanStart(t.Context(), w.owner, w.thread, w.plan.ID, model.AgentAction{ID: planStartID(w.plan.ID, "c"), Name: startIssueName, Title: "C",
		Input: []byte(`{}`), ProjectID: w.project.ID, TargetID: w.item("c").IssueID, TaskID: taskIDFor(planStartID(w.plan.ID, "c"))}); err != nil || !begun {
		t.Fatalf("begun %v, %v", begun, err)
	}
	if _, err := w.o.st.MoveAgentAction(t.Context(), w.owner, w.thread, planStartID(w.plan.ID, "a"), model.ActionDone, model.ActionRunning, "", ""); err != nil {
		t.Fatal(err)
	}
	w.o.Close()
	gitRun(t, w.repo, "merge", "--no-ff", "-m", "merge", branch)

	old := w.o
	w.o = New(Deps{Config: *old.conf(), Store: old.st, Bus: events.New()})
	defer w.o.Close()
	w.o.SetUsageSource(w.usage)
	w.o.modelCatalog = old.modelCatalog
	setConfig(w.o, func(c *config.Config) { c.Queue.MaxConcurrent = -1 })
	settledTurns(t, w.o, w.owner, w.thread)
	w.pass()
	w.wantStarted("a", "b")
	w.setTask("b", model.TaskDone)
	w.pass()
	w.wantStarted("a", "b", "c")
}

// Two loops at once, as a kick during a pass, start nothing twice.
func TestPlanStartsOnce(t *testing.T) {
	w := newPlanWorld(t, planItemOf("a", "A"), planItemOf("b", "B"))
	done := make(chan struct{})
	for range 4 {
		go func() { w.o.SyncPlans(t.Context(), w.now); done <- struct{}{} }()
	}
	for range 4 {
		<-done
	}
	w.wantStarted("a", "b")
}

// A deleted thread takes its plan along: nothing starts for it any more, and
// what was made stays.
func TestDeletedThreadEndsItsPlan(t *testing.T) {
	w := newPlanWorld(t, planItemOf("a", "A"))
	if err := w.o.DeleteThread(t.Context(), w.owner, w.thread, false); err != nil {
		t.Fatal(err)
	}
	w.pass()
	if n := len(tasksIn(t, w.o, w.project.ID)); n != 0 {
		t.Fatalf("%d tasks", n)
	}
	if n := projectIssueCount(t, w.o, w.project.ID); n != 2 {
		t.Fatalf("%d issues", n)
	}
}

// The loop runs by itself after a change.
func TestPlanLoop(t *testing.T) {
	withTimings(t, func(v *timings) { v.planQuiet = 100 * time.Millisecond })
	w := newPlanWorld(t)
	w.approve(planItemOf("a", "A"), planItemOf("b", "B", "a"))
	wait := func(ids ...string) {
		t.Helper()
		for until := time.Now().Add(testWaitBound(t)); !slices.Equal(w.started(), ids); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(until) {
				t.Fatalf("started %v, want %v", w.started(), ids)
			}
		}
	}
	wait("a")
	setTask(t, w.o, w.item("a").Start.TaskID, model.TaskDone)
	w.setIssue("a", model.IssueDone)
	wait("a", "b")
}
