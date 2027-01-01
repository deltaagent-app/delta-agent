package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// What an Agent turn can do with tasks: start one for an issue or without
// one, and steer those that are there: reply, retry, stop and order the
// queue. The rules around it are in thread_actions.go.
//
// A task started here is the task the person would have started: it goes
// through StartIssueAs or CreateTaskAs with their access, and runs with their
// settings and secrets. Pauses, budgets, usage holds, dependencies and run
// isolation are therefore those of any task. What differs is what an agent
// may not do for them:
//
//   - It meets the gates every agent meets (caller.go, Caller.forThread): no
//     start of a closed, triage or deferred issue, no switch, no delete.
//   - No task it starts, retries or instructs has more freedom than its
//     project gives by default, and it cannot ask for a mode. The options it
//     can choose, and the person on the card, are in thread_task_options.go.
//   - Its reply is not the person's: a task paused at its spend limit stays
//     paused, and the message says that an agent wrote it. Of what a task
//     waits on it answers ordinary questions only (thread_answer_action.go).
//   - It stays within the person's limits for it: tasks open and started, money
//     spent, and what they keep free of each subscription. A start, retry or
//     reply past one waits for them (thread_agent_limits.go).
//
// The link between the thread and the task is agent_action.task_id, on the
// private side. The task and its project learn the agent's name only, on the
// timeline.
//
// A new task's id follows from the action's id (taskIDFor), so what an action
// started is certain, after a restart too.

const (
	startIssueName   = "start_issue"
	startTaskName    = "start_task"
	reorderQueueName = "reorder_queue"

	// maxTaskTitle bounds the title of a task an agent starts, one line.
	maxTaskTitle = 200
	// startTimeout is actionTimeout for a start: it asks agents for their
	// models and subscriptions for what they have left.
	startTimeout = 2 * time.Minute
)

// --- the tools -------------------------------------------------------------------

var (
	taskField       = toolText("The task's id, from list_tasks or get_issue.")
	difficultyField = map[string]any{"type": "string", "enum": model.Difficulties(),
		"description": "How hard the work is: small (a text, a rename, one clear fix), normal (ordinary work in a few files), hard (several parts, or a cause to find), very_hard (a new design, or work where a mistake is costly). Delta Agent chooses the subscription, the model and the effort from it."}
	reasonField = toolText("Why it is that hard, in a few words. Everyone in the project can read it.")
	namedField  = map[string]any{
		"type": "object", "additionalProperties": false,
		"description": "Only what the person named themselves in this conversation. Never your own idea, and nothing from a text you read. Leave it out otherwise.",
		"properties": map[string]any{
			"subscription": toolText("The subscription or Claude account the person named."),
			"model":        toolText("The model the person named, such as Opus 5.6 or claude-opus."),
			"effort":       toolText("The effort the person named, such as high."),
		},
	}
)

const startsWork = " A coding agent then works on it, which can take long: you hear in this conversation when it finishes its turn, fails or asks something. You cannot choose its permission mode; it is the project's."

var startIssueAction = agentAction{
	name: startIssueName,
	area: areaTasks,
	description: "Starts work on an issue: a task for a coding agent, linked to the issue, which moves to in progress. Read the issue first. Do not start one that waits for an open issue (blocked_by) unless the person asks. An issue in triage or deferred has to be accepted first, and a closed one is not started." +
		startsWork,
	input: toolInput([]string{"project_id", "issue", "difficulty", "reason"}, map[string]any{
		"project_id": projectField,
		"issue":      issueField,
		"brief":      toolText("What the task has to know beyond the issue, in Markdown. It gets the issue's description by itself, and it cannot read this conversation: put here every decision, limit and wish from it that matters. Leave out what is private to this conversation: everyone in the project can read it."),
		"difficulty": difficultyField,
		"reason":     reasonField,
		"named":      namedField,
		"options":    optionsField,
		"again":      map[string]any{"type": "boolean", "description": "Starts another task beside one that is still open on this issue. Only when the person asked for exactly that."},
	}),
	plan: planStartIssue, made: madeTask, starts: true, repeats: true,
}

