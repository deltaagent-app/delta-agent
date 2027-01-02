package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// What an Agent turn can do with a task beside starting and steering it
// (thread_task_actions.go): edit one that has not started, start a queued one
// now, link it to an issue or take it off one, follow it up and hand the
// outcome of its subtasks back to it. Each goes through the route a person
// takes, with their access; what an agent may not do is the same as there.
// None deletes a task, switches its subscription, changes its permission mode
// or moves it to another machine.

const (
	editTaskName        = "edit_task"
	startQueuedTaskName = "start_queued_task"
	linkTaskName        = "link_task"
	unlinkTaskName      = "unlink_task"
	followUpTaskName    = "follow_up_task"
	handBackName        = "hand_back_subtasks"
)

var editTaskAction = agentAction{
	name: editTaskName, area: areaTasks, deferred: true,
	description: "Edits a queued task, one that has not started: its title, its brief, the task it waits for, or whether it gets its own worktree. Give only what has to change. add_to_brief puts text below the brief and keeps the rest; brief replaces all of it, so read it with get_task first and use it only when the old text is wrong. Its subscription, model, effort and permission mode cannot be changed.",
	input: toolInput([]string{"task_id"}, map[string]any{
		"task_id":      taskField,
		"title":        toolText("The new title, one line."),
		"brief":        toolText("The new brief, in Markdown. It replaces the whole brief. Everyone in the project can read it."),
		"add_to_brief": toolText("Text to add below the brief, in Markdown. Everyone in the project can read it."),
		"depends_on":   toolText(`The id of a task of the same project that it has to wait for; "" removes the wait, so that the queue may start it.`),
		"worktree":     map[string]any{"type": "boolean", "description": "Whether it works in a git worktree of its own."},
	}),
	plan: planEditTask, made: madeEdit, repeats: true,
}

var startQueuedTaskAction = agentAction{
	name: startQueuedTaskName, area: areaTasks, deferred: true,
	description: "Starts a queued task now instead of when the queue reaches it. Only when the person asks for that: the queue starts it by itself otherwise. It is refused when no place for a run is free, a spend limit or the subscription's usage limit holds it, or it waits for another task. A coding agent then works on it in its own permission mode; you hear in this conversation when it finishes its turn, fails or asks something.",
	input:       toolInput([]string{"task_id"}, map[string]any{"task_id": taskField}),
	plan:        planStartQueued, made: madeRetry, starts: true, repeats: true,
}

var linkFields = toolInput([]string{"project_id", "issue", "task_id"}, map[string]any{
	"project_id": projectField,
	"issue":      issueField,
	"task_id":    taskField,
})

var linkTaskAction = agentAction{
	name: linkTaskName, area: areaTasks, deferred: true,
	description: "Links a task to an issue of its project, so that the issue follows it. A task belongs to at most one issue: linking one that has an issue moves it.",
	input:       linkFields,
	plan:        planLinkTask, made: madeLink, repeats: true,
}

var unlinkTaskAction = agentAction{
	name: unlinkTaskName, area: areaTasks, deferred: true,
	description: "Takes a task off an issue. The task and the issue stay, and the issue keeps its status.",
	input:       linkFields,
	plan:        planUnlinkTask, made: madeUnlink, repeats: true,
}

var followUpTaskAction = agentAction{
	name: followUpTaskName, area: areaTasks, deferred: true,
	description: "Starts a new task that goes on from an earlier one: the same project, agent, model, subscription and issue, and it waits until the person marked the earlier task done. To say something to the earlier task's own agent use reply_task instead." + startsWork,
	input: toolInput([]string{"task_id", "title", "brief"}, map[string]any{
		"task_id": taskField,
		"title":   toolText("One line that says what has to be done."),
		"brief":   toolText("Everything the new task has to know, in Markdown: it sees neither this conversation nor the earlier task's. Everyone in the project can read it."),
	}),
	plan: planFollowUpTask, made: madeTask, starts: true, repeats: true,
}

