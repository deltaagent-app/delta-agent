package orchestrator

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Deleting in Agent mode: an agent proposes to delete tasks, issues or a
// project, and only a person carries that out, on a card that nothing skips
// (thread_sensitive_actions.go).
//
//   - The rows are deleted by what the Work screens use, with their refusals
//     (DeleteTask, DeleteIssue, DeleteProject), all of a card in one
//     transaction: everything on it or nothing (store.MakeDeletion).
//   - The card lists what the server found (thread_delete_facts.go): what goes,
//     what stays, and which commits are not merged. It is read again on
//     acceptance; when one item differs, nothing is deleted.
//   - The person may leave items of a list out (AgentDecision.LeaveOut), and
//     can change nothing else.
//   - It asks to type a name for a project, and for a list as long as an item
//     that stays on it has work that is not merged, or may have.

const (
	deleteTasksName   = "delete_tasks"
	deleteIssuesName  = "delete_issues"
	deleteProjectName = "delete_project"

	// maxDeleteItems is how many tasks or issues one card lists.
	maxDeleteItems = 20
	// maxTypedName is the longest title a person is asked to type; a longer one
	// is confirmed with its id.
	maxTypedName = 60
)

// deleteListAsked is what delete_tasks and delete_issues store and show.
type deleteListAsked struct {
	ProjectID string       `json:"project_id"`
	Items     []deleteItem `json:"items"`
	// LeftOut are those the person took off the list when they accepted it.
	LeftOut []deleteRef `json:"left_out"`
	// Confirm is what they type while an item is Unsafe: the name of the only
	// item, or the project's for a list. Leaving items out does not change it.
	Confirm string `json:"confirm"`
	// Reason is the agent's own.
	Reason string `json:"reason"`
}

// deleteProjectAsked is what delete_project stores and shows.
type deleteProjectAsked struct {
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
	deleteProjectFacts
	Reason string `json:"reason"`
}

func isDeleteAction(name string) bool {
	return name == deleteTasksName || name == deleteIssuesName || name == deleteProjectName
}

// typedName is a name as a person can type it, else the id.
func typedName(name, id string) string {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || utf8.RuneCountInString(name) > maxTypedName {
		return id
	}
	return name
}

// --- tasks and issues -------------------------------------------------------------

// deleteList is what differs between a list of tasks and one of issues.
type deleteList struct {
	// project is the project whose list the person may change.
	project func(ctx context.Context, o *Orchestrator, p *actionPerson, id string) (*model.Project, error)
	// read finds the items by the ids or identifiers given, with their facts.
	// It refuses what the Work screens refuse.
	read func(ctx context.Context, o *Orchestrator, project *model.Project, mask *secretMasker, refs []string) ([]deleteItem, error)
	// delete deletes the items for the running action id.
	delete func(ctx context.Context, o *Orchestrator, p *actionPerson, id string, items []deleteItem) error
}

