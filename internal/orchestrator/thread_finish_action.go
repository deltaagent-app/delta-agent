package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// How an agent of Agent mode finishes a task by itself: it merges the work
// and marks the task done, without a person. close_task lets an agent mark one
// done on its own judgement, and never merges (thread_close_action.go).
//
// Only an agent on Autopilot has the tool, and only for a task it started
// itself (finishGate). It either does the work or refuses: it never becomes a
// card to accept, because what a card would ask is what the person does on
// the task itself. What has to hold is in finishFacts (Delta Agent's own
// records) and finishTree (the task's folder and branches). Each condition
// fails closed: what cannot be read is not met.
//
// All of it is read right before the merge and again right before the task is
// marked done (readyToFinish). The merge takes the commit that was checked,
// from and to branches that have not moved (worktree.MergeExact), and marking
// done takes only the turn that was looked at (MarkDoneOptions.only).
//
// What it cannot rule out: the checks run in the task's own folder, so its
// agent can have changed the tests, and ignored files there are not looked at.

const (
	finishTaskName = "finish_task"
	// finishTimeout bounds one call. The merge has its own bound and is never
	// cut off by this one.
	finishTimeout = 5 * time.Minute
	// finishAfterMerge is the time to mark a task done once it is merged.
	finishAfterMerge = 2 * time.Minute

	eventFinishRefused = "agent_finish.refused"
	// doneByAgent is "by" of the task.done and worktree.merged events of a task
	// that an agent finished.
	doneByAgent = "agent"
)

// finishInstructions extend actionInstructions for a turn on Autopilot.
const finishInstructions = ` There is one exception to what only the person does, because they set you to Autopilot: finish_task merges the work of a task that you started and marks it done, when its checks passed and Delta Agent finds every other condition met. When the task's issue is a step of a plan that the person approved, that issue is closed with it, and the plan goes on; any other issue stays theirs to close. The answer says which it was. Use it once such a task is in review, also when Delta Agent tells you so, unless the person asked to look at the work first. Call it before you read a result with get_task: after that it refuses. When it refuses, the task stays in review: say in plain words what is missing and that the person decides on the task's card. Only when it says that the base branch moved on may you ask the task, with reply_task, to merge that branch into its own, test and commit, and try again once it is in review; do that once and then leave it to the person.`

var finishTaskAction = agentAction{
	name: finishTaskName,
	area: areaTasks,
	description: "Finishes a task that you started and that is in review: merges its work into its base branch on this machine and marks it done, without the person. Delta Agent checks first that every check of the project passed on exactly the commit it merges, that a person confirmed the definition of done, that nothing is uncommitted or still running and that the base branch is not protected. " +
		"It refuses with the reason when anything is missing, and the task then stays in review for the person. The issue of the task is closed too when it is a step of a plan that the person approved; any other issue stays open for them. It never pushes. Call it before you read the task's result.",
	input: toolInput([]string{"task_id"}, map[string]any{"task_id": taskField}),
	plan:  planFinishTask, made: madeFinish, repeats: true, autopilot: true,
}

var errNotAutopilot = conflict("you are not on Autopilot for this person, so only they mark this task done and merge it")

type finishTaskInput struct {
	TaskID string `json:"task_id"`
}

func planFinishTask(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in finishTaskInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	task, err := o.finishableBy(ctx, p, in.TaskID)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, task.ProjectID)
	if err != nil {
		return plan, err
	}
	in.TaskID = task.ID
	plan.project, plan.task, plan.title, plan.input = task.ProjectID, task.ID, mask.Mask(task.Title), in
	if task.Status == model.TaskDone {
		return plan, conflict("this task is done already")
	}
	plan.run = func(ctx context.Context, _ string) (string, error) {
		return task.ID, o.finishTask(ctx, p.owner, p.thread, task.ID)
	}
	return plan, nil
}

// madeFinish is the task when an agent marked it done.
func madeFinish(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err != nil {
		return "", err
	}
	task, err := o.st.GetTask(ctx, act.TaskID)
	if err != nil || task == nil {
		return "", err
	}
	f, err := o.agentFinish(ctx, *task)
	if err != nil {
		return "", err
	}
	if f != nil && f.State == model.AgentFinished {
		o.closePlanIssue(ctx, owner, thread, *task)
		return task.ID, nil
	}
	o.finishInterrupted(ctx, *task)
	return "", nil
}