var handBackAction = agentAction{
	name: handBackName, area: areaTasks, deferred: true,
	description: "Sends the outcome of a task's finished subtasks to the agent of that task, which then goes on with them. Without subtask_ids it sends every outcome that is ready and was not sent yet. Delta Agent writes the message from the subtasks' own replies. It marks nothing done and sends no outcome a second time.",
	input: toolInput([]string{"task_id"}, map[string]any{
		"task_id":     toolText("The id of the task that delegated the subtasks."),
		"subtask_ids": toolTexts("The ids of the subtasks to send, at most 8. Leave out for all that are ready."),
	}),
	plan: planHandBack, made: madeHandBack, repeats: true,
}

// --- editing -------------------------------------------------------------------

type editTaskInput struct {
	TaskID    string  `json:"task_id"`
	Title     *string `json:"title,omitempty"`
	Brief     *string `json:"brief,omitempty"`
	Add       string  `json:"add_to_brief,omitempty"`
	DependsOn *string `json:"depends_on,omitempty"`
	Worktree  *bool   `json:"worktree,omitempty"`
	// Was is the brief that Brief replaces, so that a card accepted later does
	// not write over what somebody changed meanwhile. The server sets it.
	Was string `json:"was,omitempty"`
}

func briefMark(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

// newBrief is what the brief becomes, nil when the edit leaves it.
func (in editTaskInput) newBrief(now string) *string {
	switch {
	case in.Brief != nil:
		return in.Brief
	case in.Add != "":
		s := strings.TrimSpace(now + "\n\n" + in.Add)
		return &s
	}
	return nil
}

// same reports whether two calls ask for the same edit.
func (in editTaskInput) same(other editTaskInput) bool {
	in.Was, other.Was = "", ""
	a, _ := json.Marshal(in)
	b, _ := json.Marshal(other)
	return string(a) == string(b)
}

func planEditTask(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in editTaskInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	task, caller, err := p.changeTask(ctx, o, in.TaskID)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, task.ProjectID)
	if err != nil {
		return plan, err
	}
	in.TaskID = task.ID
	if in.Title != nil {
		title := strings.Join(strings.Fields(mask.Mask(*in.Title)), " ")
		if title == "" || len([]rune(title)) > maxTaskTitle {
			return plan, fmt.Errorf("%w: a title has 1 to %d characters", ErrInvalid, maxTaskTitle)
		}
		if err := noThreadLink(title); err != nil {
			return plan, err
		}
		in.Title = &title
	}
	if in.Brief != nil {
		if in.Add != "" {
			return plan, fmt.Errorf("%w: give brief or add_to_brief, not both", ErrInvalid)
		}
		brief, err := taskText(mask, *in.Brief)
		if err != nil {
			return plan, err
		}
		if brief == "" {
			return plan, fmt.Errorf("%w: a brief cannot be empty", ErrInvalid)
		}
		in.Brief = &brief
	}
	if in.Add, err = taskText(mask, in.Add); err != nil {
		return plan, err
	}
	if in.DependsOn != nil {
		dep := strings.TrimSpace(*in.DependsOn)
		in.DependsOn = &dep
	}
	if in.Title == nil && in.Brief == nil && in.Add == "" && in.DependsOn == nil && in.Worktree == nil {
		return plan, fmt.Errorf("%w: say what has to change", ErrInvalid)
	}
	was := in.Was
	in.Was = ""
	if in.Brief != nil {
		in.Was = briefMark(task.Prompt)
	}
	plan.project, plan.task, plan.title, plan.input = task.ProjectID, task.ID, mask.Mask(task.Title), in
	plan.same = func(act model.AgentAction, thisTurn bool) bool {
		var before editTaskInput
		return thisTurn && json.Unmarshal(act.Input, &before) == nil && in.same(before)
	}
	switch {
	case task.Status != model.TaskQueued:
		return plan, conflict("this task has left the queue: it is %s, and only a task that has not started is edited", strings.ReplaceAll(string(task.Status), "_", " "))
	case task.IsQuestion():
		return plan, conflict("this task answers a question about the code; ask another with ask_code")
	case task.BakeOffID != "" && (in.Brief != nil || in.Add != "" || in.Worktree != nil):
		return plan, conflict("this task is part of a bake-off, whose tasks share one brief and keep their worktrees")
	case was != "" && in.Brief != nil && was != in.Was && *in.Brief != task.Prompt:
		return plan, conflict("the brief was changed since; read it again with get_task")
	}
	if err := o.authorizePermissionEdit(ctx, caller, "task", task.PermissionMode); err != nil {
		return plan, err
	}
	if err := o.authorizeSandboxReach(ctx, caller, *task, nil); err != nil {
		return plan, err
	}
	if in.Add != "" && strings.HasSuffix(task.Prompt, in.Add) {
		return plan, conflict("the brief holds that already")
	}
	brief := in.newBrief(task.Prompt)
	depends := in.DependsOn != nil && *in.DependsOn != task.DependsOn
	if (in.Title == nil || *in.Title == task.Title) && (brief == nil || *brief == task.Prompt) && !depends &&
		(in.Worktree == nil || *in.Worktree == task.Worktree) {
		return plan, conflict("the task has this already: nothing would change")
	}
	if depends && *in.DependsOn != "" {
		// The dependency is named in a card, so it has to be one in reach.
		dep, _, err := p.task(ctx, o, *in.DependsOn)
		if err != nil {
			return plan, err
		}
		if err := o.checkDependency(ctx, task.ID, dep.ID, task.ProjectID); err != nil {
			return plan, err
		}
	}
	// Taking the wait away can have the queue start it: that is setting a task
	// to work.
	if depends && task.DependsOn != "" && task.AutoStart {
		if plan.limit, err = p.limitReached(ctx, o, task.ID); err != nil {
			return plan, err
		}
	}
	plan.run = func(ctx context.Context, _ string) (string, error) {
		cur, err := o.st.GetTask(ctx, task.ID)
		if err != nil {
			return "", err
		}
		// EditTaskAs renames a task in any status; this action does not.
		if cur.Status != model.TaskQueued {
			return "", conflict("this task has left the queue meanwhile")
		}
		_, err = o.EditTaskAs(ctx, caller, task.ID, EditTaskInput{Title: in.Title, Prompt: in.newBrief(cur.Prompt),
			DependsOn: in.DependsOn, Worktree: in.Worktree})
		return task.ID, err
	}
	return plan, nil
}

