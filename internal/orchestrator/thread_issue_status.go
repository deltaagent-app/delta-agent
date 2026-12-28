package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// cancel_issue and reopen_issue: an agent of Agent mode proposes to give up
// accepted work, or to open a closed issue again. Whether work is wanted is
// the person's call, so both always become a card, at every level, and the
// reason goes in the issue's history. Neither touches a task, a sub-issue or
// an issue that waits for it: the card names those that are open.
//
// A closed issue does not follow its tasks and a reopened one does again, so
// in progress and in review stay what the work makes them (followStatus).

const (
	cancelIssueName = "cancel_issue"
	reopenIssueName = "reopen_issue"
	// maxLeftNamed bounds what a card names of what a decision leaves open.
	maxLeftNamed = 10
)

var statusReasonField = toolText(fmt.Sprintf("Why, in one or two sentences, at most %d characters. It goes in the issue's history, where everyone in the project reads it, so leave out what is private to this conversation.", maxCloseReason))

var cancelIssueAction = agentAction{
	name:     cancelIssueName,
	area:     areaIssues,
	deferred: true,
	description: "Proposes to cancel an accepted issue: work that will not be done. It always becomes a card that the person accepts. " +
		"It stops and changes nothing else: its tasks keep running (use stop_task when they should stop), its sub-issues stay open, and issues that waited for it wait no longer, so say so when there are any. " +
		"For an issue in triage or deferred use triage_issue, for finished work close_issue.",
	input: toolInput([]string{"project_id", "issue", "reason"}, map[string]any{
		"project_id": projectField, "issue": issueField, "reason": statusReasonField,
	}),
	plan: planCancelIssue, made: nothingMade, change: changeOf[cancelIssueInput], repeats: true,
}

var reopenIssueAction = agentAction{
	name:     reopenIssueName,
	area:     areaIssues,
	deferred: true,
	description: "Proposes to reopen an issue that is done or cancelled. It always becomes a card that the person accepts. " +
		"It goes to backlog or todo, and on to in progress or in review when a task of it is at that point.",
	input: toolInput([]string{"project_id", "issue", "reason"}, map[string]any{
		"project_id": projectField, "issue": issueField, "reason": statusReasonField,
		"to": toolEnum("Where it goes: backlog (the default) or todo.", string(model.IssueBacklog), string(model.IssueTodo)),
	}),
	plan: planReopenIssue, made: nothingMade, change: changeOf[reopenIssueInput], repeats: true,
}

type cancelIssueInput struct {
	ProjectID string `json:"project_id"`
	Issue     string `json:"issue"`
	Reason    string `json:"reason"`
}

type reopenIssueInput struct {
	ProjectID string `json:"project_id"`
	Issue     string `json:"issue"`
	To        string `json:"to,omitempty"`
	Reason    string `json:"reason"`
}

func (in cancelIssueInput) reach(ctx context.Context, o *Orchestrator, iss *model.Issue) (string, error) {
	return o.issueReach(ctx, iss, false)
}

func (in reopenIssueInput) reach(ctx context.Context, o *Orchestrator, iss *model.Issue) (string, error) {
	return o.issueReach(ctx, iss, false)
}

func (in cancelIssueInput) names() (fields, refs []string) { return []string{"status"}, nil }
func (in reopenIssueInput) names() (fields, refs []string) { return []string{"status"}, nil }

// issueLeaver is a change whose card also says what is open around the issue.
type issueLeaver interface {
	// left adds to now what the change leaves as it is, and returns the issues
	// it names, by identifier.
	left(ctx context.Context, o *Orchestrator, iss *model.Issue, now map[string]any) ([]string, error)
}

func (in cancelIssueInput) left(ctx context.Context, o *Orchestrator, iss *model.Issue, now map[string]any) ([]string, error) {
	if err := o.openTaskTitles(ctx, iss, now); err != nil {
		return nil, err
	}
	subs, err := o.st.ListIssues(ctx, store.IssueFilter{ProjectID: iss.ProjectID, ParentID: iss.ID})
	if err != nil {
		return nil, err
	}
	var open []string
	for _, s := range subs {
		if !s.Status.Closed() {
			open = append(open, s.Identifier)
		}
	}
	blocking, err := o.st.IssueBlocking(ctx, iss.ID)
	if err != nil {
		return nil, err
	}
	refs, err := o.st.ProjectIssueRefs(ctx, iss.ProjectID)
	if err != nil {
		return nil, err
	}
	var waiting []string
	for _, r := range refs {
		if !r.Status.Closed() && slices.Contains(blocking, r.ID) {
			waiting = append(waiting, r.Identifier)
		}
	}
	var named []string
	for key, list := range map[string][]string{"open_sub_issues": open, "waiting_issues": waiting} {
		if len(list) == 0 {
			continue
		}
		list = list[:min(len(list), maxLeftNamed)]
		now[key], named = list, append(named, list...)
	}
	return named, nil
}

func (in reopenIssueInput) left(ctx context.Context, o *Orchestrator, iss *model.Issue, now map[string]any) ([]string, error) {
	return nil, o.openTaskTitles(ctx, iss, now)
}

