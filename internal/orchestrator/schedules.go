package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

const (
	// scheduleTick is how often the scheduler looks for due schedules. Schedule
	// creation and updates nudge it earlier.
	scheduleTick = 30 * time.Second
)

// ScheduleInput is the create/update payload for a recurring task. Pointer
// fields let PATCH keep the stored value for absent members.
type ScheduleInput struct {
	Name   *string `json:"name"`
	Prompt *string `json:"prompt"`
	// ProfileID is refused: named agents were archived.
	ProfileID   *string `json:"profile_id"`
	TemplateID  *string `json:"template_id"`
	RepoPath    *string `json:"repo_path"`
	AgentKind   *string `json:"agent_kind"`
	AgentModel  *string `json:"agent_model"`
	AgentEffort *string `json:"agent_effort"`
	Worktree    *bool   `json:"worktree"`
	// DropKeptSettings removes the settings kept from a named agent. What the
	// schedule stores itself stays: its agent, model, effort, worktree and
	// permission mode.
	DropKeptSettings bool `json:"drop_kept_settings"`
	// PermissionMode is the mode the schedule's tasks run with. On create,
	// absent or "" takes the template's, then the project's unattended
	// default; on update absent keeps it and "" resolves again, from the
	// template, the kept settings, then the project.
	PermissionMode *string `json:"permission_mode"`
	// Kind is "interval" (the default) or "calendar".
	Kind            *string `json:"kind"`
	IntervalMinutes *int    `json:"interval_minutes"`
	// Times ("HH:MM"), Weekdays ("mon".."sun", empty = every day) and
	// Timezone (IANA, empty = the server's zone) define a calendar.
	Times     *[]string `json:"times"`
	Weekdays  *[]string `json:"weekdays"`
	Timezone  *string   `json:"timezone"`
	MissedRun *string   `json:"missed_run"`
	Enabled   *bool     `json:"enabled"`

	// id is a new schedule's id, for what has to know that beforehand
	// (thread_automation_actions.go).
	id string
}

// SchedulePreviewInput asks when a cadence would run. ScheduleID names a
// stored schedule the cadence fields are applied to, as a PATCH would; without
// it they describe a new schedule. Only the cadence fields are read.
type SchedulePreviewInput struct {
	ScheduleInput
	ScheduleID string `json:"schedule_id"`
	// Count is the number of runs to list: 1..10, default 3.
	Count int `json:"count"`
}

// SchedulePreview is the answer: the normalized cadence and its next runs.
type SchedulePreview struct {
	Kind            string      `json:"kind"`
	IntervalMinutes int         `json:"interval_minutes,omitempty"`
	Times           []string    `json:"times,omitempty"`
	Weekdays        []string    `json:"weekdays,omitempty"`
	Timezone        string      `json:"timezone,omitempty"`
	MissedRun       string      `json:"missed_run"`
	NextRuns        []time.Time `json:"next_runs"`
}

// CreateSchedule validates and stores a new recurring task in a project. The
// first occurrence is one interval from now; the returned schedule carries the
// effective template defaults and next_run_at.
func (o *Orchestrator) CreateSchedule(ctx context.Context, projectID string, in ScheduleInput) (*model.Schedule, error) {
	return o.CreateScheduleAs(ctx, Human, projectID, in)
}

// CreateScheduleAs is CreateSchedule on behalf of c, which cannot give the
// schedule a permission mode above its own task's.
func (o *Orchestrator) CreateScheduleAs(ctx context.Context, c Caller, projectID string, in ScheduleInput) (*model.Schedule, error) {
	sched, err := o.newSchedule(ctx, c, projectID, in)
	if err != nil {
		return nil, err
	}
	created, err := o.st.CreateSchedule(ctx, *sched)
	if err != nil {
		return nil, err
	}
	o.fillScheduleBlocked(ctx, created)
	o.kickSchedule()
	return created, nil
}

