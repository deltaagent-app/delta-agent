package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
)

// The brakes of a project, and the watching of a task, as an Agent turn has
// them: pause_project, resume_project, stop_all_tasks and watch_task. They are
// Pause, Resume, StopAll and WatchTask done by the agent for the person, with
// the person's role in the project.
//
// An agent applies a pause at its own level. Stopping everything waits for a
// card that lists what stops below Autopilot, and lifting a pause waits for a
// card at every level. None of these lifts the pause of the agent itself (a
// paused agent changes nothing and nothing of it can be accepted) or of a task
// at its spend limit, which only a person's reply or retry does.
//
// They act on one project, never on the whole instance.

const (
	pauseProjectName  = "pause_project"
	resumeProjectName = "resume_project"
	stopAllName       = "stop_all_tasks"
	watchTaskName     = "watch_task"
)

var (
	pauseProjectAction = agentAction{
		name:        pauseProjectName,
		area:        areaControl,
		description: "Pauses a project: nothing new starts in it until it is resumed. Agents that are running finish their turn and are not stopped; stop_all_tasks does that.",
		input: toolInput([]string{"project_id"}, map[string]any{
			"project_id": projectField,
			"reason":     toolText("Why, in a few words. Optional; it is kept with the pause and sent with its notification."),
		}),
		plan: planPauseProject, made: madePause, repeats: true,
	}
	resumeProjectAction = agentAction{
		name:        resumeProjectName,
		area:        areaControl,
		description: "Lifts the pause of a project, so queued tasks, schedules and triggers start again. The person always has to accept it. Tasks that were stopped stay stopped.",
		input:       toolInput([]string{"project_id"}, map[string]any{"project_id": projectField}),
		plan:        planResumeProject, made: madeResume, repeats: true,
	}
	stopAllAction = agentAction{
		name:        stopAllName,
		area:        areaControl,
		description: "Stop everything in a project: pauses it and stops every task in it that is starting, running, waiting for input or waiting on background work. Use it when the person says to stop everything, not stop_task one by one. Queued tasks stay queued behind the pause and tasks in review are left alone. The result lists what stopped and what could not be stopped.",
		input: toolInput([]string{"project_id"}, map[string]any{
			"project_id": projectField,
			"reason":     toolText("Why, in a few words. Optional; it is kept with the pause."),
		}),
		plan: planStopAll, made: madeStopAll, repeats: true,
	}
	watchTaskAction = agentAction{
		name:        watchTaskName,
		area:        areaControl,
		description: "Watches a task for the person, so that its needs-input, review and failure notifications reach them, or stops watching it. It changes only their own notifications; where those go is set by them.",
		input: toolInput([]string{"task_id", "watch"}, map[string]any{
			"task_id": taskField,
			"watch":   map[string]any{"type": "boolean", "description": "true to watch the task, false to stop watching it."},
		}),
		plan: planWatchTask, made: madeWatch, repeats: true,
	}
)

// controlInput is what pause_project and resume_project ask.
type controlInput struct {
	ProjectID string `json:"project_id"`
	Reason    string `json:"reason,omitempty"`
}

// stopAllActionInput is what stop_all_tasks asks. Result is what it came to,
// written by the server once it ran.
type stopAllActionInput struct {
	ProjectID string         `json:"project_id"`
	Reason    string         `json:"reason,omitempty"`
	Result    *stopAllRecord `json:"result,omitempty"`
}

// stopAllRecord is what a stop-all of an action did.
type stopAllRecord struct {
	Stopped []string      `json:"stopped"`
	Failed  []stopFailure `json:"failed,omitempty"`
	Queued  int           `json:"queued"`
}

type stopFailure struct {
	TaskID string `json:"task_id"`
	Error  string `json:"error"`
}

type watchTaskInput struct {
	TaskID string `json:"task_id"`
	Watch  *bool  `json:"watch"`
}

// controlProject is a project the person may brake: one they may change. A
// pause of it is no reason to refuse, unlike changeProject.
func (p *actionPerson) controlProject(ctx context.Context, o *Orchestrator, id string) (*model.Project, error) {
	project, err := p.project(ctx, o, id)
	if err == nil && !p.reader.writes(project.ID) {
		return nil, errViewerOnly
	}
	return project, err
}

