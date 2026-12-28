package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
)

// Tasks an automation started close themselves. A schedule or a trigger runs
// with nobody watching, so its settled turn would otherwise wait in review for
// a person who never asked for that piece of work. Once such a task's turn has
// settled and stayed settled, Delta Agent marks it done, and whatever the work
// leaves for a person goes to triage as an issue instead of the review queue:
//
//   - the agent files it with delta-agent:issue blocks: its context says it runs
//     unattended (renderUnattendedSection);
//   - Delta Agent files one follow-up issue itself for what the agent could not
//     see or report: review checks that failed after its turn, and work in the
//     task's own worktree that is not merged. Commits that already wait in
//     the open request of another branch, which several tasks may share, have
//     their place for a person and are not filed again (handedOver).
//
// It is the one exception to "only a human marks a task done", and a narrow
// one:
//
//   - only a project task that a schedule or trigger created, or that an agent
//     of such a task created (a subtask, or a task through the API);
//   - only while no person has taken the conversation over: the latest run is
//     a fresh attempt whose only message is the automation's brief. A reply, a
//     handed-back subtask outcome or a resumed retry makes the task the
//     human's to close again;
//   - only from review (never waiting or needs_input), on a live run,
//     autoDoneGrace after the turn settled and the transcript went quiet, and
//     once the review checks have finished;
//   - only once every subtask its agent delegated has ended (done, failed or
//     stopped): a parent never closes before the work it handed out. Open
//     subtasks already keep it waiting; one settled in review keeps it in
//     review until that subtask closes too;
//   - a definition of done (rubric) is a human sign-off, and a follow-up that
//     cannot be filed would be lost: either keeps the task in review, with a
//     note in the conversation saying why;
//   - with the Issues module off in the project, triage is a page the project
//     hid: a task that left something for a person stays in review instead,
//     its status line naming what it left. So does a task whose
//     agent wrote issue blocks the tailer kept in its reply because Issues
//     was off. Delta Agent files nothing, and the task is the
//     person's to close from then on, even once Issues is switched back on.

const (
	// autoDoneTick is how often settled automation tasks are looked at.
	autoDoneTick = 15 * time.Second
	// autoDoneGrace is how long a turn must have been settled, with nothing
	// read from the transcript, before Delta Agent closes the task. It covers
	// the tailer reading the final reply (and filing its issue blocks) and a
	// background job's wake-up turn starting.
	autoDoneGrace = 30 * time.Second
	// autoDoneOriginDepth bounds the walk from an agent-created task to the
	// automation task at its root. Subtasks nest two deep.
	autoDoneOriginDepth = 4
	// autoDoneGitTimeout bounds the branch inspection of one closing task.
	autoDoneGitTimeout = 20 * time.Second
	// autoDoneHostTimeout bounds asking the Git host where its commits are.
	autoDoneHostTimeout = 45 * time.Second
	// autoDoneReplyBytes caps the final reply quoted in a follow-up issue.
	autoDoneReplyBytes = 4 << 10
	// autoDoneHeldEvent is the timeline row of a task left in review.
	autoDoneHeldEvent = "task.auto_done_held"
	// autoDoneLabel marks the follow-up issues Delta Agent files.
	autoDoneLabel = "automation"
)

// Reasons an automation task stays in review.
const (
	autoDoneHeldRubric    = "rubric_incomplete"
	autoDoneHeldFollowUp  = "follow_up_not_filed"
	autoDoneHeldIssuesOff = "issues_off"
)

// automationOrigin is the schedule or trigger a task traces back to.
type automationOrigin struct {
	ScheduleID string
	TriggerID  string
	// Name is the schedule's or trigger's name; empty once it is deleted.
	Name string
	// ViaTaskID is the automation's own task when an agent created this one
	// (a subtask, or a task through the API); empty for that task itself.
	ViaTaskID string
}

func (a *automationOrigin) kind() string {
	if a.ScheduleID != "" {
		return "schedule"
	}
	return "trigger"
}