func (l deleteList) plan(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var asked deleteListAsked
	var refs []string
	if p.accepting {
		if err := decodeAction(input, &asked); err != nil {
			return actionPlan{}, err
		}
		for _, item := range asked.Items {
			refs = append(refs, item.ID)
		}
	} else {
		var in struct {
			ProjectID string   `json:"project_id"`
			IDs       []string `json:"ids"`
			Reason    string   `json:"reason"`
		}
		if err := decodeAction(input, &in); err != nil {
			return actionPlan{}, err
		}
		refs = trimmedOnce(in.IDs)
		asked = deleteListAsked{ProjectID: in.ProjectID, LeftOut: []deleteRef{}, Reason: in.Reason}
	}
	project, err := l.project(ctx, o, p, asked.ProjectID)
	if err != nil {
		return actionPlan{}, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return actionPlan{}, err
	}
	if !p.accepting {
		if asked.Reason, err = proposalReason(mask, asked.Reason); err != nil {
			return actionPlan{}, err
		}
	}
	if len(refs) == 0 || len(refs) > maxDeleteItems {
		return actionPlan{}, fmt.Errorf("%w: ids names 1 to %d of them", ErrInvalid, maxDeleteItems)
	}
	items, err := l.read(ctx, o, project, mask, refs)
	if err != nil {
		if p.accepting {
			return actionPlan{}, deleteStale(err)
		}
		return actionPlan{}, err
	}
	if p.accepting {
		for i, was := range asked.Items {
			if what := itemChanged(was, items[i]); what != "" {
				return actionPlan{}, conflict("%s is not as this card shows it: %s. %s", was.label(), what, nothingDeleted)
			}
		}
	} else {
		// ABC-2 before ABC-12; the same list in another order is the same card.
		slices.SortFunc(items, func(a, b deleteItem) int {
			return cmp.Or(cmp.Compare(len(a.Name), len(b.Name)), strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
		})
		if items = slices.CompactFunc(items, func(a, b deleteItem) bool { return a.ID == b.ID }); len(items) == 1 {
			asked.Confirm = typedName(items[0].label(), items[0].ID)
		} else {
			asked.Confirm = typedName(project.Name, project.ID)
		}
		asked.ProjectID = project.ID
	}
	asked.Items = items
	plan := actionPlan{project: project.ID, title: project.Name, input: asked}
	if len(items)+len(asked.LeftOut) == 1 {
		plan.title = items[0].label()
	}
	plan.same = func(act model.AgentAction, _ bool) bool {
		var other deleteListAsked
		if act.State == model.ActionDone || json.Unmarshal(act.Input, &other) != nil {
			return false
		}
		other.Reason = asked.Reason
		return sameJSON(other, asked)
	}
	plan.run = func(ctx context.Context, id string) (string, error) { return "", l.delete(ctx, o, p, id, items) }
	return plan, nil
}

const nothingDeleted = "Nothing was deleted. Leave it out, or reject this card and ask the agent again"

// deleteStale words a refusal that came up after the card was made.
func deleteStale(err error) error {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, store.ErrNotFound):
		return conflict("%s: it is not there any more. %s", err, nothingDeleted)
	case errors.Is(err, ErrConflict):
		return conflict("%s. %s", err, nothingDeleted)
	}
	return err
}

func sameJSON(a, b any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && string(x) == string(y)
}

var deleteTaskList = deleteList{
	project: func(ctx context.Context, o *Orchestrator, p *actionPerson, id string) (*model.Project, error) {
		return p.changeProject(ctx, o, id)
	},
	read: func(ctx context.Context, o *Orchestrator, project *model.Project, mask *secretMasker, refs []string) ([]deleteItem, error) {
		tasks := make([]*model.Task, len(refs))
		ids := make([]string, len(refs))
		for i, ref := range refs {
			task, err := o.st.GetTask(ctx, ref)
			if errors.Is(err, store.ErrNotFound) || err == nil && (task == nil || task.ProjectID != project.ID) {
				return nil, fmt.Errorf("%w: task %s in %s", ErrNotFound, truncate(ref, 80), project.Name)
			}
			if err != nil {
				return nil, err
			}
			tasks[i], ids[i] = task, task.ID
		}
		runs := make([][]model.Run, len(refs))
		for i, task := range tasks {
			var err error
			if runs[i], err = o.deletableTask(ctx, task); err != nil {
				return nil, err
			}
		}
		if err := o.st.TasksDeletable(ctx, ids); err != nil {
			return nil, taskDeleteError(err)
		}
		facts := o.newDeleteFacts(mask)
		items := make([]deleteItem, len(refs))
		for i, task := range tasks {
			items[i] = facts.task(ctx, task, runs[i])
		}
		return items, nil
	},
	delete: func(ctx context.Context, o *Orchestrator, p *actionPerson, id string, items []deleteItem) error {
		var d store.Deletion
		runs := map[string][]model.Run{}
		for _, item := range items {
			list, err := o.st.ListRuns(ctx, item.ID)
			if err != nil {
				return err
			}
			runs[item.ID] = list // they go with the task
			d.Tasks = append(d.Tasks, store.TaskDeletion{ID: item.ID, Status: model.TaskStatus(item.Status)})
		}
		deleted, err := func() ([]model.Task, error) {
			o.mu.Lock()
			defer o.mu.Unlock()
			for _, item := range items {
				if err := o.queuedTaskBusyLocked(item.ID, "be deleted"); err != nil {
					return nil, err
				}
			}
			deleted, err := o.st.MakeDeletion(ctx, p.owner, p.thread, id, d)
			for i := range deleted {
				o.taskDeletedLocked(&deleted[i])
			}
			return deleted, err
		}()
		if err != nil {
			return deletionError(taskDeleteError(err), items)
		}
		failed := map[string]bool{}
		for i := range deleted {
			o.taskDeleted(ctx, &deleted[i], runs[deleted[i].ID], failed)
		}
		return nil
	},
}

