package orchestrator

import (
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

// Protected branches in Agent mode: an agent proposes to add or remove some,
// and only an admin accepts it, as only an admin changes them in Work (PATCH
// /api/projects/{id}). The list keeps agents from merging, so the action is
// sensitive (thread_sensitive_actions.go). It can be put back in Work, so it
// asks for no typed confirmation.

const (
	changeProtectedName = "change_protected_branches"
	maxProposalReason   = 500
)

// protectedAsked is what the action stores and its card shows. From is the
// list it was proposed for: with another one by now it is not carried out.
type protectedAsked struct {
	ProjectID string   `json:"project_id"`
	From      []string `json:"from"`
	To        []string `json:"to"`
	// Added and Removed are the difference. Covered are those removed that
	// another name in To still protects.
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Covered []string `json:"covered"`
	// Reason is the agent's own.
	Reason string `json:"reason"`
}

func planProtectedBranches(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var asked protectedAsked
	var project *model.Project
	var err error
	if p.accepting {
		if err := decodeAction(input, &asked); err != nil {
			return actionPlan{}, err
		}
		if project, err = p.settingsProject(ctx, o, asked.ProjectID); err != nil {
			return actionPlan{}, err
		}
		if !slices.Equal(project.ProtectedBranches, asked.From) {
			return actionPlan{}, protectedMoved(project)
		}
	} else if project, asked, err = o.askedProtected(ctx, p, input); err != nil {
		return actionPlan{}, err
	}
	plan := actionPlan{project: project.ID, title: project.Name, input: asked}
	if slices.Equal(asked.From, asked.To) {
		plan.nothing = "The protected branches are like that already: " + branchList(asked.From) + ". Nothing was proposed."
		return plan, nil
	}
	// A card that waits for the same change is this one.
	plan.same = func(act model.AgentAction, _ bool) bool {
		var other protectedAsked
		return act.State != model.ActionDone && json.Unmarshal(act.Input, &other) == nil && other.ProjectID == asked.ProjectID &&
			slices.Equal(other.From, asked.From) && slices.Equal(other.To, asked.To)
	}
	plan.run = func(ctx context.Context, id string) (string, error) {
		o.protectedBranches.Lock()
		defer o.protectedBranches.Unlock()
		err := o.st.MakeProtectedBranchesChange(ctx, p.owner, p.thread, id, store.ProtectedBranchesChange{Project: project.ID, From: asked.From, To: asked.To})
		if errors.Is(err, store.ErrProtectedBranchesChanged) {
			now, err := o.getProject(ctx, project.ID)
			if err != nil {
				return "", err
			}
			return "", protectedMoved(now)
		}
		if err == nil {
			// Open tabs read their projects again.
			o.bus.Publish(events.Event{Type: events.SettingsUpdated})
		}
		return "", err
	}
	return plan, nil
}

func protectedMoved(project *model.Project) error {
	return conflict("the protected branches of %s were changed after the agent proposed this; they are now %s. Nothing was changed. Reject this card and ask the agent again",
		project.Name, branchList(project.ProtectedBranches))
}

func branchList(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// askedProtected reads the model's arguments against the list as it is.
func (o *Orchestrator) askedProtected(ctx context.Context, p *actionPerson, input json.RawMessage) (*model.Project, protectedAsked, error) {
	var in struct {
		ProjectID string   `json:"project_id"`
		Add       []string `json:"add"`
		Remove    []string `json:"remove"`
		Reason    string   `json:"reason"`
	}
	fail := func(err error) (*model.Project, protectedAsked, error) { return nil, protectedAsked{}, err }
	if err := decodeAction(input, &in); err != nil {
		return fail(err)
	}
	project, err := p.settingsProject(ctx, o, in.ProjectID)
	if err != nil {
		return fail(err)
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return fail(err)
	}
	if len(in.Add)+len(in.Remove) == 0 {
		return fail(fmt.Errorf("%w: name at least one branch to add or remove", ErrInvalid))
	}
	reason := strings.TrimSpace(mask.Mask(in.Reason))
	switch {
	case reason == "":
		return fail(fmt.Errorf("%w: reason is required: the person reads why you propose this", ErrInvalid))
	case utf8.RuneCountInString(reason) > maxProposalReason:
		return fail(fmt.Errorf("%w: reason is at most %d characters", ErrInvalid, maxProposalReason))
	}
	from := append([]string{}, project.ProtectedBranches...)
	// Case does not count in what a name protects (model.BranchProtected).
	at := func(list []string, name string) int {
		return slices.IndexFunc(list, func(have string) bool { return strings.EqualFold(have, name) })
	}
	var add, remove model.Project
	if err := errors.Join(applyProjectProtectedBranches(&add, ProjectInput{ProtectedBranches: &in.Add}),
		applyProjectProtectedBranches(&remove, ProjectInput{ProtectedBranches: &in.Remove})); err != nil {
		return fail(err)
	}
	out := protectedAsked{ProjectID: project.ID, From: from, Added: []string{}, Removed: []string{}, Covered: []string{}, Reason: reason}
	to := slices.Clone(from)
	for _, name := range remove.ProtectedBranches {
		if at(add.ProtectedBranches, name) >= 0 {
			return fail(fmt.Errorf("%w: %s is both added and removed", ErrInvalid, name))
		}
		i := at(to, name)
		if i < 0 {
			return fail(fmt.Errorf("%w: %s is not one of the protected branches; they are: %s", ErrInvalid, name, branchList(from)))
		}
		out.Removed = append(out.Removed, to[i])
		to = slices.Delete(to, i, i+1)
	}
	for _, name := range add.ProtectedBranches {
		if mask.Mask(name) != name {
			return fail(fmt.Errorf("%w: a branch name holds the value of a secret", ErrInvalid))
		}
		if at(to, name) < 0 {
			out.Added = append(out.Added, name)
			to = append(to, name)
		}
	}
	checked := *project
	if err := applyProjectProtectedBranches(&checked, ProjectInput{ProtectedBranches: &to}); err != nil {
		return fail(err)
	}
	out.To = checked.ProtectedBranches
	for _, name := range out.Removed {
		if model.BranchProtected(out.To, name) {
			out.Covered = append(out.Covered, name)
		}
	}
	return project, out, nil
}

var changeProtectedBranchesAction = agentAction{
	name: changeProtectedName,
	area: areaProjects,
	description: "Proposes adding or removing protected branches of a project: branches that no agent merges into by itself. It never happens by itself, at any autonomy level: an admin has to accept the card in their own signed-in session. " +
		"The card shows the old and the new list, what follows from it, and your reason as your words. get_project_settings has the list as it is.",
	input: toolInput([]string{"project_id", "reason"}, map[string]any{
		"project_id": projectField,
		"add":        toolTexts("Branch names to protect; * stands for any text, such as release/*."),
		"remove":     toolTexts("Names to take off the list, as they are on it."),
		"reason":     toolText("Why you propose this, in one or two sentences."),
	}),
	plan: planProtectedBranches,
	// Writing it and marking it done are one step: one that was still running
	// when the server stopped has changed nothing.
	made:    func(context.Context, *Orchestrator, string, string, string) (string, error) { return "", nil },
	repeats: true,
	sensitive: &sensitiveAction{
		allowed: func(r SourceReader) bool { return r.ChangesProjects },
		refused: fmt.Errorf("%w: only an admin can change the protected branches of a project", ErrActionRole),
		log: func(input json.RawMessage) map[string]any {
			var asked protectedAsked
			if json.Unmarshal(input, &asked) != nil {
				return nil
			}
			return map[string]any{"from": asked.From, "to": asked.To}
		},
	},
}