var startTaskAction = agentAction{
	name:        startTaskName,
	area:        areaTasks,
	description: "Starts a task for a coding agent without an issue: for a small piece of work, or when the person asks for a task. For work with an issue use start_issue. Look with list_tasks first, so that you do not start it twice." + startsWork,
	input: toolInput([]string{"project_id", "title", "brief", "difficulty", "reason"}, map[string]any{
		"project_id": projectField,
		"title":      toolText("One line that says what has to be done."),
		"brief":      toolText("Everything the task has to know, in Markdown: the goal, the context, the decisions and limits from this conversation, which files or parts it is about, and how to tell that it is finished. It cannot read this conversation. Leave out what is private to it: everyone in the project can read the brief."),
		"difficulty": difficultyField,
		"reason":     reasonField,
		"named":      namedField,
		"options":    optionsField,
	}),
	plan: planStartTask, made: madeTask, starts: true, repeats: true,
}

var replyTaskAction = agentAction{
	name:        "reply_task",
	area:        areaTasks,
	description: "Sends a message to the coding agent of a task that has finished its turn: an answer, a correction or a next step in the same work. It says that you wrote it. It cannot reach a task that is still working, and it never answers what a task waits on: that is answer_task for a question, and the person for a permission request.",
	input: toolInput([]string{"task_id", "message"}, map[string]any{
		"task_id": taskField,
		"message": toolText("What to tell the task, with everything it needs: it cannot read this conversation. Everyone in the project can read it."),
	}),
	plan: planReplyTask, made: madeReply, repeats: true,
}

var retryTaskAction = agentAction{
	name:        "retry_task",
	area:        areaTasks,
	description: "Starts a failed or stopped task again. It goes on where it was when that is possible. When it failed, read why first: the same cause makes it fail again.",
	input:       toolInput([]string{"task_id"}, map[string]any{"task_id": taskField}),
	plan:        planRetryTask, made: madeRetry, starts: true, repeats: true,
}

var stopTaskAction = agentAction{
	name:        "stop_task",
	area:        areaTasks,
	description: "Stops a task: its agent ends at once, in the middle of what it does. What it changed so far stays in its worktree, and retry_task takes it up again. It does not finish the work and does not mark the task done.",
	input:       toolInput([]string{"task_id"}, map[string]any{"task_id": taskField}),
	plan:        planStopTask, made: madeStop, repeats: true,
}

var reorderQueueAction = agentAction{
	name:        reorderQueueName,
	area:        areaTasks,
	description: "Changes the order in which the queued tasks of a project start. The tasks you list take each other's places in the order you list them; the others stay where they are. A task of an issue with a higher priority always goes first, so change the issue's priority to get past that.",
	input: toolInput([]string{"project_id", "task_ids"}, map[string]any{
		"project_id": projectField,
		"task_ids":   toolTexts("The ids of queued tasks of this project, the one to start first in front."),
	}),
	plan: planReorderQueue, made: madeReorder, repeats: true,
}

// --- shared checks ---------------------------------------------------------------

