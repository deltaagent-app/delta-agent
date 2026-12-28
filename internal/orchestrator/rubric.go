package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

const (
	maxRubricCriteria   = 12
	maxRubricCriterion  = 300
	maxRubricName       = 120
	maxRubricDesc       = 1000
	maxRubricCheckNote  = 500
	rubricIncompleteMsg = "confirm the remaining criteria or close the task with an explicit override"
)

// ErrRubricIncomplete reports that a task cannot be marked done because its
// definition of done still has open criteria. The message carries the count.
var ErrRubricIncomplete = errors.New("rubric_incomplete")

// RubricInput is a create/update payload for the rubric library.
type RubricInput struct {
	Name        *string   `json:"name"`
	Description *string   `json:"description"`
	Criteria    *[]string `json:"criteria"`
	// CheckIDs binds criteria to project checks, aligned with the criteria
	// ("" leaves a criterion unbound). When criteria change without it, each
	// criterion keeps the binding of an old criterion with the same text.
	CheckIDs *[]string `json:"check_ids"`
	Archived *bool     `json:"archived"`
}

// RubricView is a rubric with usage counts for the library.
type RubricView struct {
	model.Rubric
	// UsedBy counts the schedules and triggers that keep it from an archived
	// named agent.
	UsedBy int `json:"used_by"`
}

// ListRubrics returns one project's rubrics, active first.
func (o *Orchestrator) ListRubrics(ctx context.Context, projectID string, includeArchived bool, query string) ([]RubricView, error) {
	rubrics, err := o.st.ListRubrics(ctx, store.RubricFilter{
		ProjectID:       projectID,
		IncludeArchived: includeArchived,
		Query:           strings.TrimSpace(query),
	})
	if err != nil {
		return nil, err
	}
	out := make([]RubricView, 0, len(rubrics))
	for _, rubric := range rubrics {
		count, err := o.st.CountRubricKept(ctx, rubric.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, RubricView{Rubric: rubric, UsedBy: count})
	}
	return out, nil
}

// GetRubric returns one rubric.
func (o *Orchestrator) GetRubric(ctx context.Context, id string) (*model.Rubric, error) {
	rubric, err := o.st.GetRubric(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: rubric %s", ErrNotFound, id)
		}
		return nil, err
	}
	return rubric, nil
}

// CreateRubric validates and stores a definition of done.
func (o *Orchestrator) CreateRubric(ctx context.Context, projectID string, in RubricInput) (*model.Rubric, error) {
	return o.createRubric(ctx, "", projectID, in)
}

// createRubric is CreateRubric under a given id, once; "" picks one.
func (o *Orchestrator) createRubric(ctx context.Context, id, projectID string, in RubricInput) (*model.Rubric, error) {
	if _, err := o.projectFor(ctx, projectID); err != nil {
		return nil, err
	}
	o.definitions.Lock()
	defer o.definitions.Unlock()
	if id != "" {
		if made, err := o.st.GetRubric(ctx, id); err == nil || !errors.Is(err, store.ErrNotFound) {
			return made, err
		}
	}
	rubric := model.Rubric{ID: id, ProjectID: projectID}
	applyRubricInput(&rubric, in)
	if err := validateRubric(rubric); err != nil {
		return nil, err
	}
	if err := o.validateRubricChecks(ctx, &rubric); err != nil {
		return nil, err
	}
	return o.st.CreateRubric(ctx, rubric)
}

// UpdateRubric applies a partial update.
func (o *Orchestrator) UpdateRubric(ctx context.Context, id string, in RubricInput) (*model.Rubric, error) {
	return o.updateRubric(ctx, id, in, nil)
}

// updateRubric is UpdateRubric, unless ok refuses the rubric as it is now.
func (o *Orchestrator) updateRubric(ctx context.Context, id string, in RubricInput, ok func(now model.Rubric) error) (*model.Rubric, error) {
	o.definitions.Lock()
	defer o.definitions.Unlock()
	rubric, err := o.GetRubric(ctx, id)
	if err != nil {
		return nil, err
	}
	if ok != nil {
		if err := ok(*rubric); err != nil {
			return nil, err
		}
	}
	applyRubricInput(rubric, in)
	if err := validateRubric(*rubric); err != nil {
		return nil, err
	}
	if err := o.validateRubricChecks(ctx, rubric); err != nil {
		return nil, err
	}
	// The row was read with its previous updated_at; stamp the edit so the
	// store does not write the old value back and hide the change.
	rubric.UpdatedAt = time.Now().UTC()
	updated, err := o.st.UpdateRubric(ctx, *rubric)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: rubric %s", ErrNotFound, id)
		}
		return nil, err
	}
	return updated, nil
}