// newSchedule is the schedule CreateScheduleAs stores: checked, with its
// defaults and first occurrence. It writes nothing.
func (o *Orchestrator) newSchedule(ctx context.Context, c Caller, projectID string, in ScheduleInput) (*model.Schedule, error) {
	project, err := o.projectFor(ctx, projectID)
	if err != nil {
		return nil, err
	}
	sched := model.Schedule{ID: in.id, Enabled: true}
	if project != nil {
		sched.ProjectID = project.ID
	}
	applyScheduleInput(&sched, in)
	if sched.RepoPath == "" && project != nil {
		sched.RepoPath = project.Path
	}
	profile, tpl, err := o.resolveScheduleDefaults(ctx, &sched, in, true)
	if err != nil {
		return nil, err
	}
	if err := o.inheritScheduleAgentModel(ctx, &sched, in, tpl, profile); err != nil {
		return nil, err
	}
	if err := o.checkCallerRepoPath(ctx, c, project, sched.RepoPath); err != nil {
		return nil, err
	}
	sched.PermissionMode, err = o.automationPermission(ctx, c, "schedule", sched.AgentKind, "", in.PermissionMode, true, tpl, profile, project)
	if err != nil {
		return nil, err
	}
	if err := o.validateSchedule(&sched, in); err != nil {
		return nil, err
	}
	if err := o.checkStoredAgentPick(ctx, c, sched.ProjectID, AgentCandidate{Kind: sched.AgentKind, Account: storedAccount(sched.AgentKind, tpl, profile), Model: sched.AgentModel},
		in.AgentKind, nil, in.AgentModel); err != nil {
		return nil, err
	}
	next, err := scheduleFirstRun(sched, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	sched.NextRunAt = &next
	return &sched, nil
}

// UpdateSchedule applies a partial update. A cadence change (kind, interval,
// times, weekdays or timezone) restarts the cadence from now; resuming a
// paused schedule moves next_run_at to its first occurrence after now instead
// of firing immediately. A missed_run change alone keeps next_run_at.
func (o *Orchestrator) UpdateSchedule(ctx context.Context, id string, in ScheduleInput) (*model.Schedule, error) {
	return o.UpdateScheduleAs(ctx, Human, id, in)
}

// UpdateScheduleAs is UpdateSchedule on behalf of c. An agent cannot change a
// schedule that runs with more than its own task's permission mode.
func (o *Orchestrator) UpdateScheduleAs(ctx context.Context, c Caller, id string, in ScheduleInput) (*model.Schedule, error) {
	o.scheduleMu.Lock()
	defer o.scheduleMu.Unlock()
	sched, err := o.editedSchedule(ctx, c, id, in)
	if err != nil {
		return nil, err
	}
	updated, err := o.st.UpdateSchedule(ctx, *sched)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: schedule %s", ErrNotFound, id)
		}
		return nil, err
	}
	o.fillScheduleBlocked(ctx, updated)
	o.kickSchedule()
	return updated, nil
}

// editedSchedule is the row UpdateScheduleAs stores, checked. It writes
// nothing: to store the row, hold scheduleMu from here on.
func (o *Orchestrator) editedSchedule(ctx context.Context, c Caller, id string, in ScheduleInput) (*model.Schedule, error) {
	sched, err := o.st.GetSchedule(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: schedule %s", ErrNotFound, id)
		}
		return nil, err
	}
	wasEnabled := sched.Enabled
	before := *sched
	oldKind := sched.AgentKind
	nextRun := sched.NextRunAt
	applyScheduleInput(sched, in)
	if err := refuseAgentUnpause(c, "schedule", before.PausedReason, wasEnabled, sched.Enabled); err != nil {
		return nil, err
	}
	// The stored worktree is already a resolved choice. Worktree inheritance
	// runs at creation only: re-deriving it here would turn a PATCH that omits
	// the field into a silent switch to an isolated checkout.
	profile, tpl, err := o.resolveScheduleDefaults(ctx, sched, in, false)
	if err != nil {
		return nil, err
	}
	if oldKind != sched.AgentKind {
		// The stored model belonged to the old agent: drop it and take the
		// new agent's defaults unless the request names new values.
		dropStaleAgentModel(oldKind, sched.AgentKind, in.AgentModel, in.AgentEffort, &sched.AgentModel, &sched.AgentEffort)
		if err := o.inheritScheduleAgentModel(ctx, sched, in, tpl, profile); err != nil {
			return nil, err
		}
	}
	project, err := o.projectFor(ctx, sched.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := o.checkCallerRepoPath(ctx, c, project, sched.RepoPath); err != nil {
		return nil, err
	}
	sched.PermissionMode, err = o.automationPermission(ctx, c, "schedule", sched.AgentKind, before.PermissionMode, in.PermissionMode, false, tpl, profile, project)
	if err != nil {
		return nil, err
	}
	if err := o.validateSchedule(sched, in); err != nil {
		return nil, err
	}
	if err := o.checkStoredAgentPick(ctx, c, sched.ProjectID, AgentCandidate{Kind: sched.AgentKind, Account: storedAccount(sched.AgentKind, tpl, profile), Model: sched.AgentModel},
		in.AgentKind, nil, in.AgentModel); err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	retime := false
	switch {
	case scheduleCadenceChanged(before, *sched):
		retime = true
	case !sched.Enabled:
		// Pausing keeps the current due time so a resume can decide whether it
		// was missed.
	case !wasEnabled:
		// Like ResumeSchedule: only an occurrence that was missed while the
		// schedule was off moves; one still ahead is kept.
		retime = nextRun == nil || !nextRun.After(now)
	case nextRun == nil:
		retime = true
	}
	if retime {
		next, err := scheduleFirstRun(*sched, now)
		if err != nil {
			return nil, err
		}
		nextRun = &next
	}
	sched.NextRunAt = nextRun
	// The row was read with its previous updated_at, so without a fresh stamp
	// the store would keep the old value and the edit would be invisible in
	// the schedule's metadata.
	sched.UpdatedAt = time.Now().UTC()
	return sched, nil
}