// --- who may ------------------------------------------------------------------------

// finishGate says whether the agent of a thread may finish a task by itself,
// as things are at this moment. It is the one place that decides it, and is
// asked again right before each step that cannot be taken back. Whatever else
// can keep an agent from acting by itself belongs here.
func (o *Orchestrator) finishGate(ctx context.Context, owner, thread, taskID string) (*model.Task, error) {
	p, err := o.actionPerson(ctx, owner, thread)
	if err != nil {
		return nil, err
	}
	return o.finishableBy(ctx, p, taskID)
}

func (o *Orchestrator) finishableBy(ctx context.Context, p *actionPerson, taskID string) (*model.Task, error) {
	if p.paused {
		return nil, ErrAgentPaused
	}
	if p.level != model.AutonomyAutopilot {
		return nil, errNotAutopilot
	}
	task, _, err := p.changeTask(ctx, o, taskID)
	if err != nil {
		return nil, err
	}
	if task.IsQuestion() {
		return nil, conflict("this task only answers a question about the code: there is nothing to merge, and Delta Agent marks it done by itself unless something kept it from that")
	}
	started, err := o.st.StartedByAgent(ctx, p.owner, p.agentID(), task.ID)
	if err != nil {
		return nil, err
	}
	if !started {
		return nil, conflict("you did not start this task for this person, so only a person marks it done and merges it")
	}
	return task, nil
}

// --- what has to hold ---------------------------------------------------------------

// finishRefusal is a condition about the task that is not met.
type finishRefusal struct {
	reason string // a model.Finish constant
	// what names what it is about: a check, a branch, a status.
	what string
	// base, commit and merged are filled in where they are known.
	base, commit string
	merged       bool
}

func refuseFinish(reason, what string) *finishRefusal {
	return &finishRefusal{reason: reason, what: what}
}

func (r *finishRefusal) Is(target error) bool { return target == ErrConflict }

func (r *finishRefusal) Error() string {
	var why string
	switch r.reason {
	case model.FinishWorking:
		why = "its turn has to be over, with nothing left running in the background and no open question or request"
	case model.FinishCompared:
		why = "it is one of several attempts at the same work, and a person chooses between those"
	case model.FinishLimit:
		why = "a usage limit of its subscription ended its turn before the work was finished"
	case model.FinishSubtasks:
		why = "one of its subtasks has not ended"
	case model.FinishNoChecks:
		why = "the project has no checks, so nothing shows that the work is right. A person can add checks in the project's settings"
	case model.FinishCheckMissing:
		why = "this check has no result yet for the work as it is now: " + r.what
	case model.FinishCheckFailed:
		why = "this check did not pass: " + r.what
	case model.FinishCheckUnproven:
		why = "it is not certain that this check ran on exactly the commit to merge, with nothing uncommitted: " + r.what + ". A person can run the checks again on the task's page"
	case model.FinishRubric:
		why = "a person has not confirmed every point of its definition of done since its last turn (" + r.what + " confirmed)"
	case model.FinishNoWorktree:
		why = "it did not work in a folder and branch of its own with a known base branch"
	case model.FinishUncommitted:
		why = "its folder holds changes that are not committed on its branch"
	case model.FinishBaseMoved:
		why = r.what + " has commits that the checked work does not hold"
	case model.FinishProtected:
		why = "no agent merges into " + r.what + " in this project: that branch is protected"
	case model.FinishMergeRefused:
		why = "the merge into " + r.what + " was refused: its folder has uncommitted changes in the way, or another task works there"
	case model.FinishChanged:
		why = "something about it changed at the same moment"
	case model.FinishStopped:
		why = "Delta Agent stopped in between"
	default:
		why = "Delta Agent could not read its folder, its branches or its records"
	}
	if r.merged {
		return "the work is merged into " + r.base + ", but the task is NOT marked done and stays in review: " + why
	}
	return "nothing was merged now and the task stays in review: " + why
}

// finishCase is a task that an agent may finish, with all that was read to
// say so.
type finishCase struct {
	task model.Task
	run  model.Run
	turn int64
	// branch is the task's, base the one it goes into.
	branch, base string
	// commit is the one every check passed on, and baseHead where base was.
	commit, baseHead string
	checks           []model.CheckRun
	// merged: base holds the commit already, in a state that was checked.
	merged bool
}