// madeEdit reports whether the task holds what the edit asked for.
func madeEdit(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err != nil {
		return "", err
	}
	var in editTaskInput
	if err := json.Unmarshal(act.Input, &in); err != nil {
		return "", err
	}
	task, err := o.st.GetTask(ctx, in.TaskID)
	if errors.Is(err, store.ErrNotFound) || err == nil && task == nil {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if in.Title != nil && *in.Title != task.Title || in.Brief != nil && *in.Brief != task.Prompt ||
		in.Add != "" && !strings.HasSuffix(task.Prompt, in.Add) || in.DependsOn != nil && *in.DependsOn != task.DependsOn ||
		in.Worktree != nil && *in.Worktree != task.Worktree {
		return "", nil
	}
	return task.ID, nil
}

// --- starting a queued task ------------------------------------------------------

func planStartQueued(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	plan, task, caller, err := planTask(ctx, o, p, input)
	if err != nil {
		return plan, err
	}
	if task.Status != model.TaskQueued {
		return plan, conflict("this task is not queued: it is %s", strings.ReplaceAll(string(task.Status), "_", " "))
	}
	// Starting it is as much as retrying one: not with more freedom than the
	// project gives by default.
	if err := o.authorizeTaskAction(ctx, caller, task.ID, taskActionRetry); err != nil {
		return plan, err
	}
	if task.IssueID != "" {
		iss, err := o.st.GetIssue(ctx, task.IssueID)
		if err != nil {
			return plan, err
		}
		if err := authorizeIssueStart(caller, iss); err != nil {
			return plan, err
		}
	}
	status, found, err := o.st.DependencyStatus(ctx, task.DependsOn)
	if err != nil {
		return plan, err
	}
	if found && status != model.TaskDone {
		return plan, conflict("this task waits for task %s, which is not done; only the person starts it anyway", task.DependsOn)
	}
	// A person's start goes past a machine that is short of memory; an
	// agent's does not.
	if task.QueueHold != nil && task.QueueHold.Reason == model.QueueHoldMemoryPressure {
		return plan, conflict("the machine is short of memory, so the queue holds this task; it starts when there is room")
	}
	if plan.limit, err = p.limitReached(ctx, o, task.ID); err != nil {
		return plan, err
	}
	plan.run = func(ctx context.Context, _ string) (string, error) {
		if err := p.keepsFree(ctx, o, *task); err != nil {
			return "", err
		}
		err := o.beginStartAs(ctx, task.ID)
		var exhausted *UsageExhaustedError
		if errors.As(err, &exhausted) {
			err = conflict("%s; the queue starts it when there is room again, and only the person starts it anyway",
				strings.TrimSuffix(exhausted.Message, "; start with force to run it anyway"))
		}
		var full *QueueFullError
		if errors.As(err, &full) {
			err = conflict("there is no place for another run now (%s); the queue starts it when one is free", full.Message)
		}
		return task.ID, err
	}
	return plan, nil
}

// --- linking ---------------------------------------------------------------------

type linkTaskInput struct {
	ProjectID string `json:"project_id"`
	Issue     string `json:"issue"`
	TaskID    string `json:"task_id"`
}

// planLink is what linking and unlinking share: the issue and the task, both
// of one project that the person may change.
func planLink(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, *model.Issue, *model.Task, Caller, error) {
	var plan actionPlan
	var in linkTaskInput
	fail := func(err error) (actionPlan, *model.Issue, *model.Task, Caller, error) {
		return plan, nil, nil, Caller{}, err
	}
	if err := decodeAction(input, &in); err != nil {
		return fail(err)
	}
	project, err := p.changeIssueProject(ctx, o, in.ProjectID)
	if err != nil {
		return fail(err)
	}
	iss, err := o.resolveIssue(ctx, project.ID, in.Issue)
	if err != nil {
		return fail(err)
	}
	task, _, err := p.task(ctx, o, in.TaskID)
	if err != nil {
		return fail(err)
	}
	if task.ProjectID != project.ID {
		return fail(fmt.Errorf("%w: task %s belongs to another project", ErrInvalid, task.ID))
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return fail(err)
	}
	plan.project, plan.target, plan.task = project.ID, iss.ID, task.ID
	plan.title, plan.input = mask.Mask(task.Title), linkTaskInput{project.ID, iss.Identifier, task.ID}
	return plan, iss, task, p.caller(project), nil
}

// issueWorkAsks is why changing which tasks an issue has waits for the person,
// whatever the level: an agent that closes issues by itself would choose what
// it is judged by. leaves is the issue the task comes off, joins the one it is
// put under with work that is done.
func (p *actionPerson) issueWorkAsks(ctx context.Context, o *Orchestrator, projectID string, leaves, joins string, done bool) (string, error) {
	if p.closesIssues && (leaves != "" || joins != "" && done) {
		return model.ApprovalIssueWork, nil
	}
	// On Autopilot finishing the task of a step of an approved plan closes its
	// issue (thread_plan_close.go).
	if p.level != model.AutonomyAutopilot {
		return "", nil
	}
	for _, id := range givenRefs(leaves, joins) {
		step, err := o.st.ApprovedPlanStep(ctx, p.owner, p.agentID(), projectID, id)
		if err != nil || step {
			return model.ApprovalIssueWork, err
		}
	}
	return "", nil
}

func planLinkTask(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	plan, iss, task, caller, err := planLink(ctx, o, p, input)
	if err != nil {
		return plan, err
	}
	if err := authorizeIssueLink(caller, iss); err != nil {
		return plan, err
	}
	if task.IssueID == iss.ID {
		return plan, conflict("this task is linked to %s already", iss.Identifier)
	}
	if plan.asks, err = p.issueWorkAsks(ctx, o, task.ProjectID, task.IssueID, iss.ID, task.Status == model.TaskDone); err != nil {
		return plan, err
	}
	if plan.asks == "" {
		// The issue's status can follow its new task, in its tracker too.
		tracker, err := o.issueReach(ctx, iss, false)
		if err != nil {
			return plan, err
		}
		plan.asks = asksFor(tracker)
	}
	plan.run = func(ctx context.Context, _ string) (string, error) {
		_, err := o.LinkIssueTaskAs(ctx, caller, task.ProjectID, iss.ID, task.ID)
		return iss.ID, err
	}
	return plan, nil
}

func planUnlinkTask(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	plan, iss, task, _, err := planLink(ctx, o, p, input)
	if err != nil {
		return plan, err
	}
	if task.IssueID != iss.ID {
		return plan, conflict("this task is not linked to %s", iss.Identifier)
	}
	if plan.asks, err = p.issueWorkAsks(ctx, o, task.ProjectID, iss.ID, "", false); err != nil {
		return plan, err
	}
	plan.run = func(ctx context.Context, _ string) (string, error) {
		_, err := o.UnlinkIssueTask(ctx, task.ProjectID, iss.ID, task.ID)
		return iss.ID, err
	}
	return plan, nil
}

func madeLink(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	return linkMade(ctx, o, owner, thread, id, true)
}

func madeUnlink(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	return linkMade(ctx, o, owner, thread, id, false)
}

func linkMade(ctx context.Context, o *Orchestrator, owner, thread, id string, linked bool) (string, error) {
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err != nil {
		return "", err
	}
	task, err := o.st.GetTask(ctx, act.TaskID)
	if errors.Is(err, store.ErrNotFound) || err == nil && (task == nil || (task.IssueID == act.TargetID) != linked) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return act.TargetID, nil
}

// --- following up ----------------------------------------------------------------

type followUpTaskInput struct {
	TaskID string `json:"task_id"`
	Title  string `json:"title"`
	Brief  string `json:"brief"`
	// Parent is the earlier task's title, for the card. The server sets it.
	Parent string `json:"parent,omitempty"`
}

func planFollowUpTask(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in followUpTaskInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	parent, caller, err := p.changeTask(ctx, o, in.TaskID)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, parent.ProjectID)
	if err != nil {
		return plan, err
	}
	in.TaskID, in.Parent = parent.ID, mask.Mask(parent.Title)
	in.Title = strings.Join(strings.Fields(mask.Mask(in.Title)), " ")
	if in.Title == "" || len([]rune(in.Title)) > maxTaskTitle {
		return plan, fmt.Errorf("%w: a title has 1 to %d characters", ErrInvalid, maxTaskTitle)
	}
	if in.Brief, err = taskText(mask, in.Brief); err != nil {
		return plan, err
	}
	if in.Brief == "" {
		return plan, fmt.Errorf("%w: brief is required: the task knows nothing but its brief", ErrInvalid)
	}
	if err := noThreadLink(in.Title); err != nil {
		return plan, err
	}
	plan.project, plan.title, plan.input = parent.ProjectID, in.Title, in
	plan.same = func(act model.AgentAction, _ bool) bool {
		var was followUpTaskInput
		return json.Unmarshal(act.Input, &was) == nil && was.TaskID == in.TaskID && was.Title == in.Title && was.Brief == in.Brief
	}
	if parent.IsQuestion() {
		return plan, conflict("this task only answers questions about the code: ask the next one with ask_code and its task_id, or start a normal task for work")
	}
	if parent.IssueID != "" {
		iss, err := o.st.GetIssue(ctx, parent.IssueID)
		if err != nil {
			return plan, err
		}
		if err := authorizeIssueStart(caller, iss); err != nil {
			return plan, err
		}
	}
	if plan.limit, err = p.limitReached(ctx, o, ""); err != nil {
		return plan, err
	}
	plan.run = func(ctx context.Context, id string) (string, error) {
		// It runs on the earlier task's subscription.
		if err := p.keepsFree(ctx, o, *parent); err != nil {
			return "", err
		}
		return o.makeTask(ctx, id, func(id string) error {
			_, err := o.FollowUpAs(ctx, caller, parent.ID, FollowupInput{id: id, Title: in.Title, Prompt: in.Brief})
			return err
		})
	}
	return plan, nil
}

