package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/projectfs"
	"deltaagent.app/delta-agent/internal/store"
)

// SkillInput is a create/update payload for the skill library.
type SkillInput struct {
	Name         *string   `json:"name"`
	Description  *string   `json:"description"`
	WhenToUse    *string   `json:"when_to_use"`
	Instructions *string   `json:"instructions"`
	Tags         *[]string `json:"tags"`
	Group        *string   `json:"group"`
	Archived     *bool     `json:"archived"`
	// id names a new skill, for a create that must happen once.
	id string
}

// maxSkillGroupLen caps a group name: it is a short heading, not a sentence.
const maxSkillGroupLen = 64

// ListSkills returns one project's skills, active first. An empty projectID
// lists every project.
func (o *Orchestrator) ListSkills(ctx context.Context, projectID string, includeArchived bool, query string) ([]model.Skill, error) {
	return o.st.ListSkills(ctx, store.SkillFilter{
		ProjectID:       projectID,
		IncludeArchived: includeArchived,
		Query:           strings.TrimSpace(query),
	})
}

// GetSkill returns one skill.
func (o *Orchestrator) GetSkill(ctx context.Context, id string) (*model.Skill, error) {
	skill, err := o.st.GetSkill(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: skill %s", ErrNotFound, id)
		}
		return nil, err
	}
	return skill, nil
}

// SkillFiles lists the supporting files loaded with a skill, without their
// bytes. A skill written in Delta Agent has none.
func (o *Orchestrator) SkillFiles(ctx context.Context, id string) ([]model.SkillFile, error) {
	if _, err := o.GetSkill(ctx, id); err != nil {
		return nil, err
	}
	return o.st.ListSkillFileInfo(ctx, id)
}

// SkillFile returns one supporting file of a skill for the read-only viewer:
// the text of a UTF-8 file, or only the media type of a binary one. filePath
// must match a stored path exactly (relative to the skill's folder).
func (o *Orchestrator) SkillFile(ctx context.Context, id, filePath string) (*model.SkillFileView, error) {
	if strings.TrimSpace(filePath) == "" {
		return nil, fmt.Errorf("%w: path is required", ErrInvalid)
	}
	if _, err := o.GetSkill(ctx, id); err != nil {
		return nil, err
	}
	stored, err := o.st.GetSkillFile(ctx, id, filePath)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: skill %s has no file %s", ErrNotFound, id, filePath)
		}
		return nil, err
	}
	shown := projectfs.Classify(path.Base(stored.Path), stored.Data)
	stored.Data = nil
	return &model.SkillFileView{
		SkillFile: *stored,
		Name:      shown.Name,
		MediaType: shown.MediaType,
		Text:      shown.Text,
		Content:   shown.Content,
		Truncated: shown.Truncated,
	}, nil
}

// CreateSkill validates and stores a skill in a project.
func (o *Orchestrator) CreateSkill(ctx context.Context, projectID string, in SkillInput) (*model.Skill, error) {
	return o.CreateSkillAs(ctx, Human, projectID, in)
}

// CreateSkillAs is CreateSkill on behalf of c. An agent's new skill reaches
// no task unless its group is new, which every named agent's context lists
// (authorizeSkillWrite).
func (o *Orchestrator) CreateSkillAs(ctx context.Context, c Caller, projectID string, in SkillInput) (*model.Skill, error) {
	if _, err := o.projectFor(ctx, projectID); err != nil {
		return nil, err
	}
	skill := model.Skill{ID: in.id, ProjectID: projectID}
	applySkillInput(&skill, in)
	if err := validateSkill(skill); err != nil {
		return nil, err
	}
	if err := o.authorizeSkillWrite(ctx, c, projectID, nil, &skill); err != nil {
		return nil, err
	}
	return o.st.CreateSkill(ctx, skill)
}

// UpdateSkill applies a partial update to a skill.
func (o *Orchestrator) UpdateSkill(ctx context.Context, id string, in SkillInput) (*model.Skill, error) {
	return o.UpdateSkillAs(ctx, Human, id, in)
}

