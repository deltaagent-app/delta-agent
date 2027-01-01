package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// Project membership. An account's role applies in every project
// unless an admin limits it to some: it then reaches only the projects it
// was granted, with the role granted in each, never above its own. An
// admin always reaches every project, since what an admin changes holds for
// all of them. The API enforces it per route; the notifications and the
// waiting list leave out what belongs to a project the person does not
// reach.

// limitedAccount reports whether u reaches only the projects it was
// granted.
func limitedAccount(u model.User) bool {
	return u.Role != userauth.RoleAdmin && !u.AllProjects
}

// LimitedAccount reports whether u reaches only the projects it was
// granted.
func LimitedAccount(u model.User) bool { return limitedAccount(u) }

// AccountProjectRole is the role u holds in project, and whether u reaches
// project at all: its own role in every project unless it is limited, else
// the role granted there, capped by its own. A limited account reaches no
// unfiled row (project "").
func AccountProjectRole(u model.User, project string) (string, bool) {
	if !limitedAccount(u) {
		return u.Role, true
	}
	if project == "" {
		return "", false
	}
	for _, g := range u.Projects {
		if g.ProjectID != project {
			continue
		}
		if userauth.RoleRank(g.Role) > userauth.RoleRank(u.Role) {
			return u.Role, true
		}
		return g.Role, true
	}
	return "", false
}

var (
	errAdminEveryProject = fmt.Errorf("%w: an admin reaches every project: make the account an operator or viewer to limit it to some", ErrInvalid)
	errGrantsNeedLimit   = fmt.Errorf("%w: projects are granted to an account limited to some projects: set all_projects to false", ErrInvalid)
)

// NewAccountProjects checks the projects a new account of role is given:
// every one, unless all is false, which limits it to grants. It reports
// whether the account is limited, and its checked grants. `delta-agent user`
// asks it too.
func NewAccountProjects(ctx context.Context, st *store.Store, role string, all *bool, grants []model.ProjectGrant) (bool, []model.ProjectGrant, error) {
	limit := all != nil && !*all
	switch {
	case limit && role == userauth.RoleAdmin:
		return false, nil, errAdminEveryProject
	case limit:
		checked, err := checkProjectGrants(ctx, st, role, grants)
		return true, checked, err
	case len(grants) > 0:
		return false, nil, errGrantsNeedLimit
	}
	return false, nil, nil
}

// ChangeAccountProjects turns a change of before's projects into ch, checked
// against the account's role after the change (ch.Role, when it is set): an
// admin has every project, and a grant never outranks the account. A nil
// all or grants leaves that part as it is. `delta-agent user` asks it too.
func ChangeAccountProjects(ctx context.Context, st *store.Store, before model.User, all *bool, grants *[]model.ProjectGrant, ch *store.UserChange) error {
	role := before.Role
	if ch.Role != nil {
		role = *ch.Role
	}
	if role == userauth.RoleAdmin {
		if all != nil && !*all {
			return errAdminEveryProject
		}
		if grants != nil && len(*grants) > 0 {
			return errGrantsNeedLimit
		}
		if !before.AllProjects {
			yes := true
			ch.AllProjects = &yes
		}
		return nil
	}
	ch.AllProjects = all
	if grants == nil {
		return nil
	}
	every := before.AllProjects
	if all != nil {
		every = *all
	}
	if every {
		if len(*grants) > 0 {
			return errGrantsNeedLimit
		}
		return nil
	}
	checked, err := checkProjectGrants(ctx, st, role, *grants)
	if err != nil {
		return err
	}
	ch.Projects = &checked
	return nil
}

// NoteAccountProjects puts on a user.changed payload what a change did to
// the account's projects: all_projects when that switched, projects when
// the grants of a limited account differ.
func NoteAccountProjects(payload map[string]any, before, after model.User) {
	if before.AllProjects != after.AllProjects {
		payload["all_projects"] = after.AllProjects
	}
	if !after.AllProjects && grantsChanged(before.Projects, after.Projects) {
		payload["projects"] = after.Projects
	}
}

// checkProjectGrants validates the grants an admin gives an account of
// role: projects that exist, each once, each a viewer or operator role no
// higher than the account's own.
func checkProjectGrants(ctx context.Context, st *store.Store, role string, grants []model.ProjectGrant) ([]model.ProjectGrant, error) {
	out := make([]model.ProjectGrant, 0, len(grants))
	seen := make(map[string]bool, len(grants))
	for _, g := range grants {
		id := strings.TrimSpace(g.ProjectID)
		grantRole := strings.TrimSpace(g.Role)
		if id == "" {
			return nil, fmt.Errorf("%w: a project grant needs a project_id", ErrInvalid)
		}
		if seen[id] {
			return nil, fmt.Errorf("%w: project %s is granted twice", ErrInvalid, id)
		}
		seen[id] = true
		if grantRole != userauth.RoleViewer && grantRole != userauth.RoleOperator {
			return nil, fmt.Errorf("%w: a role in a project is viewer or operator", ErrInvalid)
		}
		if userauth.RoleRank(grantRole) > userauth.RoleRank(role) {
			return nil, fmt.Errorf("%w: a %s account cannot be %s in a project: its own role caps every project's", ErrInvalid, role, grantRole)
		}
		if _, err := st.GetProject(ctx, id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: project %s does not exist", ErrInvalid, id)
			}
			return nil, err
		}
		out = append(out, model.ProjectGrant{ProjectID: id, Role: grantRole})
	}
	return out, nil
}

// grantsChanged reports whether two grant lists differ, in any order.
func grantsChanged(before, after []model.ProjectGrant) bool {
	if len(before) != len(after) {
		return true
	}
	roles := make(map[string]string, len(before))
	for _, g := range before {
		roles[g.ProjectID] = g.Role
	}
	for _, g := range after {
		if role, ok := roles[g.ProjectID]; !ok || role != g.Role {
			return true
		}
	}
	return false
}

// Row kinds a route names by id, for RowProject.
const (
	RowTask        = "task"
	RowArtifact    = "artifact"
	RowTemplate    = "template"
	RowBakeOff     = "bake_off"
	RowProfile     = "agent_profile"
	RowSkill       = "skill"
	RowSkillSource = "skill_source"
	RowMemory      = "memory"
	RowSchedule    = "schedule"
	RowTrigger     = "task_trigger"
	RowRubric      = "rubric"
	RowCheck       = "project_check"
	RowDialogRule  = "dialog_rule"
	RowLearning    = "learning"
	RowAgentSetup  = "agent_setup"
	RowImage       = "image"
	RowIssueView   = "issue_view"
	RowSecret      = "secret"
	RowSandboxAsk  = "sandbox_question"
	RowDelivery    = "webhook_delivery"
)

// RowProject returns the project the row of kind with id belongs to: ""
// for an unfiled or shared row, ErrNotFound for none.
func (o *Orchestrator) RowProject(ctx context.Context, kind, id string) (string, error) {
	project, err := o.st.RowProject(ctx, kind, strings.TrimSpace(id))
	if errors.Is(err, store.ErrNotFound) {
		return "", fmt.Errorf("%w: %s %s", ErrNotFound, kind, id)
	}
	return project, err
}

// IssueProject returns the project of the issue ref names: an issue id, or
// an identifier read in scope.
func (o *Orchestrator) IssueProject(ctx context.Context, scope, ref string) (string, error) {
	iss, err := o.resolveIssue(ctx, scope, ref)
	if err != nil {
		return "", err
	}
	return iss.ProjectID, nil
}