// --- handing subtasks back -------------------------------------------------------

type handBackInput struct {
	TaskID     string   `json:"task_id"`
	SubtaskIDs []string `json:"subtask_ids,omitempty"`
	// Subtasks are their keys, for the card. The server sets them.
	Subtasks []string `json:"subtasks,omitempty"`
}

// readyHandbacks are the subtasks of a task whose outcome can be sent and was
// not, at most as many as one message carries.
func (o *Orchestrator) readyHandbacks(ctx context.Context, parent string) ([]string, error) {
	family, err := o.st.ListSubtasks(ctx, parent)
	if err != nil {
		return nil, err
	}
	handed := o.handedBackAt(ctx, family)
	var ids []string
	for _, t := range family {
		if len(ids) < maxHandbackSubtasks && handbackReady(t, handed) {
			ids = append(ids, t.ID)
		}
	}
	return ids, nil
}

func planHandBack(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in handBackInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	parent, caller, err := p.changeTask(ctx, o, in.TaskID)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, parent.ProjectID)
	if err != nil {
		return plan, err
	}
	asked := dedupeIDs(in.SubtaskIDs)
	in = handBackInput{TaskID: parent.ID, SubtaskIDs: asked}
	plan.project, plan.task, plan.title, plan.input = parent.ProjectID, parent.ID, mask.Mask(parent.Title), in
	// A call that left the ids out is the same one after they were sent.
	plan.same = func(act model.AgentAction, thisTurn bool) bool {
		var was handBackInput
		return thisTurn && json.Unmarshal(act.Input, &was) == nil && was.TaskID == parent.ID &&
			(len(asked) == 0 || slices.Equal(was.SubtaskIDs, asked))
	}
	if len(in.SubtaskIDs) == 0 {
		if in.SubtaskIDs, err = o.readyHandbacks(ctx, parent.ID); err != nil {
			return plan, err
		}
		if len(in.SubtaskIDs) == 0 {
			return plan, conflict("no outcome is ready to send: a subtask has to have finished its turn, and each outcome is sent once")
		}
	}
	_, subs, err := o.handbackSubtasks(ctx, parent.ID, in.SubtaskIDs)
	if err != nil {
		return plan, err
	}
	if len(o.handedBackAt(ctx, subs)) > 0 {
		return plan, conflict("an outcome among these was sent already; only the person sends one again")
	}
	in.Subtasks = subtaskKeys(subs)
	plan.input = in
	// It is a message to the task's agent, with the same rules.
	if err := o.takesReply(*parent); err != nil {
		return plan, err
	}
	if err := o.authorizeTaskAction(ctx, caller, parent.ID, taskActionMessage); err != nil {
		return plan, err
	}
	if plan.limit, err = p.spentToday(ctx, o); err != nil {
		return plan, err
	}
	plan.run = func(ctx context.Context, _ string) (string, error) {
		if err := p.keepsFree(ctx, o, *parent); err != nil {
			return "", err
		}
		if err := o.authorizeTaskAction(ctx, caller, parent.ID, taskActionMessage); err != nil {
			return "", err
		}
		_, err := o.SendHandback(ctx, parent.ID, HandbackInput{SubtaskIDs: in.SubtaskIDs, agent: true})
		return parent.ID, err
	}
	return plan, nil
}

func madeHandBack(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err != nil {
		return "", err
	}
	var in handBackInput
	if err := json.Unmarshal(act.Input, &in); err != nil {
		return "", err
	}
	handed, err := o.st.HandedBackAt(ctx, in.SubtaskIDs)
	if err != nil {
		return "", err
	}
	for _, sub := range in.SubtaskIDs {
		if at, ok := handed[sub]; !ok || at.Before(act.UpdatedAt) {
			return "", nil
		}
	}
	return in.TaskID, nil
}
