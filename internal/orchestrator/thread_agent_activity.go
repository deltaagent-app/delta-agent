package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// What an agent of Agent mode did for a person, and putting it back.
//
// The log is a view on the actions of the person's own threads with the
// agent, never a copy: what is deleted with a thread or an agent is gone from
// it too. Nobody else can ask for it, the owner of a shared agent included.
//
// Putting back is the person's own change, with their access, so it works
// while the agent is paused or out of reach. It needs what was there before,
// which the issue's timeline keeps (issueValues), and gives way to every later
// change of the same field.

const (
	activityPage    = 50
	maxActivityPage = 100
	// maxActivityWhy and maxActivityText bound, in bytes, the question of an
	// entry and each text of its input: the thread has them whole.
	maxActivityWhy  = 200
	maxActivityText = 300
)

// ActivityQuery selects a page of AgentActivity. Before is the Next of the
// page before it, and Limit activityPage when zero.
type ActivityQuery struct {
	Project string
	Before  string
	Limit   int
}

// AgentActivity lists what an agent (BuiltinAgentID is the built-in one) did
// or proposed for a person, newest first.
func (o *Orchestrator) AgentActivity(ctx context.Context, person, id string, q ActivityQuery, reader SourceReader) (*model.AgentActivity, error) {
	f := store.ActivityFilter{Project: q.Project, Limit: q.Limit}
	if f.Limit == 0 {
		f.Limit = activityPage
	}
	if f.Limit < 1 || f.Limit > maxActivityPage {
		return nil, fmt.Errorf("%w: limit must be 1 to %d", ErrInvalid, maxActivityPage)
	}
	if q.Before != "" {
		at, action, ok := strings.Cut(q.Before, "_")
		ms, err := strconv.ParseInt(at, 10, 64)
		if !ok || err != nil || action == "" {
			return nil, fmt.Errorf("%w: before is the next of an earlier page", ErrInvalid)
		}
		f.Before, f.BeforeID = time.UnixMilli(ms), action
	}
	agent, _, err := o.noteAgent(ctx, person, id)
	if err != nil {
		return nil, err
	}
	check, err := o.sourceAccess(ctx, reader)
	if err != nil {
		return nil, err
	}
	if q.Project != "" {
		if _, name := check.access(q.Project); name == "" {
			return nil, fmt.Errorf("%w: project %s", ErrNotFound, q.Project)
		}
	}
	out := &model.AgentActivity{Entries: []model.AgentActivityEntry{}, Projects: []model.SourceProjectRef{}}
	projects, err := o.st.AgentActivityProjects(ctx, person, agentIDOf(agent))
	if err != nil {
		return nil, err
	}
	for _, p := range projects {
		if access, name := check.access(p); name != "" {
			out.Projects = append(out.Projects, model.SourceProjectRef{ID: p, Name: name, Access: access})
		}
	}
	f.Limit++ // one more tells whether there is a next page
	rows, err := o.st.AgentActivity(ctx, person, agentIDOf(agent), f)
	if err != nil {
		return nil, err
	}
	if len(rows) == f.Limit {
		rows = rows[:f.Limit-1]
		last := rows[len(rows)-1]
		out.Next = strconv.FormatInt(last.CreatedAt.UnixMilli(), 10) + "_" + last.ID
	}
	acts := make([]model.AgentAction, len(rows))
	for i, r := range rows {
		acts[i] = r.AgentAction
	}
	if err := o.describeActions(ctx, acts, reader); err != nil {
		return nil, err
	}
	notes, _, err := o.st.AgentNotes(ctx, person, agentIDOf(agent))
	if err != nil {
		return nil, err
	}
	if err := o.describeNoteActions(ctx, notes, acts, reader); err != nil {
		return nil, err
	}
	for i, r := range rows {
		a := acts[i]
		if a.Project != nil && a.Project.Name == "" || a.Sensitive && a.Project == nil && a.Title == "" {
			out.Entries = append(out.Entries, model.AgentActivityEntry{ThreadID: r.ThreadID, Hidden: true, AgentAction: model.AgentAction{
				ID: a.ID, Name: a.Name, Input: json.RawMessage("{}"), Approval: a.Approval, Limit: a.Limit, State: a.State,
				Project: hiddenProject(a.Project), UndoneAt: a.UndoneAt, Sensitive: a.Sensitive, DecidedAt: a.DecidedAt, DecidedBy: a.DecidedBy, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
			}})
			continue
		}
		a.Input = shortInput(a.Input)
		e := model.AgentActivityEntry{AgentAction: a, ThreadID: r.ThreadID, Scheduled: r.Scheduled, Automatic: r.Automatic}
		if !r.Automatic {
			e.Why = clip(strings.Join(strings.Fields(r.Asked), " "), maxActivityWhy)
		}
		out.Entries = append(out.Entries, e)
	}
	return out, nil
}