// DeleteSchedule removes a schedule. Tasks it already created keep their
// history and schedule_id link.
func (o *Orchestrator) DeleteSchedule(ctx context.Context, id string) error {
	o.scheduleMu.Lock()
	defer o.scheduleMu.Unlock()
	if err := o.st.DeleteSchedule(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: schedule %s", ErrNotFound, id)
		}
		return err
	}
	return nil
}

// ListSchedules returns one project's schedules, ordered by name and id. An
// empty projectID lists every project.
func (o *Orchestrator) ListSchedules(ctx context.Context, projectID string) ([]model.Schedule, error) {
	schedules, err := o.st.ListSchedules(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for i := range schedules {
		o.fillScheduleBlocked(ctx, &schedules[i])
	}
	return schedules, nil
}

// GetSchedule returns one schedule.
func (o *Orchestrator) GetSchedule(ctx context.Context, id string) (*model.Schedule, error) {
	sched, err := o.st.GetSchedule(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: schedule %s", ErrNotFound, id)
		}
		return nil, err
	}
	o.fillScheduleBlocked(ctx, sched)
	return sched, nil
}

// RunScheduleNow creates a task immediately without moving next_run_at. It
// records last_run_at/last_task_id so the schedule card links the manual run.
// A pause over the schedule's project refuses it with PausedError, and one the
// upgrade paused is refused until a person switches it on.
func (o *Orchestrator) RunScheduleNow(ctx context.Context, id string) (*model.Schedule, *model.TaskView, error) {
	return o.runScheduleNow(ctx, id, "")
}

// RunScheduleNowAs is RunScheduleNow on behalf of c.
func (o *Orchestrator) RunScheduleNowAs(ctx context.Context, c Caller, id string) (*model.Schedule, *model.TaskView, error) {
	if c.Agent {
		sched, err := o.GetSchedule(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		if err := o.authorizeSandboxStart(ctx, c, "schedule", sched.ProjectID); err != nil {
			return nil, nil, err
		}
	}
	return o.runScheduleNow(ctx, id, "")
}

// runScheduleNow is RunScheduleNow with the id of the new task, "" for any.
func (o *Orchestrator) runScheduleNow(ctx context.Context, id, taskID string) (*model.Schedule, *model.TaskView, error) {
	o.scheduleMu.Lock()
	defer o.scheduleMu.Unlock()
	sched, err := o.st.GetSchedule(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, fmt.Errorf("%w: schedule %s", ErrNotFound, id)
		}
		return nil, nil, err
	}
	if err := o.pauseRefusal(ctx, sched.ProjectID); err != nil {
		return nil, nil, err
	}
	if err := refusePausedRun(sched.PausedReason); err != nil {
		return nil, nil, err
	}
	task, err := o.createTaskFromSchedule(ctx, *sched, taskID)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	if err := o.st.SetScheduleRun(ctx, sched.ID, now, sched.NextRunAt, task.ID); err != nil {
		o.log.Warn("schedule: record run-now", "schedule", sched.ID, "err", err)
	}
	if sched, err = o.GetSchedule(ctx, sched.ID); err != nil {
		return nil, nil, err
	}
	return sched, task, nil
}

// PauseSchedule sets enabled=false and leaves the due time unchanged.
func (o *Orchestrator) PauseSchedule(ctx context.Context, id string) (*model.Schedule, error) {
	o.scheduleMu.Lock()
	defer o.scheduleMu.Unlock()
	sched, err := o.GetSchedule(ctx, id)
	if err != nil {
		return nil, err
	}
	if !sched.Enabled {
		return sched, nil
	}
	if err := o.st.SetScheduleEnabled(ctx, id, false); err != nil {
		return nil, err
	}
	return o.GetSchedule(ctx, id)
}