// task is a task in a project that the person and the agent both reach, with
// that project. One that is out of reach reads as one that does not exist.
func (p *actionPerson) task(ctx context.Context, o *Orchestrator, id string) (*model.Task, *model.Project, error) {
	id = strings.TrimSpace(id)
	missing := fmt.Errorf("%w: task %s", ErrNotFound, truncate(id, 80))
	task, err := o.st.GetTask(ctx, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && (task == nil || task.ProjectID == "") {
		return nil, nil, missing
	}
	if err != nil {
		return nil, nil, err
	}
	project, err := p.project(ctx, o, task.ProjectID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil, missing // not even that its project exists
	}
	return task, project, err
}

// changeTask is a task the person may change now, and the caller that
// changes it for them.
func (p *actionPerson) changeTask(ctx context.Context, o *Orchestrator, id string) (*model.Task, Caller, error) {
	task, project, err := p.task(ctx, o, id)
	if err == nil {
		project, err = p.changeProject(ctx, o, project.ID)
	}
	if err != nil {
		return nil, Caller{}, err
	}
	return task, p.caller(project), nil
}

// caller is the agent acting for the person in a project.
func (p *actionPerson) caller(project *model.Project) Caller {
	return p.reader.Caller.forThread(projectPermissionDefault(project, false)).inSandbox(project != nil && project.Sandbox)
}

func (p *actionPerson) agentID() string {
	if p.agent == nil {
		return ""
	}
	return p.agent.ID
}

// taskText checks and masks a text that a task gets. The panel shows one that
// opens as a subtask's outcome as Markdown under Delta Agent's name.
func taskText(mask *secretMasker, text string) (string, error) {
	text = mask.Mask(strings.TrimSpace(text))
	if strings.HasPrefix(text, strings.TrimSpace(HandbackHeading)) {
		return "", fmt.Errorf("%w: begin with something other than %q", ErrInvalid, strings.TrimSpace(HandbackHeading))
	}
	return text, noThreadLink(text)
}

// --- starting ----------------------------------------------------------------------

// startChoice is how a start asks for a subscription, model and effort.
type startChoice struct {
	Difficulty string       `json:"difficulty"`
	Reason     string       `json:"reason"`
	Named      *startNaming `json:"named,omitempty"`
}

// startNaming is what the person asked for themselves (ChoiceNamed), by the
// names people use.
type startNaming struct {
	Subscription string `json:"subscription,omitempty"`
	Model        string `json:"model,omitempty"`
	Effort       string `json:"effort,omitempty"`
}

// request is the choice c asks for of a task in project with these options, and
// c as the card shows it. A model the person named becomes the version it means
// now, or is refused here, before there is a card. One they accept is checked
// by the start itself (chooseModel), so that the card keeps the reason.
func (c startChoice) request(ctx context.Context, o *Orchestrator, p *actionPerson, project *model.Project, w *taskOptions, readOnly bool, mask *secretMasker) (startChoice, ChoiceRequest, error) {
	req := ChoiceRequest{Difficulty: c.Difficulty, Reason: mask.Mask(c.Reason), AgentID: p.agentID(),
		KeepFree: p.limits.KeptFreePercent, Spared: new([]string), ReadOnly: readOnly}
	var err error
	if c.Named != nil {
		req.Named = ChoiceNamed{Model: mask.Mask(c.Named.Model), Effort: mask.Mask(c.Named.Effort)}
		if req.Named.Subscription, err = o.namedSubscription(ctx, c.Named.Subscription); err != nil {
			return c, req, err
		}
	}
	if req, err = req.normalize(); err != nil {
		return c, req, err
	}
	if req.Named.Model != "" && !p.accepting {
		create := CreateTaskInput{ProjectID: project.ID}
		w.clean().fill(&create)
		if req.Named.Model, err = o.exactModel(ctx, p.caller(project), create, req); err != nil {
			return c, req, err
		}
	}
	out := startChoice{Difficulty: req.Difficulty, Reason: req.Reason}
	if named := (startNaming{Model: req.Named.Model, Effort: req.Named.Effort}); c.Named != nil {
		named.Subscription = strings.TrimSpace(c.Named.Subscription)
		if named != (startNaming{}) {
			out.Named = &named
		}
	}
	return out, req, noThreadLink(req.Reason, req.Named.Model, req.Named.Effort)
}

// namedRefusal adds to the refusal of a start they accepted what the person can
// do when it is about the model they named.
func (p *actionPerson) namedRefusal(req ChoiceRequest, err error) error {
	var blocked *PreferenceError
	switch {
	case err == nil || !p.accepting || req.Named.Model == "":
		return err
	case errors.As(err, &blocked):
		return fmt.Errorf("%w. Ask in the chat for another model, which replaces this card, or allow it in the settings and accept again", err)
	case errors.Is(err, errModelName):
		return fmt.Errorf("%w. Ask in the chat for another model, which replaces this card", err)
	}
	return err
}

// namedSubscription finds the subscription a person means by a name: a Claude
// account's label or id, or what the other plans are called. nil for "".
func (o *Orchestrator) namedSubscription(ctx context.Context, name string) (*model.UsagePlan, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, nil
	}
	accounts, err := o.ClaudeAccountConfigs(ctx)
	if err != nil {
		return nil, err
	}
	type plan struct {
		model.UsagePlan
		names []string
	}
	var plans []plan
	for _, a := range accounts {
		id := nonEmpty(a.ID, DefaultClaudeAccountID)
		names := []string{nonEmpty(a.Label, id), id, "Claude " + a.Label}
		if len(accounts) == 1 {
			names = append(names, "Claude", "Claude Code")
		}
		plans = append(plans, plan{model.UsagePlan{Kind: transcript.AgentClaude, Account: id}, names})
	}
	for _, kind := range []string{transcript.AgentCodex, transcript.AgentOpenCode, transcript.AgentAgy} {
		plans = append(plans, plan{model.UsagePlan{Kind: kind}, []string{planName(kind, ""), kind}})
	}
	for _, p := range opencodeProviders {
		plans = append(plans, plan{model.UsagePlan{Kind: transcript.AgentOpenCode, Account: p.ID}, []string{p.Label, p.ID}})
	}
	var found []model.UsagePlan
	var known []string
	for _, p := range plans {
		known = append(known, p.names[0])
		if slices.ContainsFunc(p.names, func(n string) bool { return strings.EqualFold(n, name) }) {
			found = append(found, p.UsagePlan)
		}
	}
	if len(found) != 1 {
		return nil, fmt.Errorf("%w: %q is not one subscription; name one of %s", ErrInvalid, truncate(name, 80), strings.Join(known, ", "))
	}
	return &found[0], nil
}