// DeleteRubric removes a rubric. Tasks keep their snapshot; the
// schedules and triggers that keep it start tasks without a rubric.
func (o *Orchestrator) DeleteRubric(ctx context.Context, id string) error {
	if err := o.st.DeleteRubric(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: rubric %s", ErrNotFound, id)
		}
		return err
	}
	return nil
}

// TaskRubric returns the task's criteria snapshot and recorded checks.
func (o *Orchestrator) TaskRubric(ctx context.Context, taskID string) ([]string, []model.RubricCheck, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	if task == nil {
		return nil, nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	checks, err := o.st.ListRubricChecks(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	return task.Rubric, checks, nil
}

// RubricCheckInput is the payload for one review verdict.
type RubricCheckInput struct {
	Position int    `json:"position"`
	State    string `json:"state"`
	Note     string `json:"note"`
}

// SetRubricCheck records the human verdict for one criterion and returns the
// refreshed task. A terminal task keeps its review frozen.
func (o *Orchestrator) SetRubricCheck(ctx context.Context, taskID string, in RubricCheckInput) (*model.TaskView, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	if len(task.Rubric) == 0 {
		return nil, fmt.Errorf("%w: task %s has no rubric", ErrInvalid, taskID)
	}
	if in.Position < 0 || in.Position >= len(task.Rubric) {
		return nil, fmt.Errorf("%w: rubric position %d is out of range", ErrInvalid, in.Position)
	}
	state := strings.TrimSpace(in.State)
	if state == "" {
		state = model.RubricStatePass
	}
	if state != model.RubricStatePass && state != model.RubricStateOpen {
		return nil, fmt.Errorf("%w: rubric state must be pass or open", ErrInvalid)
	}
	note := strings.TrimSpace(in.Note)
	if len([]rune(note)) > maxRubricCheckNote {
		return nil, fmt.Errorf("%w: rubric note is longer than %d characters", ErrInvalid, maxRubricCheckNote)
	}
	switch task.Status {
	case model.TaskDone, model.TaskFailed:
		return nil, conflict("task %s is %s; its review is closed", taskID, task.Status)
	}
	if err := o.st.SetRubricCheck(ctx, taskID, in.Position, state, note); err != nil {
		return nil, err
	}
	runID := ""
	if run, err := o.st.LatestRun(ctx, taskID); err == nil && run != nil {
		runID = run.ID
	}
	o.timeline(ctx, taskID, runID, "rubric.checked", map[string]any{
		"position": in.Position, "state": state,
	})
	o.publish(events.TaskUpdated, taskID, runID, 0)
	return o.GetTask(ctx, taskID)
}

// rubricGate refuses completion while criteria remain open. A task without a
// rubric always passes.
func (o *Orchestrator) rubricGate(ctx context.Context, task model.Task) error {
	if len(task.Rubric) == 0 {
		return nil
	}
	checks, err := o.st.ListRubricChecks(ctx, task.ID)
	if err != nil {
		return err
	}
	passed := 0
	for _, c := range checks {
		if c.State == model.RubricStatePass && c.Position >= 0 && c.Position < len(task.Rubric) {
			passed++
		}
	}
	if passed < len(task.Rubric) {
		return &rubricIncompleteError{passed: passed, total: len(task.Rubric)}
	}
	return nil
}

// rubricIncompleteError is rubricGate's refusal, with how many criteria are
// confirmed. It is ErrRubricIncomplete.
type rubricIncompleteError struct{ passed, total int }

func (e *rubricIncompleteError) Error() string {
	return fmt.Sprintf("%s: %d of %d criteria confirmed; %s", ErrRubricIncomplete, e.passed, e.total, rubricIncompleteMsg)
}

func (e *rubricIncompleteError) Unwrap() error { return ErrRubricIncomplete }

// resolveTaskRubric picks the explicit rubric, else the one in kept settings.
// An explicit archived or unknown rubric is invalid; an archived kept one is
// ignored so an old library edit cannot block new tasks. A rubric of another
// project is always refused.
func (o *Orchestrator) resolveTaskRubric(ctx context.Context, projectID, explicitID string, profile *model.AgentProfile) (*model.Rubric, error) {
	id := strings.TrimSpace(explicitID)
	if id == "" && profile != nil {
		id = strings.TrimSpace(profile.RubricID)
	}
	if id == "" {
		return nil, nil
	}
	rubric, err := o.st.GetRubric(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			if strings.TrimSpace(explicitID) != "" {
				return nil, fmt.Errorf("%w: rubric %s not found", ErrInvalid, id)
			}
			return nil, nil
		}
		return nil, err
	}
	if !sameProject(rubric.ProjectID, projectID) {
		return nil, fmt.Errorf("%w: rubric %s belongs to another project", ErrInvalid, id)
	}
	if rubric.Archived {
		if strings.TrimSpace(explicitID) != "" {
			return nil, fmt.Errorf("%w: rubric %s is archived", ErrInvalid, id)
		}
		return nil, nil
	}
	return rubric, nil
}

func applyRubricInput(rubric *model.Rubric, in RubricInput) {
	if in.Name != nil {
		rubric.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		rubric.Description = strings.TrimSpace(*in.Description)
	}
	if in.Criteria != nil {
		old, oldIDs := rubric.Criteria, rubric.CheckIDs
		rubric.Criteria = *in.Criteria
		if in.CheckIDs == nil && len(oldIDs) == len(old) {
			// Keep each binding with its criterion's text, so reordering or
			// editing other criteria does not move a binding.
			byText := make(map[string]string, len(old))
			for i, c := range old {
				if oldIDs[i] != "" {
					byText[strings.ToLower(strings.TrimSpace(c))] = oldIDs[i]
				}
			}
			ids := make([]string, len(rubric.Criteria))
			for i, c := range rubric.Criteria {
				ids[i] = byText[strings.ToLower(strings.TrimSpace(c))]
			}
			rubric.CheckIDs = ids
		}
	}
	if in.CheckIDs != nil {
		rubric.CheckIDs = append([]string(nil), (*in.CheckIDs)...)
	}
	if in.Archived != nil {
		rubric.Archived = *in.Archived
	}
}

// validateRubricChecks normalises a rubric's check binding: it is padded to
// the criteria, every bound id must be a check of the rubric's project, and
// a binding with nothing bound is dropped.
func (o *Orchestrator) validateRubricChecks(ctx context.Context, rubric *model.Rubric) error {
	if len(rubric.CheckIDs) > len(rubric.Criteria) {
		return fmt.Errorf("%w: check_ids has %d entries for %d criteria",
			ErrInvalid, len(rubric.CheckIDs), len(rubric.Criteria))
	}
	ids := make([]string, len(rubric.Criteria))
	bound := false
	for i := range rubric.CheckIDs {
		id := strings.TrimSpace(rubric.CheckIDs[i])
		if id == "" {
			continue
		}
		check, err := o.st.GetCheck(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("%w: criterion %d names unknown check %s", ErrInvalid, i+1, id)
			}
			return err
		}
		if check.ProjectID != rubric.ProjectID {
			return fmt.Errorf("%w: criterion %d names check %s of another project", ErrInvalid, i+1, id)
		}
		ids[i] = id
		bound = true
	}
	if bound {
		rubric.CheckIDs = ids
	} else {
		rubric.CheckIDs = nil
	}
	return nil
}