// ResumeSchedule sets enabled=true and moves a missed occurrence to the
// first occurrence after now (now + interval, or the calendar's next time) so
// resuming never hot-loops or fires immediately. An occurrence missed while
// paused is not "missed" in the missed_run sense: pausing was deliberate.
func (o *Orchestrator) ResumeSchedule(ctx context.Context, id string) (*model.Schedule, error) {
	return o.ResumeScheduleAs(ctx, Human, id)
}

// ResumeScheduleAs is ResumeSchedule on behalf of c. One the upgrade paused is
// switched on by a person only.
func (o *Orchestrator) ResumeScheduleAs(ctx context.Context, c Caller, id string) (*model.Schedule, error) {
	o.scheduleMu.Lock()
	defer o.scheduleMu.Unlock()
	sched, err := o.GetSchedule(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := refuseAgentUnpause(c, "schedule", sched.PausedReason, sched.Enabled, true); err != nil {
		return nil, err
	}
	if err := o.authorizeSandboxStart(ctx, c, "schedule", sched.ProjectID); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if sched.NextRunAt == nil || !sched.NextRunAt.After(now) {
		next, err := scheduleFirstRun(*sched, now)
		if err != nil {
			return nil, err
		}
		if err := o.st.SetScheduleNextRun(ctx, id, &next); err != nil {
			return nil, err
		}
	}
	if !sched.Enabled {
		if err := o.st.SetScheduleEnabled(ctx, id, true); err != nil {
			return nil, err
		}
	}
	o.kickSchedule()
	return o.GetSchedule(ctx, id)
}

// PreviewSchedule lists when a cadence would run if it were saved now,
// computed by the same rules the scheduler uses. With a schedule id the
// fields apply to that schedule like a PATCH: an unchanged cadence keeps its
// stored next run, a changed one starts again from now. Without one they
// describe a new schedule.
func (o *Orchestrator) PreviewSchedule(ctx context.Context, in SchedulePreviewInput) (*SchedulePreview, error) {
	count := in.Count
	if count == 0 {
		count = 3
	}
	if count < 1 || count > maxSchedulePreview {
		return nil, fmt.Errorf("%w: count must be between 1 and %d", ErrInvalid, maxSchedulePreview)
	}
	var stored *model.Schedule
	sched := model.Schedule{Enabled: true}
	if id := strings.TrimSpace(in.ScheduleID); id != "" {
		found, err := o.st.GetSchedule(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: schedule %s", ErrNotFound, id)
			}
			return nil, err
		}
		stored = found
		sched = *found
	}
	cadence := ScheduleInput{
		Kind: in.Kind, IntervalMinutes: in.IntervalMinutes, Times: in.Times,
		Weekdays: in.Weekdays, Timezone: in.Timezone, MissedRun: in.MissedRun,
	}
	applyScheduleInput(&sched, cadence)
	if err := checkScheduleCadence(&sched, cadence); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var first time.Time
	if stored != nil && !scheduleCadenceChanged(*stored, sched) &&
		stored.NextRunAt != nil && stored.NextRunAt.After(now) {
		first = *stored.NextRunAt
	} else {
		next, err := scheduleFirstRun(sched, now)
		if err != nil {
			return nil, err
		}
		first = next
	}
	runs, err := scheduleRuns(sched, first, count)
	if err != nil {
		return nil, err
	}
	return &SchedulePreview{
		Kind: sched.Kind, IntervalMinutes: sched.IntervalMinutes,
		Times: sched.Times, Weekdays: sched.Weekdays, Timezone: sched.Timezone,
		MissedRun: sched.MissedRun, NextRuns: runs,
	}, nil
}

// startScheduleLoop starts the schedule scheduler exactly once, from
// construction, so recurring work resumes at boot without waiting for herdr.
func (o *Orchestrator) startScheduleLoop() {
	o.scheduleOnce.Do(func() {
		go o.scheduleLoop(o.schedCtx)
	})
}

// kickSchedule nudges the schedule loop without ever blocking a caller.
func (o *Orchestrator) kickSchedule() {
	if o.scheduleKick == nil {
		return
	}
	select {
	case o.scheduleKick <- struct{}{}:
	default:
	}
}

func (o *Orchestrator) scheduleLoop(ctx context.Context) {
	ticker := time.NewTicker(scheduleTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-o.scheduleKick:
		}
		o.runDueSchedules(ctx)
		o.runDueAgentSchedules(ctx)
	}
}

