package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// TemplateInput is a create/update payload. Pointer fields let PATCH keep the
// stored value for absent members.
type TemplateInput struct {
	Name      *string `json:"name"`
	Prompt    *string `json:"prompt"`
	RepoPath  *string `json:"repo_path"`
	AgentKind *string `json:"agent_kind"`
	// AgentModel and AgentEffort are defaults for AgentKind; "" clears.
	AgentModel  *string `json:"agent_model"`
	AgentEffort *string `json:"agent_effort"`
	// AgentAccount is the template's Claude account pin: absent/"" leaves it
	// unpinned, "default" explicitly pins the implicit account, and a named id
	// pins that account. It needs agent_kind claude; a kind switch without it
	// clears the pin.
	AgentAccount *string `json:"agent_account"`
	Worktree     *bool   `json:"worktree"`
	// PermissionMode is the template's tasks' permission mode; "" inherits
	// the project's.
	PermissionMode *string `json:"permission_mode"`
	// id is as in SkillInput.
	id string
}

// ListTemplates returns one project's presets ordered by name. An empty
// projectID lists every project.
func (o *Orchestrator) ListTemplates(ctx context.Context, projectID string) ([]model.Template, error) {
	return o.st.ListTemplates(ctx, projectID)
}

// GetTemplate returns one preset.
func (o *Orchestrator) GetTemplate(ctx context.Context, id string) (*model.Template, error) {
	t, err := o.st.GetTemplate(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: template %s", ErrNotFound, id)
		}
		return nil, err
	}
	return t, nil
}

// CreateTemplate validates and stores a preset in a project.
func (o *Orchestrator) CreateTemplate(ctx context.Context, projectID string, in TemplateInput) (*model.Template, error) {
	return o.CreateTemplateAs(ctx, Human, projectID, in)
}

// CreateTemplateAs is CreateTemplate on behalf of c, which cannot give the
// template a permission mode above its own task's.
func (o *Orchestrator) CreateTemplateAs(ctx context.Context, c Caller, projectID string, in TemplateInput) (*model.Template, error) {
	project, err := o.projectFor(ctx, projectID)
	if err != nil {
		return nil, err
	}
	// A template defaults to giving its tasks their own worktree, like a task
	// created without one.
	t := model.Template{ID: in.id, Worktree: true}
	if project != nil {
		t.ProjectID = project.ID
	}
	if in.Name != nil {
		t.Name = strings.TrimSpace(*in.Name)
	}
	if in.Prompt != nil {
		t.Prompt = strings.TrimSpace(*in.Prompt)
	}
	if in.RepoPath != nil {
		t.RepoPath = strings.TrimSpace(*in.RepoPath)
	}
	if in.AgentKind != nil {
		t.AgentKind = strings.TrimSpace(*in.AgentKind)
	}
	if in.AgentModel != nil {
		t.AgentModel = *in.AgentModel
	}
	if in.AgentEffort != nil {
		t.AgentEffort = *in.AgentEffort
	}
	if in.AgentAccount != nil {
		t.AgentAccount = *in.AgentAccount
	}
	if in.Worktree != nil {
		t.Worktree = *in.Worktree
	}
	t.RepoPath = expandTemplateRepo(t.RepoPath)
	if t.RepoPath == "" && project != nil {
		t.RepoPath = project.Path
	}
	if t.PermissionMode, err = o.libraryPermission(ctx, c, "template", t.ProjectID, t.AgentKind, "", in.PermissionMode, true); err != nil {
		return nil, err
	}
	if err := o.validateTemplate(ctx, &t, true); err != nil {
		return nil, err
	}
	if err := o.checkStoredAgentPick(ctx, c, t.ProjectID, AgentCandidate{Kind: t.AgentKind, Account: t.AgentAccount, Model: t.AgentModel},
		in.AgentKind, in.AgentAccount, in.AgentModel); err != nil {
		return nil, err
	}
	if err := o.checkCallerRepoPath(ctx, c, project, t.RepoPath); err != nil {
		return nil, err
	}
	return o.st.CreateTemplate(ctx, t)
}

// UpdateTemplate applies a partial update to a preset.
func (o *Orchestrator) UpdateTemplate(ctx context.Context, id string, in TemplateInput) (*model.Template, error) {
	return o.UpdateTemplateAs(ctx, Human, id, in)
}

