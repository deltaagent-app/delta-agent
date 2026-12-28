package orchestrator

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strings"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/learnings"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// ListLearnings returns the learning inbox. Empty filters mean every project,
// every status.
func (o *Orchestrator) ListLearnings(ctx context.Context, f store.LearningFilter) ([]model.Learning, error) {
	f.Status = strings.TrimSpace(f.Status)
	if f.Status != "" {
		switch f.Status {
		case model.LearningStatusProposed, model.LearningStatusAccepted, model.LearningStatusDismissed:
		default:
			return nil, fmt.Errorf("%w: status must be proposed, accepted or dismissed", ErrInvalid)
		}
	}
	f.Kind = strings.TrimSpace(f.Kind)
	if f.Kind != "" && f.Kind != model.LearningKindMemory && f.Kind != model.LearningKindSkill {
		return nil, fmt.Errorf("%w: kind must be memory or skill", ErrInvalid)
	}
	return o.st.ListLearnings(ctx, f)
}

// TaskLearnings returns the proposals made during one task.
func (o *Orchestrator) TaskLearnings(ctx context.Context, taskID, status string) ([]model.Learning, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	return o.ListLearnings(ctx, store.LearningFilter{TaskID: taskID, Status: status})
}

var msgLearningsProposed = i18n.Define("server.status.learningsProposed",
	"{count, plural, one {# learning proposal} other {# learning proposals}} waiting in the library for review.",
	"Status line in a task's conversation. The library is the Library page, where learnings are reviewed.")

// captureLearnings parses an agent message and records any proposals. It is
// idempotent: the (task, fingerprint) key means re-reading a transcript only
// adds rows that were never seen. Failures are logged, never fatal.
func (o *Orchestrator) captureLearnings(ctx context.Context, taskID, runID, content string) {
	if !learnings.Contains(content) {
		return
	}
	_, proposals := learnings.Extract(content)
	if len(proposals) == 0 {
		return
	}
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil {
		if err != nil {
			o.log.Debug("learnings: load task", "task", taskID, "err", err)
		}
		return
	}
	created := 0
	for _, p := range proposals {
		row := model.Learning{
			ProjectID:   task.ProjectID,
			TaskID:      taskID,
			RunID:       runID,
			ProfileID:   task.ProfileID,
			Kind:        p.Kind,
			Title:       p.Title,
			Summary:     p.Summary,
			Content:     p.Content,
			Category:    p.Category,
			Importance:  p.Importance,
			WhenToUse:   p.WhenToUse,
			Group:       p.Group,
			Tags:        p.Tags,
			Fingerprint: learningFingerprint(p),
		}
		if row.Kind == model.LearningKindMemory && row.Title == "" {
			row.Title = firstLine(row.Content)
		}
		_, isNew, err := o.st.CreateLearning(ctx, row)
		if err != nil {
			o.log.Warn("learnings: store proposal", "task", taskID, "err", err)
			continue
		}
		if !isNew {
			continue
		}
		created++
	}
	if created == 0 {
		return
	}
	o.timeline(ctx, taskID, runID, "learning.proposed", map[string]any{"count": created})
	o.appendRunStatus(ctx, taskID, runID, msgLearningsProposed, i18n.Args{"count": created})
	o.publish(events.LearningProposed, taskID, runID, 0)
}

// AcceptLearningInput optionally links an existing library row instead of
// creating a new one. The task detail's "Edit" flow saves through the normal
// dialog and then marks the proposal accepted with the new id.
//
// Group overrides the group a skill proposal suggested; "" files the skill
// as ungrouped and nil keeps the proposal's. It applies only when the accept
// creates a skill, never to a linked one or a memory.
//
// Scope says where a new memory goes: "global", the project, or "repo", the
// repository of the task that proposed it. It may be left out, which means the
// project, unless the proposal came from a task with a named agent's settings:
// it was written as that agent's own, so a person decides who reads it.
type AcceptLearningInput struct {
	MemoryID string  `json:"memory_id"`
	SkillID  string  `json:"skill_id"`
	Group    *string `json:"group"`
	Scope    string  `json:"scope"`
}