// label names the automation: `the schedule "Nightly deps"`, or `a schedule`
// once it is deleted.
func (a *automationOrigin) label() string {
	if a.Name == "" {
		return "a " + a.kind()
	}
	return fmt.Sprintf("the %s %q", a.kind(), a.Name)
}

// startedThis says how the automation started the task, as a sentence start.
func (a *automationOrigin) startedThis() string {
	if a.ViaTaskID != "" {
		return "An agent working for " + a.label() + " created this task"
	}
	return capitalize(a.label()) + " started this task"
}

// args are the values of automationClause: via (agent when an agent working
// for the automation created the task), automation (its kind, deleted…
// once it is gone) and name.
func (a *automationOrigin) args() i18n.Args {
	automation := a.kind()
	if a.Name == "" {
		automation = "deleted" + capitalize(automation)
	}
	via := "self"
	if a.ViaTaskID != "" {
		via = "agent"
	}
	return i18n.Args{"via": via, "automation": automation, "name": a.Name}
}

// automationClause says how an automation started a task, in lowercase, as
// startedThis does: the opening clause of the status lines below.
const automationClause = "{via, select, " +
	"agent {an agent working for {automation, select, schedule {the schedule \"{name}\"} trigger {the trigger \"{name}\"} " +
	"deletedSchedule {a schedule} other {a trigger}} created this task} " +
	"other {{automation, select, schedule {the schedule \"{name}\"} trigger {the trigger \"{name}\"} " +
	"deletedSchedule {a schedule} other {a trigger}} started this task}}"

// automationNote explains automationClause to a translator.
const automationNote = " The opening clause says what started the task: a schedule or a trigger, " +
	"by its name (deleted… once it is gone), or an agent working for one."

var (
	msgAutoDone = i18n.Define("server.status.autoDone",
		"Marked done by Delta Agent: "+automationClause+" and its turn ended.",
		"Status line in the conversation of a task a schedule or trigger started."+automationNote)
	msgAutoDoneFiled = i18n.Define("server.status.autoDoneFiled",
		"Marked done by Delta Agent: "+automationClause+" and its turn ended. Filed {issue} in triage for what it left for you.",
		"Status line in the conversation of a task a schedule or trigger started. {issue} is an issue id (ABC-42); triage is the issue status."+automationNote)
	msgAutoDoneHeldRubric = i18n.Define("server.status.autoDoneHeldRubric",
		"Left in review: "+automationClause+", but its definition of done needs your sign-off "+
			"({confirmed} of {total} criteria confirmed). Confirm the criteria and mark it done.",
		"Status line in the conversation of a task a schedule or trigger started, which waits for a person."+automationNote)
	msgAutoDoneHeldFollowUp = i18n.Define("server.status.autoDoneHeldFollowUp",
		"Left in review: "+automationClause+", but Delta Agent could not file an issue for what it left ({error}). Review it and mark it done.",
		"Status line in the conversation of a task a schedule or trigger started, which waits for a person. {error} is in English."+automationNote)
	msgAutoDoneHeldIssuesOff = i18n.Define("server.status.autoDoneHeldIssuesOff",
		"Left in review: "+automationClause+", but the Issues module "+
			"{issuesOn, select, yes {was off when its reply was read} other {is off in this project}} (Settings > Modules), "+
			"so Delta Agent filed no issue for what it left."+
			"{blocks, select, yes { Its agent wrote follow-ups as delta-agent:issue blocks; they stay in its reply above.} other {}}"+
			"{hasFollowUps, select, yes { {followUps}} other {}} Mark it done once you have dealt with it.",
		"Status line in the conversation of a task a schedule or trigger started, which waits for a person. "+
			"Issues is a module's name; delta-agent:issue is the name of a block the agent writes: keep it. "+
			"{followUps} is what the task left (failed checks, unmerged work), in English."+automationNote)
)

