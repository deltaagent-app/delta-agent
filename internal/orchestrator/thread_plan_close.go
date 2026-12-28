package orchestrator

import (
	"context"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// An issue is a person's to close, with two exceptions. One is an issue that
// an agent judges done where its owner allows that (thread_close_issue.go).
// The other is here: a step of a plan that they approved, once the agent of
// that plan, on Autopilot, has finished its task (finishTask). The plan then
// goes on without them.
//
// It rests on what finish_task has just proved about the work, so it happens
// right after that and at no other time: nothing goes looking for issues to
// close. Whatever is not certain leaves the issue to the person, and the plan
// says that it waits for them (model.PlanWaitIssueOpen). The parent issue of a
// plan is never closed here: whether the whole is right is theirs to say.

// closePlanIssue closes the issue of a task that the agent of a thread has
// just merged and marked done, when that is a step of an approved plan. The
// task stays finished whatever comes of it.
func (o *Orchestrator) closePlanIssue(ctx context.Context, owner, thread string, task model.Task) {
	if task.IssueID == "" {
		return
	}
	if err := o.closeStep(ctx, owner, thread, task); err != nil {
		o.log.Info("an agent left the issue of a plan open", "task", task.ID, "issue", task.IssueID, "err", err)
	}
}

func (o *Orchestrator) closeStep(ctx context.Context, owner, thread string, task model.Task) error {
	p, err := o.actionPerson(ctx, owner, thread)
	if err != nil {
		return err
	}
	// Still on Autopilot, not paused, and the project still within reach.
	if _, err := o.finishableBy(ctx, p, task.ID); err != nil {
		return err
	}
	if _, err := p.changeIssueProject(ctx, o, task.ProjectID); err != nil {
		return err
	}
	step, err := o.st.ApprovedPlanStep(ctx, p.owner, p.agentID(), task.ProjectID, task.IssueID)
	if err != nil || !step {
		return err
	}
	ctx = p.acting(ctx)
	o.issueMu.Lock()
	defer o.issueMu.Unlock()
	iss, err := o.resolveIssue(ctx, task.ProjectID, task.IssueID)
	if err != nil {
		return err
	}
	// Its task put it in review. Closed, put off or at work again it is not
	// this task that decides.
	if iss.Status != model.IssueInReview {
		return nil
	}
	rows, err := o.st.IssueTaskRows(ctx, iss.ProjectID, iss.ID)
	if err != nil || !tasksOver(rows) {
		return err
	}
	subs, err := o.st.ListIssues(ctx, store.IssueFilter{ProjectID: iss.ProjectID, ParentID: iss.ID})
	if err != nil || slices.ContainsFunc(subs, func(s model.Issue) bool { return !s.Status.Closed() }) {
		return err
	}
	from, now := iss.Status, time.Now().UTC()
	setIssueStatus(iss, model.IssueDone, now)
	iss.UpdatedAt = now
	if _, err := o.st.UpdateIssue(ctx, *iss); err != nil {
		return err
	}
	o.issueTimeline(ctx, iss.ID, "issue.status", byAgent(ctx, map[string]any{"from": from, "to": iss.Status, "task": task.ID}))
	o.publishIssue(events.IssueUpdated, iss.ID)
	o.noteIssueTracker(iss.ID, false)
	return nil
}

// tasksOver says whether the tasks of an issue leave nothing to do: at least
// one is done, and every other one is done or was given up.
func tasksOver(rows []store.IssueTaskRow) bool {
	done := false
	for _, r := range rows {
		switch s := r.Summary.Status; {
		case s == model.TaskDone:
			done = true
		case !gaveUp(s):
			return false
		}
	}
	return done
}

func gaveUp(s model.TaskStatus) bool { return s == model.TaskFailed || s == model.TaskStopped }