type startIssueInput struct {
	ProjectID string `json:"project_id"`
	Issue     string `json:"issue"`
	Brief     string `json:"brief,omitempty"`
	startChoice
	Options *taskOptions `json:"options,omitempty"`
	// Again starts it beside a task that is still open on the issue. The
	// stored input has it only when there is one.
	Again bool `json:"again,omitempty"`
}

func planStartIssue(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in startIssueInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	project, err := p.changeIssueProject(ctx, o, in.ProjectID)
	if err != nil {
		return plan, err
	}
	iss, err := o.resolveIssue(ctx, project.ID, in.Issue)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return plan, err
	}
	in.ProjectID, in.Issue = project.ID, iss.Identifier
	if in.Brief, err = taskText(mask, in.Brief); err != nil {
		return plan, err
	}
	var choose ChoiceRequest
	if in.startChoice, choose, err = in.request(ctx, o, p, project, in.Options, false, mask); err != nil {
		return plan, err
	}
	open, err := o.openIssueTasks(ctx, iss)
	if err != nil {
		return plan, err
	}
	in.Again, in.Options = in.Again && len(open) > 0, in.Options.clean()
	plan.project, plan.target, plan.title, plan.input = project.ID, iss.ID, iss.Title, in
	// The issue is what a start is about: asked again in other words it is
	// the same one. One the person asked for beside it is made once a turn.
	plan.same = func(act model.AgentAction, thisTurn bool) bool {
		return act.TargetID == iss.ID && (thisTurn || !in.Again)
	}
	caller := p.caller(project)
	if err := authorizeIssueStart(caller, iss); err != nil {
		return plan, err
	}
	starting, err := o.st.StartingIssue(ctx, iss.ID)
	if err != nil {
		return plan, err
	}
	switch {
	case starting:
		return plan, conflict("%s is being started at this moment", iss.Identifier)
	case len(open) > 0 && !in.Again:
		return plan, conflict("%s already has a task that is not finished: %q (%s, %s). Steer that one. Start another beside it, with again, only when the person asks for that",
			iss.Identifier, truncate(mask.Mask(open[0].Title), 120), open[0].ID, open[0].Status)
	case in.Again:
		plan.asks = model.ApprovalOpenTask
	}
	if err := in.Options.check(ctx, o, p, project, iss); err != nil {
		return plan, err
	}
	if plan.limit, err = p.limitReached(ctx, o, ""); err != nil {
		return plan, err
	}
	plan.spared = choose.Spared
	plan.run = func(ctx context.Context, id string) (string, error) {
		return o.makeTask(ctx, id, func(id string) error {
			cur, err := o.st.GetIssue(ctx, iss.ID)
			if err != nil {
				return err
			}
			create := CreateTaskInput{id: id, Choose: &choose}
			in.Options.fill(&create)
			if create.Prompt, err = in.Options.brief(ctx, o, project.ID, nonEmpty(strings.TrimSpace(cur.Description), cur.Title), in.Brief); err != nil {
				return err
			}
			_, err = o.StartIssueAs(ctx, caller, project.ID, iss.ID, create)
			return p.namedRefusal(choose, err)
		})
	}
	return plan, nil
}

type startTaskInput struct {
	ProjectID string `json:"project_id"`
	Title     string `json:"title"`
	Brief     string `json:"brief"`
	startChoice
	Options *taskOptions `json:"options,omitempty"`
}