func (a *automationOrigin) payload() map[string]any {
	out := map[string]any{}
	if a.ScheduleID != "" {
		out["schedule"] = a.ScheduleID
	}
	if a.TriggerID != "" {
		out["trigger"] = a.TriggerID
	}
	if a.ViaTaskID != "" {
		out["via_task"] = a.ViaTaskID
	}
	return out
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// automationOriginOf reports the automation a project task traces back to,
// nil for work a person started. A bake-off contender never counts: its
// review is the comparison a person makes between contenders.
func (o *Orchestrator) automationOriginOf(ctx context.Context, task model.Task) *automationOrigin {
	if strings.TrimSpace(task.ProjectID) == "" || task.BakeOffID != "" {
		return nil
	}
	return o.automationOriginFrom(ctx, task.ScheduleID, task.TriggerID, task.CreatedByTaskID)
}

// automationOriginFrom resolves a task's origin from its schedule, trigger
// and creating task. A task an agent created belongs to whoever started that
// agent's task, so its own schedule_id, which the create API accepts, does
// not count: an agent cannot make a task close itself by claiming one.
func (o *Orchestrator) automationOriginFrom(ctx context.Context, scheduleID, triggerID, createdBy string) *automationOrigin {
	via := ""
	for depth := 0; strings.TrimSpace(createdBy) != ""; depth++ {
		if depth == autoDoneOriginDepth {
			return nil
		}
		parent, err := o.st.GetTask(ctx, strings.TrimSpace(createdBy))
		if err != nil || parent == nil {
			return nil
		}
		via = parent.ID
		scheduleID, triggerID, createdBy = parent.ScheduleID, parent.TriggerID, parent.CreatedByTaskID
	}
	origin := &automationOrigin{
		ScheduleID: strings.TrimSpace(scheduleID),
		TriggerID:  strings.TrimSpace(triggerID),
		ViaTaskID:  via,
	}
	switch {
	case origin.ScheduleID != "":
		origin.TriggerID = ""
		if sched, err := o.st.GetSchedule(ctx, origin.ScheduleID); err == nil && sched != nil {
			origin.Name = strings.TrimSpace(sched.Name)
		}
	case origin.TriggerID != "":
		if trg, err := o.st.GetTrigger(ctx, origin.TriggerID); err == nil && trg != nil {
			origin.Name = strings.TrimSpace(trg.Name)
		}
	default:
		return nil
	}
	return origin
}

// automationOriginForInput is automationOriginOf for a task being created or
// edited, whose row is not stored yet.
func (o *Orchestrator) automationOriginForInput(ctx context.Context, in CreateTaskInput) *automationOrigin {
	if strings.TrimSpace(in.ProjectID) == "" {
		return nil
	}
	return o.automationOriginFrom(ctx, in.ScheduleID, in.TriggerID, in.caller.createdBy())
}

// renderUnattendedSection is the "## Unattended run" block of a task an
// automation started: nobody reads its reply, so it must not end on a question,
// and what it leaves for a person goes in issue blocks. issues is whether the
// Issues module is on in the project. While it is off the blocks are still
// asked for, since they are how the agent says it left something for a
// person, but they are not filed: they keep the task in review instead.
func renderUnattendedSection(origin *automationOrigin, rubric *model.Rubric, issues bool) string {
	if origin == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Unattended run\n")
	b.WriteString(origin.startedThis())
	b.WriteString(", and no one is watching it.\n")
	if rubric != nil && len(rubric.Criteria) > 0 {
		b.WriteString("Its definition of done needs a person's sign-off, so the task waits in review\n")
		b.WriteString("when your turn ends, but nobody will answer in the meantime.\n")
	} else {
		b.WriteString("When your turn ends, Delta Agent marks the task done without waiting for a reply.\n")
	}
	b.WriteString("Do not end with a question or an offer: decide what you can, finish the work,\n")
	b.WriteString("and say in your final reply what you did and what you found.\n")
	b.WriteString("Anything that still needs a person or more work (a decision, a failure you\n")
	b.WriteString("could not fix, changes to review or merge, access you lacked, a next step) goes\n")
	b.WriteString("in a delta-agent:issue block, one per follow-up: four backticks, a title: line,\n")
	if issues {
		b.WriteString("then a line with only --- and a description. Delta Agent files them in triage.")
	} else {
		b.WriteString("then a line with only --- and a description. The Issues module is off in this\n")
		b.WriteString("project, so Delta Agent files none of them: the task waits in review instead, with\n")
		b.WriteString("them in your reply.")
	}
	return b.String()
}

// startAutoDoneLoop runs closeAutomationTasks from construction until Close.
func (o *Orchestrator) startAutoDoneLoop() {
	o.autoDoneOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(autoDoneTick)
			defer ticker.Stop()
			for {
				select {
				case <-o.schedCtx.Done():
					return
				case <-ticker.C:
					o.closeAutomationTasks(o.schedCtx, time.Now())
				}
			}
		}()
	})
}