// runDueSchedules processes every due schedule in next_run_at order. A
// slow/overlapping pass is safe: next_run_at advances to strictly after now,
// and the last_task_id guard prevents a second copy while one is active.
func (o *Orchestrator) runDueSchedules(ctx context.Context) {
	if ctx.Err() != nil || o.isClosed() {
		return
	}
	o.scheduleMu.Lock()
	defer o.scheduleMu.Unlock()
	due, err := o.st.DueSchedules(ctx, time.Now().UTC())
	if err != nil {
		if ctx.Err() == nil && !o.isClosed() {
			o.log.Warn("schedule: due schedules", "err", err)
		}
		return
	}
	for _, sched := range due {
		if ctx.Err() != nil || o.isClosed() {
			return
		}
		o.runSchedule(ctx, sched)
	}
}

// runSchedule handles one due schedule. While a pause covers its project the
// due occurrences are skipped (skipPausedOccurrence). Occurrences the scheduler reached
// more than scheduleMissedGrace late were missed (the server was down, asleep
// or busy): the skip policy drops them and records schedule.missed, run_once
// lets one task stand for all of them and records schedule.caught_up. An
// on-time occurrence runs as before: skipped while the previous task is still
// queued/active (each skip extends the schedule's skip streak and may raise
// the schedule_blocked alert, see schedule_blocked.go), and never disabling
// the schedule because task creation failed. next_run_at always moves to the first occurrence after now, so an
// outage never turns into a burst.
func (o *Orchestrator) runSchedule(ctx context.Context, sched model.Schedule) {
	now := time.Now().UTC()
	acct, err := accountDue(sched, now)
	if err != nil {
		// Only a row written around validation (a hand-edited database) gets
		// here. Retry hourly rather than every tick.
		retry := now.Add(time.Hour)
		o.log.Warn("schedule: cadence", "schedule", sched.ID, "err", err)
		o.timeline(ctx, "", "", "schedule.failed", map[string]any{
			"schedule": sched.ID, "error": err.Error(), "next_run_at": retry,
		})
		if err := o.st.SetScheduleNextRun(ctx, sched.ID, &retry); err != nil {
			o.log.Warn("schedule: advance invalid cadence", "schedule", sched.ID, "err", err)
		}
		return
	}
	next := acct.next
	if p := o.pausedFor(sched.ProjectID); p != nil {
		o.skipPausedOccurrence(ctx, sched, acct, *p)
		return
	}
	if !o.moduleOn(ctx, sched.ProjectID, modules.Automations) {
		o.skipModuleOffOccurrence(ctx, sched, acct)
		return
	}
	runOnce := sched.MissedRun == model.ScheduleMissedRunOnce

	if acct.missed > 0 && !runOnce {
		o.timeline(ctx, "", "", "schedule.missed", acct.payload(sched, map[string]any{
			"policy": model.ScheduleMissedSkip, "next_run_at": next,
		}))
		if !acct.onTime {
			if err := o.st.SetScheduleNextRun(ctx, sched.ID, &next); err != nil {
				o.log.Warn("schedule: advance missed occurrence", "schedule", sched.ID, "err", err)
			}
			return
		}
	}

	if sched.LastTaskID != "" {
		task, err := o.st.GetTask(ctx, sched.LastTaskID)
		switch {
		case err == nil && task != nil && scheduleTaskActive(task.Status):
			// The skipped occurrence: a run_once catch-up stands for the
			// first one it missed, otherwise it is the newest due one.
			due := acct.latest
			if runOnce && acct.missed > 0 {
				due = acct.firstMissed
			}
			o.skipScheduleOccurrence(ctx, sched, task, due, next)
			return
		case err != nil && !errors.Is(err, store.ErrNotFound):
			// A transient read failure must not create a duplicate; retry on
			// the next tick without moving the schedule.
			o.log.Warn("schedule: read previous task", "schedule", sched.ID,
				"task", sched.LastTaskID, "err", err)
			return
		}
	}

	task, err := o.createTaskFromSchedule(ctx, sched, "")
	if err != nil {
		o.log.Warn("schedule: create task", "schedule", sched.ID, "err", err)
		o.timeline(ctx, "", "", "schedule.failed", map[string]any{
			"schedule": sched.ID, "error": err.Error(), "next_run_at": next,
		})
		if err := o.st.SetScheduleNextRun(ctx, sched.ID, &next); err != nil {
			o.log.Warn("schedule: advance failed occurrence", "schedule", sched.ID, "err", err)
		}
		return
	}
	if err := o.st.SetScheduleRun(ctx, sched.ID, now, &next, task.ID); err != nil {
		o.log.Warn("schedule: record run", "schedule", sched.ID, "task", task.ID, "err", err)
	}
	if acct.missed > 0 && runOnce {
		o.timeline(ctx, "", "", "schedule.caught_up", acct.payload(sched, map[string]any{
			"policy": model.ScheduleMissedRunOnce, "task": task.ID, "next_run_at": next,
		}))
	}
}