// AcceptLearningResult is the accepted proposal plus the library row it
// produced or was linked to.
type AcceptLearningResult struct {
	Learning *model.Learning `json:"learning"`
	Memory   *model.Memory   `json:"memory,omitempty"`
	Skill    *model.Skill    `json:"skill,omitempty"`
}

// AcceptLearning turns one proposal into a library row with source=learned.
func (o *Orchestrator) AcceptLearning(ctx context.Context, id string, in AcceptLearningInput) (*AcceptLearningResult, error) {
	learning, err := o.st.GetLearning(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: learning %s", ErrNotFound, id)
		}
		return nil, err
	}
	if learning.Status != model.LearningStatusProposed {
		return nil, conflict("learning %s is already %s", id, learning.Status)
	}
	result := &AcceptLearningResult{}
	switch learning.Kind {
	case model.LearningKindMemory:
		memory, err := o.acceptMemory(ctx, learning, strings.TrimSpace(in.MemoryID), strings.TrimSpace(in.Scope))
		if err != nil {
			return nil, err
		}
		result.Memory = memory
		result.Learning, err = o.st.SetLearningStatus(ctx, id, model.LearningStatusAccepted, memory.ID)
		if err != nil {
			return nil, err
		}
	case model.LearningKindSkill:
		skill, err := o.acceptSkill(ctx, learning, strings.TrimSpace(in.SkillID), in.Group)
		if err != nil {
			return nil, err
		}
		result.Skill = skill
		result.Learning, err = o.st.SetLearningStatus(ctx, id, model.LearningStatusAccepted, skill.ID)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w: unknown learning kind %q", ErrInvalid, learning.Kind)
	}
	o.timeline(ctx, learning.TaskID, learning.RunID, "learning.accepted", map[string]any{
		"learning": id, "kind": learning.Kind, "library_id": result.Learning.AcceptedID,
	})
	o.publish(events.LearningUpdated, learning.TaskID, learning.RunID, 0)
	return result, nil
}

func (o *Orchestrator) acceptMemory(ctx context.Context, learning *model.Learning, existingID, scope string) (*model.Memory, error) {
	if existingID != "" {
		memory, err := o.GetMemory(ctx, existingID)
		if err != nil {
			return nil, err
		}
		if memory.Archived {
			return nil, fmt.Errorf("%w: memory %s is archived", ErrInvalid, existingID)
		}
		return memory, nil
	}
	scope, repo, err := o.learningScope(ctx, learning, scope)
	if err != nil {
		return nil, err
	}
	content := learning.Content
	if strings.TrimSpace(content) == "" {
		content = learning.Title
	}
	category := learning.Category
	if category == "" {
		category = "project"
	}
	importance := learning.Importance
	if importance < 1 || importance > 5 {
		importance = 3
	}
	learnedSource := model.MemorySourceLearned
	memory, err := o.CreateMemory(ctx, learning.ProjectID, MemoryInput{
		Content:    &content,
		Category:   &category,
		Importance: &importance,
		Tags:       &learning.Tags,
		WhenToUse:  &learning.WhenToUse,
		Scope:      &scope,
		RepoPath:   &repo,
		Source:     &learnedSource,
	})
	if err != nil {
		return nil, err
	}
	return memory, nil
}

// learningScope is where an accepted memory goes: the scope asked for, or the
// project when none was, and its repository for scope repo.
func (o *Orchestrator) learningScope(ctx context.Context, learning *model.Learning, scope string) (string, string, error) {
	switch scope {
	case "", model.MemoryScopeRepo:
		task, err := o.st.GetTask(ctx, learning.TaskID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return "", "", err
		}
		if scope == model.MemoryScopeRepo {
			if task == nil || task.RepoPath == "" {
				return "", "", fmt.Errorf("%w: the task that proposed this has no repository; use scope global", ErrInvalid)
			}
			return scope, task.RepoPath, nil
		}
		if learning.ProfileID != "" || (task != nil && task.ContextInputs != nil && task.ContextInputs.Kept != nil) {
			return "", "", fmt.Errorf("%w: a named agent learned this for itself; say where it goes now: scope global (the project) or repo", ErrInvalid)
		}
		return model.MemoryScopeGlobal, "", nil
	case model.MemoryScopeGlobal:
		return scope, "", nil
	}
	return "", "", fmt.Errorf("%w: scope must be global or repo", ErrInvalid)
}