// closeAutomationTasks closes every automation task whose settled turn has
// nothing left to wait for. Only live runs in review are looked at: closing
// one ends its agent, which needs the run's pane. Tests call it with a later
// now to skip the grace.
func (o *Orchestrator) closeAutomationTasks(ctx context.Context, now time.Time) {
	if ctx.Err() != nil || o.isClosed() {
		return
	}
	o.mu.Lock()
	ids := make([]string, 0, len(o.active))
	live := make(map[string]bool, len(o.active))
	for id, ar := range o.active {
		live[ar.run.ID] = true
		if ar.task.Status == model.TaskReview {
			ids = append(ids, id)
		}
	}
	o.mu.Unlock()
	o.forgetAutoDoneHolds(live)
	for _, id := range ids {
		if ctx.Err() != nil || o.isClosed() {
			return
		}
		task, err := o.st.GetTask(ctx, id)
		if err != nil || task == nil || task.Status != model.TaskReview {
			continue
		}
		if task.ScheduleID == "" && task.TriggerID == "" && task.CreatedByTaskID == "" {
			continue
		}
		o.closeAutomationTask(ctx, *task, now)
	}
}

// autoDoneRun is what closeAutomationTask reads of a live run under o.mu.
type autoDoneRun struct {
	run model.Run
	// quietSince is the later of the last status change and the last
	// transcript activity.
	quietSince time.Time
}

// autoDoneLive snapshots a task's live run. ok is false while anything still
// owns the turn: no live run, a start attempt, a status other than review, an
// undelivered brief, a dialog on screen or being answered, background work or
// a stalled prompt being sent again.
func (o *Orchestrator) autoDoneLive(taskID string) (autoDoneRun, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.settledRunLocked(taskID)
	if !ok {
		return autoDoneRun{}, false
	}
	since := ar.task.UpdatedAt
	if ar.run.LastActivityAt.After(since) {
		since = ar.run.LastActivityAt
	}
	return autoDoneRun{run: ar.run, quietSince: since}, true
}

// settledRunLocked is a task's live run while it is in review and nothing owns
// its turn any more. Callers hold o.mu.
func (o *Orchestrator) settledRunLocked(taskID string) (*activeRun, bool) {
	if _, starting := o.starting[taskID]; starting {
		return nil, false
	}
	ar, ok := o.active[taskID]
	if !ok || ar.ended || ar.task.Status != model.TaskReview {
		return nil, false
	}
	if ar.run.PromptDeliveryID == "" || ar.initialPrompt != "" || ar.initialDelivering ||
		ar.answering || ar.recoveringTurn != 0 || len(ar.background) > 0 ||
		ar.dialog != nil || ar.unreported {
		return nil, false
	}
	return ar, true
}

// turnRef is one turn of one run.
type turnRef struct {
	run  string
	turn int64
}

// settledTurn is the run and the turn a task in review settled in, for an
// agent that may finish it (thread_finish_action.go).
func (o *Orchestrator) settledTurn(taskID string) (run model.Run, turn int64, ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.settledRunLocked(taskID)
	if !ok || ar.deliveringTurn != 0 {
		return run, 0, false
	}
	return ar.run, ar.turnID, true
}

// unattendedAttempt reports whether the run is a fresh attempt whose only
// message is the task's brief: nobody has replied, sent a subtask outcome or
// resumed the session to talk to the agent.
func (o *Orchestrator) unattendedAttempt(ctx context.Context, run model.Run) bool {
	if run.Resumed {
		return false
	}
	n, err := o.st.CountUserText(ctx, run.ID)
	return err == nil && n == 1
}

