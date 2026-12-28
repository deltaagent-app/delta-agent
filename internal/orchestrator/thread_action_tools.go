package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

// The actions an Agent turn has (thread_actions.go has the rules around
// them). Reads are small on purpose: at most maxToolList records or one
// record's text, masked, from one project the person and the agent both
// reach. They never return a checkout, a file, a transcript or a secret.

// maxToolList is the most records one list returns.
const maxToolList = 25

// toolTextSteps are the caps on one long text of a record, tried until the
// answer fits maxActionResult.
var toolTextSteps = []int{10 << 10, 5 << 10, 2 << 10, 500, 0}

func toolInput(required []string, fields map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": fields, "required": required, "additionalProperties": false}
}

func toolText(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func toolChoice[T ~string](description string, values []T) map[string]any {
	return map[string]any{"type": "array", "description": description, "items": map[string]any{"type": "string", "enum": values}}
}

var projectField = toolText("The project's id, from list_projects.")

var taskStatuses = []model.TaskStatus{model.TaskQueued, model.TaskStarting, model.TaskRunning, model.TaskNeedsInput,
	model.TaskWaiting, model.TaskReview, model.TaskDone, model.TaskFailed, model.TaskStopped}

var priorityWords = []string{"none", "urgent", "high", "medium", "low"}

// agentActions is everything an Agent turn can do.
var agentActions = []agentAction{
	{
		name:        "list_projects",
		area:        areaProjects,
		direct:      true,
		description: "Lists the Work projects you can use here, with the ids the other tools need.",
		input: toolInput([]string{}, map[string]any{
			"query":    toolText("Only projects whose name contains this."),
			"archived": map[string]any{"type": "boolean", "description": "List the archived projects instead. The other tools do not open them."},
		}),
		read: readProjects, noWorkText: true,
	},
	{
		name:        "list_issues",
		area:        areaIssues,
		description: fmt.Sprintf("Lists issues of one project, at most %d. Without status and query it gives the open ones. Search before you create an issue, so that you do not file it twice.", maxToolList),
		input: toolInput([]string{"project_id"}, map[string]any{
			"project_id": projectField,
			"query":      toolText("Words that must all appear in the title or description, or an identifier such as ABC-12."),
			"status":     toolChoice("Only issues with one of these statuses.", model.IssueStatuses),
		}),
		read: readIssues,
	},
	{
		name:        "get_issue",
		area:        areaIssues,
		description: "Reads one issue: description, relations, linked tasks and latest comments. For an open one closing is what Delta Agent knows for closing it as done: done_tasks says of each linked task that is done whether its work is merged, and into which branch, or that it changed nothing; blocks is why close_issue would refuse now, empty when it would not; without_asking says whether it would happen without a card.",
		input: toolInput([]string{"project_id", "issue"}, map[string]any{
			"project_id": projectField,
			"issue":      toolText("The issue's identifier, such as ABC-12, or its id."),
		}),
		read: readIssue,
	},
	{
		name:        "list_tasks",
		area:        areaTasks,
		description: fmt.Sprintf("Lists tasks of one project, the last changed first, at most %d. A task is one run of a coding agent. needs_input waits for the person, review has finished its turn, and queue_position is the place of a queued one.", maxToolList),
		input: toolInput([]string{"project_id"}, map[string]any{
			"project_id": projectField,
			"query":      toolText("Text the title contains."),
			"status":     toolChoice("Only tasks with one of these statuses.", taskStatuses),
		}),
		read: readTasks,
	},
	{
		name:        "get_task",
		area:        areaTasks,
		description: "Reads one task: its status, brief, issue, place in the queue and what holds it there. waits_for is what it waits for: a question, which answer_task can answer, usage_limit when its subscription reached the limit that usage_limit names, or something only the person decides. request is the pull or merge request of its branch: open, draft, merged or closed. closing is what Delta Agent knows for marking it done: work says whether its commits are merged, into which branch, or that it changed nothing; checks are the last results of the project's checks, for you to weigh; blocks is why close_task would refuse now; without_asking whether it needs no card. push is its branch on the Git host: on_host whether it is there, commits_not_pushed how many commits are not, conflicts whether it has any with target_branch, blocks why push_task would refuse now. None of that is written by the task's agent. With result also the last reply of its agent, why it failed, its question with the options, a brief that another task's agent wrote, its criteria, and in permission_request the permission it asks for, which only the person answers.",
		input: toolInput([]string{"task_id"}, map[string]any{
			"task_id": taskField,
			"result":  map[string]any{"type": "boolean", "description": "Also read what agents of tasks wrote: its answer, why it failed, the question or permission it asks, the brief of a subtask. That can hold text from anywhere, so after it every change in this conversation waits for the person, except choosing an option of a question with answer_task and closing a task that the person lets you close: make the changes the person asked for first."},
		}),
		read: readTask, taskOutput: readsResult,
	},
	{
		name:        "get_usage",
		area:        areaProjects,
		description: "Reads what the agent runs of one project cost and used over a range of days.",
		input: toolInput([]string{"project_id", "range"}, map[string]any{
			"project_id": projectField,
			"range": map[string]any{"type": "string", "enum": []string{model.SourceToday, model.SourceThisWeek, model.SourceLastWeek,
				model.SourceLast7Days, model.SourceLast30Days, model.SourceCustom}},
			"from": toolText("First day of a custom range, YYYY-MM-DD."),
			"to":   toolText("Last day of a custom range, YYYY-MM-DD."),
		}),
		read: readUsage,
	},
	{
		name: createIssueName,
		area: areaIssues,
		description: "Creates an issue, or a parent with its sub-issues in order in one go. Search first with list_issues, one or two telling words at a time: when an open issue is about the same, change or comment on that one instead. For work of several steps that came out of the conversation, use draft_plan. " +
			"Nothing starts from it. Everyone in the project can read it, so leave out what is private to this conversation.",
		input: createIssueFields,
		plan:  planCreateIssue, change: changeOf[createIssueInput],
		made: func(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
			return o.st.FiledIssue(ctx, owner, thread, actionProposalKey(id))
		},
	},
	updateIssueAction,
	commentIssueAction,
	triageIssueAction,
	createProjectAction,
	getProjectSettingsAction,
	changeProjectSettingsAction,
	changeSpendLimitsAction,
	changeProtectedBranchesAction,
	getTaskChoicesAction,
	recommendAnswerAction,
	changeTaskPermissionAction,
	switchSubscriptionAction,
	liftSpendPauseAction,
	confirmCriterionAction,
	listSecretsAction,
	saveSecretAction,
	saveConnectionAction,
	deleteTasksAction,
	deleteIssuesAction,
	deleteProjectAction,
	changePermissionsAction,
	listAgentsAction,
	changeAgentRulesAction,
	listDialogRulesAction,
	changeDialogRuleAction,
	startIssueAction,
	startTaskAction,
	listTaskOptionsAction,
	askCodeAction,
	replyTaskAction,
	answerTaskAction,
	finishTaskAction,
	closeTaskAction,
	closeIssueAction,
	cancelIssueAction,
	reopenIssueAction,
	saveViewAction,
	pushTaskAction,
	listMergeRequestsAction,
	listBranchesAction,
	getCheckoutStatusAction,
	getTaskDiffAction,
	fetchProjectAction,
	pullBranchAction,
	switchBranchAction,
	cleanUpBranchesAction,
	retryTaskAction,
	stopTaskAction,
	reorderQueueAction,
	editTaskAction,
	startQueuedTaskAction,
	linkTaskAction,
	unlinkTaskAction,
	followUpTaskAction,
	handBackAction,
	pauseProjectAction,
	resumeProjectAction,
	stopAllAction,
	watchTaskAction,
	listNotesAction,
	saveNoteAction,
	draftPlanAction,
	revisePlanAction,
	getPlanAction,
	waitingAction,
	limitsAction,
	searchAction,
	insightsAction,
	membersAction,
	connectionsAction,
	runnersAction,
	getBakeOffAction,
	createBakeOffAction,
	keepBakeOffAction,
	listChecksAction,
	runChecksAction,
	proposeCheckAction,
	listRubricsAction,
	saveRubricAction,
	listLibraryAction,
	getLibraryAction,
	saveSkillAction,
	saveMemoryAction,
	saveTemplateAction,
	decideLearningAction,
	listAutomationsAction,
	getAutomationAction,
	saveScheduleAction,
	saveTriggerAction,
	runAutomationAction,
	pauseAutomationAction,
	resumeAutomationAction,
}

// --- reads ---------------------------------------------------------------------

func readProjects(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		Query    string `json:"query"`
		Archived bool   `json:"archived"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	rows, err := o.st.ListProjects(ctx, store.ProjectFilter{Query: strings.TrimSpace(in.Query), IncludeArchived: in.Archived})
	if err != nil {
		return nil, err
	}
	type project struct {
		ID          string `json:"project_id"`
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
		Issues      bool   `json:"issues_on"`
		ReadOnly    bool   `json:"read_only,omitempty"`
		Paused      bool   `json:"paused,omitempty"`
	}
	var out []project
	total := 0
	for _, r := range rows {
		if r.Archived != in.Archived || !p.reader.reaches(r.ID) || !p.agent.Allows(r.ID) {
			continue
		}
		if total++; total > maxToolList {
			continue
		}
		item := project{ID: r.ID, Name: r.Name, Issues: o.moduleOn(ctx, r.ID, modules.Issues), ReadOnly: !p.reader.writes(r.ID), Paused: o.pausedFor(r.ID) != nil}
		// Text that cannot be masked now is left out.
		if mask, err := o.maskerForWrite(ctx, r.ID); err == nil {
			item.Description = truncate(mask.Mask(r.Description), 200)
		}
		out = append(out, item)
	}
	return listOf(out, total, maxToolList), nil
}

// issuesProject is a project to read issues of, with its masker.
func issuesProject(ctx context.Context, o *Orchestrator, p *actionPerson, id string) (*model.Project, *secretMasker, error) {
	project, err := p.project(ctx, o, id)
	if err != nil {
		return nil, nil, err
	}
	if !o.moduleOn(ctx, project.ID, modules.Issues) {
		return nil, nil, &ModuleOffError{Module: modules.Issues}
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	return project, mask, err
}

type toolIssue struct {
	Issue    string   `json:"issue"`
	Title    string   `json:"title"`
	Status   string   `json:"status"`
	Priority string   `json:"priority,omitempty"`
	Labels   []string `json:"labels,omitempty"`
	Updated  string   `json:"updated,omitempty"`
}

func toolIssueOf(r model.IssueRef, mask *secretMasker) toolIssue {
	return toolIssue{Issue: r.Identifier, Title: mask.Mask(r.Title), Status: string(r.Status), Priority: priorityWord(r.Priority)}
}

func toolTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func readIssues(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		ProjectID string              `json:"project_id"`
		Query     string              `json:"query"`
		Status    []model.IssueStatus `json:"status"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	project, mask, err := issuesProject(ctx, o, p, in.ProjectID)
	if err != nil {
		return nil, err
	}
	if len(in.Status) == 0 && strings.TrimSpace(in.Query) == "" {
		for _, st := range model.IssueStatuses {
			if !st.Closed() {
				in.Status = append(in.Status, st)
			}
		}
	}
	list, err := o.ListIssues(ctx, store.IssueFilter{ProjectID: project.ID, Query: in.Query, Statuses: in.Status})
	if err != nil {
		return nil, err
	}
	var out []toolIssue
	for _, iss := range list.Issues[:min(len(list.Issues), maxToolList)] {
		item := toolIssueOf(model.IssueRef{Identifier: iss.Identifier, Title: iss.Title, Status: iss.Status, Priority: iss.Priority}, mask)
		item.Labels, item.Updated = iss.Labels, toolTime(iss.UpdatedAt)
		out = append(out, item)
	}
	return listOf(out, len(list.Issues), maxToolList), nil
}

type toolTask struct {
	ID       string `json:"task_id"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Issue    string `json:"issue,omitempty"`
	Position int    `json:"queue_position,omitempty"`
	Updated  string `json:"updated,omitempty"`
	// Question marks a task of ask_code.
	Question bool `json:"code_question,omitempty"`
}

func toolTaskOf(t model.Task, mask *secretMasker) toolTask {
	return toolTask{ID: t.ID, Title: truncate(mask.Mask(t.Title), 200), Status: string(t.Status), Updated: toolTime(t.UpdatedAt), Question: t.IsQuestion()}
}

func readIssue(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		ProjectID string `json:"project_id"`
		Issue     string `json:"issue"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	project, mask, err := issuesProject(ctx, o, p, in.ProjectID)
	if err != nil {
		return nil, err
	}
	iss, err := o.GetIssue(ctx, project.ID, in.Issue)
	if err != nil {
		return nil, err
	}
	type comment struct {
		At     string `json:"at"`
		Author string `json:"author,omitempty"`
		Body   string `json:"body"`
	}
	type detail struct {
		toolIssue
		Project     string                 `json:"project"`
		Assignee    string                 `json:"assignee,omitempty"`
		Description string                 `json:"description,omitempty"`
		Parent      *toolIssue             `json:"parent,omitempty"`
		Children    *sourceList[toolIssue] `json:"sub_issues,omitempty"`
		BlockedBy   *sourceList[toolIssue] `json:"blocked_by,omitempty"`
		Tasks       *sourceList[toolTask]  `json:"tasks,omitempty"`
		Comments    *sourceList[comment]   `json:"latest_comments,omitempty"`
		Closing     *issueClosing          `json:"closing,omitempty"`
	}
	var closing *issueClosing
	if !iss.Status.Closed() {
		closing = o.issueClosingOf(ctx, p, iss.Issue, mask)
	}
	assignee := o.assigneeName(ctx, iss.Assignee)
	return fitted(func(text int) any {
		limit := 10
		if text == 0 {
			limit = 3
		}
		refs := func(list []model.IssueRef) *sourceList[toolIssue] {
			var out []toolIssue
			for _, r := range list {
				out = append(out, toolIssueOf(r, mask))
			}
			return someOf(out, limit)
		}
		d := detail{Project: project.Name, Closing: closing, Assignee: assignee, Description: clipText(mask.Mask(iss.Description), text),
			toolIssue: toolIssueOf(model.IssueRef{Identifier: iss.Identifier, Title: iss.Title, Status: iss.Status, Priority: iss.Priority}, mask)}
		d.Labels, d.Updated = iss.Labels, toolTime(iss.UpdatedAt)
		if iss.Parent != nil {
			parent := toolIssueOf(*iss.Parent, mask)
			d.Parent = &parent
		}
		d.Children, d.BlockedBy = refs(iss.Children), refs(iss.BlockedByIssues)
		var tasks []toolTask
		for _, t := range iss.TaskList {
			tasks = append(tasks, toolTask{ID: t.ID, Title: mask.Mask(t.Title), Status: string(t.Status)})
		}
		d.Tasks = someOf(tasks, limit)
		var comments []comment
		for i := len(iss.Comments) - 1; i >= 0; i-- {
			c := iss.Comments[i]
			comments = append(comments, comment{At: toolTime(c.CreatedAt), Author: c.Author, Body: clipText(mask.Mask(c.Body), text/5)})
		}
		d.Comments = someOf(comments, limit/2)
		return d
	})
}

func readTasks(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		ProjectID string             `json:"project_id"`
		Query     string             `json:"query"`
		Status    []model.TaskStatus `json:"status"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	project, err := p.project(ctx, o, in.ProjectID)
	if err != nil {
		return nil, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	filter := store.TaskFilter{ProjectID: project.ID, Query: strings.TrimSpace(in.Query), Statuses: in.Status, Limit: maxToolList}
	// A list of work in review does not name the answers to questions.
	filter.ToReview = len(in.Status) > 0
	tasks, err := o.st.ListTasks(ctx, filter)
	if err != nil {
		return nil, err
	}
	counts, err := o.CountTasks(ctx, filter)
	if err != nil {
		return nil, err
	}
	positions, err := o.st.QueuePositions(ctx)
	if err != nil {
		return nil, err
	}
	issues := o.issueRefs(ctx, tasks)
	var out []toolTask
	for _, t := range tasks {
		item := toolTaskOf(t, mask)
		item.Position = positions[t.ID]
		if ref := issues[t.IssueID]; ref != nil {
			item.Issue = ref.Identifier
		}
		out = append(out, item)
	}
	return listOf(out, counts.Total, maxToolList), nil
}

// readTaskInput is what get_task asks for. Without Result the answer leaves
// out what the agent of a task wrote, the brief it gave a subtask included.
type readTaskInput struct {
	TaskID string `json:"task_id"`
	Result bool   `json:"result"`
}

// readsResult reports whether the answer holds what a task's agent wrote.
func readsResult(input json.RawMessage) bool {
	var in readTaskInput
	return decodeAction(input, &in) != nil || in.Result
}

func readTask(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in readTaskInput
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	task, project, err := p.task(ctx, o, in.TaskID)
	if err != nil {
		return nil, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	reply, failure := "", ""
	if in.Result {
		failure = mask.Mask(task.Error)
		if run, err := o.st.LatestRun(ctx, task.ID); err == nil && run != nil {
			if msg, err := o.st.LastAssistantText(ctx, run.ID); err == nil && msg != nil {
				reply = mask.Mask(msg.Content)
			}
		}
	}
	type detail struct {
		toolTask
		Project string `json:"project"`
		Agent   string `json:"agent"`
		Model   string `json:"model,omitempty"`
		Created string `json:"created"`
		Held    string `json:"held,omitempty"`
		Waits   string `json:"waits_for,omitempty"`
		Limit   string `json:"usage_limit,omitempty"`
		Brief   string `json:"brief,omitempty"`
		Error   string `json:"error,omitempty"`
		Reply   string `json:"last_reply,omitempty"`
		// Question is what it asks, only with result.
		Question *askedQuestion `json:"question,omitempty"`
		// Permission is the permission request it waits on, and Criteria its
		// definition of done, both only with result.
		Permission *askedPermission `json:"permission_request,omitempty"`
		Criteria   []taskCriterion  `json:"criteria,omitempty"`
		// Commit is what the task of a question read, and NotClosed why Delta
		// Agent did not close it.
		Commit    string `json:"read_commit,omitempty"`
		NotClosed string `json:"not_closed,omitempty"`
		// Request, Closing and Push are facts of the server and the Git host, so
		// they need no result.
		Request *taskRequest `json:"request,omitempty"`
		Closing *taskClosing `json:"closing,omitempty"`
		Push    *taskPush    `json:"push,omitempty"`
		// Watching: the person gets its notifications as a watcher.
		Watching bool `json:"watching,omitempty"`
	}
	d := detail{toolTask: toolTaskOf(*task, mask), Project: project.Name, Agent: task.AgentKind, Model: task.AgentModel, Created: toolTime(task.CreatedAt)}
	if ref := o.issueRef(ctx, task.IssueID); ref != nil {
		d.Issue = ref.Identifier
	}
	if p.owner != "" {
		watchers, err := o.TaskWatchers(ctx, Person{UserID: p.owner}, task.ID)
		if err != nil {
			return nil, err
		}
		d.Watching = watchers.Watching
	}
	if task.IsQuestion() {
		d.Commit = shortCommit(task.Question.Commit)
		if task.Status == model.TaskReview && task.Question.Held != "" {
			d.NotClosed = questionHeldWords(task.Question.Held)
		}
	}
	if task.Status == model.TaskQueued {
		if d.Position, err = o.st.QueuePosition(ctx, task.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if task.QueueHold != nil {
			d.Held = nonEmpty(task.QueueHold.Message, task.QueueHold.Reason)
		}
	}
	if task.Status == model.TaskNeedsInput {
		waits := o.taskWaitsFor(task.ID)
		d.Waits = waits.kind
		if in.Result {
			d.Question, d.Permission = questionOf(mask, waits), permissionOf(mask, waits)
		}
	}
	if in.Result {
		if d.Criteria, err = o.criteriaOf(ctx, mask, *task); err != nil {
			return nil, err
		}
	}
	stop, err := o.latestLimitStop(ctx, *task)
	if err != nil {
		return nil, err
	}
	if stop != nil {
		d.Waits, d.Limit = waitsLimit, limitWords(stop)
	}
	if task.Status != model.TaskDone {
		if d.Closing, err = o.closingOf(ctx, p, *task); err != nil {
			return nil, err
		}
	}
	d.Request = o.requestShown(ctx, *task)
	if d.Push, err = o.pushOf(ctx, p, *task); err != nil {
		return nil, err
	}
	return fitted(func(text int) any {
		d := d
		d.Brief, d.Error, d.Reply = clipText(mask.Mask(task.Prompt), text/2), clipText(failure, text/5), clipText(reply, text)
		if task.CreatedByTaskID != "" && !in.Result {
			d.Brief = "Another task's agent wrote it: read it with result."
		}
		if task.IsQuestion() {
			// The rest of its brief can hold the answer to an earlier one.
			d.Brief = clipText(mask.Mask(task.Question.Text), text/2)
		}
		return d
	})
}

func readUsage(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		ProjectID string `json:"project_id"`
		Range     string `json:"range"`
		From      string `json:"from"`
		To        string `json:"to"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	project, err := p.project(ctx, o, in.ProjectID)
	if err != nil {
		return nil, err
	}
	window, err := resolveWindow(p.reader.rangeFor(model.SourceRange{Preset: in.Range, From: in.From, To: in.To}), time.Now())
	if err != nil {
		return nil, err
	}
	s := projectSource{project: *project}
	if s.spend, s.active, err = o.st.SourceSpend(ctx, project.ID, window.Start, window.End); err != nil {
		return nil, err
	}
	s.describeUsage()
	return struct {
		Project  string     `json:"project"`
		From     string     `json:"from"`
		To       string     `json:"to"`
		Timezone string     `json:"timezone"`
		Usage    usageBlock `json:"usage"`
		Notes    []string   `json:"notes,omitempty"`
	}{project.Name, window.From, window.To, window.Timezone, s.usageBlock(), s.notes}, nil
}

// fitted renders a record with as much of its long texts as fits one answer.
func fitted(render func(text int) any) (any, error) {
	for _, text := range toolTextSteps {
		v := render(text)
		b, err := turnJSON(v)
		if err != nil {
			return nil, err
		}
		// Room for the note around it.
		if len(b) <= maxActionResult-200 || text == 0 {
			return v, nil
		}
	}
	return nil, nil
}

// someOf is listOf for a part that is left out when empty.
func someOf[T any](items []T, limit int) *sourceList[T] {
	if len(items) == 0 {
		return nil
	}
	l := listOf(items, len(items), limit)
	return &l
}