// shortInput is an action's input with its long texts cut.
func shortInput(input json.RawMessage) json.RawMessage {
	if len(input) <= maxActivityText {
		return input
	}
	d := json.NewDecoder(bytes.NewReader(input))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return json.RawMessage("{}")
	}
	var cut func(any) any
	cut = func(v any) any {
		switch v := v.(type) {
		case string:
			return clip(v, maxActivityText)
		case []any:
			for i := range v {
				v[i] = cut(v[i])
			}
		case map[string]any:
			for k := range v {
				v[k] = cut(v[k])
			}
		}
		return v
	}
	out, err := json.Marshal(cut(v))
	if err != nil {
		return json.RawMessage("{}")
	}
	return out
}

// undoable says why a change cannot be put back whatever became of its issue,
// nil when it may be.
func undoable(a model.AgentAction) error {
	does := findAgentAction(a.Name)
	switch {
	case a.UndoneAt != nil:
		return conflict("this change was put back already")
	case a.State != model.ActionDone:
		return conflict("this action is %s: there is nothing to put back", a.State)
	case does == nil || !does.undo || does.sensitive != nil:
		return conflict("a change of this kind cannot be put back")
	case a.EventID == 0:
		return conflict("Delta Agent did not keep what was there before this change")
	}
	return nil
}

// UndoAgentAction puts back what a change of an issue, a decision about one in
// triage or closing one, replaced: all of it or, when any of it was changed since, nothing.
// It is the person's own change on the issue's timeline. Comments a merge
// wrote stay. Asking again gives the action as it is.
func (o *Orchestrator) UndoAgentAction(ctx context.Context, owner, thread, id string, reader SourceReader) (*model.AgentAction, error) {
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err != nil {
		return nil, err
	}
	if act.UndoneAt == nil {
		if act, err = o.putBack(ctx, owner, thread, act, reader); err != nil {
			return nil, err
		}
	}
	return o.describedAction(ctx, owner, thread, act, reader)
}