// closesItself reports whether a task that settles into review now will be
// closed by Delta Agent, so its "ready for review" notification is noise. A task
// that is held after all is noted in its conversation, and the hold raises the
// notification its settle did not (noteAutoDoneHeld).
func (o *Orchestrator) closesItself(ctx context.Context, taskID string) bool {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil || len(task.Rubric) > 0 {
		return false
	}
	if o.automationOriginOf(ctx, *task) == nil {
		return false
	}
	run, err := o.st.LatestRun(ctx, taskID)
	if err != nil || run == nil || o.autoDoneHeldReason(run.ID) != "" {
		return false
	}
	return o.unattendedAttempt(ctx, *run)
}

// closeAutomationTask marks one automation task done when its turn has been
// settled for autoDoneGrace and nothing holds it, filing a follow-up issue
// first when the work left something for a person. It reports whether the
// task was closed.
func (o *Orchestrator) closeAutomationTask(ctx context.Context, task model.Task, now time.Time) bool {
	origin := o.automationOriginOf(ctx, task)
	if origin == nil {
		return false
	}
	live, ok := o.autoDoneLive(task.ID)
	if !ok || now.Sub(live.quietSince) < autoDoneGrace {
		return false
	}
	run := live.run
	if o.checks.running(task.ID) {
		return false
	}
	if o.subtasksUnfinished(ctx, task.ID) {
		return false
	}
	// The tailer cannot read the final reply while the secrets key is
	// locked; its issue blocks would be lost with the run.
	if o.maskBlocked(ctx, task.ProjectID) {
		return false
	}
	if !o.unattendedAttempt(ctx, run) {
		return false
	}
	// A usage limit ended the turn, not the agent: the work is not finished.
	if o.limitError(ctx, run.ID) != nil {
		return false
	}
	if err := o.rubricGate(ctx, task); err != nil {
		var open *rubricIncompleteError
		if errors.As(err, &open) {
			args := origin.args()
			args["confirmed"], args["total"] = open.passed, open.total
			o.noteAutoDoneHeld(ctx, task, run, autoDoneHeldRubric, sayStatus(msgAutoDoneHeldRubric, args))
		}
		return false
	}

	// A task left for a person while Issues was off stays theirs: what it
	// left is only in its conversation, and Delta Agent cannot tell when they
	// have dealt with it.
	held, blocks, err := o.issuesOffState(ctx, task.ID, run.ID)
	if err != nil || held {
		return false
	}

	event := origin.payload()
	event["by"] = "automation"
	var filed *model.Issue
	reasons := o.automationFollowUps(ctx, task, run)
	issuesOn := o.moduleOn(ctx, task.ProjectID, modules.Issues)
	if blocks || (len(reasons) > 0 && !issuesOn) {
		o.noteAutoDoneHeld(ctx, task, run, autoDoneHeldIssuesOff, issuesOffHeldStatus(origin, reasons, blocks, issuesOn))
		return false
	}
	if len(reasons) > 0 {
		iss, err := o.fileAutomationFollowUp(ctx, task, run, origin, reasons)
		if err != nil {
			o.log.Warn("automation: file follow-up", "task", task.ID, "err", err)
			args := origin.args()
			args["error"] = err
			o.noteAutoDoneHeld(ctx, task, run, autoDoneHeldFollowUp, sayStatus(msgAutoDoneHeldFollowUp, args))
			return false
		}
		filed = iss
		event["follow_up_issue"] = iss.ID
	}
	if _, err := o.MarkDoneWithOptions(ctx, task.ID, MarkDoneOptions{expect: model.TaskReview, event: event}); err != nil {
		// A reply or a new turn won the race; the task is the human's again.
		o.log.Debug("automation: mark done", "task", task.ID, "err", err)
		return false
	}
	o.appendStatusLine(ctx, task.ID, run.ID, autoDoneStatus(origin, filed))
	return true
}