func (o *Orchestrator) acceptSkill(ctx context.Context, learning *model.Learning, existingID string, groupOverride *string) (*model.Skill, error) {
	var skill *model.Skill
	if existingID != "" {
		found, err := o.GetSkill(ctx, existingID)
		if err != nil {
			return nil, err
		}
		if found.Archived {
			return nil, fmt.Errorf("%w: skill %s is archived", ErrInvalid, existingID)
		}
		skill = found
	} else {
		name := strings.TrimSpace(learning.Title)
		if name == "" {
			name = firstLine(learning.Content)
		}
		description := strings.TrimSpace(learning.Summary)
		instructions := learning.Content
		if strings.TrimSpace(instructions) == "" {
			instructions = name
		}
		group := learning.Group
		if groupOverride != nil {
			group = *groupOverride
		}
		// Reuse the spelling of a group the project already has, so a proposal
		// for "code review" joins "Code review" instead of starting a twin.
		if groups, err := o.projectSkillGroups(ctx, learning.ProjectID, true); err == nil {
			group = canonicalSkillGroup(group, groups)
		}
		created, err := o.CreateSkill(ctx, learning.ProjectID, SkillInput{
			Name:         &name,
			Description:  &description,
			WhenToUse:    &learning.WhenToUse,
			Instructions: &instructions,
			Tags:         &learning.Tags,
			Group:        &group,
		})
		if err != nil {
			return nil, err
		}
		skill = created
	}
	return skill, nil
}

// projectSkillGroups lists the distinct groups the project's active skills use,
// sorted case-insensitively, keeping the first spelling of each. Without
// builtins, a group only the seeded platform guides use (Delta Agent, Artifacts)
// is left out: a learned method rarely belongs among them.
func (o *Orchestrator) projectSkillGroups(ctx context.Context, projectID string, builtins bool) ([]string, error) {
	if strings.TrimSpace(projectID) == "" {
		return nil, nil
	}
	skills, err := o.st.ListSkills(ctx, store.SkillFilter{ProjectID: projectID})
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var groups []string
	for _, skill := range skills {
		group := store.NormalizeSkillGroup(skill.Group)
		if group == "" || (!builtins && skill.BuiltinKey != "") {
			continue
		}
		key := strings.ToLower(group)
		if seen[key] {
			continue
		}
		seen[key] = true
		groups = append(groups, group)
	}
	sort.SliceStable(groups, func(i, j int) bool {
		return strings.ToLower(groups[i]) < strings.ToLower(groups[j])
	})
	return groups, nil
}

// canonicalSkillGroup normalizes group and, when it matches an existing group
// apart from case, returns that group's spelling.
func canonicalSkillGroup(group string, existing []string) string {
	group = store.NormalizeSkillGroup(group)
	for _, name := range existing {
		if strings.EqualFold(name, group) {
			return name
		}
	}
	return group
}

// DismissLearning hides a proposal. A dismissal is permanent for this task
// because the fingerprint key prevents the transcript from proposing it again.
func (o *Orchestrator) DismissLearning(ctx context.Context, id string) (*model.Learning, error) {
	learning, err := o.st.GetLearning(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: learning %s", ErrNotFound, id)
		}
		return nil, err
	}
	if learning.Status == model.LearningStatusDismissed {
		return learning, nil
	}
	if learning.Status == model.LearningStatusAccepted {
		return nil, conflict("learning %s was already accepted", id)
	}
	updated, err := o.st.SetLearningStatus(ctx, id, model.LearningStatusDismissed, "")
	if err != nil {
		return nil, err
	}
	o.timeline(ctx, learning.TaskID, learning.RunID, "learning.dismissed", map[string]any{"learning": id})
	o.publish(events.LearningUpdated, learning.TaskID, learning.RunID, 0)
	return updated, nil
}

func learningFingerprint(p learnings.Proposal) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		p.Kind, p.Title, p.Content, p.WhenToUse,
	}, "\x00")))
	return fmt.Sprintf("%x", sum[:])
}

// firstLine is a small heading for a proposal: the first non-empty line,
// trimmed to a readable length.
func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return truncate(line, 90)
		}
	}
	return "Learning"
}

func pluralSuffix(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