// UpdateSkillAs is UpdateSkill on behalf of c. An agent cannot change a skill
// that later tasks read while its project runs anything above the agent's
// own mode (authorizeSkillWrite).
func (o *Orchestrator) UpdateSkillAs(ctx context.Context, c Caller, id string, in SkillInput) (*model.Skill, error) {
	skill, err := o.st.GetSkill(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: skill %s", ErrNotFound, id)
		}
		return nil, err
	}
	before := *skill
	applySkillInput(skill, in)
	if err := validateSkill(*skill); err != nil {
		return nil, err
	}
	if err := o.authorizeSkillWrite(ctx, c, before.ProjectID, &before, skill); err != nil {
		return nil, err
	}
	// The row was read with its previous updated_at; stamp the edit so the
	// store does not write the old value back. For a built-in skill this also
	// protects the edit from the untouched-row seed refresh.
	skill.UpdatedAt = time.Now().UTC()
	updated, err := o.st.UpdateSkill(ctx, *skill)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: skill %s", ErrNotFound, id)
		}
		return nil, err
	}
	return updated, nil
}

// DeleteSkill removes a skill and its profile attachments.
func (o *Orchestrator) DeleteSkill(ctx context.Context, id string) error {
	return o.DeleteSkillAs(ctx, Human, id)
}

// DeleteSkillAs is DeleteSkill on behalf of c, held like UpdateSkillAs:
// removing text later tasks read changes what they do too.
func (o *Orchestrator) DeleteSkillAs(ctx context.Context, c Caller, id string) error {
	if c.Agent {
		skill, err := o.GetSkill(ctx, id)
		if err != nil {
			return err
		}
		if err := o.authorizeSkillWrite(ctx, c, skill.ProjectID, skill, nil); err != nil {
			return err
		}
	}
	if err := o.st.DeleteSkill(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: skill %s", ErrNotFound, id)
		}
		return err
	}
	return nil
}

func applySkillInput(skill *model.Skill, in SkillInput) {
	if in.Name != nil {
		skill.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		skill.Description = strings.TrimSpace(*in.Description)
	}
	if in.WhenToUse != nil {
		skill.WhenToUse = strings.TrimSpace(*in.WhenToUse)
	}
	if in.Instructions != nil {
		skill.Instructions = strings.TrimSpace(*in.Instructions)
	}
	if in.Tags != nil {
		skill.Tags = *in.Tags
	}
	if in.Group != nil {
		skill.Group = store.NormalizeSkillGroup(*in.Group)
	}
	if in.Archived != nil {
		skill.Archived = *in.Archived
	}
}

func validateSkill(skill model.Skill) error {
	if strings.TrimSpace(skill.Name) == "" {
		return fmt.Errorf("%w: skill name is required", ErrInvalid)
	}
	if utf8.RuneCountInString(skill.Group) > maxSkillGroupLen {
		return fmt.Errorf("%w: skill group must be at most %d characters", ErrInvalid, maxSkillGroupLen)
	}
	return nil
}

// MemoryInput is a create/update payload for the memory library.
type MemoryInput struct {
	Content    *string   `json:"content"`
	Category   *string   `json:"category"`
	Importance *int      `json:"importance"`
	Pinned     *bool     `json:"pinned"`
	Tags       *[]string `json:"tags"`
	WhenToUse  *string   `json:"when_to_use"`
	Scope      *string   `json:"scope"`
	ProfileID  *string   `json:"profile_id"`
	RepoPath   *string   `json:"repo_path"`
	Source     *string   `json:"source"`
	Archived   *bool     `json:"archived"`
	// id is as in SkillInput.
	id string
}

// ListMemories returns memories matching the filter. A repo filter is expanded
// like a task repo so it matches stored task checkouts.
func (o *Orchestrator) ListMemories(ctx context.Context, f store.MemoryFilter) ([]model.Memory, error) {
	f.Scope = strings.TrimSpace(f.Scope)
	f.ProfileID = strings.TrimSpace(f.ProfileID)
	f.Category = strings.TrimSpace(f.Category)
	f.Query = strings.TrimSpace(f.Query)
	if f.RepoPath != "" {
		f.RepoPath = expandMemoryRepo(f.RepoPath)
	}
	return o.st.ListMemories(ctx, f)
}

