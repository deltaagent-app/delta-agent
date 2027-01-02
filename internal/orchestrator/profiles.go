package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// ProfileView is a profile with its attached skills and profile-scoped
// memories. The list endpoint keeps Skills/Memories empty to stay compact; the
// detail endpoint fills them.
type ProfileView struct {
	model.AgentProfile
	Skills   []model.Skill  `json:"skills,omitempty"`
	Memories []model.Memory `json:"memories,omitempty"`
}

// RefuseProfileWrite answers a client that still creates, changes or deletes a
// named agent. They were archived and stay as they were: old tasks show them,
// and a person may read one to use its text again.
func (o *Orchestrator) RefuseProfileWrite() error {
	return errNamedAgentsArchived()
}

// ListProfiles returns one project's named agents with stats. They are all
// archived, so includeArchived decides whether there are any. An empty
// projectID lists every project.
func (o *Orchestrator) ListProfiles(ctx context.Context, projectID string, includeArchived bool, query string) ([]ProfileView, error) {
	profiles, err := o.st.ListProfiles(ctx, store.ProfileFilter{
		ProjectID:       projectID,
		IncludeArchived: includeArchived,
		Query:           strings.TrimSpace(query),
	})
	if err != nil {
		return nil, err
	}
	out := make([]ProfileView, 0, len(profiles))
	for _, profile := range profiles {
		stats, err := o.st.CountProfileStats(ctx, profile.ID)
		if err != nil {
			return nil, err
		}
		profile.Stats = stats
		out = append(out, ProfileView{AgentProfile: profile})
	}
	return out, nil
}

// GetProfile returns one profile with stats, attached skills and its
// profile-scoped memories.
func (o *Orchestrator) GetProfile(ctx context.Context, id string) (*ProfileView, error) {
	profile, err := o.st.GetProfile(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: profile %s", ErrNotFound, id)
		}
		return nil, err
	}
	stats, err := o.st.CountProfileStats(ctx, profile.ID)
	if err != nil {
		return nil, err
	}
	profile.Stats = stats
	skills, err := o.st.ListProfileSkills(ctx, profile.ID)
	if err != nil {
		return nil, err
	}
	memories, err := o.st.ListMemories(ctx, store.MemoryFilter{
		Scope:     model.MemoryScopeProfile,
		ProfileID: profile.ID,
	})
	if err != nil {
		return nil, err
	}
	return &ProfileView{AgentProfile: *profile, Skills: skills, Memories: memories}, nil
}

// ProfileStats returns the work aggregate for one profile.
func (o *Orchestrator) ProfileStats(ctx context.Context, id string) (*model.ProfileStats, error) {
	if _, err := o.st.GetProfile(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: profile %s", ErrNotFound, id)
		}
		return nil, err
	}
	return o.st.CountProfileStats(ctx, id)
}

// ProfileWork returns the profile's compact task summaries, newest update
// first, with their latest run and the profile summary attached.
func (o *Orchestrator) ProfileWork(ctx context.Context, id string, limit int) ([]model.TaskSummary, error) {
	profile, err := o.st.GetProfile(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: profile %s", ErrNotFound, id)
		}
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	tasks, err := o.st.ListProfileWork(ctx, id, limit)
	if err != nil {
		return nil, err
	}
	positions, posErr := o.st.QueuePositions(ctx)
	if posErr != nil {
		o.log.Debug("profile work: queue positions", "err", posErr)
	}
	summary := profileSummaryOf(*profile)
	out := make([]model.TaskSummary, 0, len(tasks))
	usages := o.loadTaskUsages(ctx, taskIDsOf(tasks))
	for _, task := range tasks {
		view := model.TaskSummaryOf(task)
		view.Profile = summary
		view.QueuePosition = positions[task.ID]
		view.Warning, view.WarningMsgs = o.taskWarnings(ctx, task)
		run, err := o.st.LatestRun(ctx, task.ID)
		if err == nil {
			view.Run = model.RunSummaryOf(run)
		}
		view.SandboxState, _ = o.taskSandboxState(ctx, task, run)
		view.Usage = taskUsageSummaryOf(usages[task.ID], view.Run)
		out = append(out, view)
	}
	return out, nil
}

func profileSummaryOf(profile model.AgentProfile) *model.ProfileSummary {
	return &model.ProfileSummary{
		ID: profile.ID, Name: profile.Name, Role: profile.Role,
		Emoji: profile.Emoji, Accent: profile.Accent,
	}
}