var deleteIssueList = deleteList{
	project: func(ctx context.Context, o *Orchestrator, p *actionPerson, id string) (*model.Project, error) {
		return p.changeIssueProject(ctx, o, id)
	},
	read: func(ctx context.Context, o *Orchestrator, project *model.Project, mask *secretMasker, refs []string) ([]deleteItem, error) {
		facts := o.newDeleteFacts(mask)
		items := make([]deleteItem, len(refs))
		for i, ref := range refs {
			iss, err := o.resolveIssue(ctx, project.ID, ref)
			if err != nil {
				return nil, err
			}
			if items[i], err = facts.issue(ctx, iss); err != nil {
				return nil, err
			}
		}
		return items, nil
	},
	delete: func(ctx context.Context, o *Orchestrator, p *actionPerson, id string, items []deleteItem) error {
		var d store.Deletion
		for _, item := range items {
			links := store.IssueLinks{SubIssues: refIDs(item.SubIssues), Tasks: refIDs(item.Tasks), Comments: item.Comments}
			d.Issues = append(d.Issues, store.IssueDeletion{ID: item.ID, IssueLinks: links})
		}
		o.issueMu.Lock()
		defer o.issueMu.Unlock()
		if _, err := o.st.MakeDeletion(ctx, p.owner, p.thread, id, d); err != nil {
			return deletionError(err, items)
		}
		for _, item := range items {
			o.issueDeleted(ctx, item.ID, item.Name, item.Title)
		}
		return nil
	},
}

// deletionError words what stopped a deletion between the check on acceptance
// and the transaction. Nothing was deleted.
func deletionError(err error, items []deleteItem) error {
	var changed *store.DeletionChangedError
	if errors.As(err, &changed) {
		name := changed.ID
		for _, item := range items {
			if item.ID == changed.ID {
				name = item.label()
			}
		}
		return conflict("%s changed just now. %s", name, nothingDeleted)
	}
	return deleteStale(err)
}

// leaveOutItems is the input of a card without the items of ids, which it then
// names as left out. It adds and changes nothing: each id has to be on the
// list, and at least one item stays.
func leaveOutItems(input json.RawMessage, ids []string) (json.RawMessage, error) {
	var asked deleteListAsked
	if err := decodeAction(input, &asked); err != nil {
		return nil, err
	}
	for i, id := range ids {
		at := slices.IndexFunc(asked.Items, func(item deleteItem) bool { return item.ID == id })
		if at < 0 || slices.Contains(ids[:i], id) {
			return nil, fmt.Errorf("%w: leave_out names %s, which is not on the list", ErrInvalid, truncate(id, 80))
		}
		item := asked.Items[at]
		asked.LeftOut = append(asked.LeftOut, deleteRef{ID: item.ID, Name: item.Name, Title: item.Title})
		asked.Items = slices.Delete(asked.Items, at, at+1)
	}
	if len(asked.Items) == 0 {
		return nil, fmt.Errorf("%w: leave_out names everything on the list; reject the card instead", ErrInvalid)
	}
	return json.Marshal(asked)
}

// confirmList asks for the name on the card while an item on it is unsafe.
// It goes by the card: acceptance reads the facts again and refuses others.
func confirmList(_ context.Context, _ *Orchestrator, act model.AgentAction) (string, error) {
	var asked deleteListAsked
	if err := decodeAction(act.Input, &asked); err != nil {
		return "", err
	}
	if !slices.ContainsFunc(asked.Items, func(item deleteItem) bool { return item.Unsafe }) {
		return "", errNothingToType
	}
	return asked.Confirm, nil
}

// logDeleteList is what the events keep: names, never the agent's words.
func logDeleteList(input json.RawMessage) map[string]any {
	var asked deleteListAsked
	if json.Unmarshal(input, &asked) != nil {
		return nil
	}
	type entry struct {
		ID     string `json:"id"`
		Name   string `json:"name,omitempty"`
		Title  string `json:"title"`
		Unsafe bool   `json:"unmerged,omitempty"`
	}
	list := make([]entry, len(asked.Items))
	for i, item := range asked.Items {
		list[i] = entry{item.ID, item.Name, item.Title, item.Unsafe}
	}
	out := map[string]any{"delete": list}
	if len(asked.LeftOut) > 0 {
		out["left_out"] = refIDs(asked.LeftOut)
	}
	return out
}