// planControl checks the project and reason that the three brakes share.
func planControl(ctx context.Context, o *Orchestrator, p *actionPerson, in *controlInput) (actionPlan, *model.Project, error) {
	var plan actionPlan
	project, err := p.controlProject(ctx, o, in.ProjectID)
	if err != nil {
		return plan, nil, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return plan, nil, err
	}
	in.ProjectID = project.ID
	in.Reason = mask.Mask(strings.TrimSpace(in.Reason))
	if n := len([]rune(in.Reason)); n > maxPauseReasonRunes {
		return plan, nil, fmt.Errorf("%w: reason is longer than %d characters", ErrInvalid, maxPauseReasonRunes)
	}
	if err := noThreadLink(in.Reason); err != nil {
		return plan, nil, err
	}
	plan.project, plan.title = project.ID, mask.Mask(project.Name)
	return plan, project, nil
}

// sameCard finds the card that already waits for this action on a project.
func sameCard(name, project string) func(model.AgentAction, bool) bool {
	return func(act model.AgentAction, _ bool) bool {
		return act.State == model.ActionWaiting && act.Name == name && act.ProjectID == project
	}
}

func planPauseProject(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var in controlInput
	if err := decodeAction(input, &in); err != nil {
		return actionPlan{}, err
	}
	plan, project, err := planControl(ctx, o, p, &in)
	if err != nil {
		return plan, err
	}
	plan.input, plan.same = in, sameCard(pauseProjectName, project.ID)
	plan.run = func(ctx context.Context, _ string) (string, error) {
		_, err := o.Pause(ctx, PauseInput{ProjectID: project.ID, Reason: in.Reason})
		return "", err
	}
	return plan, nil
}

// projectPaused reports the pause of the project itself, not the global one.
func (o *Orchestrator) projectPaused(projectID string) bool {
	_, ok := o.pauses.Load().get(projectID)
	return ok
}

func planResumeProject(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var in controlInput
	if err := decodeAction(input, &in); err != nil {
		return actionPlan{}, err
	}
	in.Reason = ""
	plan, project, err := planControl(ctx, o, p, &in)
	if err != nil {
		return plan, err
	}
	plan.input, plan.same = in, sameCard(resumeProjectName, project.ID)
	plan.asks = model.ApprovalResuming
	if !o.projectPaused(project.ID) {
		return plan, conflict("this project is not paused")
	}
	plan.run = func(ctx context.Context, _ string) (string, error) {
		_, err := o.Resume(ctx, PauseInput{ProjectID: project.ID})
		return "", err
	}
	return plan, nil
}

func planStopAll(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var in stopAllActionInput
	if err := decodeAction(input, &in); err != nil {
		return actionPlan{}, err
	}
	asked := controlInput{ProjectID: in.ProjectID, Reason: in.Reason}
	plan, project, err := planControl(ctx, o, p, &asked)
	if err != nil {
		return plan, err
	}
	in = stopAllActionInput{ProjectID: asked.ProjectID, Reason: asked.Reason}
	plan.input, plan.same = in, sameCard(stopAllName, project.ID)
	plan.asks = model.ApprovalStopAll
	owner, thread := p.owner, p.thread
	plan.run = func(ctx context.Context, id string) (string, error) {
		preview, err := o.StopAllPreview(ctx, project.ID)
		if err != nil {
			return "", err
		}
		result, err := o.StopAll(ctx, PauseInput{ProjectID: project.ID, Reason: in.Reason})
		if err != nil {
			return "", err
		}
		record := &stopAllRecord{Stopped: make([]string, 0, len(result.Stopped)), Queued: preview.Queued}
		for _, t := range result.Stopped {
			record.Stopped = append(record.Stopped, t.ID)
		}
		mask, maskErr := o.maskerForWrite(ctx, project.ID)
		for _, f := range result.Failed {
			why := "it could not be stopped"
			if maskErr == nil {
				why = mask.Mask(f.Error)
			}
			record.Failed = append(record.Failed, stopFailure{TaskID: f.ID, Error: why})
		}
		done := in
		done.Result = record
		stored, err := json.Marshal(done)
		if err != nil {
			return "", err
		}
		// The stop happened: a record that cannot be written is logged only.
		if err := o.st.SetAgentActionInput(context.WithoutCancel(ctx), owner, thread, id, stored); err != nil {
			o.log.Error("record what an Agent stop-all stopped", "action", id, "err", err)
		}
		return "", nil
	}
	return plan, nil
}