// skipPausedOccurrence records the occurrences a pause held back as one
// schedule.skipped row with reason paused, and moves the schedule to its first
// occurrence after now, so a resume never turns the pause into a burst. The
// skip streak is left alone: it counts skips behind a live task.
func (o *Orchestrator) skipPausedOccurrence(ctx context.Context, sched model.Schedule, acct dueAccount, p model.Pause) {
	scope := "global"
	if p.ProjectID != "" {
		scope = "project"
	}
	payload := map[string]any{
		"schedule": sched.ID, "reason": "paused", "scope": scope,
		"due_at": acct.latest, "next_run_at": acct.next,
	}
	if acct.missed > 0 {
		payload["missed"] = acct.missed
	}
	o.timeline(ctx, "", "", "schedule.skipped", payload)
	o.log.Debug("schedule: occurrence held by a pause", "schedule", sched.ID, "scope", scope)
	next := acct.next
	if err := o.st.SetScheduleNextRun(ctx, sched.ID, &next); err != nil {
		o.log.Warn("schedule: advance paused occurrence", "schedule", sched.ID, "err", err)
	}
}

// skipModuleOffOccurrence records a due occurrence of a schedule whose
// project has the Automations module off and moves the schedule past it, as
// a pause does: switching the module back on does not replay what was
// skipped.
func (o *Orchestrator) skipModuleOffOccurrence(ctx context.Context, sched model.Schedule, acct dueAccount) {
	payload := map[string]any{
		"schedule": sched.ID, "reason": "module_off", "module": modules.Automations,
		"due_at": acct.latest, "next_run_at": acct.next,
	}
	if acct.missed > 0 {
		payload["missed"] = acct.missed
	}
	o.timeline(ctx, "", "", "schedule.skipped", payload)
	o.log.Debug("schedule: occurrence skipped, automations module off", "schedule", sched.ID)
	next := acct.next
	if err := o.st.SetScheduleNextRun(ctx, sched.ID, &next); err != nil {
		o.log.Warn("schedule: advance module-off occurrence", "schedule", sched.ID, "err", err)
	}
}

// payload is the timeline body of a missed or caught-up occurrence set.
func (a dueAccount) payload(sched model.Schedule, extra map[string]any) map[string]any {
	out := map[string]any{
		"schedule":        sched.ID,
		"missed":          a.missed,
		"first_missed_at": a.firstMissed,
		"last_missed_at":  a.lastMissed,
	}
	if a.capped {
		out["missed_capped"] = true
	}
	for key, value := range extra {
		out[key] = value
	}
	return out
}

// createTaskFromSchedule reuses CreateTask so queue limits, context
// composition, worktree creation and lifecycle apply unchanged. id is the
// task's, "" for any.
func (o *Orchestrator) createTaskFromSchedule(ctx context.Context, sched model.Schedule, id string) (*model.TaskView, error) {
	autostart := true
	worktree := sched.Worktree
	return o.CreateTask(ctx, CreateTaskInput{
		Title:     sched.Name,
		Prompt:    sched.Prompt,
		ProjectID: sched.ProjectID,
		RepoPath:  sched.RepoPath,
		AgentKind: sched.AgentKind,
		// The schedule stores its resolved choice, "" included.
		AgentModel:  &sched.AgentModel,
		AgentEffort: &sched.AgentEffort,
		// The schedule stores its resolved mode, so the task runs in exactly
		// the mode the schedule shows.
		PermissionMode: &sched.PermissionMode,
		Worktree:       &worktree,
		Autostart:      &autostart,
		TemplateID:     sched.TemplateID,
		ScheduleID:     sched.ID,
		id:             id,
		kept:           sched.KeptSettings.Clone(),
	})
}

// scheduleTaskActive reports whether a previous schedule run still occupies a
// slot, waits for a human or still has background work running. review is
// intentionally excluded: the turn is settled, so the next scheduled
// occurrence may create fresh work.
func scheduleTaskActive(status model.TaskStatus) bool {
	switch status {
	case model.TaskQueued, model.TaskStarting, model.TaskRunning, model.TaskNeedsInput, model.TaskWaiting:
		return true
	}
	return false
}