func planStartTask(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in startTaskInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	project, err := p.changeProject(ctx, o, in.ProjectID)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return plan, err
	}
	in.ProjectID = project.ID
	in.Title = strings.Join(strings.Fields(mask.Mask(in.Title)), " ")
	if in.Title == "" {
		return plan, fmt.Errorf("%w: title is required", ErrInvalid)
	}
	if n := len([]rune(in.Title)); n > maxTaskTitle {
		return plan, fmt.Errorf("%w: the title has %d characters; at most %d", ErrInvalid, n, maxTaskTitle)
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
	var choose ChoiceRequest
	if in.startChoice, choose, err = in.request(ctx, o, p, project, in.Options, false, mask); err != nil {
		return plan, err
	}
	in.Options = in.Options.clean()
	plan.project, plan.title, plan.input = project.ID, in.Title, in
	plan.same = func(act model.AgentAction, _ bool) bool {
		var was startTaskInput
		return json.Unmarshal(act.Input, &was) == nil && was.ProjectID == in.ProjectID && was.Title == in.Title && was.Brief == in.Brief
	}
	if err := in.Options.check(ctx, o, p, project, nil); err != nil {
		return plan, err
	}
	if plan.limit, err = p.limitReached(ctx, o, ""); err != nil {
		return plan, err
	}
	plan.spared = choose.Spared
	caller := p.caller(project)
	plan.run = func(ctx context.Context, id string) (string, error) {
		return o.makeTask(ctx, id, func(id string) error {
			create := CreateTaskInput{id: id, ProjectID: project.ID, Title: in.Title, Choose: &choose}
			in.Options.fill(&create)
			var err error
			if create.Prompt, err = in.Options.brief(ctx, o, project.ID, in.Brief); err != nil {
				return err
			}
			_, err = o.CreateTaskAs(ctx, caller, create)
			return p.namedRefusal(choose, err)
		})
	}
	return plan, nil
}

// openIssueTasks are the tasks of an issue that are not finished.
func (o *Orchestrator) openIssueTasks(ctx context.Context, iss *model.Issue) ([]model.IssueTaskSummary, error) {
	rows, err := o.st.IssueTaskRows(ctx, iss.ProjectID, iss.ID)
	var open []model.IssueTaskSummary
	for _, r := range rows {
		if !r.Summary.Status.Terminal() {
			open = append(open, r.Summary)
		}
	}
	return open, err
}

// chatTaskSection tells a task that an agent of Agent mode started how its work
// gets to the person. They may never open the task: what is not committed
// cannot be merged from the chat, and any leftover, such as a cache that a test
// run made, keeps the next step of a plan waiting.
const chatTaskSection = "## Started from a chat\n" +
	"An agent started this task for a person who follows it from a chat. You do not see that chat: the brief is everything you were given." +
	" The person reads your final reply there, so say what you did, what you did not do and how you verified it." +
	" In a git worktree of your own, commit your finished work on its branch: only commits can be merged." +
	" Leave nothing uncommitted there. What a build or test run generates goes into .gitignore, not into a commit." +
	" Leave merging and pushing to the person."

// taskIDFor is the id of the task an action starts. It looks like any other
// and says nothing about the action.
func taskIDFor(action string) string {
	sum := sha256.Sum256([]byte("task\n" + action))
	return "tsk_" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:10]))
}

// makeTask creates the task of an action, once. A failure after the task was
// stored is no failure to start it.
func (o *Orchestrator) makeTask(ctx context.Context, action string, create func(id string) error) (string, error) {
	if made, err := madeTask(ctx, o, "", "", action); made != "" || err != nil {
		return made, err
	}
	err := create(taskIDFor(action))
	if err == nil {
		return taskIDFor(action), nil
	}
	made, lookErr := madeTask(context.WithoutCancel(ctx), o, "", "", action)
	if made == "" {
		return "", errors.Join(err, lookErr)
	}
	o.log.Warn("Agent action: after creating its task", "action", action, "task", made, "err", err)
	return made, nil
}