func validateRubric(rubric model.Rubric) error {
	if strings.TrimSpace(rubric.Name) == "" {
		return fmt.Errorf("%w: rubric name is required", ErrInvalid)
	}
	if len([]rune(rubric.Name)) > maxRubricName {
		return fmt.Errorf("%w: rubric name is longer than %d characters", ErrInvalid, maxRubricName)
	}
	if len([]rune(rubric.Description)) > maxRubricDesc {
		return fmt.Errorf("%w: rubric description is longer than %d characters", ErrInvalid, maxRubricDesc)
	}
	if len(rubric.Criteria) == 0 {
		return fmt.Errorf("%w: a rubric needs at least one criterion", ErrInvalid)
	}
	if len(rubric.Criteria) > maxRubricCriteria {
		return fmt.Errorf("%w: a rubric may have at most %d criteria", ErrInvalid, maxRubricCriteria)
	}
	seen := make(map[string]bool, len(rubric.Criteria))
	for i, raw := range rubric.Criteria {
		criterion := strings.TrimSpace(raw)
		if criterion == "" {
			return fmt.Errorf("%w: criterion %d is empty", ErrInvalid, i+1)
		}
		if len([]rune(criterion)) > maxRubricCriterion {
			return fmt.Errorf("%w: criterion %d is longer than %d characters", ErrInvalid, i+1, maxRubricCriterion)
		}
		key := strings.ToLower(criterion)
		if seen[key] {
			return fmt.Errorf("%w: criterion %d duplicates an earlier one", ErrInvalid, i+1)
		}
		seen[key] = true
		rubric.Criteria[i] = criterion
	}
	return nil
}