// nextScheduleRun advances from the previous due time by whole intervals until
// it is strictly after now. Anchoring on the previous due time keeps a slow or
// missed tick from causing drift. The arithmetic form is O(1): a long outage or
// a stale epoch timestamp must not turn one tick into a long loop.
func nextScheduleRun(sched model.Schedule, now time.Time) time.Time {
	interval := scheduleInterval(sched)
	base := now
	if sched.NextRunAt != nil && !sched.NextRunAt.IsZero() {
		base = *sched.NextRunAt
	}
	next := base.Add(interval)
	if next.After(now) {
		return next
	}
	steps := now.Sub(next)/interval + 1
	return next.Add(steps * interval)
}

func scheduleInterval(sched model.Schedule) time.Duration {
	minutes := sched.IntervalMinutes
	if minutes < 1 {
		minutes = 1
	}
	return time.Duration(minutes) * time.Minute
}

func applyScheduleInput(sched *model.Schedule, in ScheduleInput) {
	if in.Name != nil {
		sched.Name = strings.TrimSpace(*in.Name)
	}
	if in.Prompt != nil {
		sched.Prompt = strings.TrimSpace(*in.Prompt)
	}
	if in.DropKeptSettings {
		sched.KeptSettings = nil
	}
	if in.TemplateID != nil {
		sched.TemplateID = strings.TrimSpace(*in.TemplateID)
	}
	if in.RepoPath != nil {
		sched.RepoPath = strings.TrimSpace(*in.RepoPath)
	}
	if in.AgentKind != nil {
		sched.AgentKind = strings.TrimSpace(*in.AgentKind)
	}
	if in.AgentModel != nil {
		sched.AgentModel = strings.TrimSpace(*in.AgentModel)
	}
	if in.AgentEffort != nil {
		sched.AgentEffort = strings.TrimSpace(*in.AgentEffort)
	}
	if in.Worktree != nil {
		sched.Worktree = *in.Worktree
	}
	if in.Kind != nil {
		sched.Kind = strings.ToLower(strings.TrimSpace(*in.Kind))
	}
	if in.IntervalMinutes != nil {
		sched.IntervalMinutes = *in.IntervalMinutes
	}
	if in.Times != nil {
		sched.Times = slices.Clone(*in.Times)
	}
	if in.Weekdays != nil {
		sched.Weekdays = slices.Clone(*in.Weekdays)
	}
	if in.Timezone != nil {
		sched.Timezone = strings.TrimSpace(*in.Timezone)
	}
	if in.MissedRun != nil {
		sched.MissedRun = strings.ToLower(strings.TrimSpace(*in.MissedRun))
	}
	if in.Enabled != nil {
		sched.Enabled = *in.Enabled
	}
}

// checkScheduleCadence refuses cadence fields that belong to the other kind,
// so a client that forgot "kind" hears about it instead of having its times
// or interval silently dropped, then normalizes the cadence.
func checkScheduleCadence(sched *model.Schedule, in ScheduleInput) error {
	kind := strings.ToLower(strings.TrimSpace(sched.Kind))
	switch kind {
	case model.ScheduleCalendar:
		if in.IntervalMinutes != nil && *in.IntervalMinutes != 0 {
			return fmt.Errorf("%w: interval_minutes applies only to kind %q; a calendar schedule uses times, weekdays and timezone",
				ErrInvalid, model.ScheduleInterval)
		}
	case "", model.ScheduleInterval:
		if (in.Times != nil && len(*in.Times) > 0) ||
			(in.Weekdays != nil && len(*in.Weekdays) > 0) ||
			(in.Timezone != nil && strings.TrimSpace(*in.Timezone) != "") {
			return fmt.Errorf("%w: times, weekdays and timezone apply only to kind %q; send it with them",
				ErrInvalid, model.ScheduleCalendar)
		}
	}
	return normalizeScheduleCadence(sched)
}