// openTaskTitles names the tasks of iss that are not finished.
func (o *Orchestrator) openTaskTitles(ctx context.Context, iss *model.Issue, now map[string]any) error {
	rows, err := o.st.IssueTaskRows(ctx, iss.ProjectID, iss.ID)
	if err != nil {
		return err
	}
	mask, err := o.maskerForWrite(ctx, iss.ProjectID)
	if err != nil {
		return err
	}
	var open []string
	for _, r := range rows {
		if followStatus([]store.IssueTaskRow{r}) != "" && len(open) < maxLeftNamed {
			open = append(open, truncate(mask.Mask(r.Summary.Title), 200))
		}
	}
	if len(open) > 0 {
		now["open_tasks"] = open
	}
	return nil
}

func planCancelIssue(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var in cancelIssueInput
	if err := decodeAction(input, &in); err != nil {
		return actionPlan{}, err
	}
	iss, reason, err := o.statusDecision(ctx, p, in.ProjectID, in.Issue, in.Reason)
	if err != nil {
		return actionPlan{}, err
	}
	in.ProjectID, in.Issue, in.Reason = iss.ProjectID, iss.Identifier, reason
	return o.planStatus(ctx, p, iss, in, reason, model.ApprovalCancelling, model.IssueCancelled, func(cur *model.Issue) error {
		switch {
		case cur.Status.Closed():
			return closedAlready(cur)
		case cur.Status.Parked():
			return conflict("%s is in %s, not accepted work: dismiss it with triage_issue", cur.Identifier, cur.Status)
		}
		return nil
	})
}

func planReopenIssue(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var in reopenIssueInput
	if err := decodeAction(input, &in); err != nil {
		return actionPlan{}, err
	}
	iss, reason, err := o.statusDecision(ctx, p, in.ProjectID, in.Issue, in.Reason)
	if err != nil {
		return actionPlan{}, err
	}
	if in.To == "" {
		in.To = string(model.IssueBacklog)
	}
	if in.To != string(model.IssueBacklog) && in.To != string(model.IssueTodo) {
		return actionPlan{}, fmt.Errorf("%w: to must be backlog or todo", ErrInvalid)
	}
	in.ProjectID, in.Issue, in.Reason = iss.ProjectID, iss.Identifier, reason
	return o.planStatus(ctx, p, iss, in, reason, model.ApprovalReopening, model.IssueStatus(in.To), func(cur *model.Issue) error {
		if !cur.Status.Closed() {
			return conflict("%s is %s, not closed", cur.Identifier, strings.ReplaceAll(string(cur.Status), "_", " "))
		}
		return nil
	})
}

// statusDecision is the issue and the reason of a cancel or a reopen.
func (o *Orchestrator) statusDecision(ctx context.Context, p *actionPerson, projectID, ref, reason string) (*model.Issue, string, error) {
	iss, err := p.changeIssue(ctx, o, projectID, ref)
	if err != nil {
		return nil, "", err
	}
	mask, err := o.maskerForWrite(ctx, iss.ProjectID)
	if err != nil {
		return nil, "", err
	}
	if reason, err = reasonGiven(mask, reason); err != nil {
		return nil, "", err
	}
	return iss, reason, noThreadLink(reason)
}

// planStatus is the change to the status to that waits for the person under
// approval. holds says why the issue cannot make it.
func (o *Orchestrator) planStatus(ctx context.Context, p *actionPerson, iss *model.Issue, in issueChanger, reason, approval string, to model.IssueStatus, holds func(*model.Issue) error) (actionPlan, error) {
	plan := actionPlan{project: iss.ProjectID, target: iss.ID, title: iss.Identifier, input: in, asks: approval}
	// One card for an issue, in whatever words it is proposed again.
	plan.same = func(act model.AgentAction, _ bool) bool {
		return act.TargetID == iss.ID && (act.State == model.ActionWaiting || act.State == model.ActionRunning)
	}
	if err := holds(iss); err != nil {
		return plan, err
	}
	tracker, err := in.reach(ctx, o, iss)
	if err != nil {
		return plan, err
	}
	plan.run = func(ctx context.Context, id string) (string, error) {
		made, err := o.changeIssueAs(ctx, p, id, iss.ID, tracker, in, func(cur *model.Issue, now time.Time) (issueEdit, error) {
			if err := holds(cur); err != nil {
				return issueEdit{}, err
			}
			next := *cur
			setIssueStatus(&next, to, now)
			next.UpdatedAt = now
			return issueEdit{IssueChange: store.IssueChange{
				Issues: []model.Issue{next},
				Events: []model.TimelineEvent{{IssueID: cur.ID, Type: "issue.status", CreatedAt: now,
					Payload: map[string]any{"from": cur.Status, "to": to, "reason": reason, "accepted": true}}},
			}}, nil
		})
		if err == nil && !to.Closed() {
			o.followOpenTask(ctx, iss.ID)
		}
		return made, err
	}
	return plan, nil
}

// followOpenTask moves a reopened issue to where an unfinished task has it.
func (o *Orchestrator) followOpenTask(ctx context.Context, issueID string) {
	rows, err := o.st.IssueTaskRows(ctx, "", issueID)
	if err != nil {
		o.log.Warn("issue: reopened, tasks", "issue", issueID, "err", err)
		return
	}
	to := followStatus(rows)
	for _, r := range rows {
		if to != "" && followStatus([]store.IssueTaskRow{r}) == to {
			o.syncIssueStatus(ctx, issueID, r.Summary.ID)
			return
		}
	}
}
