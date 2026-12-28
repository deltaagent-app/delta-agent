package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
)

// Who an agent of Agent mode can assign an issue to: the members of its
// project, which are the accounts that are on and can open it.

const (
	// assigneeFilterNone is the value of a view's filter for nobody.
	assigneeFilterNone = "none"
	maxMembersNamed    = 20
)

// memberAssignee is the stored assignee for who: "" for nobody, "me" for the
// owner of the thread, or the id, username or name of a member.
func (o *Orchestrator) memberAssignee(ctx context.Context, p *actionPerson, projectID, who string) (string, error) {
	switch who = strings.TrimSpace(who); {
	case who == model.AssigneeNone:
		return who, nil
	case who == model.AssigneeMe && p.owner == model.ActorOperator:
		return who, nil
	case who == model.AssigneeMe:
		who = p.owner
	}
	users, err := o.ListUsers(ctx)
	if err != nil {
		return "", err
	}
	members := slices.DeleteFunc(users, func(u model.User) bool {
		_, reaches := AccountProjectRole(u, projectID)
		return !reaches || u.Disabled()
	})
	for _, matches := range []func(model.User) bool{
		func(u model.User) bool { return u.ID == who },
		func(u model.User) bool { return strings.EqualFold(u.Username, who) },
		func(u model.User) bool { return strings.EqualFold(u.Name(), who) },
	} {
		var found []string
		for _, u := range members {
			if matches(u) {
				found = append(found, u.ID)
			}
		}
		if len(found) == 1 {
			return found[0], nil
		}
		if len(found) > 1 {
			return "", fmt.Errorf("%w: more than one member is named %q: use the username", ErrInvalid, truncate(who, 80))
		}
	}
	var names []string
	for _, u := range members[:min(len(members), maxMembersNamed)] {
		names = append(names, fmt.Sprintf("%s (%s)", u.Name(), u.Username))
	}
	if len(names) == 0 {
		return "", fmt.Errorf("%w: this Delta Agent has no accounts: assignee is me or empty", ErrInvalid)
	}
	return "", fmt.Errorf("%w: %q is no member of this project. Members: %s", ErrInvalid, truncate(who, 80), strings.Join(names, ", "))
}

// assigneeName is an issue's assignee as the model reads it.
func (o *Orchestrator) assigneeName(ctx context.Context, assignee string) string {
	if !model.IsUserAssignee(assignee) {
		return assignee
	}
	u, err := o.st.GetUser(ctx, assignee)
	if err != nil {
		return assignee
	}
	return fmt.Sprintf("%s (%s)", u.Name(), u.Username)
}