// UpdateTemplateAs is UpdateTemplate on behalf of c. An agent cannot change a
// template that runs with more than its own task's permission mode, nor
// change one at all while its project runs anything above that mode
// (authorizeTemplateWrite).
func (o *Orchestrator) UpdateTemplateAs(ctx context.Context, c Caller, id string, in TemplateInput) (*model.Template, error) {
	t, err := o.st.GetTemplate(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: template %s", ErrNotFound, id)
		}
		return nil, err
	}
	before := *t
	oldKind := t.AgentKind
	if in.Name != nil {
		t.Name = strings.TrimSpace(*in.Name)
	}
	if in.Prompt != nil {
		t.Prompt = strings.TrimSpace(*in.Prompt)
	}
	if in.RepoPath != nil {
		t.RepoPath = strings.TrimSpace(*in.RepoPath)
	}
	if in.AgentKind != nil {
		t.AgentKind = strings.TrimSpace(*in.AgentKind)
	}
	if in.AgentModel != nil {
		t.AgentModel = *in.AgentModel
	}
	if in.AgentEffort != nil {
		t.AgentEffort = *in.AgentEffort
	}
	if in.AgentAccount != nil {
		t.AgentAccount = *in.AgentAccount
	}
	dropStaleAgentModel(oldKind, t.AgentKind, in.AgentModel, in.AgentEffort, &t.AgentModel, &t.AgentEffort)
	dropStaleAgentAccount(t.AgentKind, t.AgentModel, in.AgentAccount, &t.AgentAccount)
	if in.Worktree != nil {
		t.Worktree = *in.Worktree
	}
	if t.PermissionMode, err = o.libraryPermission(ctx, c, "template", t.ProjectID, t.AgentKind, t.PermissionMode, in.PermissionMode, false); err != nil {
		return nil, err
	}
	t.RepoPath = expandTemplateRepo(t.RepoPath)
	// Unrelated edits may preserve a stale pin so rename and other maintenance
	// still work. Naming the account or changing the kind revalidates it; task
	// creation remains the hard refusal point for a removed account.
	revalidateAccount := in.AgentAccount != nil || oldKind != t.AgentKind
	if err := o.validateTemplate(ctx, t, revalidateAccount); err != nil {
		return nil, err
	}
	if err := o.checkStoredAgentPick(ctx, c, t.ProjectID, AgentCandidate{Kind: t.AgentKind, Account: t.AgentAccount, Model: t.AgentModel},
		in.AgentKind, in.AgentAccount, in.AgentModel); err != nil {
		return nil, err
	}
	if in.RepoPath != nil {
		project, err := o.projectFor(ctx, t.ProjectID)
		if err != nil {
			return nil, err
		}
		if err := o.checkCallerRepoPath(ctx, c, project, t.RepoPath); err != nil {
			return nil, err
		}
	}
	if err := o.authorizeTemplateWrite(ctx, c, before, t); err != nil {
		return nil, err
	}
	// The row was read with its previous updated_at; stamp the edit so the
	// store does not write the old value back and hide the change.
	t.UpdatedAt = time.Now().UTC()
	return o.st.UpdateTemplate(ctx, *t)
}

// DeleteTemplate removes a preset.
func (o *Orchestrator) DeleteTemplate(ctx context.Context, id string) error {
	return o.DeleteTemplateAs(ctx, Human, id)
}

// DeleteTemplateAs is DeleteTemplate on behalf of c. An agent cannot remove
// a template while its project runs anything above its own task's mode
// (authorizeTemplateWrite): the schedules, triggers and people that start
// tasks from it would lose it.
func (o *Orchestrator) DeleteTemplateAs(ctx context.Context, c Caller, id string) error {
	if c.Agent {
		t, err := o.st.GetTemplate(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("%w: template %s", ErrNotFound, id)
			}
			return err
		}
		if err := o.authorizeTemplateWrite(ctx, c, *t, nil); err != nil {
			return err
		}
	}
	if err := o.st.DeleteTemplate(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: template %s", ErrNotFound, id)
		}
		return err
	}
	return nil
}

func (o *Orchestrator) validateTemplate(ctx context.Context, t *model.Template, revalidateAccount bool) error {
	if strings.TrimSpace(t.Name) == "" {
		return fmt.Errorf("%w: template name is required", ErrInvalid)
	}
	if strings.TrimSpace(t.Prompt) == "" {
		return fmt.Errorf("%w: template prompt is required", ErrInvalid)
	}
	if t.AgentKind != "" && !o.conf().AllowedAgent(t.AgentKind) {
		return errAgentNotEnabled(t.AgentKind)
	}
	mdl, effort, err := validateDefaultAgentModel(o.conf(), t.AgentKind, t.AgentModel, t.AgentEffort)
	if err != nil {
		return err
	}
	t.AgentModel, t.AgentEffort = mdl, effort
	if revalidateAccount {
		account, err := o.validateDefaultAgentAccount(ctx, t.AgentKind, t.AgentModel, t.AgentAccount)
		if err != nil {
			return err
		}
		t.AgentAccount = account
	}
	return nil
}

// expandTemplateRepo normalises a template's stored repo path. It is applied
// before persistence so a CreateTask that fills from the template does not
// re-expand an already absolute path.
func expandTemplateRepo(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	return config.Expand(strings.TrimSpace(path))
}