func planWatchTask(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in watchTaskInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	if in.Watch == nil {
		return plan, fmt.Errorf("%w: watch is required: true to watch, false to stop watching", ErrInvalid)
	}
	person := Person{UserID: p.owner}
	if !person.signedIn() {
		return plan, fmt.Errorf("%w: watching a task needs a user account; the operator already gets every task's alerts", ErrInvalid)
	}
	task, project, err := p.task(ctx, o, in.TaskID)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return plan, err
	}
	in.TaskID = task.ID
	plan.project, plan.task, plan.title, plan.input = project.ID, task.ID, mask.Mask(task.Title), in
	on := *in.Watch
	plan.run = func(ctx context.Context, _ string) (string, error) {
		_, err := o.WatchTask(ctx, person, task.ID, on)
		return task.ID, err
	}
	return plan, nil
}

// --- after a restart ---------------------------------------------------------------

func madeInput[T any](ctx context.Context, o *Orchestrator, owner, thread, id string) (model.AgentAction, T, error) {
	var in T
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err == nil {
		err = json.Unmarshal(act.Input, &in)
	}
	return act, in, err
}

func madePause(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	_, in, err := madeInput[controlInput](ctx, o, owner, thread, id)
	if err != nil || !o.projectPaused(in.ProjectID) {
		return "", err
	}
	return in.ProjectID, nil
}

func madeResume(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	_, in, err := madeInput[controlInput](ctx, o, owner, thread, id)
	if err != nil || o.projectPaused(in.ProjectID) {
		return "", err
	}
	return in.ProjectID, nil
}

func madeStopAll(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	_, in, err := madeInput[stopAllActionInput](ctx, o, owner, thread, id)
	if err != nil || !o.projectPaused(in.ProjectID) {
		return "", err
	}
	left, err := o.stopAllTargets(ctx, in.ProjectID)
	if err != nil || len(left) > 0 {
		return "", err
	}
	return in.ProjectID, nil
}

func madeWatch(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	_, in, err := madeInput[watchTaskInput](ctx, o, owner, thread, id)
	if err != nil || in.Watch == nil {
		return "", err
	}
	view, err := o.TaskWatchers(ctx, Person{UserID: owner}, in.TaskID)
	if errors.Is(err, ErrNotFound) || err == nil && view.Watching != *in.Watch {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return in.TaskID, nil
}

// --- what the card and the model see -------------------------------------------

// stopAllRecorded is what the stop-all of an action did, nil before it ran.
func stopAllRecorded(a model.AgentAction) *stopAllRecord {
	var in stopAllActionInput
	if a.Name != stopAllName || json.Unmarshal(a.Input, &in) != nil {
		return nil
	}
	return in.Result
}

// describeStopAll gives a stop-all card that still waits or runs what it would
// stop now: the ids, and on the action the count of queued tasks it would hold.
func (o *Orchestrator) describeStopAll(ctx context.Context, a *model.AgentAction) ([]string, error) {
	preview, err := o.StopAllPreview(ctx, a.ProjectID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.Queued = preview.Queued
	ids := make([]string, len(preview.Tasks))
	for i, t := range preview.Tasks {
		ids[i] = t.ID
	}
	return ids, nil
}

// stopAllOutcome tells the model what a stop-all did, by title.
type stopAllOutcome struct {
	Stopped []string `json:"stopped"`
	Failed  []string `json:"not_stopped,omitempty"`
	Queued  int      `json:"still_queued"`
}

func (o *Orchestrator) stopAllOutcome(ctx context.Context, act model.AgentAction) *stopAllOutcome {
	record := stopAllRecorded(act)
	if record == nil {
		return nil
	}
	mask, err := o.maskerForWrite(ctx, act.ProjectID)
	title := func(id string) string {
		if task, lookErr := o.st.GetTask(ctx, id); err == nil && lookErr == nil && task != nil {
			return truncate(mask.Mask(task.Title), 120) + " (" + id + ")"
		}
		return id
	}
	out := &stopAllOutcome{Stopped: []string{}, Queued: record.Queued}
	// The whole list is on the card; an answer too large to send says nothing.
	for _, id := range record.Stopped[:min(len(record.Stopped), maxToolList)] {
		out.Stopped = append(out.Stopped, title(id))
	}
	if more := len(record.Stopped) - maxToolList; more > 0 {
		out.Stopped = append(out.Stopped, fmt.Sprintf("and %d more", more))
	}
	for _, f := range record.Failed[:min(len(record.Failed), maxToolList)] {
		out.Failed = append(out.Failed, title(f.TaskID)+": "+truncate(f.Error, 200))
	}
	return out
}

// stopAllTaskIDs are the tasks a stop-all that ran was about.
func stopAllTaskIDs(record *stopAllRecord) []string {
	ids := slices.Clone(record.Stopped)
	for _, f := range record.Failed {
		ids = append(ids, f.TaskID)
	}
	return ids
}