func (o *Orchestrator) putBack(ctx context.Context, owner, thread string, act model.AgentAction, reader SourceReader) (model.AgentAction, error) {
	if err := undoable(act); err != nil {
		return act, err
	}
	person, allowed, err := o.ownerReader(ctx, owner, "UTC")
	if err != nil {
		return act, err
	}
	if !allowed {
		return act, errAccountBarred
	}
	if !reader.reaches(act.ProjectID) {
		return act, fmt.Errorf("%w: project %s", ErrNotFound, act.ProjectID)
	}
	// The person, without the agent: its links and level say nothing here.
	p := &actionPerson{owner: owner, thread: thread, reader: person}

	o.issueMu.Lock()
	defer o.issueMu.Unlock()
	cur, err := p.changeIssue(ctx, o, act.ProjectID, act.TargetID)
	if err != nil {
		return act, err
	}
	was, err := o.st.IssueEvent(ctx, cur.ID, act.EventID)
	if errors.Is(err, store.ErrNotFound) {
		return act, conflict("what %s held before this change is not kept any more", cur.Identifier)
	}
	if err != nil {
		return act, err
	}
	now := time.Now().UTC()
	next := *cur
	var fields []string
	switch act.Name {
	case triageIssueAction.name:
		fields, err = o.undoTriage(ctx, cur, &next, was, now)
	case closeIssueName:
		fields, err = undoClose(cur, &next, was, now)
	default:
		fields, err = o.undoUpdate(ctx, act, cur, &next, was, now)
	}
	if err != nil {
		return act, err
	}
	next.UpdatedAt = now
	timeline := []model.TimelineEvent{{IssueID: cur.ID, Type: "issue.updated", CreatedAt: now, Payload: map[string]any{"fields": fields, "undo": true}}}
	if next.Status != cur.Status {
		timeline = append(timeline, model.TimelineEvent{IssueID: cur.ID, Type: "issue.status", CreatedAt: now,
			Payload: map[string]any{"from": cur.Status, "to": next.Status, "by": Human.actor()}})
	}
	undone, err := o.st.UndoAgentAction(ctx, owner, thread, act.ID, next, timeline)
	if errors.Is(err, store.ErrActionState) {
		return o.st.GetAgentAction(ctx, owner, thread, act.ID) // another tab was first
	}
	if err = o.threadChanged(owner, thread, err == nil, err); err != nil {
		return act, err
	}
	// From here on as UpdateIssueAs does for a person.
	if held, changed, _ := trackerHeldAfter(Human, cur, &next, fields); changed {
		if err := o.st.SetIssueTrackerHeld(ctx, cur.ID, held); err != nil {
			o.log.Warn("issue: clear held fields", "issue", cur.ID, "err", err)
		}
	}
	o.publishIssue(events.IssueUpdated, cur.ID)
	o.noteIssueTracker(cur.ID, false)
	return undone, nil
}

// undoTriage puts the status back that a decision ended.
func (o *Orchestrator) undoTriage(ctx context.Context, cur, next *model.Issue, was *model.TimelineEvent, now time.Time) ([]string, error) {
	from, _ := was.Payload["from"].(string)
	to, _ := was.Payload["to"].(string)
	if was.Type != "issue.status" || !model.IssueStatus(from).Parked() {
		return nil, conflict("what %s held before this change is not kept any more", cur.Identifier)
	}
	if string(cur.Status) != to {
		return nil, changedSince(cur, "status")
	}
	open, err := o.openIssueTasks(ctx, cur)
	if err != nil {
		return nil, err
	}
	if len(open) > 0 {
		return nil, conflict("%s has a task that is not finished: it cannot go back to %s", cur.Identifier, from)
	}
	setIssueStatus(next, model.IssueStatus(from), now)
	return []string{"status"}, nil
}

// undoClose opens an issue again that close_issue closed, with the status it
// had. From then on only a person closes it (issueRecords).
func undoClose(cur, next *model.Issue, was *model.TimelineEvent, now time.Time) ([]string, error) {
	from, _ := was.Payload["from"].(string)
	to, _ := was.Payload["to"].(string)
	if status := model.IssueStatus(from); was.Type != "issue.status" || !status.Valid() || status.Closed() {
		return nil, conflict("what %s held before this change is not kept any more", cur.Identifier)
	}
	if string(cur.Status) != to {
		return nil, changedSince(cur, "status")
	}
	setIssueStatus(next, model.IssueStatus(from), now)
	return []string{"status"}, nil
}

func changedSince(iss *model.Issue, field string) error {
	return conflict("the %s of %s was changed since, so nothing is put back", fieldWords[field], iss.Identifier)
}

var fieldWords = map[string]string{
	"title": "title", "description": "description", "priority": "priority", "labels": "labels", "assignee": "assignee", "status": "status",
	"parent_id": "parent", "blocked_by": "blockers", "rank": "place in the order",
}