// resolveScheduleDefaults loads the referenced template and fills empty
// repo/agent fields using explicit > template > kept settings > configuration
// precedence. A request that names an agent is refused. Worktree is inherited only when creating a schedule: the stored
// bool is the resolved effective value, so a PATCH that omits it keeps it
// instead of being re-derived. It returns the kept settings as the agent they
// came from, nil without them.
func (o *Orchestrator) resolveScheduleDefaults(ctx context.Context, sched *model.Schedule, in ScheduleInput, creating bool) (*model.AgentProfile, *model.Template, error) {
	if err := refuseProfilePtr(in.ProfileID); err != nil {
		return nil, nil, err
	}
	projectID := strings.TrimSpace(sched.ProjectID)
	var tpl *model.Template
	if id := strings.TrimSpace(sched.TemplateID); id != "" {
		found, err := o.st.GetTemplate(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, nil, fmt.Errorf("%w: template %s not found", ErrInvalid, id)
			}
			return nil, nil, err
		}
		if !sameProject(found.ProjectID, projectID) {
			return nil, nil, fmt.Errorf("%w: template %s belongs to another project", ErrInvalid, id)
		}
		tpl = found
	}
	profile := keptProfile(sched.KeptSettings)
	if strings.TrimSpace(sched.RepoPath) == "" {
		if tpl != nil {
			sched.RepoPath = strings.TrimSpace(tpl.RepoPath)
		}
		if sched.RepoPath == "" && profile != nil {
			sched.RepoPath = strings.TrimSpace(profile.RepoPath)
		}
	}
	if sched.RepoPath != "" {
		sched.RepoPath = config.Expand(sched.RepoPath)
	}
	if strings.TrimSpace(sched.AgentKind) == "" {
		if tpl != nil {
			sched.AgentKind = strings.TrimSpace(tpl.AgentKind)
		}
		if sched.AgentKind == "" && profile != nil {
			sched.AgentKind = strings.TrimSpace(profile.AgentKind)
		}
		if sched.AgentKind == "" {
			sched.AgentKind = o.conf().DefaultAgentKind()
		}
	}
	// Worktree is a plain bool in storage, so an explicit value always wins.
	// Only a new schedule inherits it from the template or the
	// configuration; on update the stored value is the resolved one and an
	// omitted field must leave it alone.
	if creating && in.Worktree == nil {
		switch {
		case tpl != nil && tpl.Worktree:
			sched.Worktree = true
		case o.worktreesEnabled():
			sched.Worktree = true
		}
	}
	return profile, tpl, nil
}

// inheritScheduleAgentModel fills a model/effort the request did not name
// from the template, then the kept settings, when that source is for the
// schedule's agent kind, then from the default of the account its runs
// inherit. Like agent_kind, the schedule stores the resolved
// value, so each occurrence runs what the schedule shows.
func (o *Orchestrator) inheritScheduleAgentModel(ctx context.Context, sched *model.Schedule, in ScheduleInput, tpl *model.Template, profile *model.AgentProfile) error {
	var layers []agentModelLayer
	var accountLayers []agentAccountLayer
	if tpl != nil {
		layers = append(layers, agentModelLayer{kind: tpl.AgentKind, model: tpl.AgentModel, effort: tpl.AgentEffort})
		accountLayers = append(accountLayers, agentAccountLayer{kind: tpl.AgentKind, account: tpl.AgentAccount})
	}
	if profile != nil {
		layers = append(layers, agentModelLayer{kind: profile.AgentKind, model: profile.AgentModel, effort: profile.AgentEffort})
		accountLayers = append(accountLayers, agentAccountLayer{kind: profile.AgentKind, account: profile.AgentAccount})
	}
	reqModel, reqEffort := in.AgentModel, in.AgentEffort
	if reqModel == nil && sched.AgentModel != "" {
		reqModel = &sched.AgentModel
	}
	if reqEffort == nil && sched.AgentEffort != "" {
		reqEffort = &sched.AgentEffort
	}
	def, err := o.accountModelDefault(ctx, sched.AgentKind, resolveAgentAccount(sched.AgentKind, nil, nil, accountLayers...))
	if err != nil {
		return err
	}
	if !supportsModelSelection(sched.AgentKind) {
		// A schedule stores a model for the built-in agents only.
		def = agentModelLayer{}
	}
	mdl, effort := resolveAgentModel(sched.AgentKind, reqModel, reqEffort, layers...)
	sched.AgentModel, sched.AgentEffort = applyAccountModelDefault(def, reqModel, reqEffort, mdl, effort)
	return nil
}

func (o *Orchestrator) validateSchedule(sched *model.Schedule, in ScheduleInput) error {
	if strings.TrimSpace(sched.Name) == "" {
		return fmt.Errorf("%w: schedule name is required", ErrInvalid)
	}
	if strings.TrimSpace(sched.Prompt) == "" {
		return fmt.Errorf("%w: schedule prompt is required", ErrInvalid)
	}
	if err := checkScheduleCadence(sched, in); err != nil {
		return err
	}
	if sched.AgentKind != "" && !o.conf().AllowedAgent(sched.AgentKind) {
		return errAgentNotEnabled(sched.AgentKind)
	}
	mdl, effort, err := validateDefaultAgentModel(sched.AgentKind, sched.AgentModel, sched.AgentEffort)
	if err != nil {
		return err
	}
	sched.AgentModel, sched.AgentEffort = mdl, effort
	return nil
}
