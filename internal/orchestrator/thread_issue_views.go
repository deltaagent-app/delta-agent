package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// save_view: an agent of Agent mode saves a filtered view of a project's
// issues. It only adds one: everyone in the project sees a view, so it never
// overwrites or removes one.

const saveViewName = "save_view"

var saveViewAction = agentAction{
	name:     saveViewName,
	area:     areaIssues,
	deferred: true,
	description: "Saves a filtered view of a project's issues, which everyone in the project can open on the Issues page. Each filter keeps issues that match any of its values. " +
		"It only adds a view: it cannot change or remove one.",
	input: toolInput([]string{"project_id", "name"}, map[string]any{
		"project_id": projectField,
		"name":       toolText(fmt.Sprintf("Its name, at most %d characters, unlike that of any view the project has.", maxIssueViewNameRunes)),
		"layout":     toolEnum("How it is shown: list (the default) or board.", "list", "board"),
		"group_by":   toolEnum("What the issues are grouped by: status (the default), priority, assignee, label or none.", "status", "priority", "assignee", "label", "none"),
		"status":     toolTexts("Statuses: triage, deferred, backlog, todo, in_progress, in_review, done, cancelled."),
		"priority":   toolTexts("Priorities: " + strings.Join(priorityWords, ", ") + "."),
		"labels":     toolTexts("Labels."),
		"assignee":   toolTexts("Assignees: me (whoever looks at the view), none, or the username or name of a project member."),
		"query":      toolText("Words that the title or description has to hold."),
		"show_closed": map[string]any{"type": "boolean",
			"description": "Also show done and cancelled issues. It is on when status names one of them."},
	}),
	plan: planSaveView, repeats: true,
	made: func(ctx context.Context, o *Orchestrator, _, _, id string) (string, error) {
		v, err := o.st.GetIssueView(ctx, actionViewID(id))
		if errors.Is(err, store.ErrNotFound) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return v.ID, nil
	},
}

// actionViewID is the id of the view an action saves, so that running it
// again finds it.
func actionViewID(action string) string { return "ivw_" + action }

type saveViewInput struct {
	ProjectID  string   `json:"project_id"`
	Name       string   `json:"name"`
	Layout     string   `json:"layout,omitempty"`
	GroupBy    string   `json:"group_by,omitempty"`
	Status     []string `json:"status,omitempty"`
	Priority   []string `json:"priority,omitempty"`
	Labels     []string `json:"labels,omitempty"`
	Assignee   []string `json:"assignee,omitempty"`
	Query      string   `json:"query,omitempty"`
	ShowClosed bool     `json:"show_closed,omitempty"`
}

func planSaveView(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in saveViewInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	project, err := p.changeIssueProject(ctx, o, in.ProjectID)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return plan, err
	}
	in.ProjectID = project.ID
	in.Name, in.Query = mask.Mask(in.Name), mask.Mask(in.Query)
	for i := range in.Labels {
		in.Labels[i] = mask.Mask(in.Labels[i])
	}
	if err := noThreadLink(append([]string{in.Name, in.Query}, in.Labels...)...); err != nil {
		return plan, err
	}
	filters := model.IssueViewFilters{Labels: in.Labels, Query: in.Query, ShowClosed: in.ShowClosed}
	for _, s := range in.Status {
		status := model.IssueStatus(s)
		filters.Statuses = append(filters.Statuses, status)
		filters.ShowClosed = filters.ShowClosed || status.Closed()
	}
	for _, word := range in.Priority {
		n, err := priorityOf(word)
		if err != nil {
			return plan, err
		}
		filters.Priorities = append(filters.Priorities, n)
	}
	for _, who := range in.Assignee {
		// "me" stays: the view shows each reader their own.
		if who != model.AssigneeMe && who != assigneeFilterNone {
			if who, err = o.memberAssignee(ctx, p, project.ID, who); err != nil {
				return plan, err
			}
		}
		if who != "" && !slices.Contains(filters.Assignees, who) {
			filters.Assignees = append(filters.Assignees, who)
		}
	}
	view := model.IssueView{ProjectID: project.ID, Layout: "list", GroupBy: "status"}
	set := IssueViewInput{Name: &in.Name, Filters: &filters}
	if in.Layout != "" {
		set.Layout = &in.Layout
	}
	if in.GroupBy != "" {
		set.GroupBy = &in.GroupBy
	}
	if err := applyIssueViewInput(&view, set); err != nil {
		return plan, err
	}
	in.Name, in.Layout, in.GroupBy = view.Name, view.Layout, view.GroupBy
	in.Labels, in.Query, in.Assignee, in.ShowClosed = view.Filters.Labels, view.Filters.Query, view.Filters.Assignees, view.Filters.ShowClosed
	plan = actionPlan{project: project.ID, title: view.Name, input: in}
	if err := o.freeViewName(ctx, project.ID, view.Name); err != nil {
		return plan, err
	}
	plan.run = func(ctx context.Context, id string) (string, error) {
		o.issueMu.Lock()
		defer o.issueMu.Unlock()
		view.ID = actionViewID(id)
		if _, err := o.st.GetIssueView(ctx, view.ID); !errors.Is(err, store.ErrNotFound) {
			return view.ID, err
		}
		if err := o.freeViewName(ctx, project.ID, view.Name); err != nil {
			return "", err
		}
		if _, err := o.st.CreateIssueView(ctx, view); err != nil {
			return "", err
		}
		o.publishIssue(events.IssueUpdated, "")
		return view.ID, nil
	}
	return plan, nil
}

// freeViewName refuses a second view of a name, which nobody could tell apart.
func (o *Orchestrator) freeViewName(ctx context.Context, projectID, name string) error {
	views, err := o.st.ListIssueViews(ctx, projectID)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(views, func(v model.IssueView) bool { return strings.EqualFold(v.Name, name) }) {
		return conflict("the project has a view named %q already; pick another name", name)
	}
	return nil
}