// same reports whether two readings are about the same work, judged on the
// same results.
func (c *finishCase) same(d *finishCase) bool {
	return c.run.ID == d.run.ID && c.turn == d.turn && c.branch == d.branch && c.base == d.base && c.commit == d.commit &&
		slices.EqualFunc(c.checks, d.checks, func(a, b model.CheckRun) bool { return a.ID == b.ID }) && slices.Equal(c.task.Rubric, d.task.Rubric)
}

// readyToFinish reads everything that has to hold, for a step that follows at
// once. Reading a folder can take a while, so whatever a click can change in
// the meantime is read after it as well.
func (o *Orchestrator) readyToFinish(ctx context.Context, owner, thread, taskID string) (*finishCase, error) {
	task, err := o.finishGate(ctx, owner, thread, taskID)
	if err != nil {
		return nil, err
	}
	c, err := o.finishFacts(ctx, *task)
	if err != nil {
		return nil, err
	}
	if err := o.finishTree(ctx, c); err != nil {
		return nil, err
	}
	if o.beforeFinishStep != nil {
		o.beforeFinishStep(c.merged)
	}
	if task, err = o.finishGate(ctx, owner, thread, taskID); err != nil {
		return nil, err
	}
	again, err := o.finishFacts(ctx, *task)
	if err != nil {
		return nil, err
	}
	if !c.same(again) {
		return nil, refuseFinish(model.FinishChanged, "")
	}
	return c, nil
}

// finishFacts judges a task by what Delta Agent has on record.
func (o *Orchestrator) finishFacts(ctx context.Context, task model.Task) (*finishCase, error) {
	c := &finishCase{task: task}
	var settled bool
	if c.run, c.turn, settled = o.settledTurn(task.ID); !settled || task.Status != model.TaskReview {
		return nil, refuseFinish(model.FinishWorking, string(task.Status))
	}
	if task.BakeOffID != "" {
		return nil, refuseFinish(model.FinishCompared, "")
	}
	if o.limitError(ctx, c.run.ID) != nil {
		return nil, refuseFinish(model.FinishLimit, "")
	}
	asked, err := o.st.ListTaskSecretRequests(ctx, task.ID)
	if err != nil {
		return nil, o.unreadable(task, "secret requests", err)
	}
	for _, r := range asked {
		if r.Status == model.SecretRequestPending {
			return nil, refuseFinish(model.FinishWorking, string(task.Status))
		}
	}
	if waits, err := o.questionWaits(ctx, task.ID); err != nil {
		return nil, o.unreadable(task, "sandbox questions", err)
	} else if waits {
		return nil, refuseFinish(model.FinishWorking, string(task.Status))
	}
	// With the secrets key locked the last reply, and what it asks, is not
	// read yet.
	if o.maskBlocked(ctx, task.ProjectID) {
		return nil, refuseFinish(model.FinishUnreadable, "")
	}
	if o.subtasksUnfinished(ctx, task.ID) {
		return nil, refuseFinish(model.FinishSubtasks, "")
	}
	_, ref, err := o.settledBranch(ctx, task.ID)
	switch {
	case errors.Is(err, ErrNoBranch):
		return nil, refuseFinish(model.FinishNoWorktree, "")
	case err != nil:
		return nil, o.unreadable(task, "branch", err)
	case !ref.Isolated || ref.Run.ID != c.run.ID || ref.Run.WorktreePath == "" || ref.Base == "" || ref.Base == "HEAD":
		return nil, refuseFinish(model.FinishNoWorktree, "")
	}
	c.branch, c.base = ref.Branch, ref.Base
	project, err := o.getProject(ctx, task.ProjectID)
	if err != nil {
		return nil, o.unreadable(task, "project", err)
	}
	if model.BranchProtected(project.ProtectedBranches, c.base) {
		return nil, refuseFinish(model.FinishProtected, c.base)
	}
	if err := o.finishChecks(ctx, c); err != nil {
		return nil, err
	}
	return c, o.finishRubric(ctx, task)
}