// GetMemory returns one memory.
func (o *Orchestrator) GetMemory(ctx context.Context, id string) (*model.Memory, error) {
	m, err := o.st.GetMemory(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: memory %s", ErrNotFound, id)
		}
		return nil, err
	}
	return m, nil
}

// CreateMemory validates and stores a memory in a project.
func (o *Orchestrator) CreateMemory(ctx context.Context, projectID string, in MemoryInput) (*model.Memory, error) {
	return o.CreateMemoryAs(ctx, Human, projectID, in)
}

// CreateMemoryAs is CreateMemory on behalf of c. An agent cannot add a
// memory that later tasks read (pinned or important, or scoped to a
// repository) while its project runs anything above the agent's own mode
// (authorizeMemoryWrite).
func (o *Orchestrator) CreateMemoryAs(ctx context.Context, c Caller, projectID string, in MemoryInput) (*model.Memory, error) {
	project, err := o.projectFor(ctx, projectID)
	if err != nil {
		return nil, err
	}
	pid := ""
	if project != nil {
		pid = project.ID
	}
	m := model.Memory{
		ID:         in.id,
		ProjectID:  pid,
		Category:   "project",
		Importance: 3,
		Scope:      model.MemoryScopeGlobal,
		Source:     model.MemorySourceUser,
	}
	applyMemoryInput(&m, in)
	m.RepoPath = expandMemoryRepo(m.RepoPath)
	if err := o.maskMemory(ctx, &m, in); err != nil {
		return nil, err
	}
	if m.Scope == model.MemoryScopeProfile || m.ProfileID != "" {
		return nil, errAgentMemory()
	}
	if err := validateMemory(m); err != nil {
		return nil, err
	}
	if err := o.checkCallerRepoPath(ctx, c, project, m.RepoPath); err != nil {
		return nil, err
	}
	if err := o.authorizeMemoryWrite(ctx, c, pid, nil, &m); err != nil {
		return nil, err
	}
	return o.st.CreateMemory(ctx, m)
}

// maskMemory masks the text a memory input sets (redact.go). Memories reach
// every later task's context and the library search, so a secret value or a
// credential is replaced by its label, whoever wrote it; a value an agent
// needs is a secret it asks for, not a memory.
func (o *Orchestrator) maskMemory(ctx context.Context, m *model.Memory, in MemoryInput) error {
	if in.Content == nil && in.WhenToUse == nil {
		return nil
	}
	masker, err := o.maskerForWrite(ctx, m.ProjectID)
	if err != nil {
		return err
	}
	if in.Content != nil {
		m.Content = masker.Mask(m.Content)
	}
	if in.WhenToUse != nil {
		m.WhenToUse = masker.Mask(m.WhenToUse)
	}
	return nil
}

// UpdateMemory applies a partial update to a memory.
func (o *Orchestrator) UpdateMemory(ctx context.Context, id string, in MemoryInput) (*model.Memory, error) {
	return o.UpdateMemoryAs(ctx, Human, id, in)
}

// UpdateMemoryAs is UpdateMemory on behalf of c, held like CreateMemoryAs
// before and after the change.
func (o *Orchestrator) UpdateMemoryAs(ctx context.Context, c Caller, id string, in MemoryInput) (*model.Memory, error) {
	m, err := o.st.GetMemory(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: memory %s", ErrNotFound, id)
		}
		return nil, err
	}
	before := *m
	applyMemoryInput(m, in)
	m.RepoPath = expandMemoryRepo(m.RepoPath)
	if err := o.maskMemory(ctx, m, in); err != nil {
		return nil, err
	}
	// A memory of an archived agent can be edited where it is or moved to the
	// project or a repository, and nothing moves to an agent any more.
	if m.Scope != model.MemoryScopeProfile {
		if in.ProfileID != nil && m.ProfileID != "" {
			return nil, errAgentMemory()
		}
		m.ProfileID = ""
	} else if before.Scope != model.MemoryScopeProfile || m.ProfileID != before.ProfileID {
		return nil, errAgentMemory()
	}
	if err := validateMemory(*m); err != nil {
		return nil, err
	}
	if m.RepoPath != "" && c.limited() {
		project, err := o.projectFor(ctx, m.ProjectID)
		if err != nil {
			return nil, err
		}
		if err := o.checkCallerRepoPath(ctx, c, project, m.RepoPath); err != nil {
			return nil, err
		}
	}
	if err := o.authorizeMemoryWrite(ctx, c, before.ProjectID, &before, m); err != nil {
		return nil, err
	}
	// The row was read with its previous updated_at; stamp the edit so the
	// store does not write the old value back and hide the change.
	m.UpdatedAt = time.Now().UTC()
	updated, err := o.st.UpdateMemory(ctx, *m)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: memory %s", ErrNotFound, id)
		}
		return nil, err
	}
	return updated, nil
}