func listDeletion(allowed error) *sensitiveAction {
	return &sensitiveAction{
		allowed: func(r SourceReader) bool { return r.DeletesWork },
		refused: allowed,
		confirm: confirmList,
		leave:   leaveOutItems,
		log:     logDeleteList,
	}
}

// Deleting and marking the action done are one step: one that was still running
// when the server stopped has deleted nothing.
func madeDeletion(context.Context, *Orchestrator, string, string, string) (string, error) {
	return "", nil
}

const deleteToolRules = " It never happens by itself, at any autonomy level: the person has to accept the card in their own signed-in session, and it cannot be undone. The card shows what the server finds, and your reason as your words. All of a list is deleted together; the person can leave some out."

var (
	deleteTasksAction = agentAction{
		name:     deleteTasksName,
		area:     areaTasks,
		deferred: true,
		description: "Proposes deleting tasks of one project, with their conversation and history. Propose this only when the person wants them gone: to end a task use close_task or stop it, which keeps its history. " +
			"Only queued, done, failed and stopped tasks can be deleted, and not while a worktree of theirs is on disk: clean_up_branches removes those. Branches and commits stay." + deleteToolRules,
		input: toolInput([]string{"project_id", "ids", "reason"}, map[string]any{
			"project_id": projectField,
			"ids":        toolTexts(fmt.Sprintf("The ids of 1 to %d tasks.", maxDeleteItems)),
			"reason":     toolText("Why you propose this, in one or two sentences."),
		}),
		plan: deleteTaskList.plan, made: madeDeletion, repeats: true,
		sensitive: listDeletion(fmt.Errorf("%w: only an operator or an admin can delete tasks", ErrActionRole)),
	}
	deleteIssuesAction = agentAction{
		name:     deleteIssuesName,
		area:     areaIssues,
		deferred: true,
		description: "Proposes deleting issues of one project, with their description and comments. Propose this only for what should never have been there, such as a duplicate or a test: for work that is done or not wanted any more use close_issue or cancel_issue, which keep it findable. " +
			"Their tasks stay, without an issue, and their sub-issues become issues of their own: name those too when they should go." + deleteToolRules,
		input: toolInput([]string{"project_id", "ids", "reason"}, map[string]any{
			"project_id": projectField,
			"ids":        toolTexts(fmt.Sprintf("The identifiers of 1 to %d issues, such as ABC-12.", maxDeleteItems)),
			"reason":     toolText("Why you propose this, in one or two sentences."),
		}),
		plan: deleteIssueList.plan, made: madeDeletion, repeats: true,
		sensitive: listDeletion(fmt.Errorf("%w: only an operator or an admin can delete issues", ErrActionRole)),
	}
	deleteProjectAction = agentAction{
		name: deleteProjectName,
		area: areaProjects,
		description: "Proposes deleting a project with its issues, library, automations and settings. Archiving it with " + changeSettingsName + " hides it and keeps everything: suggest that first when it is enough. " +
			"A project that still has tasks cannot be deleted. Its folder, repository and branches stay on disk. It never happens by itself, at any autonomy level: an admin has to accept the card in their own signed-in session and type the project's name, and it cannot be undone. The card shows what the server finds, and your reason as your words.",
		input: toolInput([]string{"project_id", "reason"}, map[string]any{
			"project_id": projectField,
			"reason":     toolText("Why you propose this, in one or two sentences."),
		}),
		plan: planDeleteProject, made: madeDeletion, repeats: true,
		sensitive: &sensitiveAction{
			allowed: func(r SourceReader) bool { return r.ChangesProjects },
			refused: fmt.Errorf("%w: only an admin can delete a project", ErrActionRole),
			confirm: func(_ context.Context, _ *Orchestrator, act model.AgentAction) (string, error) {
				var asked deleteProjectAsked
				err := decodeAction(act.Input, &asked)
				return typedName(asked.Name, asked.ProjectID), err
			},
			log: func(input json.RawMessage) map[string]any {
				var asked deleteProjectAsked
				if json.Unmarshal(input, &asked) != nil {
					return nil
				}
				return map[string]any{"name": asked.Name, "contents": asked.Contents}
			},
		},
	}
)