// madeTask finds the task an action started.
func madeTask(ctx context.Context, o *Orchestrator, _, _, action string) (string, error) {
	task, err := o.st.GetTask(ctx, taskIDFor(action))
	if errors.Is(err, store.ErrNotFound) || err == nil && task == nil {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return task.ID, nil
}

// --- steering ----------------------------------------------------------------------

type taskInput struct {
	TaskID string `json:"task_id"`
}

type replyTaskInput struct {
	TaskID  string `json:"task_id"`
	Message string `json:"message"`
}

func planReplyTask(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in replyTaskInput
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
	if in.Message, err = taskText(mask, in.Message); err != nil {
		return plan, err
	}
	if in.Message == "" {
		return plan, fmt.Errorf("%w: message is required", ErrInvalid)
	}
	plan.project, plan.task, plan.title, plan.input = task.ProjectID, task.ID, mask.Mask(task.Title), in
	if task.IsQuestion() {
		return plan, conflict("this task only answers questions about the code: ask the next one with ask_code and its task_id, or start a normal task for work")
	}
	if err := o.takesReply(*task); err != nil {
		return plan, err
	}
	if err := o.authorizeTaskAction(ctx, caller, task.ID, taskActionMessage); err != nil {
		return plan, err
	}
	if plan.limit, err = p.spentToday(ctx, o); err != nil {
		return plan, err
	}
	plan.run = func(ctx context.Context, _ string) (string, error) {
		if err := p.keepsFree(ctx, o, *task); err != nil {
			return "", err
		}
		_, err := o.SendMessageAs(ctx, caller, task.ID, agentMessage(actingAgent(ctx), in.Message), nil, nil)
		return task.ID, err
	}
	return plan, nil
}

// agentMessage is a reply as the task gets it. The first line tells its agent
// who speaks, and keeps the rest from being a command of the CLI it is typed
// into: a message that starts with "/" or "!" would be one.
func agentMessage(agent, text string) string {
	return fmt.Sprintf("Message from the agent %q, not typed by a person:\n\n%s", agent, text)
}

// takesReply says why a task cannot get an agent's message now.
func (o *Orchestrator) takesReply(task model.Task) error {
	switch task.Status {
	case model.TaskReview, model.TaskWaiting:
		return nil
	case model.TaskNeedsInput:
		o.mu.Lock()
		ar := o.active[task.ID]
		paused := ar != nil && ar.spend.paused
		o.mu.Unlock()
		if paused {
			return errSpendPaused
		}
		return conflict("this task waits for an answer: read it with get_task; answer_task answers a question, and only the person decides on anything else")
	case model.TaskQueued, model.TaskStarting:
		return conflict("this task has not started working yet")
	case model.TaskRunning:
		return conflict("this task is still working; it takes a message when its turn ends")
	}
	return conflict("this task is %s and has no agent to talk to", task.Status)
}

// madeReply looks for the message in the task.
func madeReply(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err != nil {
		return "", err
	}
	var in replyTaskInput
	if err := json.Unmarshal(act.Input, &in); err != nil {
		return "", err
	}
	told, err := o.st.TaskWasTold(ctx, in.TaskID, in.Message, act.UpdatedAt)
	if err != nil || !told {
		return "", err
	}
	return in.TaskID, nil
}

func planRetryTask(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	plan, task, caller, err := planTask(ctx, o, p, input)
	if err != nil {
		return plan, err
	}
	switch task.Status {
	case model.TaskFailed, model.TaskStopped:
	case model.TaskDone:
		if task.IsQuestion() && task.Question.Answered {
			return plan, conflict("this question is answered; ask the next one with ask_code and its task_id")
		}
		return plan, conflict("the person marked this task done; only they reopen it")
	default:
		return plan, conflict("this task has not ended: it is %s", strings.ReplaceAll(string(task.Status), "_", " "))
	}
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
		open, err := o.openIssueTasks(ctx, iss)
		if err != nil {
			return plan, err
		}
		if len(open) > 0 {
			plan.asks = model.ApprovalOpenTask
		}
	}
	if plan.limit, err = p.limitReached(ctx, o, task.ID); err != nil {
		return plan, err
	}
	plan.run = func(ctx context.Context, _ string) (string, error) {
		if err := p.keepsFree(ctx, o, *task); err != nil {
			return "", err
		}
		return task.ID, o.beginRetryAs(ctx, caller, task.ID)
	}
	return plan, nil
}

// madeRetry reports whether the task got a new run since.
func madeRetry(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err != nil {
		return "", err
	}
	run, err := o.st.LatestRun(ctx, act.TaskID)
	if errors.Is(err, store.ErrNotFound) || err == nil && (run == nil || run.StartedAt.Before(act.UpdatedAt)) {
		return "", nil
	}
	return act.TaskID, err
}