// DeleteMemory removes one memory.
func (o *Orchestrator) DeleteMemory(ctx context.Context, id string) error {
	return o.DeleteMemoryAs(ctx, Human, id)
}

// DeleteMemoryAs is DeleteMemory on behalf of c, held like UpdateMemoryAs.
func (o *Orchestrator) DeleteMemoryAs(ctx context.Context, c Caller, id string) error {
	if c.Agent {
		m, err := o.GetMemory(ctx, id)
		if err != nil {
			return err
		}
		if err := o.authorizeMemoryWrite(ctx, c, m.ProjectID, m, nil); err != nil {
			return err
		}
	}
	if err := o.st.DeleteMemory(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: memory %s", ErrNotFound, id)
		}
		return err
	}
	return nil
}

func applyMemoryInput(m *model.Memory, in MemoryInput) {
	if in.Content != nil {
		m.Content = strings.TrimSpace(*in.Content)
	}
	if in.Category != nil {
		m.Category = strings.TrimSpace(*in.Category)
	}
	if m.Category == "" {
		m.Category = "project"
	}
	if in.Importance != nil {
		m.Importance = *in.Importance
	}
	if in.Pinned != nil {
		m.Pinned = *in.Pinned
	}
	if in.Tags != nil {
		m.Tags = *in.Tags
	}
	if in.WhenToUse != nil {
		m.WhenToUse = strings.TrimSpace(*in.WhenToUse)
	}
	if in.Scope != nil {
		m.Scope = strings.TrimSpace(*in.Scope)
	}
	if in.ProfileID != nil {
		m.ProfileID = strings.TrimSpace(*in.ProfileID)
	}
	if in.RepoPath != nil {
		m.RepoPath = strings.TrimSpace(*in.RepoPath)
	}
	if in.Source != nil {
		m.Source = strings.TrimSpace(*in.Source)
	}
	if in.Archived != nil {
		m.Archived = *in.Archived
	}
}

// errAgentMemory refuses to give a named agent a memory.
func errAgentMemory() error {
	return fmt.Errorf("%w: named agents were archived and take no new memories; use scope global (the project) or repo", ErrInvalid)
}

func validateMemory(m model.Memory) error {
	if strings.TrimSpace(m.Content) == "" {
		return fmt.Errorf("%w: memory content is required", ErrInvalid)
	}
	if m.Importance < 1 || m.Importance > 5 {
		return fmt.Errorf("%w: memory importance must be between 1 and 5", ErrInvalid)
	}
	switch m.Scope {
	case model.MemoryScopeGlobal:
	case model.MemoryScopeProfile:
		// Only one that was the agent's already (UpdateMemoryAs).
	case model.MemoryScopeRepo:
		if m.RepoPath == "" {
			return fmt.Errorf("%w: repo_path is required for a repo-scoped memory", ErrInvalid)
		}
		m.RepoPath = expandMemoryRepo(m.RepoPath)
	default:
		return fmt.Errorf("%w: memory scope must be global or repo", ErrInvalid)
	}
	switch m.Source {
	case model.MemorySourceUser, model.MemorySourceManual, model.MemorySourceLearned:
	default:
		return fmt.Errorf("%w: memory source must be user, manual or learned", ErrInvalid)
	}
	return nil
}

func expandMemoryRepo(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	return config.Expand(path)
}