// --- a project -----------------------------------------------------------------------

func planDeleteProject(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var asked, was deleteProjectAsked
	if p.accepting {
		if err := decodeAction(input, &was); err != nil {
			return actionPlan{}, err
		}
		asked = deleteProjectAsked{ProjectID: was.ProjectID, Reason: was.Reason}
	} else {
		var in struct {
			ProjectID string `json:"project_id"`
			Reason    string `json:"reason"`
		}
		if err := decodeAction(input, &in); err != nil {
			return actionPlan{}, err
		}
		asked = deleteProjectAsked{ProjectID: in.ProjectID, Reason: in.Reason}
	}
	project, err := p.settingsProject(ctx, o, asked.ProjectID)
	if err != nil {
		return actionPlan{}, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return actionPlan{}, err
	}
	if !p.accepting {
		if asked.Reason, err = proposalReason(mask, asked.Reason); err != nil {
			return actionPlan{}, err
		}
	}
	tasks, err := o.st.CountProjectTasks(ctx, project.ID)
	if err != nil {
		return actionPlan{}, err
	}
	if tasks > 0 {
		return actionPlan{}, projectDeleteError(project.ID, store.ErrProjectNotEmpty)
	}
	asked.ProjectID, asked.Name = project.ID, project.Name
	if asked.deleteProjectFacts, err = o.projectFacts(ctx, project, mask); err != nil {
		return actionPlan{}, err
	}
	if p.accepting && !sameJSON(was, asked) {
		return actionPlan{}, conflict("%s is not as this card shows it: %s. Nothing was deleted. Reject this card and ask the agent again", was.Name, projectChanged(was, asked))
	}
	plan := actionPlan{project: project.ID, title: project.Name, input: asked}
	plan.same = func(act model.AgentAction, _ bool) bool {
		var other deleteProjectAsked
		if act.State == model.ActionDone || json.Unmarshal(act.Input, &other) != nil {
			return false
		}
		other.Reason = asked.Reason
		return sameJSON(other, asked)
	}
	plan.run = func(ctx context.Context, id string) (string, error) {
		_, err := o.st.MakeDeletion(ctx, p.owner, p.thread, id, store.Deletion{Project: &store.ProjectDeletion{ID: project.ID, Contents: asked.Contents}})
		if changed := (*store.DeletionChangedError)(nil); errors.As(err, &changed) {
			return "", conflict("what is in %s changed just now. Nothing was deleted. Reject this card and ask the agent again", project.Name)
		}
		if err != nil {
			return "", projectDeleteError(project.ID, err)
		}
		o.projectDeleted(ctx, project.ID)
		// Open tabs read their projects again.
		o.bus.Publish(events.Event{Type: events.SettingsUpdated})
		return "", nil
	}
	return plan, nil
}

// --- the thread afterwards --------------------------------------------------------------

// describeDeleted keeps the card of a project that this very action deleted
// readable: its project is gone, and only that hides the texts of others.
func describeDeleted(a *model.AgentAction, title string, input json.RawMessage) {
	if a.Name != deleteProjectName || a.State != model.ActionDone || a.Project == nil || a.Project.Access != model.SourceAccessMissing {
		return
	}
	a.Title, a.Input = title, input
	a.Project = &model.SourceProjectRef{ID: a.ProjectID, Name: title, Access: model.SourceAccessMissing}
}

// deleteAskedOf tells a later turn which things a card was about.
func deleteAskedOf(act model.AgentAction) any {
	if act.Name == deleteProjectName {
		return nil // the title names it
	}
	var asked deleteListAsked
	if json.Unmarshal(act.Input, &asked) != nil {
		return nil
	}
	out := struct {
		Delete  []string `json:"delete"`
		LeftOut []string `json:"left_out_by_the_person,omitempty"`
	}{Delete: []string{}}
	for _, item := range asked.Items {
		out.Delete = append(out.Delete, firstNonEmpty(item.Name, item.ID))
	}
	for _, ref := range asked.LeftOut {
		out.LeftOut = append(out.LeftOut, firstNonEmpty(ref.Name, ref.ID))
	}
	return out
}