// subtasksUnfinished reports whether a subtask of taskID has not ended yet.
// A read error counts as unfinished: the task stays for the next tick.
func (o *Orchestrator) subtasksUnfinished(ctx context.Context, taskID string) bool {
	subs, err := o.st.ListSubtasks(ctx, taskID)
	if err != nil {
		o.log.Debug("automation: list subtasks", "task", taskID, "err", err)
		return true
	}
	for _, t := range subs {
		if !t.Status.Terminal() {
			return true
		}
	}
	return false
}

// autoDoneStatus is the conversation line of a task Delta Agent closed.
func autoDoneStatus(origin *automationOrigin, filed *model.Issue) statusLine {
	args := origin.args()
	if filed != nil {
		args["issue"] = filed.Identifier
		return sayStatus(msgAutoDoneFiled, args)
	}
	return sayStatus(msgAutoDone, args)
}

// noteAutoDoneHeld records once per run and reason why an automation task
// stays in review: a timeline row and a line in its conversation.
func (o *Orchestrator) noteAutoDoneHeld(ctx context.Context, task model.Task, run model.Run, reason string, line statusLine) {
	o.autoDoneMu.Lock()
	if o.autoDoneHeld == nil {
		o.autoDoneHeld = make(map[string]string)
	}
	if o.autoDoneHeld[run.ID] == reason {
		o.autoDoneMu.Unlock()
		return
	}
	o.autoDoneHeld[run.ID] = reason
	o.autoDoneMu.Unlock()
	// A restart forgets the map; the timeline remembers.
	if events, err := o.st.ListEvents(ctx, task.ID, 200); err == nil {
		for _, e := range events {
			if e.Type == autoDoneHeldEvent && e.RunID == run.ID && e.Payload["reason"] == reason {
				return
			}
		}
	}
	o.timeline(ctx, task.ID, run.ID, autoDoneHeldEvent, map[string]any{"reason": reason})
	o.appendStatusLine(ctx, task.ID, run.ID, line)
	// Its settle into review raised no desktop alert, as it was about to
	// close itself (closesItself); now it waits for a person after all. A
	// rubric was known at the settle, which alerted then.
	if reason != autoDoneHeldRubric {
		o.notifyTask(task.ID, run.ID, task.Title, model.TaskReview, "")
	}
}

// autoDoneHeldReason is the reason this process last held a run in review
// for, "" for none.
func (o *Orchestrator) autoDoneHeldReason(runID string) string {
	o.autoDoneMu.Lock()
	defer o.autoDoneMu.Unlock()
	return o.autoDoneHeld[runID]
}

// issuesOffState reads a run's timeline for the Issues-off rules. held
// reports that Delta Agent already left the run in review because the Issues
// module was off (a restart forgets the in-memory note; the timeline keeps
// it). blocks reports that the tailer kept a delta-agent:issue block of the run
// in its reply, unfiled, because Issues was off (heldBlocks). A held run is
// remembered, so it costs one read; a read error leaves the task for the
// next tick.
func (o *Orchestrator) issuesOffState(ctx context.Context, taskID, runID string) (held, blocks bool, err error) {
	if o.autoDoneHeldReason(runID) == autoDoneHeldIssuesOff {
		return true, false, nil
	}
	events, err := o.st.ListEvents(ctx, taskID, 0)
	if err != nil {
		o.log.Debug("automation: read timeline", "task", taskID, "err", err)
		return false, false, err
	}
	refused := heldBlockEvent(modules.Issues)
	for _, e := range events {
		if e.RunID != runID {
			continue
		}
		switch {
		case e.Type == autoDoneHeldEvent && e.Payload["reason"] == autoDoneHeldIssuesOff:
			held = true
		case e.Type == refused && e.Payload["reason"] == "module_off" && e.Payload["module"] == modules.Issues:
			blocks = true
		}
	}
	if held {
		o.autoDoneMu.Lock()
		if o.autoDoneHeld == nil {
			o.autoDoneHeld = make(map[string]string)
		}
		o.autoDoneHeld[runID] = autoDoneHeldIssuesOff
		o.autoDoneMu.Unlock()
	}
	return held, blocks, nil
}

