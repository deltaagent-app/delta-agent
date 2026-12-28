package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	issuespkg "deltaagent.app/delta-agent/internal/issues"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Issues are the project's work items: the backlog, the board and triage.
// A task is one agent attempt; an issue is the work behind any number of
// them. The issue follows its tasks (see syncIssueStatus), but only a human
// closes one, except for a step of an approved plan (thread_plan_close.go) and
// what an agent judges done where its owner allows that (thread_close_issue.go).

const (
	maxIssueTitleRunes       = issuespkg.MaxTitleRunes
	maxIssueDescriptionBytes = 64 << 10
	maxIssueViewNameRunes    = 60
	// issueEventsLimit bounds the activity an issue detail carries.
	issueEventsLimit = 200
	// issueRankGap is the smallest gap a move may split. A smaller one
	// renumbers the project's ranks first.
	issueRankGap = 1e-6
)

var issuePrefixRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{1,5}$`)

// IssueInput is the create/update payload of an issue. Pointer fields let
// PATCH keep the stored value for absent members.
type IssueInput struct {
	Title       *string            `json:"title"`
	Description *string            `json:"description"`
	Status      *model.IssueStatus `json:"status"`
	Priority    *int               `json:"priority"`
	Labels      *[]string          `json:"labels"`
	Assignee    *string            `json:"assignee"`
	// ParentID and BlockedBy name other issues of the project by id or
	// identifier. "" and [] clear.
	ParentID  *string   `json:"parent_id"`
	BlockedBy *[]string `json:"blocked_by"`
	// SourceTaskID names the task whose agent files the issue (agents send
	// $DELTA_AGENT_TASK_ID). It is only read on create.
	SourceTaskID string `json:"source_task_id"`

	// Set by the capture and trigger paths, never decoded.
	source          string
	sourceTriggerID string
	fingerprint     string
	// external links an issue imported from the project's tracker.
	external *model.IssueExternal
	// proposal files the issue for a private Agent thread's proposal and
	// records the mapping in the same transaction (thread_proposals.go).
	proposal *store.ThreadProposal
	// subs are filed under the issue, only with proposal
	// (thread_issue_actions.go).
	subs []issueSub
}

// IssueMoveInput re-ranks an issue and can change its status in the same
// call: a drag on the board.
type IssueMoveInput struct {
	Status   *model.IssueStatus `json:"status"`
	BeforeID string             `json:"before_id"`
	AfterID  string             `json:"after_id"`
}

// IssueList is GET /api/issues. Counts cover the whole project, unfiltered.
type IssueList struct {
	Issues []model.Issue             `json:"issues"`
	Counts map[model.IssueStatus]int `json:"counts"`
}

// IssueStartResult is POST /api/issues/{id}/start.
type IssueStartResult struct {
	Issue *model.IssueDetail `json:"issue"`
	Task  *model.TaskView    `json:"task"`
}

// IssueViewInput is the create/update payload of a saved view.
type IssueViewInput struct {
	Name    *string                 `json:"name"`
	Layout  *string                 `json:"layout"`
	GroupBy *string                 `json:"group_by"`
	Filters *model.IssueViewFilters `json:"filters"`
}

// --- reads -----------------------------------------------------------------

// ListIssues returns the project's issues matching f in rank order, with
// their task and sub-issue aggregates, plus unfiltered status counts. A
// ParentID may be an identifier.
func (o *Orchestrator) ListIssues(ctx context.Context, f store.IssueFilter) (*IssueList, error) {
	project, err := o.issueProject(ctx, f.ProjectID)
	if err != nil {
		return nil, err
	}
	f.ProjectID = project.ID
	if f.ParentID != "" {
		parent, err := o.resolveIssue(ctx, project.ID, f.ParentID)
		if err != nil {
			return nil, err
		}
		f.ParentID = parent.ID
	}
	for _, st := range f.Statuses {
		if !st.Valid() {
			return nil, fmt.Errorf("%w: unknown issue status %q", ErrInvalid, st)
		}
	}
	f.Assignees = resolveAssigneesMe(ctx, f.Assignees)
	issues, err := o.st.ListIssues(ctx, f)
	if err != nil {
		return nil, err
	}
	agg, err := o.issueAggregates(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	for i := range issues {
		agg.fill(ctx, o, &issues[i])
	}
	return &IssueList{Issues: issues, Counts: agg.counts}, nil
}

// GetIssue returns one issue with everything its page shows. ref is the
// iss_ id or the identifier in the project.
func (o *Orchestrator) GetIssue(ctx context.Context, projectID, ref string) (*model.IssueDetail, error) {
	iss, err := o.resolveIssue(ctx, projectID, ref)
	if err != nil {
		return nil, err
	}
	return o.issueDetail(ctx, iss)
}

// IssueLabels returns the labels in use in a project, most used first.
func (o *Orchestrator) IssueLabels(ctx context.Context, projectID string) ([]model.IssueLabel, error) {
	project, err := o.issueProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return o.st.ProjectIssueLabels(ctx, project.ID)
}

// IssueSettings returns the project's identifier prefix and next number. A
// project without issues reports the prefix its first issue will get.
func (o *Orchestrator) IssueSettings(ctx context.Context, projectID string) (*model.IssueSettings, error) {
	project, err := o.issueProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	row, found, err := o.st.GetIssueProject(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	if !found {
		row.Prefix = deriveIssuePrefix(project.Name)
	}
	return &model.IssueSettings{ProjectID: project.ID, Prefix: row.Prefix, NextNumber: row.LastNumber + 1}, nil
}

// SetIssueSettings changes the identifier prefix. Every identifier changes
// with it; numbers stay.
func (o *Orchestrator) SetIssueSettings(ctx context.Context, projectID, prefix string) (*model.IssueSettings, error) {
	project, err := o.issueProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	prefix = strings.TrimSpace(prefix)
	if !issuePrefixRE.MatchString(prefix) {
		return nil, fmt.Errorf("%w: prefix must be 2-6 ASCII letters or digits starting with a letter", ErrInvalid)
	}
	prefix = strings.ToUpper(prefix)
	before, found, err := o.st.GetIssueProject(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	if err := o.st.SetIssuePrefix(ctx, project.ID, prefix); err != nil {
		return nil, err
	}
	if !found || before.Prefix != prefix {
		o.timeline(ctx, "", "", "issue.settings", map[string]any{
			"project": project.ID, "from": before.Prefix, "to": prefix,
		})
		o.publishIssue(events.IssueUpdated, "")
	}
	return o.IssueSettings(ctx, project.ID)
}

// --- writes ----------------------------------------------------------------

// CreateIssue files a new issue in a project.
func (o *Orchestrator) CreateIssue(ctx context.Context, projectID string, in IssueInput) (*model.IssueDetail, error) {
	return o.CreateIssueAs(ctx, Human, projectID, in)
}

// CreateIssueAs is CreateIssue on behalf of c: an agent cannot file an issue
// that is already done or cancelled.
func (o *Orchestrator) CreateIssueAs(ctx context.Context, c Caller, projectID string, in IssueInput) (*model.IssueDetail, error) {
	if in.Status != nil {
		if err := authorizeIssueStatus(c, "", *in.Status); err != nil {
			return nil, err
		}
	}
	iss, _, err := o.createIssue(ctx, projectID, in)
	if err != nil {
		return nil, err
	}
	return o.issueDetail(ctx, iss)
}

// createIssue validates and stores an issue. created is false when an agent
// proposal with the same fingerprint was already filed by the same task, or
// a thread proposal's key was already filed; the existing issue is returned
// and nothing is published.
func (o *Orchestrator) createIssue(ctx context.Context, projectID string, in IssueInput) (*model.Issue, bool, error) {
	project, err := o.issueProject(ctx, projectID)
	if err != nil {
		return nil, false, err
	}
	if in.Title == nil {
		return nil, false, fmt.Errorf("%w: title is required", ErrInvalid)
	}
	now := time.Now().UTC()
	iss := model.Issue{
		ProjectID:       project.ID,
		Status:          model.IssueBacklog,
		Source:          model.IssueSourceHuman,
		SourceTriggerID: in.sourceTriggerID,
		Fingerprint:     in.fingerprint,
		External:        in.external,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if in.source != "" {
		iss.Source = in.source
	}
	if in.proposal != nil && strings.TrimSpace(in.SourceTaskID) != "" {
		// A private thread is no task of the project: never stamp one.
		return nil, false, fmt.Errorf("%w: a proposal from an Agent thread names no source task", ErrInvalid)
	}
	if id := strings.TrimSpace(in.SourceTaskID); id != "" {
		task, err := o.st.GetTask(ctx, id)
		if err != nil || task == nil || task.ProjectID != project.ID {
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, false, err
			}
			return nil, false, fmt.Errorf("%w: source task %s is not a task of this project", ErrInvalid, id)
		}
		iss.SourceTaskID = task.ID
		if in.source == "" {
			iss.Source = model.IssueSourceAgent
		}
	}

	o.issueMu.Lock()
	defer o.issueMu.Unlock()
	if _, err := o.applyIssueInput(ctx, &iss, in, true, now); err != nil {
		return nil, false, err
	}
	var stored *model.Issue
	var subs []*model.Issue
	var created bool
	if in.proposal != nil {
		stored, subs, created, err = o.fileThreadIssue(ctx, iss, in, deriveIssuePrefix(project.Name))
	} else {
		stored, created, err = o.st.CreateIssue(ctx, iss, deriveIssuePrefix(project.Name))
	}
	if err != nil {
		return nil, false, err
	}
	if !created {
		return stored, false, nil
	}
	for _, iss := range append([]*model.Issue{stored}, subs...) {
		o.issueCreated(ctx, iss)
	}
	return stored, true, nil
}

// issueCreated puts a new issue on its timeline, on the event bus and, when
// a person made it, on its way to the tracker.
func (o *Orchestrator) issueCreated(ctx context.Context, stored *model.Issue) {
	event := map[string]any{
		"identifier": stored.Identifier, "title": stored.Title,
		"status": stored.Status, "source": stored.Source,
	}
	if stored.SourceTaskID != "" {
		event["task"] = stored.SourceTaskID
	}
	if stored.SourceTriggerID != "" {
		event["trigger"] = stored.SourceTriggerID
	}
	o.issueTimeline(ctx, stored.ID, "issue.created", event)
	o.publishIssue(events.IssueCreated, stored.ID)
	if stored.External == nil {
		// Only an issue the human filed is exported on creation; an agent's or
		// a trigger's waits for the human (accept, or an explicit push).
		o.noteIssueTracker(stored.ID, stored.Source == model.IssueSourceHuman)
	}
}

// UpdateIssue changes any of an issue's fields. A status change by PATCH is
// the human's: it may close, reopen or move the issue anywhere.
func (o *Orchestrator) UpdateIssue(ctx context.Context, projectID, ref string, in IssueInput) (*model.IssueDetail, error) {
	return o.UpdateIssueAs(ctx, Human, projectID, ref, in)
}

// UpdateIssueAs is UpdateIssue on behalf of c. An agent cannot close an
// issue, reopen a closed one or move one out of triage or deferred; the check reads the
// current status under the issue lock, so it cannot race another update.
func (o *Orchestrator) UpdateIssueAs(ctx context.Context, c Caller, projectID, ref string, in IssueInput) (*model.IssueDetail, error) {
	o.issueMu.Lock()
	cur, err := o.resolveIssue(ctx, projectID, ref)
	if err != nil {
		o.issueMu.Unlock()
		return nil, err
	}
	next := *cur
	now := time.Now().UTC()
	fields, err := o.applyIssueInput(ctx, &next, in, false, now)
	if err != nil {
		o.issueMu.Unlock()
		return nil, err
	}
	if err := authorizeIssueStatus(c, cur.Status, next.Status); err != nil {
		o.issueMu.Unlock()
		return nil, err
	}
	if len(fields) > 0 {
		next.UpdatedAt = now
		held, heldChanged, heldFields := trackerHeldAfter(c, cur, &next, fields)
		if heldChanged && c.Agent {
			// Recorded before the fields change, so a push that reads the
			// issue in between already sees the agent's value as held.
			if err := o.st.SetIssueTrackerHeld(ctx, next.ID, held); err != nil {
				o.issueMu.Unlock()
				return nil, err
			}
		}
		if _, err := o.st.UpdateIssue(ctx, next); err != nil {
			if heldChanged && c.Agent {
				_ = o.st.SetIssueTrackerHeld(ctx, next.ID, cur.TrackerHeld)
			}
			o.issueMu.Unlock()
			return nil, err
		}
		if heldChanged && !c.Agent {
			if err := o.st.SetIssueTrackerHeld(ctx, next.ID, held); err != nil {
				o.log.Warn("issue: clear held fields", "issue", next.ID, "err", err)
			}
		}
		if in.BlockedBy != nil {
			if err := o.st.SetIssueBlockers(ctx, next.ID, next.BlockedBy); err != nil {
				o.issueMu.Unlock()
				return nil, err
			}
		}
		event := map[string]any{"fields": fields}
		if c.Agent {
			event["by"] = c.actor()
			if len(heldFields) > 0 {
				event["held"] = heldFields
			}
		}
		o.issueTimeline(ctx, next.ID, "issue.updated", event)
		if next.Status != cur.Status {
			o.issueTimeline(ctx, next.ID, "issue.status", map[string]any{
				"from": cur.Status, "to": next.Status, "by": c.actor(),
			})
		}
		o.publishIssue(events.IssueUpdated, next.ID)
		o.noteIssueTracker(next.ID, false)
	}
	o.issueMu.Unlock()
	if !c.Agent && next.Status == model.IssueDone && cur.Status != model.IssueDone {
		o.closeSubIssues(ctx, c, next.ProjectID, next.ID)
	}
	return o.GetIssue(ctx, "", next.ID)
}

// DeleteIssue removes an issue. Its tasks keep their history with the link
// cleared, its sub-issues become top-level and its blocker links go.
func (o *Orchestrator) DeleteIssue(ctx context.Context, projectID, ref string) (string, error) {
	o.issueMu.Lock()
	defer o.issueMu.Unlock()
	iss, err := o.resolveIssue(ctx, projectID, ref)
	if err != nil {
		return "", err
	}
	if err := o.st.DeleteIssue(ctx, iss.ID); err != nil {
		return "", err
	}
	o.issueDeleted(ctx, iss.ID, iss.Identifier, iss.Title)
	return iss.ID, nil
}

// issueDeleted records and announces a deletion.
func (o *Orchestrator) issueDeleted(ctx context.Context, id, identifier, title string) {
	o.issueTimeline(ctx, id, "issue.deleted", map[string]any{"identifier": identifier, "title": title})
	o.publishIssue(events.IssueDeleted, id)
}

// MoveIssue re-ranks an issue directly before or after a neighbour and can
// change its status in the same call. With neither neighbour it goes first
// in the target status.
func (o *Orchestrator) MoveIssue(ctx context.Context, projectID, ref string, in IssueMoveInput) (*model.IssueDetail, error) {
	return o.MoveIssueAs(ctx, Human, projectID, ref, in)
}

// MoveIssueAs is MoveIssue on behalf of c, with UpdateIssueAs's limits on a
// status change.
func (o *Orchestrator) MoveIssueAs(ctx context.Context, c Caller, projectID, ref string, in IssueMoveInput) (*model.IssueDetail, error) {
	o.issueMu.Lock()
	cur, err := o.resolveIssue(ctx, projectID, ref)
	if err != nil {
		o.issueMu.Unlock()
		return nil, err
	}
	next := *cur
	now := time.Now().UTC()
	if in.Status != nil {
		if !in.Status.Valid() {
			o.issueMu.Unlock()
			return nil, fmt.Errorf("%w: unknown issue status %q", ErrInvalid, *in.Status)
		}
		if err := authorizeIssueStatus(c, cur.Status, *in.Status); err != nil {
			o.issueMu.Unlock()
			return nil, err
		}
		setIssueStatus(&next, *in.Status, now)
	}
	var before, after *model.Issue
	if strings.TrimSpace(in.BeforeID) != "" {
		if before, err = o.resolveIssue(ctx, cur.ProjectID, in.BeforeID); err != nil {
			o.issueMu.Unlock()
			return nil, err
		}
	} else if strings.TrimSpace(in.AfterID) != "" {
		if after, err = o.resolveIssue(ctx, cur.ProjectID, in.AfterID); err != nil {
			o.issueMu.Unlock()
			return nil, err
		}
	}
	if (before != nil && before.ID == cur.ID) || (after != nil && after.ID == cur.ID) {
		o.issueMu.Unlock()
		return nil, fmt.Errorf("%w: an issue cannot move next to itself", ErrInvalid)
	}
	order, err := o.issueRank(ctx, cur.ProjectID, cur.ID, next.Status, before, after)
	if err != nil {
		o.issueMu.Unlock()
		return nil, err
	}
	if !math.IsNaN(order) {
		next.SortOrder = order
	}
	if next.SortOrder != cur.SortOrder || next.Status != cur.Status {
		next.UpdatedAt = now
		if _, err := o.st.UpdateIssue(ctx, next); err != nil {
			o.issueMu.Unlock()
			return nil, err
		}
		if next.Status != cur.Status {
			o.issueTimeline(ctx, next.ID, "issue.status", map[string]any{
				"from": cur.Status, "to": next.Status, "by": c.actor(),
			})
			o.noteIssueTracker(next.ID, false)
		}
		o.publishIssue(events.IssueUpdated, next.ID)
	}
	o.issueMu.Unlock()
	if !c.Agent && next.Status == model.IssueDone && cur.Status != model.IssueDone {
		o.closeSubIssues(ctx, c, next.ProjectID, next.ID)
	}
	return o.GetIssue(ctx, "", next.ID)
}

// issueRank computes the sort order that puts issue id before `before`,
// after `after`, or first among the project's issues in status. NaN means
// keep the current order (nothing else is in that status). A gap too small
// to split renumbers the project once.
func (o *Orchestrator) issueRank(ctx context.Context, projectID, id string, status model.IssueStatus, before, after *model.Issue) (float64, error) {
	for attempt := 0; attempt < 2; attempt++ {
		refs, err := o.st.ProjectIssueRefs(ctx, projectID)
		if err != nil {
			return 0, err
		}
		others := make([]store.IssueRefRow, 0, len(refs))
		for _, r := range refs {
			if r.ID != id {
				others = append(others, r)
			}
		}
		var lo, hi float64
		var haveLo, haveHi bool
		switch {
		case before != nil:
			for i, r := range others {
				if r.ID == before.ID {
					hi, haveHi = r.SortOrder, true
					if i > 0 {
						lo, haveLo = others[i-1].SortOrder, true
					}
					break
				}
			}
		case after != nil:
			for i, r := range others {
				if r.ID == after.ID {
					lo, haveLo = r.SortOrder, true
					if i+1 < len(others) {
						hi, haveHi = others[i+1].SortOrder, true
					}
					break
				}
			}
		default:
			for _, r := range others {
				if r.Status == status {
					hi, haveHi = r.SortOrder, true
					break
				}
			}
			if !haveHi {
				return math.NaN(), nil
			}
		}
		switch {
		case haveLo && haveHi:
			if hi-lo > issueRankGap {
				return lo + (hi-lo)/2, nil
			}
		case haveHi:
			return hi - 1, nil
		case haveLo:
			return lo + 1, nil
		default:
			return math.NaN(), nil
		}
		if attempt == 0 {
			if err := o.st.RenumberIssueRanks(ctx, projectID); err != nil {
				return 0, err
			}
		}
	}
	return math.NaN(), nil
}

// AcceptIssue moves a triage or deferred issue into the backlog or todo.
func (o *Orchestrator) AcceptIssue(ctx context.Context, projectID, ref string, to model.IssueStatus) (*model.IssueDetail, error) {
	if to == "" {
		to = model.IssueBacklog
	}
	if to != model.IssueBacklog && to != model.IssueTodo {
		return nil, fmt.Errorf("%w: accept moves an issue to backlog or todo", ErrInvalid)
	}
	return o.leaveParked(ctx, projectID, ref, to, "issue.accepted")
}

// DismissIssue cancels a triage or deferred issue.
func (o *Orchestrator) DismissIssue(ctx context.Context, projectID, ref string) (*model.IssueDetail, error) {
	return o.leaveParked(ctx, projectID, ref, model.IssueCancelled, "issue.dismissed")
}

func (o *Orchestrator) leaveParked(ctx context.Context, projectID, ref string, to model.IssueStatus, typ string) (*model.IssueDetail, error) {
	o.issueMu.Lock()
	cur, err := o.resolveIssue(ctx, projectID, ref)
	if err != nil {
		o.issueMu.Unlock()
		return nil, err
	}
	if !cur.Status.Parked() {
		o.issueMu.Unlock()
		return nil, conflict("issue %s is %s, not in triage or deferred", cur.Identifier, cur.Status)
	}
	next := *cur
	now := time.Now().UTC()
	setIssueStatus(&next, to, now)
	next.UpdatedAt = now
	if _, err := o.st.UpdateIssue(ctx, next); err != nil {
		o.issueMu.Unlock()
		return nil, err
	}
	o.issueTimeline(ctx, next.ID, typ, map[string]any{"to": to})
	o.issueTimeline(ctx, next.ID, "issue.status", map[string]any{
		"from": cur.Status, "to": to, "by": "human",
	})
	o.publishIssue(events.IssueUpdated, next.ID)
	// Accepting is the human filing it: an accepted issue may be exported,
	// agent edits made in triage included.
	if len(cur.TrackerHeld) > 0 && to != model.IssueCancelled {
		if err := o.st.SetIssueTrackerHeld(ctx, next.ID, nil); err != nil {
			o.log.Warn("issue: release held fields", "issue", next.ID, "err", err)
		}
	}
	o.noteIssueTracker(next.ID, to != model.IssueCancelled)
	o.issueMu.Unlock()
	return o.GetIssue(ctx, "", next.ID)
}

// StartIssue turns an issue into a task through the normal CreateTask path.
// The prompt defaults to the description (or the title) and the title to the
// issue's. A closed, triage or deferred issue is reopened to in_progress.
func (o *Orchestrator) StartIssue(ctx context.Context, projectID, ref string, in CreateTaskInput) (*IssueStartResult, error) {
	return o.StartIssueAs(ctx, Human, projectID, ref, in)
}

// StartIssueAs is StartIssue on behalf of c. An agent cannot start a closed,
// triage or deferred issue, since the start would reopen or accept it. The status is
// checked again under the issue lock before the issue moves.
func (o *Orchestrator) StartIssueAs(ctx context.Context, c Caller, projectID, ref string, in CreateTaskInput) (*IssueStartResult, error) {
	iss, err := o.resolveIssue(ctx, projectID, ref)
	if err != nil {
		return nil, err
	}
	if err := authorizeIssueStart(c, iss); err != nil {
		return nil, err
	}
	in.ProjectID = iss.ProjectID
	in.IssueID = iss.ID
	in.issueStart = true
	if strings.TrimSpace(in.Prompt) == "" && strings.TrimSpace(in.TemplateID) == "" {
		in.Prompt = strings.TrimSpace(iss.Description)
		if in.Prompt == "" {
			in.Prompt = iss.Title
		}
	}
	if strings.TrimSpace(in.Title) == "" {
		in.Title = iss.Title
	}
	task, err := o.CreateTaskAs(ctx, c, in)
	if err != nil {
		return nil, err
	}

	o.issueMu.Lock()
	cur, err := o.st.GetIssue(ctx, iss.ID)
	if err == nil && cur.Status != model.IssueInProgress && authorizeIssueStatus(c, cur.Status, model.IssueInProgress) == nil {
		next := *cur
		now := time.Now().UTC()
		setIssueStatus(&next, model.IssueInProgress, now)
		next.UpdatedAt = now
		if _, err := o.st.UpdateIssue(ctx, next); err != nil {
			o.log.Warn("issue: start status", "issue", iss.ID, "err", err)
		} else {
			o.issueTimeline(ctx, iss.ID, "issue.status", map[string]any{
				"from": cur.Status, "to": next.Status, "by": c.actor(), "task": task.ID,
			})
			o.noteIssueTracker(iss.ID, false)
		}
	}
	o.issueMu.Unlock()
	o.publishIssue(events.IssueUpdated, iss.ID)

	detail, err := o.GetIssue(ctx, "", iss.ID)
	if err != nil {
		return nil, err
	}
	if fresh, err := o.GetTask(ctx, task.ID); err == nil {
		task = fresh
	}
	return &IssueStartResult{Issue: detail, Task: task}, nil
}

// LinkIssueTask attaches an existing task of the project. A task belongs to
// at most one issue, so linking moves it.
func (o *Orchestrator) LinkIssueTask(ctx context.Context, projectID, ref, taskID string) (*model.IssueDetail, error) {
	return o.LinkIssueTaskAs(ctx, Human, projectID, ref, taskID)
}

// LinkIssueTaskAs is LinkIssueTask on behalf of c. An agent cannot link a
// task to a triage or deferred issue: that would put work on an issue the human has not
// accepted.
func (o *Orchestrator) LinkIssueTaskAs(ctx context.Context, c Caller, projectID, ref, taskID string) (*model.IssueDetail, error) {
	iss, err := o.resolveIssue(ctx, projectID, ref)
	if err != nil {
		return nil, err
	}
	if err := authorizeIssueLink(c, iss); err != nil {
		return nil, err
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, fmt.Errorf("%w: task_id is required", ErrInvalid)
	}
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: task %s not found", ErrInvalid, taskID)
	}
	if task.ProjectID != iss.ProjectID {
		return nil, fmt.Errorf("%w: task %s belongs to another project", ErrInvalid, taskID)
	}
	// A bake-off's contenders share one issue: linking one links them all.
	tasks := o.withBakeOffRivals(ctx, *task)
	linked := false
	for _, t := range tasks {
		if t.IssueID == iss.ID {
			continue
		}
		if err := o.st.SetTaskIssue(ctx, t.ID, iss.ID); err != nil {
			return nil, err
		}
		linked = true
		if t.IssueID != "" {
			o.issueTimeline(ctx, t.IssueID, "issue.task_unlinked", map[string]any{
				"task": t.ID, "moved_to": iss.ID,
			})
			o.publishIssue(events.IssueUpdated, t.IssueID)
		}
		o.issueTimeline(ctx, iss.ID, "issue.task_linked", map[string]any{"task": t.ID, "title": t.Title})
		o.timeline(ctx, t.ID, "", "task.issue", map[string]any{"issue": iss.ID, "identifier": iss.Identifier})
		o.publish(events.TaskUpdated, t.ID, "", 0)
		o.syncIssueStatusAs(ctx, c, iss.ID, t.ID)
	}
	if !linked {
		return o.issueDetail(ctx, iss)
	}
	o.setBakeOffIssue(ctx, *task, iss.ID)
	o.publishIssue(events.IssueUpdated, iss.ID)
	return o.GetIssue(ctx, "", iss.ID)
}

// UnlinkIssueTask detaches a task from the issue. The issue keeps its status.
func (o *Orchestrator) UnlinkIssueTask(ctx context.Context, projectID, ref, taskID string) (*model.IssueDetail, error) {
	iss, err := o.resolveIssue(ctx, projectID, ref)
	if err != nil {
		return nil, err
	}
	task, err := o.st.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil || task == nil || task.IssueID != iss.ID {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: task %s is not linked to %s", ErrNotFound, taskID, iss.Identifier)
	}
	// A bake-off's contenders share one issue: unlinking one unlinks them all.
	for _, t := range o.withBakeOffRivals(ctx, *task) {
		if t.IssueID != iss.ID {
			continue
		}
		if err := o.st.SetTaskIssue(ctx, t.ID, ""); err != nil {
			return nil, err
		}
		o.issueTimeline(ctx, iss.ID, "issue.task_unlinked", map[string]any{"task": t.ID})
		o.timeline(ctx, t.ID, "", "task.issue", map[string]any{"issue": "", "previous": iss.ID})
		o.publish(events.TaskUpdated, t.ID, "", 0)
	}
	o.setBakeOffIssue(ctx, *task, "")
	o.publishIssue(events.IssueUpdated, iss.ID)
	return o.GetIssue(ctx, "", iss.ID)
}

// --- saved views -------------------------------------------------------------

// ListIssueViews returns the project's saved views by name.
func (o *Orchestrator) ListIssueViews(ctx context.Context, projectID string) ([]model.IssueView, error) {
	project, err := o.issueProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return o.st.ListIssueViews(ctx, project.ID)
}

// CreateIssueView stores a saved view.
func (o *Orchestrator) CreateIssueView(ctx context.Context, projectID string, in IssueViewInput) (*model.IssueView, error) {
	project, err := o.issueProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	v := model.IssueView{ProjectID: project.ID, Layout: "list", GroupBy: "status"}
	if in.Name == nil {
		return nil, fmt.Errorf("%w: name is required", ErrInvalid)
	}
	if err := applyIssueViewInput(&v, in); err != nil {
		return nil, err
	}
	return o.st.CreateIssueView(ctx, v)
}

// UpdateIssueView changes a saved view.
func (o *Orchestrator) UpdateIssueView(ctx context.Context, projectID, id string, in IssueViewInput) (*model.IssueView, error) {
	v, err := o.issueView(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	if err := applyIssueViewInput(v, in); err != nil {
		return nil, err
	}
	return o.st.UpdateIssueView(ctx, *v)
}

// DeleteIssueView removes a saved view.
func (o *Orchestrator) DeleteIssueView(ctx context.Context, projectID, id string) error {
	v, err := o.issueView(ctx, projectID, id)
	if err != nil {
		return err
	}
	return o.st.DeleteIssueView(ctx, v.ID)
}

func (o *Orchestrator) issueView(ctx context.Context, projectID, id string) (*model.IssueView, error) {
	v, err := o.st.GetIssueView(ctx, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	if projectID = strings.TrimSpace(projectID); projectID != "" && v.ProjectID != projectID {
		return nil, fmt.Errorf("%w: issue view %s", ErrNotFound, id)
	}
	return v, nil
}

func applyIssueViewInput(v *model.IssueView, in IssueViewInput) error {
	if in.Name != nil {
		name := strings.Join(strings.Fields(*in.Name), " ")
		if name == "" || utf8.RuneCountInString(name) > maxIssueViewNameRunes {
			return fmt.Errorf("%w: a view name is 1-%d characters", ErrInvalid, maxIssueViewNameRunes)
		}
		v.Name = name
	}
	if in.Layout != nil {
		switch *in.Layout {
		case "list", "board":
			v.Layout = *in.Layout
		default:
			return fmt.Errorf("%w: layout must be list or board", ErrInvalid)
		}
	}
	if in.GroupBy != nil {
		switch *in.GroupBy {
		case "status", "priority", "assignee", "label", "none":
			v.GroupBy = *in.GroupBy
		default:
			return fmt.Errorf("%w: group_by must be status, priority, assignee, label or none", ErrInvalid)
		}
	}
	if in.Filters != nil {
		f := *in.Filters
		for _, st := range f.Statuses {
			if !st.Valid() {
				return fmt.Errorf("%w: unknown issue status %q", ErrInvalid, st)
			}
		}
		for _, p := range f.Priorities {
			if p < model.PriorityNone || p > model.PriorityLow {
				return fmt.Errorf("%w: priority must be 0-4", ErrInvalid)
			}
		}
		f.Labels = issuespkg.NormalizeLabels(f.Labels)
		f.Query = strings.TrimSpace(f.Query)
		v.Filters = f
	}
	return nil
}

// --- the issue follows its tasks ----------------------------------------------

// noteTaskChanged marks a task whose issue may need to follow it. publish
// calls it for task.created and task.updated, often under o.mu, so it only
// records the id and nudges the loop.
func (o *Orchestrator) noteTaskChanged(taskID string) {
	if taskID == "" {
		return
	}
	o.issueSyncMu.Lock()
	if o.issueDirty == nil {
		o.issueDirty = make(map[string]struct{})
	}
	o.issueDirty[taskID] = struct{}{}
	o.issueSyncMu.Unlock()
	select {
	case o.issueKick <- struct{}{}:
	default:
	}
}

// startIssueLoop runs the follow loop from construction until Close.
func (o *Orchestrator) startIssueLoop() {
	o.issueOnce.Do(func() {
		go func() {
			for {
				select {
				case <-o.schedCtx.Done():
					return
				case <-o.issueKick:
					o.SyncIssues(o.schedCtx)
				}
			}
		}()
	})
}

// SyncIssues brings every issue whose tasks changed since the last call in
// line with them. The loop calls it; tests call it to drain synchronously,
// which holds because a call first waits for one the loop has in flight.
func (o *Orchestrator) SyncIssues(ctx context.Context) {
	o.issueSyncRun.Lock()
	defer o.issueSyncRun.Unlock()
	o.issueSyncMu.Lock()
	dirty := o.issueDirty
	o.issueDirty = nil
	o.issueSyncMu.Unlock()
	for taskID := range dirty {
		if ctx.Err() != nil {
			return
		}
		task, err := o.st.GetTask(ctx, taskID)
		if err != nil || task == nil || task.IssueID == "" {
			continue
		}
		o.syncIssueStatus(ctx, task.IssueID, task.ID)
		if task.Status == model.TaskDone {
			o.recordIssueFix(ctx, *task)
		}
		// The aggregates (task counts, latest task) moved even when the
		// status did not.
		o.publishIssue(events.IssueUpdated, task.IssueID)
	}
}

// followStatus is where an issue's tasks put it: any live task makes it
// in_progress, otherwise any task in review makes it in_review. "" means the
// tasks do not move it.
func followStatus(tasks []store.IssueTaskRow) model.IssueStatus {
	review := false
	for _, t := range tasks {
		switch t.Summary.Status {
		case model.TaskQueued, model.TaskStarting, model.TaskRunning, model.TaskNeedsInput, model.TaskWaiting:
			return model.IssueInProgress
		case model.TaskReview:
			review = true
		}
	}
	if review {
		return model.IssueInReview
	}
	return ""
}

// syncIssueStatus applies followStatus to one issue after task activity. A
// closed issue is never moved by task activity; only the human reopens it. A
// triage or deferred issue is not moved either: it waits for the human's accept, and no
// task's progress, an agent's included, is one.
func (o *Orchestrator) syncIssueStatus(ctx context.Context, issueID, causeTaskID string) {
	o.followIssueTasks(ctx, issueID, causeTaskID, false)
}

// syncIssueStatusAs is syncIssueStatus right after c filed a task under the
// issue (a create or a link). The human doing so accepts a parked issue, as
// the human's start does; an agent never does.
func (o *Orchestrator) syncIssueStatusAs(ctx context.Context, c Caller, issueID, causeTaskID string) {
	o.followIssueTasks(ctx, issueID, causeTaskID, !c.Agent)
}

func (o *Orchestrator) followIssueTasks(ctx context.Context, issueID, causeTaskID string, leaveParked bool) {
	o.issueMu.Lock()
	defer o.issueMu.Unlock()
	iss, err := o.st.GetIssue(ctx, issueID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			o.log.Debug("issue sync: load", "issue", issueID, "err", err)
		}
		return
	}
	if iss.Status.Closed() || (iss.Status.Parked() && !leaveParked) {
		return
	}
	rows, err := o.st.IssueTaskRows(ctx, "", issueID)
	if err != nil {
		o.log.Debug("issue sync: tasks", "issue", issueID, "err", err)
		return
	}
	to := followStatus(rows)
	if to == "" || to == iss.Status {
		return
	}
	from := iss.Status
	now := time.Now().UTC()
	setIssueStatus(iss, to, now)
	iss.UpdatedAt = now
	if _, err := o.st.UpdateIssue(ctx, *iss); err != nil {
		o.log.Warn("issue sync: update", "issue", issueID, "err", err)
		return
	}
	o.issueTimeline(ctx, issueID, "issue.status", map[string]any{
		"from": from, "to": to, "by": "task", "task": causeTaskID,
	})
	o.publishIssue(events.IssueUpdated, issueID)
	o.noteIssueTracker(issueID, false)
}

// --- agent proposals -----------------------------------------------------------

var (
	msgIssueBlockUnread = i18n.Define("server.status.issueBlockUnread",
		"An issue block was ignored. Use four backticks, a title: line of 3-200 characters and, optionally, a line with only --- before the description.",
		"Status line in a task's conversation, for the agent's block that could not be read. title: and --- are what the agent types: keep them.")
	msgIssuesNoProject = i18n.Define("server.status.issuesNoProject",
		"Issue blocks are ignored: this task has no project.",
		"Status line in a task's conversation.")
	msgIssueFiled = i18n.Define("server.status.issueFiled",
		"Filed {issue} in triage.",
		"Status line in a task's conversation. {issue} is the issue's id and title (ABC-42 Fix the login); triage is the issue status.")
	msgIssuesFiled = i18n.Define("server.status.issuesFiled",
		"Filed {count, plural, one {# issue} other {# issues}} in triage: {issues}.",
		"Status line in a task's conversation. {issues} lists each issue's id and title, separated by semicolons; triage is the issue status.")
	msgIssueBlocksDropped = i18n.Define("server.status.issueBlocksDropped",
		"{count, plural, one {# issue block} other {# issue blocks}} ignored: invalid or over the limit of {max} per reply.",
		"Status line in a task's conversation. {max} is a number.")
	msgIssueParentNotFound = i18n.Define("server.status.issueParentNotFound",
		`Not filed as written: "{title}": parent {parent} not found, filed without one.`,
		"Status line in a task's conversation. {title} is the issue's title; {parent} the issue id the agent named as its parent.")
	msgIssueNotFiled = i18n.Define("server.status.issueNotFiled",
		`Not filed as written: "{title}": {error}.`,
		"Status line in a task's conversation. {title} is the issue's title; {error} says why, in English.")
)

// captureIssues files the delta-agent:issue blocks of one agent reply as triage
// issues of the task's project. The same title and description from the same
// task files nothing twice, so re-reading a transcript is safe.
func (o *Orchestrator) captureIssues(ctx context.Context, taskID, runID, content string) {
	_, res := issuespkg.Extract(content)
	if len(res.Proposals) == 0 {
		if res.Dropped > 0 {
			o.appendRunStatus(ctx, taskID, runID, msgIssueBlockUnread, nil)
		}
		return
	}
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil {
		if err != nil {
			o.log.Debug("issues: load task", "task", taskID, "err", err)
		}
		return
	}
	if task.ProjectID == "" {
		o.appendRunStatus(ctx, taskID, runID, msgIssuesNoProject, nil)
		return
	}
	var filed []string
	var problems []statusLine
	for _, p := range res.Proposals {
		parentID := ""
		if p.Parent != "" {
			parent, err := o.resolveIssue(ctx, task.ProjectID, p.Parent)
			if err != nil {
				problems = append(problems, sayStatus(msgIssueParentNotFound, i18n.Args{"title": p.Title, "parent": p.Parent}))
			} else {
				parentID = parent.ID
			}
		}
		title, description, priority, labels := p.Title, p.Description, p.Priority, p.Labels
		status := model.IssueTriage
		iss, created, err := o.createIssue(ctx, task.ProjectID, IssueInput{
			Title: &title, Description: &description, Status: &status,
			Priority: &priority, Labels: &labels, ParentID: &parentID,
			SourceTaskID: task.ID, source: model.IssueSourceAgent,
			fingerprint: p.Fingerprint(),
		})
		if err != nil {
			problems = append(problems, sayStatus(msgIssueNotFiled, i18n.Args{"title": p.Title, "error": err}))
			continue
		}
		if !created {
			continue
		}
		o.timeline(ctx, task.ID, runID, "issue.proposed", map[string]any{
			"issue": iss.ID, "identifier": iss.Identifier, "title": iss.Title,
		})
		filed = append(filed, iss.Identifier+" "+oneLineClip(iss.Title, 80))
	}
	// One line each for what was filed, what was dropped and each problem,
	// so each is a whole sentence in any language.
	switch len(filed) {
	case 0:
	case 1:
		o.appendRunStatus(ctx, taskID, runID, msgIssueFiled, i18n.Args{"issue": filed[0]})
	default:
		o.appendRunStatus(ctx, taskID, runID, msgIssuesFiled, i18n.Args{"count": len(filed), "issues": strings.Join(filed, "; ")})
	}
	if res.Dropped > 0 {
		o.appendRunStatus(ctx, taskID, runID, msgIssueBlocksDropped, i18n.Args{"count": res.Dropped, "max": issuespkg.MaxPerMessage})
	}
	for _, line := range problems {
		o.appendStatusLine(ctx, taskID, runID, line)
	}
}

// --- context -------------------------------------------------------------------

// workTrackingSection is the "## Work tracking" block: the issue a task works
// on, and how to file work it should not do now. Archiving the work-tracking
// skill opts the project out.
func (o *Orchestrator) workTrackingSection(ctx context.Context, projectID, issueID string) (string, error) {
	if strings.TrimSpace(projectID) == "" {
		return "", nil
	}
	skill, err := o.st.GetSkillByBuiltinKey(ctx, projectID, workTrackingSkillKey)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	if skill.Archived {
		return "", nil
	}
	var b strings.Builder
	b.WriteString("## Work tracking\n")
	if issueID != "" {
		if iss, err := o.st.GetIssue(ctx, issueID); err == nil {
			fmt.Fprintf(&b, "This task works on issue %s %q (%s", iss.Identifier, oneLineClip(iss.Title, 120), iss.Status)
			if iss.Priority != model.PriorityNone {
				fmt.Fprintf(&b, ", %s priority", issuePriorityName(iss.Priority))
			}
			b.WriteString("). The issue follows this task; only the human closes it.\n")
			b.WriteString("When the human marks this task done, your final reply is added to the issue\n")
			b.WriteString("as its fix description: end with what was wrong, what changed and how it was verified.\n")
		}
	}
	b.WriteString("Work you find but should not do in this task belongs in the project backlog.\n")
	b.WriteString("First check that no open issue already covers it (GET /api/issues with\n")
	b.WriteString("status=triage,deferred,backlog,todo,in_progress,in_review and q=<one short\n")
	b.WriteString("term>, a few terms); if one does, name it in your reply instead of filing. Otherwise end\n")
	b.WriteString("your reply with a delta-agent:issue block (four backticks; title:, optional\n")
	b.WriteString("priority:, labels:, parent:, then a line with only --- and a description);\n")
	b.WriteString("Delta Agent files it in triage. Read " + workTrackingGuidePath() + "\n")
	b.WriteString("before filing, grooming or starting issues through the API.")
	return b.String(), nil
}

// --- helpers -------------------------------------------------------------------

// issueProject resolves the project an issue route works in. Issues always
// belong to a project.
func (o *Orchestrator) issueProject(ctx context.Context, projectID string) (*model.Project, error) {
	id := strings.TrimSpace(projectID)
	if id == "" {
		return nil, fmt.Errorf("%w: issues belong to a project: send project_id or X-Platform-Project", ErrInvalid)
	}
	return o.getProject(ctx, id)
}

// resolveIssue finds an issue by its iss_ id or by its identifier ("ABC-42",
// "#42", "42") in the project. An id outside the given project is not found.
func (o *Orchestrator) resolveIssue(ctx context.Context, projectID, ref string) (*model.Issue, error) {
	ref = strings.TrimSpace(ref)
	projectID = strings.TrimSpace(projectID)
	if ref == "" {
		return nil, fmt.Errorf("%w: an issue id is required", ErrInvalid)
	}
	if strings.HasPrefix(ref, "iss_") {
		iss, err := o.st.GetIssue(ctx, ref)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: issue %s", ErrNotFound, ref)
			}
			return nil, err
		}
		if projectID != "" && iss.ProjectID != projectID {
			return nil, fmt.Errorf("%w: issue %s", ErrNotFound, ref)
		}
		return iss, nil
	}
	if projectID == "" {
		return nil, fmt.Errorf("%w: issue %s: an identifier needs a project", ErrInvalid, ref)
	}
	prefix, number, ok := splitIssueIdentifier(ref)
	if !ok {
		return nil, fmt.Errorf("%w: issue %s", ErrNotFound, ref)
	}
	if prefix != "" {
		row, found, err := o.st.GetIssueProject(ctx, projectID)
		if err != nil {
			return nil, err
		}
		if !found || !strings.EqualFold(prefix, row.Prefix) {
			return nil, fmt.Errorf("%w: issue %s", ErrNotFound, ref)
		}
	}
	iss, err := o.st.GetIssueByNumber(ctx, projectID, number)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: issue %s", ErrNotFound, ref)
		}
		return nil, err
	}
	return iss, nil
}

// splitIssueIdentifier reads "ABC-42" as ("ABC", 42) and "#42" or "42" as
// ("", 42).
func splitIssueIdentifier(ref string) (string, int, bool) {
	prefix, num := "", strings.TrimPrefix(ref, "#")
	if i := strings.LastIndexByte(ref, '-'); i >= 0 {
		prefix, num = ref[:i], ref[i+1:]
		if !issuePrefixRE.MatchString(prefix) {
			return "", 0, false
		}
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return prefix, n, true
}

// applyIssueInput validates the present members of in and writes them to
// iss. It returns the names of the fields that changed. creating applies
// defaults; the caller holds o.issueMu.
//
// Title and description are masked (redact.go) before they are checked and
// stored, whoever writes them, so a secret value or a credential never
// reaches the backlog, its exports or the tracker it mirrors to.
func (o *Orchestrator) applyIssueInput(ctx context.Context, iss *model.Issue, in IssueInput, creating bool, now time.Time) ([]string, error) {
	var fields []string
	var masker *secretMasker
	if in.Title != nil || in.Description != nil {
		var err error
		if masker, err = o.maskerForWrite(ctx, iss.ProjectID); err != nil {
			return nil, err
		}
	}
	if in.Title != nil {
		title := strings.Join(strings.Fields(masker.Mask(*in.Title)), " ")
		if title == "" {
			return nil, fmt.Errorf("%w: title is required", ErrInvalid)
		}
		if utf8.RuneCountInString(title) > maxIssueTitleRunes {
			return nil, fmt.Errorf("%w: title is longer than %d characters", ErrInvalid, maxIssueTitleRunes)
		}
		if title != iss.Title {
			iss.Title = title
			fields = append(fields, "title")
		}
	}
	if in.Description != nil {
		description := strings.TrimSpace(masker.Mask(*in.Description))
		if len(description) > maxIssueDescriptionBytes {
			return nil, fmt.Errorf("%w: description is larger than %d KiB", ErrInvalid, maxIssueDescriptionBytes>>10)
		}
		if description != iss.Description {
			iss.Description = description
			fields = append(fields, "description")
		}
	}
	if in.Status != nil {
		if !in.Status.Valid() {
			return nil, fmt.Errorf("%w: unknown issue status %q", ErrInvalid, *in.Status)
		}
		if *in.Status != iss.Status || creating {
			setIssueStatus(iss, *in.Status, now)
			fields = append(fields, "status")
		}
	} else if creating {
		setIssueStatus(iss, iss.Status, now)
	}
	if in.Priority != nil {
		if *in.Priority < model.PriorityNone || *in.Priority > model.PriorityLow {
			return nil, fmt.Errorf("%w: priority must be 0-4", ErrInvalid)
		}
		if *in.Priority != iss.Priority {
			iss.Priority = *in.Priority
			fields = append(fields, "priority")
		}
	}
	if in.Labels != nil {
		labels, err := cleanIssueLabels(*in.Labels)
		if err != nil {
			return nil, err
		}
		if !equalStrings(labels, iss.Labels) {
			iss.Labels = labels
			fields = append(fields, "labels")
		}
	}
	if iss.Labels == nil {
		iss.Labels = []string{}
	}
	if in.Assignee != nil {
		assignee := resolveAssigneeMe(ctx, strings.TrimSpace(*in.Assignee))
		if assignee != iss.Assignee {
			if err := o.checkIssueAssignee(ctx, iss.ProjectID, assignee); err != nil {
				return nil, err
			}
			iss.Assignee = assignee
			fields = append(fields, "assignee")
		}
	}
	if in.ParentID != nil {
		parentID := ""
		if ref := strings.TrimSpace(*in.ParentID); ref != "" {
			parent, err := o.resolveIssue(ctx, iss.ProjectID, ref)
			if err != nil {
				return nil, fmt.Errorf("%w: parent %s is not an issue of this project", ErrInvalid, ref)
			}
			if err := o.checkIssueParent(ctx, iss, parent); err != nil {
				return nil, err
			}
			parentID = parent.ID
		}
		if parentID != iss.ParentID {
			iss.ParentID = parentID
			fields = append(fields, "parent_id")
		}
	}
	if in.BlockedBy != nil {
		blockers, err := o.resolveIssueBlockers(ctx, iss, *in.BlockedBy)
		if err != nil {
			return nil, err
		}
		if !equalStrings(blockers, iss.BlockedBy) {
			iss.BlockedBy = blockers
			fields = append(fields, "blocked_by")
		}
	}
	return fields, nil
}

// setIssueStatus moves an issue and keeps its timestamps right: the first
// in_progress records started_at; done and cancelled record completed_at,
// anything else clears it.
func setIssueStatus(iss *model.Issue, to model.IssueStatus, now time.Time) {
	iss.Status = to
	if to == model.IssueInProgress && iss.StartedAt == nil {
		t := now
		iss.StartedAt = &t
	}
	if to.Closed() {
		if iss.CompletedAt == nil {
			t := now
			iss.CompletedAt = &t
		}
	} else {
		iss.CompletedAt = nil
	}
}

func (o *Orchestrator) checkIssueAssignee(ctx context.Context, projectID, assignee string) error {
	if assignee == model.AssigneeNone || assignee == model.AssigneeMe {
		return nil
	}
	if model.IsUserAssignee(assignee) {
		u, err := o.st.GetUser(ctx, assignee)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("%w: assignee %s is no user account", ErrInvalid, assignee)
			}
			return err
		}
		if u.Disabled() {
			return fmt.Errorf("%w: %s's account is disabled; assign someone whose account is on", ErrInvalid, u.Name())
		}
		return nil
	}
	if profile, err := o.st.GetProfile(ctx, assignee); err == nil && profile.ProjectID == projectID {
		return fmt.Errorf("%w: %s was a named agent, and named agents were archived; assign a person, or start the issue without one", ErrInvalid, strings.TrimSpace(profile.Name))
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return fmt.Errorf("%w: assignee must be \"\", \"me\" or a user", ErrInvalid)
}

// resolveAssigneeMe turns "me" into the signed-in person's own user id.
// Without accounts, for the operator token and for an agent "me"
// stays "me", the single operator of before.
func resolveAssigneeMe(ctx context.Context, assignee string) string {
	if assignee != model.AssigneeMe {
		return assignee
	}
	if id := createdByUser(ctx, Human); id != "" {
		return id
	}
	return assignee
}

// resolveAssigneesMe is resolveAssigneeMe over a filter, so a saved view of
// "assigned to me" lists each person's own issues.
func resolveAssigneesMe(ctx context.Context, assignees []string) []string {
	if len(assignees) == 0 {
		return assignees
	}
	out := make([]string, len(assignees))
	for i, a := range assignees {
		out[i] = resolveAssigneeMe(ctx, a)
	}
	return out
}

// checkIssueParent refuses a parent that is the issue itself or one of its
// descendants.
func (o *Orchestrator) checkIssueParent(ctx context.Context, iss *model.Issue, parent *model.Issue) error {
	if iss.ID == "" {
		return nil
	}
	if parent.ID == iss.ID {
		return fmt.Errorf("%w: an issue cannot be its own parent", ErrInvalid)
	}
	refs, err := o.st.ProjectIssueRefs(ctx, iss.ProjectID)
	if err != nil {
		return err
	}
	parentOf := make(map[string]string, len(refs))
	for _, r := range refs {
		parentOf[r.ID] = r.ParentID
	}
	for at, steps := parent.ID, 0; at != "" && steps <= len(refs); at, steps = parentOf[at], steps+1 {
		if at == iss.ID {
			return fmt.Errorf("%w: %s is a sub-issue of %s and cannot be its parent", ErrInvalid, parent.Identifier, iss.Identifier)
		}
	}
	return nil
}

// resolveIssueBlockers resolves the blockers in order, drops duplicates and
// refuses the issue itself and any blocker chain that loops back.
func (o *Orchestrator) resolveIssueBlockers(ctx context.Context, iss *model.Issue, refs []string) ([]string, error) {
	out := make([]string, 0, len(refs))
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		if strings.TrimSpace(ref) == "" {
			continue
		}
		blocker, err := o.resolveIssue(ctx, iss.ProjectID, ref)
		if err != nil {
			return nil, fmt.Errorf("%w: blocker %s is not an issue of this project", ErrInvalid, ref)
		}
		if blocker.ID == iss.ID {
			return nil, fmt.Errorf("%w: an issue cannot block itself", ErrInvalid)
		}
		if !seen[blocker.ID] {
			seen[blocker.ID] = true
			out = append(out, blocker.ID)
		}
	}
	if iss.ID == "" || len(out) == 0 {
		return out, nil
	}
	graph, err := o.st.ProjectBlockers(ctx, iss.ProjectID)
	if err != nil {
		return nil, err
	}
	graph[iss.ID] = out
	// A loop exists when iss is reachable from one of its own blockers.
	visited := make(map[string]bool)
	stack := append([]string(nil), out...)
	for len(stack) > 0 {
		at := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if at == iss.ID {
			return nil, fmt.Errorf("%w: that blocker would make %s block itself", ErrInvalid, iss.Identifier)
		}
		if visited[at] {
			continue
		}
		visited[at] = true
		stack = append(stack, graph[at]...)
	}
	return out, nil
}

func cleanIssueLabels(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, label := range raw {
		label = strings.Join(strings.Fields(label), " ")
		if label == "" {
			continue
		}
		if utf8.RuneCountInString(label) > issuespkg.MaxLabelRunes {
			return nil, fmt.Errorf("%w: label %q is longer than %d characters", ErrInvalid, label, issuespkg.MaxLabelRunes)
		}
		key := strings.ToLower(label)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, label)
	}
	if len(out) > issuespkg.MaxLabels {
		return nil, fmt.Errorf("%w: at most %d labels", ErrInvalid, issuespkg.MaxLabels)
	}
	return out, nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// deriveIssuePrefix makes a project's default identifier prefix: the
// initials of a multi-word name ("paid clipping test" → PCT), or the first
// letter and the following consonants of one word ("storage" → STR).
func deriveIssuePrefix(name string) string {
	words := strings.FieldsFunc(strings.ToUpper(name), func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	})
	kept := words[:0]
	for _, w := range words {
		if w[0] >= 'A' && w[0] <= 'Z' {
			kept = append(kept, w)
		}
	}
	switch {
	case len(kept) == 0:
		return "ISS"
	case len(kept) >= 2:
		b := make([]byte, 0, 4)
		for _, w := range kept {
			if len(b) == 4 {
				break
			}
			b = append(b, w[0])
		}
		return string(b)
	}
	w := kept[0]
	b := []byte{w[0]}
	for i := 1; i < len(w) && len(b) < 3; i++ {
		if !strings.ContainsRune("AEIOU", rune(w[i])) {
			b = append(b, w[i])
		}
	}
	if len(b) < 2 {
		if len(w) < 2 {
			return "ISS"
		}
		return w[:min(3, len(w))]
	}
	return string(b)
}

func issuePriorityName(p int) string {
	switch p {
	case model.PriorityUrgent:
		return "urgent"
	case model.PriorityHigh:
		return "high"
	case model.PriorityMedium:
		return "medium"
	case model.PriorityLow:
		return "low"
	}
	return "no"
}

func (o *Orchestrator) issueTimeline(ctx context.Context, issueID, typ string, payload map[string]any) {
	if err := o.st.AppendEvent(ctx, model.TimelineEvent{
		IssueID: issueID, Type: typ, Payload: withActingAgent(ctx, payload), CreatedAt: time.Now().UTC(),
	}); err != nil {
		o.log.Warn("append issue event", "type", typ, "err", err)
	}
}

func (o *Orchestrator) publishIssue(t events.Type, issueID string) {
	o.bus.Publish(events.Event{Type: t, IssueID: issueID})
	o.kickPlanStarts()
}

// issueRefOf is the compact shape tasks embed.
func (o *Orchestrator) issueRef(ctx context.Context, issueID string) *model.IssueRef {
	if issueID == "" {
		return nil
	}
	iss, err := o.st.GetIssue(ctx, issueID)
	if err != nil {
		return nil
	}
	return &model.IssueRef{ID: iss.ID, Identifier: iss.Identifier, Title: iss.Title, Status: iss.Status, Priority: iss.Priority}
}

// issueRefs loads each referenced issue once for a task list.
func (o *Orchestrator) issueRefs(ctx context.Context, tasks []model.Task) map[string]*model.IssueRef {
	out := make(map[string]*model.IssueRef)
	for _, t := range tasks {
		if t.IssueID == "" {
			continue
		}
		if _, ok := out[t.IssueID]; ok {
			continue
		}
		out[t.IssueID] = o.issueRef(ctx, t.IssueID)
	}
	return out
}

// issueAggs holds the project-wide data list and detail aggregates need.
type issueAggs struct {
	refs     map[string]store.IssueRefRow
	children map[string][]store.IssueRefRow
	tasks    map[string][]store.IssueTaskRow
	counts   map[model.IssueStatus]int
	profiles map[string]*model.ProfileSummary
}

func (o *Orchestrator) issueAggregates(ctx context.Context, projectID string) (*issueAggs, error) {
	refs, err := o.st.ProjectIssueRefs(ctx, projectID)
	if err != nil {
		return nil, err
	}
	rows, err := o.st.IssueTaskRows(ctx, projectID, "")
	if err != nil {
		return nil, err
	}
	a := &issueAggs{
		refs:     make(map[string]store.IssueRefRow, len(refs)),
		children: make(map[string][]store.IssueRefRow),
		tasks:    make(map[string][]store.IssueTaskRow),
		counts:   make(map[model.IssueStatus]int, len(model.IssueStatuses)),
		profiles: make(map[string]*model.ProfileSummary),
	}
	for _, st := range model.IssueStatuses {
		a.counts[st] = 0
	}
	for _, r := range refs {
		a.refs[r.ID] = r
		a.counts[r.Status]++
		if r.ParentID != "" {
			a.children[r.ParentID] = append(a.children[r.ParentID], r)
		}
	}
	for _, r := range rows {
		a.tasks[r.IssueID] = append(a.tasks[r.IssueID], r)
	}
	return a, nil
}

func (a *issueAggs) profile(ctx context.Context, o *Orchestrator, id string) *model.ProfileSummary {
	if id == "" {
		return nil
	}
	if p, ok := a.profiles[id]; ok {
		return p
	}
	p := o.profileSummary(ctx, id)
	a.profiles[id] = p
	return p
}

func (a *issueAggs) summary(ctx context.Context, o *Orchestrator, r store.IssueTaskRow) model.IssueTaskSummary {
	s := r.Summary
	s.Profile = a.profile(ctx, o, r.ProfileID)
	return s
}

// fill sets an issue's task counts, latest task, sub-issue progress, open
// blockers and assignee profile.
func (a *issueAggs) fill(ctx context.Context, o *Orchestrator, iss *model.Issue) {
	var counts model.IssueTaskCounts
	rows := a.tasks[iss.ID]
	for _, r := range rows {
		counts.Total++
		switch r.Summary.Status {
		case model.TaskQueued, model.TaskStarting, model.TaskRunning, model.TaskWaiting:
			counts.Active++
		case model.TaskNeedsInput:
			counts.Active++
			counts.NeedsInput++
		case model.TaskReview:
			counts.Review++
		case model.TaskDone:
			counts.Done++
		case model.TaskFailed:
			counts.Failed++
		}
	}
	iss.Tasks = counts
	iss.LatestTask = nil
	if len(rows) > 0 {
		latest := a.summary(ctx, o, rows[0])
		iss.LatestTask = &latest
	}
	var children model.IssueChildCounts
	for _, c := range a.children[iss.ID] {
		children.Total++
		if c.Status.Closed() {
			children.Closed++
		}
	}
	iss.SubIssues = children
	iss.BlockedOpen = 0
	for _, id := range iss.BlockedBy {
		if r, ok := a.refs[id]; ok && !r.Status.Closed() {
			iss.BlockedOpen++
		}
	}
	iss.AssigneeProfile, iss.AssigneeUser = nil, nil
	switch {
	case iss.Assignee == model.AssigneeNone || iss.Assignee == model.AssigneeMe:
	case model.IsUserAssignee(iss.Assignee):
		iss.AssigneeUser = o.personRef(iss.Assignee)
	default:
		iss.AssigneeProfile = a.profile(ctx, o, iss.Assignee)
	}
}

func (a *issueAggs) ref(id string) (model.IssueRef, bool) {
	r, ok := a.refs[id]
	return r.IssueRef, ok
}

// issueDetail assembles everything an issue page shows.
func (o *Orchestrator) issueDetail(ctx context.Context, iss *model.Issue) (*model.IssueDetail, error) {
	a, err := o.issueAggregates(ctx, iss.ProjectID)
	if err != nil {
		return nil, err
	}
	a.fill(ctx, o, iss)
	d := &model.IssueDetail{
		Issue:           *iss,
		Children:        []model.IssueRef{},
		BlockedByIssues: []model.IssueRef{},
		Blocking:        []model.IssueRef{},
		TaskList:        []model.IssueTaskSummary{},
		Events:          []model.TimelineEvent{},
		Comments:        []model.IssueComment{},
	}
	if iss.ParentID != "" {
		if r, ok := a.ref(iss.ParentID); ok {
			d.Parent = &r
		}
	}
	for _, c := range a.children[iss.ID] {
		d.Children = append(d.Children, c.IssueRef)
	}
	for _, id := range iss.BlockedBy {
		if r, ok := a.ref(id); ok {
			d.BlockedByIssues = append(d.BlockedByIssues, r)
		}
	}
	blocking, err := o.st.IssueBlocking(ctx, iss.ID)
	if err != nil {
		return nil, err
	}
	for _, id := range blocking {
		if r, ok := a.ref(id); ok {
			d.Blocking = append(d.Blocking, r)
		}
	}
	for _, r := range a.tasks[iss.ID] {
		d.TaskList = append(d.TaskList, a.summary(ctx, o, r))
	}
	if iss.SourceTaskID != "" {
		if t, err := o.st.GetTask(ctx, iss.SourceTaskID); err == nil && t != nil {
			d.SourceTask = &model.IssueTaskSummary{
				ID: t.ID, Title: t.Title, Status: t.Status, AgentKind: t.AgentKind,
				ParentID: t.ParentID, SubtaskKey: t.SubtaskKey,
				Profile:   a.profile(ctx, o, t.ProfileID),
				CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
			}
		}
	}
	evs, err := o.st.ListIssueEvents(ctx, iss.ID, issueEventsLimit)
	if err != nil {
		return nil, err
	}
	if evs != nil {
		d.Events = evs
	}
	comments, err := o.st.ListIssueComments(ctx, iss.ID)
	if err != nil {
		return nil, err
	}
	d.Comments = comments
	return d, nil
}

// trackerHeldAfter works out the held-field record after c changed fields
// of cur into next. An agent's change to a tracked field is held:
// the automatic tracker push leaves it out until the human pushes. The
// human's change to a field releases that field's hold. heldFields lists
// the fields the agent's change put on hold.
func trackerHeldAfter(c Caller, cur, next *model.Issue, fields []string) (held map[string]string, changed bool, heldFields []string) {
	held = make(map[string]string, len(cur.TrackerHeld)+len(fields))
	for k, v := range cur.TrackerHeld {
		held[k] = v
	}
	for _, f := range fields {
		if !slices.Contains(model.IssueTrackedFields, f) {
			continue
		}
		if c.Agent {
			held[f] = model.IssueFieldHash(next, f)
			heldFields = append(heldFields, f)
			changed = true
		} else if _, ok := held[f]; ok {
			delete(held, f)
			changed = true
		}
	}
	return held, changed, heldFields
}