// undoUpdate puts back every field that update_issue replaced (issueValues),
// when each still holds what the agent put there.
func (o *Orchestrator) undoUpdate(ctx context.Context, act model.AgentAction, cur, next *model.Issue, event *model.TimelineEvent, now time.Time) ([]string, error) {
	var set updateIssueInput
	if err := json.Unmarshal(act.Input, &set); err != nil {
		return nil, err
	}
	var had struct {
		Fields []string `json:"fields"`
		Was    struct {
			Title       *string            `json:"title"`
			Description *string            `json:"description"`
			Priority    *int               `json:"priority"`
			Labels      *[]string          `json:"labels"`
			Assignee    *string            `json:"assignee"`
			Status      *model.IssueStatus `json:"status"`
			Parent      *string            `json:"parent_id"`
			BlockedBy   *[]string          `json:"blocked_by"`
			Rank        *string            `json:"rank"`
		} `json:"was"`
	}
	raw, err := json.Marshal(event.Payload)
	if err == nil {
		err = json.Unmarshal(raw, &had)
	}
	if err != nil {
		return nil, err
	}
	was := had.Was
	gone := conflict("what %s held before this change is not kept any more", cur.Identifier)
	if event.Type != "issue.updated" || len(had.Fields) == 0 {
		return nil, gone
	}
	for _, f := range had.Fields {
		var known, same bool
		switch f {
		case "title":
			known, same = was.Title != nil, set.Title != nil && *set.Title == cur.Title
		case "description":
			known, same = was.Description != nil, set.Description != nil && *set.Description == cur.Description
		case "priority":
			known, same = was.Priority != nil, set.Priority != nil && *set.Priority == priorityWords[cur.Priority]
		case "labels":
			known, same = was.Labels != nil, set.Labels != nil && equalStrings(*set.Labels, cur.Labels)
		case "assignee":
			known, same = was.Assignee != nil, set.Assignee != nil && *set.Assignee == cur.Assignee
		case "status":
			known, same = was.Status != nil, set.Status != nil && *set.Status == string(cur.Status)
		case "parent_id":
			parent, err := o.issueIdentifier(ctx, cur.ParentID)
			if err != nil {
				return nil, err
			}
			known, same = was.Parent != nil, set.Parent != nil && *set.Parent == parent
		case "blocked_by":
			blockers, err := o.issueIdentifiers(ctx, cur.BlockedBy...)
			if err != nil {
				return nil, err
			}
			known, same = was.BlockedBy != nil, set.BlockedBy != nil && sameSet(*set.BlockedBy, blockers)
		case "rank":
			known = was.Rank != nil
			try := *cur
			moved, _, err := o.placeIssue(ctx, &try, set.Before, set.After)
			same = err == nil && !moved // the neighbour can be gone
		}
		if !known {
			return nil, gone
		}
		if !same {
			return nil, changedSince(cur, f)
		}
	}
	fields, err := o.applyIssueInput(ctx, next, IssueInput{Title: was.Title, Description: was.Description, Priority: was.Priority,
		Labels: was.Labels, Assignee: was.Assignee, Status: was.Status, ParentID: was.Parent, BlockedBy: was.BlockedBy}, false, now)
	if err != nil {
		// Its parent or a blocker is gone, or cannot be one any more.
		return nil, conflict("%s cannot be put back as it was: %s", cur.Identifier, invalidReason(err))
	}
	if was.Rank != nil {
		if err := o.placeBack(ctx, next, *was.Rank); err != nil {
			return nil, err
		}
		fields = append(fields, "rank")
	}
	return fields, nil
}

// placeBack ranks iss after another issue again, "" for first.
func (o *Orchestrator) placeBack(ctx context.Context, iss *model.Issue, after string) error {
	before := ""
	if after == "" {
		refs, err := o.st.ProjectIssueRefs(ctx, iss.ProjectID)
		if err != nil {
			return err
		}
		if len(refs) == 0 || refs[0].ID == iss.ID {
			return nil
		}
		before = refs[0].ID
	}
	_, _, err := o.placeIssue(ctx, iss, before, after)
	if errors.Is(err, ErrNotFound) || errors.Is(err, store.ErrNotFound) {
		return conflict("%s cannot go back to its place: %s, which it stood after, is gone", iss.Identifier, after)
	}
	return err
}

func sameSet(a, b []string) bool {
	return equalStrings(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// hiddenProject is a project out of reach as an activity shows it, without its
// id. nil stays nil: the action was about the whole Delta Agent.
func hiddenProject(p *model.SourceProjectRef) *model.SourceProjectRef {
	if p == nil {
		return nil
	}
	return &model.SourceProjectRef{Access: p.Access}
}