// issuesOffHeldStatus is the conversation line of an automation task left in
// review because the Issues module is off: what it left, in plain text, as
// the conversation shows a status line. The follow-ups are the English the
// issue body would have carried.
func issuesOffHeldStatus(origin *automationOrigin, reasons []string, blocks, issuesOn bool) statusLine {
	plain := make([]string, len(reasons))
	for i, r := range reasons {
		plain[i] = plainMarkdown(r)
	}
	args := origin.args()
	args["issuesOn"], args["blocks"] = yesNo(issuesOn), yesNo(blocks)
	args["hasFollowUps"], args["followUps"] = yesNo(len(plain) > 0), strings.Join(plain, " ")
	return sayStatus(msgAutoDoneHeldIssuesOff, args)
}

// yesNo is a select keyword for a flag.
func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// plainMarkdown drops the bold and code marks of a follow-up item, which a
// status line would show as typed.
func plainMarkdown(s string) string {
	return strings.NewReplacer("**", "", "`", "").Replace(s)
}

// forgetAutoDoneHolds drops the notes of runs that are no longer live.
func (o *Orchestrator) forgetAutoDoneHolds(live map[string]bool) {
	o.autoDoneMu.Lock()
	defer o.autoDoneMu.Unlock()
	for runID := range o.autoDoneHeld {
		if !live[runID] {
			delete(o.autoDoneHeld, runID)
		}
	}
}

// automationFollowUps lists what a closing automation task leaves for a
// person that its agent could not report: review checks that failed after its
// turn, and work in its own worktree that is not merged. Each entry is one
// Markdown list item's text.
func (o *Orchestrator) automationFollowUps(ctx context.Context, task model.Task, run model.Run) []string {
	var out []string
	if s := o.failedChecksFollowUp(ctx, task.ID, run.ID); s != "" {
		out = append(out, s)
	}
	if s := o.unmergedWorkFollowUp(ctx, task, run); s != "" {
		out = append(out, s)
	}
	return out
}

// failedChecksFollowUp names the checks of this run whose latest result is
// failing.
func (o *Orchestrator) failedChecksFollowUp(ctx context.Context, taskID, runID string) string {
	latest, err := o.st.LatestCheckRuns(ctx, taskID)
	if err != nil {
		return ""
	}
	var failed []string
	for _, r := range latest {
		if r.RunID != runID || !r.Status.Failing() {
			continue
		}
		what := string(r.Status)
		switch {
		case r.Status == model.CheckTimeout:
			what = "timed out"
		case r.ExitCode != nil:
			what = fmt.Sprintf("failed, exit %d", *r.ExitCode)
		case r.Reason != "":
			what = string(r.Status) + ": " + oneLineClip(r.Reason, 80)
		}
		failed = append(failed, fmt.Sprintf("**%s** (%s)", oneLineClip(r.Name, 80), what))
	}
	if len(failed) == 0 {
		return ""
	}
	return fmt.Sprintf("Check%s failed after its last turn: %s. The output is in the task's Checks panel.",
		pluralSuffix(len(failed)), strings.Join(failed, ", "))
}