// finishChecks wants a pass of every check of the project, as it is defined
// now, from this run and all on one commit with nothing uncommitted.
func (o *Orchestrator) finishChecks(ctx context.Context, c *finishCase) error {
	defs, err := o.st.ListChecks(ctx, store.CheckFilter{ProjectID: c.task.ProjectID, EnabledOnly: true})
	if err != nil {
		return o.unreadable(c.task, "checks", err)
	}
	if len(defs) == 0 {
		return refuseFinish(model.FinishNoChecks, "")
	}
	latest, err := o.st.LatestCheckRuns(ctx, c.task.ID)
	if err != nil {
		return o.unreadable(c.task, "check results", err)
	}
	var failed, missing, unproven []string
	for _, d := range defs {
		i := slices.IndexFunc(latest, func(r model.CheckRun) bool { return r.CheckID == d.ID })
		if i < 0 || latest[i].RunID != c.run.ID || latest[i].Command != d.Command || latest[i].Status.Pending() {
			missing = append(missing, d.Name)
			continue
		}
		r := latest[i]
		switch {
		case r.Status != model.CheckPassed:
			failed = append(failed, d.Name)
		case r.Tree != model.TreeClean || r.Commit == "" || !withinPath(c.run.WorktreePath, r.Dir) || c.commit != "" && r.Commit != c.commit:
			unproven = append(unproven, d.Name)
		default:
			c.commit = r.Commit
		}
		c.checks = append(c.checks, r)
	}
	switch {
	case len(failed) > 0:
		return refuseFinish(model.FinishCheckFailed, strings.Join(failed, ", "))
	case len(missing) > 0:
		return refuseFinish(model.FinishCheckMissing, strings.Join(missing, ", "))
	case len(unproven) > 0:
		return refuseFinish(model.FinishCheckUnproven, strings.Join(unproven, ", "))
	case o.checks.running(c.task.ID):
		return refuseFinish(model.FinishCheckMissing, checkNames(c.checks))
	}
	return nil
}

func checkNames(runs []model.CheckRun) string {
	names := make([]string, len(runs))
	for i, r := range runs {
		names[i] = r.Name
	}
	return strings.Join(names, ", ")
}