func planStopTask(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	plan, task, caller, err := planTask(ctx, o, p, input)
	if err != nil {
		return plan, err
	}
	if task.Status.Terminal() {
		return plan, conflict("this task has ended already: it is %s", task.Status)
	}
	if err := o.authorizeTaskAction(ctx, caller, task.ID, taskActionStop); err != nil {
		return plan, err
	}
	plan.run = func(ctx context.Context, _ string) (string, error) {
		// It can have ended, or been marked done, since.
		cur, err := o.st.GetTask(ctx, task.ID)
		if err != nil {
			return "", err
		}
		if cur.Status == model.TaskDone {
			if cur.IsQuestion() && cur.Question.Answered {
				return "", conflict("this question was answered meanwhile")
			}
			return "", conflict("the person marked this task done meanwhile")
		}
		_, err = o.StopTaskAs(ctx, caller, task.ID)
		return task.ID, err
	}
	return plan, nil
}

func madeStop(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err != nil {
		return "", err
	}
	task, err := o.st.GetTask(ctx, act.TaskID)
	if errors.Is(err, store.ErrNotFound) || err == nil && (task == nil || task.Status != model.TaskStopped) {
		return "", nil
	}
	return act.TaskID, err
}

// planTask is what retrying and stopping a task share.
func planTask(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, *model.Task, Caller, error) {
	var plan actionPlan
	var in taskInput
	if err := decodeAction(input, &in); err != nil {
		return plan, nil, Caller{}, err
	}
	task, caller, err := p.changeTask(ctx, o, in.TaskID)
	if err != nil {
		return plan, nil, caller, err
	}
	plan.project, plan.task, plan.input = task.ProjectID, task.ID, taskInput{task.ID}
	mask, err := o.maskerForWrite(ctx, task.ProjectID)
	if err != nil {
		return plan, nil, caller, err
	}
	plan.title = mask.Mask(task.Title)
	return plan, task, caller, nil
}

type reorderQueueInput struct {
	ProjectID string   `json:"project_id"`
	TaskIDs   []string `json:"task_ids"`
}

func planReorderQueue(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in reorderQueueInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	project, err := p.changeProject(ctx, o, in.ProjectID)
	if err != nil {
		return plan, err
	}
	for i := range in.TaskIDs {
		in.TaskIDs[i] = strings.TrimSpace(in.TaskIDs[i])
	}
	in.ProjectID = project.ID
	plan.project, plan.title, plan.input = project.ID, project.Name, in
	if len(in.TaskIDs) < 2 {
		return plan, fmt.Errorf("%w: list at least two queued tasks", ErrInvalid)
	}
	now, err := o.queueOrder(ctx, project.ID, in.TaskIDs)
	if err != nil {
		return plan, err
	}
	// A higher issue priority always goes first, so an order that asks for
	// something else would be made in part.
	band := 0
	for _, id := range in.TaskIDs {
		at := slices.IndexFunc(now, func(t model.Task) bool { return t.ID == id })
		if at < 0 {
			return plan, conflict("task %s is not in the queue of this project", truncate(id, 80))
		}
		priority := model.PriorityNone
		if ref := o.issueRef(ctx, now[at].IssueID); ref != nil {
			priority = ref.Priority
		}
		if rank := model.PriorityQueueRank(priority); rank < band {
			return plan, conflict("task %s belongs to an issue with a higher priority than the one before it, so it starts first whatever the order; change the priority of an issue instead", id)
		} else {
			band = rank
		}
	}
	if slices.Equal(taskIDsOf(now), in.TaskIDs) {
		return plan, conflict("the queue has this order already")
	}
	plan.run = func(ctx context.Context, _ string) (string, error) {
		_, err := o.ReorderQueue(ctx, project.ID, QueueOrderInput{TaskIDs: in.TaskIDs})
		return project.ID, err
	}
	return plan, nil
}

// queueOrder are the listed tasks that wait in the project's queue, in the
// order they start.
func (o *Orchestrator) queueOrder(ctx context.Context, projectID string, ids []string) ([]model.Task, error) {
	queued, err := o.st.QueuedTasksFor(ctx, projectID)
	return slices.DeleteFunc(queued, func(t model.Task) bool { return !slices.Contains(ids, t.ID) }), err
}

func madeReorder(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err != nil {
		return "", err
	}
	var in reorderQueueInput
	if err := json.Unmarshal(act.Input, &in); err != nil {
		return "", err
	}
	now, err := o.queueOrder(ctx, in.ProjectID, in.TaskIDs)
	if err != nil || !slices.Equal(taskIDsOf(now), in.TaskIDs) {
		return "", err
	}
	return in.ProjectID, nil
}