// unmergedWorkFollowUp describes work in the task's own worktree that its
// base does not have: commits not merged, or changes not committed. Commits
// that were handed over (handedOver) do not count. A task in the shared
// checkout left its changes where the human works, so it has none.
func (o *Orchestrator) unmergedWorkFollowUp(ctx context.Context, task model.Task, run model.Run) string {
	if run.WorktreePath == "" {
		return ""
	}
	gctx, cancel := context.WithTimeout(ctx, autoDoneGitTimeout)
	defer cancel()
	tb, err := o.TaskBranch(gctx, task.ID)
	if err != nil || tb == nil || !tb.Isolated {
		if err != nil {
			o.log.Debug("automation: branch status", "task", task.ID, "err", err)
		}
		return ""
	}
	b := tb.Branch
	unmerged := !b.Merged && b.Ahead > 0
	dirty := b.Checkout != nil && b.Checkout.Dirty
	if unmerged && o.handedOver(ctx, task, b.Name, tb.Base) {
		unmerged = false
	}
	if !unmerged && !dirty {
		return ""
	}
	var s strings.Builder
	switch {
	case unmerged && dirty:
		fmt.Fprintf(&s, "Its work is not merged: branch `%s` has %d commit%s that `%s` lacks, and its worktree has uncommitted changes.",
			b.Name, b.Ahead, pluralSuffix(b.Ahead), tb.Base)
	case unmerged:
		fmt.Fprintf(&s, "Its work is not merged: branch `%s` has %d commit%s that `%s` lacks.",
			b.Name, b.Ahead, pluralSuffix(b.Ahead), tb.Base)
	default:
		fmt.Fprintf(&s, "Its worktree has uncommitted changes on branch `%s`.", b.Name)
	}
	if b.PRURL != "" {
		fmt.Fprintf(&s, " A pull request is open: %s.", b.PRURL)
	} else {
		s.WriteString(" Review them in the task's Changes and merge or discard them.")
	}
	return s.String()
}

// handedOver reports that the Git host has every commit of a task's branch on
// the base, or on another branch with an open request into the base
// (worktree.FindHandover). Whatever cannot be read counts as no, so the work is
// filed: offline, a host that does not answer, and a task on a runner, whose
// repository is not asked.
func (o *Orchestrator) handedOver(ctx context.Context, task model.Task, branch, base string) bool {
	if o.Offline() || task.RunnerID != "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, autoDoneHostTimeout)
	defer cancel()
	h, err := o.prManager().FindHandover(ctx, task.RepoPath, branch, base)
	if err != nil {
		o.log.Debug("automation: look for a handover", "task", task.ID, "branch", branch, "err", err)
		return false
	}
	return h != nil
}

// fileAutomationFollowUp files the one triage issue a closing automation task
// gets for what it left. It is keyed on the run, so a second pass over the
// same run files nothing new and returns the first issue.
func (o *Orchestrator) fileAutomationFollowUp(ctx context.Context, task model.Task, run model.Run, origin *automationOrigin, reasons []string) (*model.Issue, error) {
	title := "Follow up on " + oneLineClip(nonEmpty(task.Title, task.ID), maxIssueTitleRunes-len("Follow up on "))
	reply := ""
	if msg, err := o.st.LastAssistantText(ctx, run.ID); err == nil && msg != nil {
		reply = strings.TrimSpace(msg.Content)
	}
	description := automationFollowUpDescription(task, origin, reasons, reply)
	status := model.IssueTriage
	labels := []string{autoDoneLabel}
	iss, created, err := o.createIssue(ctx, task.ProjectID, IssueInput{
		Title: &title, Description: &description, Status: &status, Labels: &labels,
		SourceTaskID: task.ID, fingerprint: "automation-follow-up:" + run.ID,
	})
	if err != nil {
		return nil, err
	}
	if created {
		o.timeline(ctx, task.ID, run.ID, "issue.proposed", map[string]any{
			"issue": iss.ID, "identifier": iss.Identifier, "title": iss.Title, "by": "automation",
		})
	}
	return iss, nil
}

// automationFollowUpDescription is the Markdown body of a follow-up issue.
func automationFollowUpDescription(task model.Task, origin *automationOrigin, reasons []string, reply string) string {
	var b strings.Builder
	title := strings.Join(strings.Fields(task.Title), " ")
	if title == "" {
		title = "Untitled task"
	}
	fmt.Fprintf(&b, "Delta Agent marked the task %q (`%s`) done when its turn ended. %s, and no one was watching it. It left this for a person:\n\n",
		title, task.ID, origin.startedThis())
	for _, r := range reasons {
		b.WriteString("- ")
		b.WriteString(r)
		b.WriteString("\n")
	}
	if reply != "" {
		b.WriteString("\n### The agent's final reply\n\n")
		b.WriteString(clipIssueFixReply(reply, autoDoneReplyBytes))
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