// withinPath compares two paths of the task's machine by their text alone.
func withinPath(root, path string) bool {
	root = strings.TrimRight(root, `/\`)
	rest, ok := strings.CutPrefix(path, root)
	return root != "" && ok && (rest == "" || rest[0] == '/' || rest[0] == '\\')
}

// finishRubric wants every criterion confirmed by a person since the turn
// settled: a verdict from before that is about other work. Only a person's
// request confirms one (SetRubricCheck).
func (o *Orchestrator) finishRubric(ctx context.Context, task model.Task) error {
	total := len(task.Rubric)
	if total == 0 {
		return nil
	}
	gate := o.rubricGate(ctx, task)
	if gate != nil && !errors.Is(gate, ErrRubricIncomplete) {
		return o.unreadable(task, "definition of done", gate)
	}
	said, err := o.st.TaskEvents(ctx, task.ID, "task.status", "rubric.checked")
	if err != nil {
		return o.unreadable(task, "timeline", err)
	}
	confirmed := map[int]bool{}
	for _, e := range said {
		if e.Type == "task.status" {
			clear(confirmed)
			continue
		}
		at, ok := e.Payload["position"].(float64)
		if ok && at >= 0 && int(at) < total {
			confirmed[int(at)] = e.Payload["state"] == model.RubricStatePass && e.Payload["by_agent"] == nil
		}
	}
	n := 0
	for _, yes := range confirmed {
		if yes {
			n++
		}
	}
	if gate != nil || n < total {
		return refuseFinish(model.FinishRubric, fmt.Sprintf("%d/%d", n, total))
	}
	return nil
}

// finishTree judges a task by its folder and the two branches.
func (o *Orchestrator) finishTree(ctx context.Context, c *finishCase) error {
	g, err := o.exactGit(c.task)
	if err != nil {
		return o.unreadable(c.task, "machine", err)
	}
	s, err := g.ReadExact(ctx, c.run.WorktreePath, c.branch, c.base)
	if err != nil {
		return o.unreadable(c.task, "folder", err)
	}
	c.baseHead = s.BaseHead
	switch {
	case !s.Clean || s.Checkout != c.branch || s.Head != s.BranchHead:
		return refuseFinish(model.FinishUncommitted, "")
	case s.Head != c.commit:
		return refuseFinish(model.FinishCheckUnproven, checkNames(c.checks))
	case s.Merged && !s.SameFiles:
		// Somebody merged it into a base that had moved on, or the base moved
		// on after this agent's own merge.
		ours, err := o.mergedByAgent(ctx, c)
		if err != nil {
			return o.unreadable(c.task, "timeline", err)
		}
		if !ours {
			return refuseFinish(model.FinishBaseMoved, c.base)
		}
	case !s.Merged && !s.Contained:
		return refuseFinish(model.FinishBaseMoved, c.base)
	}
	c.merged = s.Merged
	return nil
}

// mergedByAgent reports whether an agent merged exactly this commit into the
// base before.
func (o *Orchestrator) mergedByAgent(ctx context.Context, c *finishCase) (bool, error) {
	merges, err := o.st.TaskEvents(ctx, c.task.ID, "worktree.merged")
	return slices.ContainsFunc(merges, func(e model.TimelineEvent) bool {
		return e.Payload["by"] == doneByAgent && e.Payload["checked_commit"] == c.commit && e.Payload["base_branch"] == c.base
	}), err
}

// unreadable is the refusal for something that could not be read. What it was
// goes to the log only: it can name a path.
func (o *Orchestrator) unreadable(task model.Task, what string, err error) error {
	o.log.Warn("an agent could not finish a task", "task", task.ID, "unread", what, "err", err)
	return refuseFinish(model.FinishUnreadable, "")
}

// --- doing it -----------------------------------------------------------------------

// finishTask merges the work of a task and marks it done for the agent of a
// thread, or refuses. Its issue is closed with it when that is a step of an
// approved plan (closePlanIssue). A refusal about the task is told on the task as well;
// one about the thread or the agent stays in the thread. ctx names the person
// and the agent (actionPerson.acting).
func (o *Orchestrator) finishTask(ctx context.Context, owner, thread, taskID string) error {
	if _, busy := o.finishing.LoadOrStore(taskID, true); busy {
		return conflict("this task is being finished already")
	}
	defer o.finishing.Delete(taskID)
	c, err := o.readyToFinish(ctx, owner, thread, taskID)
	if err != nil {
		return o.finishRefused(ctx, owner, thread, taskID, nil, err)
	}
	var mergeCommit string
	if !c.merged {
		if mergeCommit, err = o.mergeForAgent(ctx, c); err != nil {
			return o.finishRefused(ctx, owner, thread, taskID, nil, err)
		}
		if o.afterFinishMerge != nil {
			o.afterFinishMerge()
		}
		// From here on the work is merged: whatever stops the rest is told.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), finishAfterMerge)
		defer cancel()
		after, err := o.readyToFinish(ctx, owner, thread, taskID)
		if err == nil && !(after.merged && c.same(after)) {
			err = refuseFinish(model.FinishChanged, "")
		}
		if err != nil {
			return o.finishRefused(ctx, owner, thread, taskID, c, err)
		}
	}
	if err := o.markDoneForAgent(ctx, c, mergeCommit); err != nil {
		return o.finishRefused(ctx, owner, thread, taskID, c, err)
	}
	o.closePlanIssue(ctx, owner, thread, c.task)
	return nil
}

// mergeForAgent merges the commit that was checked and puts it on the
// timeline, as mergeTask does for a person.
func (o *Orchestrator) mergeForAgent(ctx context.Context, c *finishCase) (string, error) {
	g, err := o.exactGit(c.task)
	if err != nil {
		return "", o.unreadable(c.task, "machine", err)
	}
	exclude := []string{c.task.ID}
	parent, err := o.idleParentOn(ctx, c.task, c.base)
	if err != nil {
		return "", o.unreadable(c.task, "parent task", err)
	}
	if parent != "" {
		exclude = append(exclude, parent)
	}
	if err := ctx.Err(); err != nil {
		return "", o.unreadable(c.task, "in time", err)
	}
	// Once begun it is not cut off half-way: it has a bound of its own.
	ctx = context.WithoutCancel(ctx)
	out, err := g.MergeExact(ctx, c.task.RepoPath, worktree.ExactMerge{Branch: c.branch, Commit: c.commit, Base: c.base, BaseHead: c.baseHead}, exclude)
	switch {
	case errors.Is(err, worktree.ErrMoved):
		return "", refuseFinish(model.FinishChanged, "")
	case errors.Is(err, worktree.ErrBaseAhead):
		return "", refuseFinish(model.FinishBaseMoved, c.base)
	case errors.Is(err, worktree.ErrDirty) || errors.Is(err, ErrConflict):
		o.log.Info("an agent's merge was refused", "task", c.task.ID, "err", err)
		return "", refuseFinish(model.FinishMergeRefused, c.base)
	case err != nil:
		return "", o.unreadable(c.task, "merge", err)
	}
	o.timeline(ctx, c.task.ID, c.run.ID, "worktree.merged", map[string]any{
		"branch": c.branch, "base_branch": c.base, "commit": out.Commit, "method": out.Method, "by": doneByAgent, "checked_commit": c.commit,
	})
	o.publish(events.TaskUpdated, c.task.ID, c.run.ID, 0)
	return out.Commit, nil
}

var msgAgentFinished = i18n.Define("server.status.agentFinished",
	"{agent} marked this task done by itself: every check passed on {commit}, and that commit is merged into {base}.",
	"Status line in the conversation of a task that an agent of Agent mode merged and marked done by itself. {agent} is the agent's name, {commit} a short commit id and {base} a branch.")

// markDoneForAgent marks the task done, only in the very turn that was judged,
// with the evidence on the timeline.
func (o *Orchestrator) markDoneForAgent(ctx context.Context, c *finishCase, mergeCommit string) error {
	checks := make([]map[string]any, len(c.checks))
	for i, r := range c.checks {
		checks[i] = map[string]any{"name": r.Name, "status": string(r.Status), "commit": r.Commit}
	}
	event := map[string]any{"by": doneByAgent, "commit": c.commit, "base_branch": c.base, "branch": c.branch, "checks": checks}
	if mergeCommit != "" {
		event["merge_commit"] = mergeCommit
	}
	if n := len(c.task.Rubric); n > 0 {
		event["criteria"] = n
	}
	_, err := o.MarkDoneWithOptions(ctx, c.task.ID, MarkDoneOptions{expect: model.TaskReview, only: &turnRef{c.run.ID, c.turn}, event: event})
	switch {
	case errors.Is(err, ErrRubricIncomplete):
		return refuseFinish(model.FinishRubric, "")
	case errors.Is(err, ErrConflict):
		return refuseFinish(model.FinishChanged, "")
	case err != nil:
		return o.unreadable(c.task, "mark done", err)
	}
	o.appendStatusLine(ctx, c.task.ID, c.run.ID, sayStatus(msgAgentFinished, i18n.Args{
		"agent": actingAgent(ctx), "commit": shortCommit(c.commit), "base": c.base}))
	return nil
}

// shortCommit is a commit as people write it.
func shortCommit(commit string) string { return commit[:min(len(commit), 8)] }

// finishRefused puts a refusal on the task and asks the person to look, once
// for each state the task is in, and returns the refusal. merged is the case
// whose work is in its base branch by then, nil when nothing was merged. An
// error about the thread, the agent or the person stays between them, unless
// the work was merged.
func (o *Orchestrator) finishRefused(ctx context.Context, owner, thread, taskID string, merged *finishCase, err error) error {
	var r *finishRefusal
	switch isRefusal := errors.As(err, &r); {
	case !isRefusal && merged == nil:
		return err
	case !isRefusal:
		o.log.Info("a task was merged for an agent and not marked done", "task", taskID, "err", err)
		r = refuseFinish(model.FinishChanged, "")
	}
	if merged != nil {
		r.merged, r.base, r.commit = true, merged.base, merged.commit
	}
	// The caller may be out of time, and the task has to say it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), actionTimeout)
	defer cancel()
	if o.noteFinishRefused(ctx, taskID, r) {
		o.tellAgentWaits(owner, thread, agentWaitsFinish)
	}
	return r
}

// noteFinishRefused records a refusal on the task's timeline, unless it says
// the same already about this review of it.
func (o *Orchestrator) noteFinishRefused(ctx context.Context, taskID string, r *finishRefusal) (noted bool) {
	said, err := o.st.TaskEvents(ctx, taskID, "task.status", eventFinishRefused)
	if err != nil {
		o.log.Warn("read what an agent was refused", "task", taskID, "err", err)
		return false
	}
	payload := map[string]any{"reason": r.reason}
	for key, value := range map[string]string{"what": r.what, "base_branch": r.base, "commit": r.commit} {
		if value != "" {
			payload[key] = value
		}
	}
	if r.merged {
		payload["merged"] = true
	}
	for _, e := range slices.Backward(said) {
		if e.Type != eventFinishRefused {
			break
		}
		same := func(key string) bool { return e.Payload[key] == payload[key] }
		if same("reason") && same("what") && same("commit") && same("merged") {
			return false
		}
	}
	run, err := o.st.LatestRun(ctx, taskID)
	if err != nil || run == nil {
		return false
	}
	o.timeline(ctx, taskID, run.ID, eventFinishRefused, payload)
	o.publish(events.TaskUpdated, taskID, run.ID, 0)
	return true
}

// finishInterrupted says on a task that a stopped server had merged its work
// for an agent and had not marked it done.
func (o *Orchestrator) finishInterrupted(ctx context.Context, task model.Task) {
	if task.Status != model.TaskReview {
		return
	}
	said, err := o.st.TaskEvents(ctx, task.ID, "task.status", "worktree.merged")
	if err != nil || len(said) == 0 {
		return
	}
	last := said[len(said)-1]
	if last.Type != "worktree.merged" || last.Payload["by"] != doneByAgent {
		return
	}
	r := refuseFinish(model.FinishStopped, "")
	r.merged = true
	r.base, _ = last.Payload["base_branch"].(string)
	r.commit, _ = last.Payload["checked_commit"].(string)
	name, _ := last.Payload["by_agent"].(string)
	ctx = model.WithActor(ctx, model.Actor{ID: last.ActorID, Name: last.ActorName})
	o.noteFinishRefused(context.WithValue(ctx, actingAgentKey{}, name), task.ID, r)
}

// --- what the task shows --------------------------------------------------------------

// agentFinish reads from the timeline what an agent did to finish this task,
// nil when that says nothing about it as it is now.
func (o *Orchestrator) agentFinish(ctx context.Context, task model.Task) (*model.AgentFinish, error) {
	var last model.TimelineEvent
	switch task.Status {
	case model.TaskDone, model.TaskReview:
		said, err := o.st.TaskEvents(ctx, task.ID, "task.status", "task.done", eventFinishRefused)
		if err != nil || len(said) == 0 {
			return nil, err
		}
		last = said[len(said)-1]
	default:
		return nil, nil
	}
	text := func(key string) string { s, _ := last.Payload[key].(string); return s }
	f := &model.AgentFinish{Agent: text("by_agent"), Person: last.ActorName, Commit: text("commit"), Base: text("base_branch"), At: last.CreatedAt}
	switch {
	case task.Status == model.TaskDone && last.Type == "task.done" && text("by") == doneByAgent:
		f.State, f.Merged = model.AgentFinished, true
		if n, ok := last.Payload["criteria"].(float64); ok {
			f.Criteria = int(n)
		}
		checks, _ := last.Payload["checks"].([]any)
		for _, c := range checks {
			if m, ok := c.(map[string]any); ok {
				if name, ok := m["name"].(string); ok {
					f.Checks = append(f.Checks, name)
				}
			}
		}
	case task.Status == model.TaskDone && last.Type == "task.done" && text("by") == doneByJudgement:
		f.State, f.Judgement, f.Evidence, f.URL = model.AgentClosed, text("reason"), text("evidence"), text("url")
		f.Merged = f.Evidence != model.ClosedUnchanged
		f.Accepted, _ = last.Payload["accepted"].(bool)
		if n, ok := last.Payload["criteria"].(float64); ok {
			f.Criteria = int(n)
		}
		checks, _ := last.Payload["checks"].([]any)
		for _, c := range checks {
			m, _ := c.(map[string]any)
			if name, ok := m["name"].(string); ok && m["status"] != string(model.CheckPassed) {
				f.NotPassed = append(f.NotPassed, name)
			}
		}
	case task.Status == model.TaskReview && last.Type == eventFinishRefused:
		f.State, f.Reason, f.What = model.AgentFinishRefused, text("reason"), text("what")
		f.Merged, _ = last.Payload["merged"].(bool)
	default:
		return nil, nil
	}
	return f, nil
}
