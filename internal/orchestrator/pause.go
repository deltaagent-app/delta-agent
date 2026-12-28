package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// A pause holds new agent work back, for the whole instance or one project.
// While one covers a task's project:
//
//   - the queue admits nothing (admitQueued) and a manual start or retry is
//     refused with PausedError (startTask);
//   - a schedule skips its occurrences and records schedule.skipped with
//     reason paused (runSchedule); Run now is refused;
//   - an Agent thread starts no turn and no report, and its schedules skip
//     their occurrences with a turn that says so (reserveTurn,
//     runAgentSchedule); only the pause of the whole instance covers them;
//   - the news of the tasks a thread started stays pending and goes, together
//     with what came in since, once the pause ends (thread_follow_ups.go);
//   - a trigger that starts tasks skips its fires with reason paused
//     (fireTrigger). A trigger that files issues still files them: an issue
//     waits in triage and starts nothing;
//   - subtask blocks are refused with a note in the conversation
//     (captureSubtasks).
//
// Agents already running finish their turn: a pause stops nothing. Stop
// everything (StopAll) pauses and then stops every active task.
//
// The pause rows are the durable state (store.SetPause/ClearPause, with their
// timeline event in the same transaction); o.pauses is the copy every check
// reads, replaced whole on each change so a reader never takes a lock.

const (
	// pauseLoadTimeout bounds the boot read of the stored pauses.
	pauseLoadTimeout = 5 * time.Second
	// maxPauseReasonRunes caps the optional note on a pause.
	maxPauseReasonRunes = 500
	// stopAllTimeout bounds a stop-all. It runs on its own context so a
	// caller that goes away cannot leave it half done.
	stopAllTimeout = 2 * time.Minute
	// eventTaskStopAll is the task timeline row of a task stop-all stopped.
	eventTaskStopAll = "task.stop_all"
)

// pauseSet is one immutable snapshot of the pauses in force.
type pauseSet struct {
	global   *model.Pause
	projects map[string]model.Pause
	// loadFailed marks a snapshot whose boot read of the pause table failed,
	// so projects is incomplete until a ListPauses succeeds.
	loadFailed bool
	// globalStandIn marks global as the memory-only stand-in installed when
	// loadPauses failed, with no known stored row.
	globalStandIn bool
}

// with returns a copy of s with p in force.
func (s *pauseSet) with(p model.Pause) *pauseSet {
	next := s.clone()
	if p.ProjectID == "" {
		next.global = &p
	} else {
		next.projects[p.ProjectID] = p
	}
	return next
}

// without returns a copy of s without the pause of projectID ("" for the
// global one).
func (s *pauseSet) without(projectID string) *pauseSet {
	next := s.clone()
	if projectID == "" {
		next.global = nil
	} else {
		delete(next.projects, projectID)
	}
	return next
}

func (s *pauseSet) clone() *pauseSet {
	next := &pauseSet{projects: make(map[string]model.Pause)}
	if s == nil {
		return next
	}
	next.loadFailed = s.loadFailed
	next.globalStandIn = s.globalStandIn
	if s.global != nil {
		g := *s.global
		next.global = &g
	}
	for id, p := range s.projects {
		next.projects[id] = p
	}
	return next
}

func pauseSetFromRows(rows []model.Pause) *pauseSet {
	set := &pauseSet{projects: make(map[string]model.Pause)}
	for _, p := range rows {
		set = set.with(p)
	}
	return set
}

// get returns the pause of projectID ("" for the global one), if any.
func (s *pauseSet) get(projectID string) (model.Pause, bool) {
	if s == nil {
		return model.Pause{}, false
	}
	if projectID == "" {
		if s.global == nil {
			return model.Pause{}, false
		}
		return *s.global, true
	}
	p, ok := s.projects[projectID]
	return p, ok
}

// PausedError refuses new agent work while a pause covers it. It unwraps to
// ErrConflict; the API answers 409 with code paused.
type PausedError struct{ Pause model.Pause }

func (e *PausedError) Error() string {
	if e.Pause.ProjectID == "" {
		return "Delta Agent is paused: new agent work waits until it is resumed"
	}
	name := e.Pause.ProjectName
	if name == "" {
		name = e.Pause.ProjectID
	}
	return fmt.Sprintf("project %s is paused: new agent work waits until it is resumed", name)
}

func (e *PausedError) Unwrap() error { return ErrConflict }

// PauseInput is the body of POST /api/pause, /api/resume and /api/stop-all.
// An empty ProjectID means the whole instance.
type PauseInput struct {
	ProjectID string `json:"project_id"`
	// Reason is an optional note, kept with the pause and sent with its
	// webhook. Resume ignores it.
	Reason string `json:"reason"`
	// Source is ui, cli or api (the default).
	Source string `json:"source"`
}

// StopAllTask is one task a stop-all stops or would stop.
type StopAllTask struct {
	ID          string           `json:"id"`
	Title       string           `json:"title"`
	Status      model.TaskStatus `json:"status"`
	ProjectID   string           `json:"project_id,omitempty"`
	ProjectName string           `json:"project_name,omitempty"`
	AgentKind   string           `json:"agent_kind"`
}

// StopAllPreview is what POST /api/stop-all would stop now, for the
// confirmation.
type StopAllPreview struct {
	Tasks []StopAllTask `json:"tasks"`
	// Queued counts the queued tasks in scope. A stop-all leaves them
	// queued: the pause holds them until it is resumed.
	Queued int `json:"queued"`
}

// StopAllFailure is a task a stop-all could not stop.
type StopAllFailure struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Error string `json:"error"`
}

// StopAllResult is the answer to POST /api/stop-all.
type StopAllResult struct {
	Pause   model.PauseState `json:"pause"`
	Stopped []StopAllTask    `json:"stopped"`
	Failed  []StopAllFailure `json:"failed"`
}

// loadPauses reads the stored pauses into o.pauses before any loop starts,
// so a pause survives a restart. A read that fails pauses the whole instance
// in memory: starting work the human had paused is worse than holding it
// until they resume.
func (o *Orchestrator) loadPauses() {
	set := &pauseSet{projects: make(map[string]model.Pause)}
	o.pauses.Store(set)
	if o.st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), pauseLoadTimeout)
	defer cancel()
	rows, err := o.st.ListPauses(ctx)
	if err != nil {
		o.log.Error("pause: stored pauses not read; holding all new work until it is resumed", "err", err)
		standIn := set.with(model.Pause{
			PausedAt: time.Now().UTC(),
			Reason:   "the stored pause state could not be read at start-up",
			Source:   model.PauseSourceAPI,
		})
		standIn.loadFailed = true
		standIn.globalStandIn = true
		o.pauses.Store(standIn)
		return
	}
	set = pauseSetFromRows(rows)
	o.pauses.Store(set)
	if set.global != nil || len(set.projects) > 0 {
		o.log.Warn("pause: starting paused", "global", set.global != nil, "projects", len(set.projects))
	}
}

// pausedFor returns the pause that holds new work in projectID: the global
// one first, then the project's own. An empty projectID (an unfiled task) is
// held only by the global pause.
func (o *Orchestrator) pausedFor(projectID string) *model.Pause {
	set := o.pauses.Load()
	if p, ok := set.get(""); ok {
		return &p
	}
	if projectID == "" {
		return nil
	}
	if p, ok := set.get(projectID); ok {
		return &p
	}
	return nil
}

// globallyPaused reports whether the whole instance is paused.
func (o *Orchestrator) globallyPaused() bool {
	_, ok := o.pauses.Load().get("")
	return ok
}

// PauseCounts reports whether the whole instance is paused and how many
// projects are paused on their own, without reading the database (metrics).
func (o *Orchestrator) PauseCounts() (global bool, projects int) {
	set := o.pauses.Load()
	if set == nil {
		return false, 0
	}
	return set.global != nil, len(set.projects)
}

// pauseRefusal is the PausedError for new work in projectID, or nil. It
// names the project for a project pause.
func (o *Orchestrator) pauseRefusal(ctx context.Context, projectID string) error {
	p := o.pausedFor(projectID)
	if p == nil {
		return nil
	}
	return o.pausedError(ctx, *p)
}

// pausedError is the refusal for pause p, with its project's name.
func (o *Orchestrator) pausedError(ctx context.Context, p model.Pause) error {
	if p.ProjectID != "" && p.ProjectName == "" {
		p.ProjectName = o.projectName(ctx, p.ProjectID)
	}
	return &PausedError{Pause: p}
}

// projectName is a project's name for messages and payloads; empty when it
// cannot be read.
func (o *Orchestrator) projectName(ctx context.Context, id string) string {
	if id == "" || o.st == nil {
		return ""
	}
	p, err := o.st.GetProject(ctx, id)
	if err != nil || p == nil {
		return ""
	}
	return p.Name
}

// PauseState returns every pause in force with its project's name.
func (o *Orchestrator) PauseState(ctx context.Context) model.PauseState {
	set := o.pauses.Load()
	state := model.PauseState{Projects: make([]model.Pause, 0)}
	if p, ok := set.get(""); ok {
		state.Global = &p
	}
	if set != nil {
		for _, p := range set.projects {
			p.ProjectName = o.projectName(ctx, p.ProjectID)
			state.Projects = append(state.Projects, p)
		}
	}
	slices.SortFunc(state.Projects, func(a, b model.Pause) int {
		if c := a.PausedAt.Compare(b.PausedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ProjectID, b.ProjectID)
	})
	return state
}

// pauseRequest is a validated pause, resume or stop-all request.
type pauseRequest struct {
	projectID, projectName, reason, source string
}

// pauseScope validates a pause, resume or stop-all request: the project must
// exist, the reason is short and the source is known.
func (o *Orchestrator) pauseScope(ctx context.Context, in PauseInput) (pauseRequest, error) {
	var req pauseRequest
	req.projectID = strings.TrimSpace(in.ProjectID)
	if req.projectID != "" {
		p, err := o.getProject(ctx, req.projectID)
		if err != nil {
			return pauseRequest{}, err
		}
		req.projectName = p.Name
	}
	req.reason = strings.TrimSpace(in.Reason)
	if utf8.RuneCountInString(req.reason) > maxPauseReasonRunes {
		return pauseRequest{}, fmt.Errorf("%w: reason is longer than %d characters", ErrInvalid, maxPauseReasonRunes)
	}
	switch req.source = strings.ToLower(strings.TrimSpace(in.Source)); req.source {
	case "":
		req.source = model.PauseSourceAPI
	case model.PauseSourceUI, model.PauseSourceCLI, model.PauseSourceAPI:
	default:
		return pauseRequest{}, fmt.Errorf("%w: source must be ui, cli or api", ErrInvalid)
	}
	return req, nil
}

// eventPayload is the timeline body of a pause, resume or stop-all.
func (r pauseRequest) eventPayload() map[string]any {
	payload := map[string]any{"source": r.source}
	if r.projectID != "" {
		payload["project_id"] = r.projectID
		payload["project_name"] = r.projectName
	}
	if r.reason != "" {
		payload["reason"] = r.reason
	}
	return payload
}

// Pause holds new agent work in one scope until it is resumed. Pausing a
// scope that is already paused changes nothing and keeps the first pause's
// time, reason and source. It records platform.paused, notifies the UI and
// sends the pause webhook.
func (o *Orchestrator) Pause(ctx context.Context, in PauseInput) (model.PauseState, error) {
	req, err := o.pauseScope(ctx, in)
	if err != nil {
		return model.PauseState{}, err
	}
	if _, err := o.setPause(ctx, req, true); err != nil {
		return model.PauseState{}, err
	}
	return o.PauseState(ctx), nil
}

// setPause applies a pause and returns the pause in force for its scope.
// notify sends the webhook; a stop-all sends its own instead.
func (o *Orchestrator) setPause(ctx context.Context, req pauseRequest, notify bool) (model.Pause, error) {
	o.pauseMu.Lock()
	cur := o.pauses.Load()
	if p, ok := cur.get(req.projectID); ok && !(req.projectID == "" && cur.globalStandIn) {
		o.pauseMu.Unlock()
		p.ProjectName = req.projectName
		return p, nil
	}
	p := model.Pause{
		ProjectID: req.projectID,
		// Millisecond precision, as the store keeps it, so the in-memory
		// time matches what a restart reads back.
		PausedAt: time.Now().UTC().Truncate(time.Millisecond),
		Reason:   req.reason,
		Source:   req.source,
	}
	created, err := o.st.SetPause(ctx, p, model.TimelineEvent{
		Type: store.PausedEvent, Payload: req.eventPayload(), CreatedAt: p.PausedAt,
	})
	if err != nil {
		o.pauseMu.Unlock()
		return model.Pause{}, err
	}
	next := cur.with(p)
	if req.projectID == "" {
		next.globalStandIn = false
	}
	if !created {
		// A row the memory did not know: keep the stored one.
		if rows, err := o.st.ListPauses(ctx); err == nil {
			if req.projectID == "" && cur.loadFailed {
				rebuilt := pauseSetFromRows(rows)
				if g, ok := rebuilt.get(""); ok {
					p = g
					next = rebuilt
				}
			} else {
				for _, row := range rows {
					if row.ProjectID == req.projectID {
						p = row
					}
				}
				next = cur.with(p)
				if req.projectID == "" {
					next.globalStandIn = false
				}
			}
		} else if req.projectID == "" && cur.globalStandIn {
			p, _ = cur.get("")
			next = cur
		}
	}
	o.pauses.Store(next)
	o.pauseMu.Unlock()

	p.ProjectName = req.projectName
	o.log.Warn("pause: new agent work held", "project", req.projectID, "source", req.source, "reason", req.reason)
	o.bus.Publish(events.Event{Type: events.PauseUpdated})
	if notify && created {
		o.webhookPause(pauseActionPaused, p, nil)
	}
	return p, nil
}

// Resume lifts the pause of one scope: the queue admits again, schedules and
// triggers run their next occurrence, subtasks start. Resuming a project
// leaves a global pause on, and resuming a scope that is not paused changes
// nothing. It records platform.resumed, notifies the UI and sends the pause
// webhook.
func (o *Orchestrator) Resume(ctx context.Context, in PauseInput) (model.PauseState, error) {
	in.Reason = ""
	req, err := o.pauseScope(ctx, in)
	if err != nil {
		return model.PauseState{}, err
	}
	o.pauseMu.Lock()
	cur := o.pauses.Load()
	was, inMemory := cur.get(req.projectID)
	var reloadedRows []model.Pause
	reloaded := false
	if req.projectID == "" && cur.loadFailed {
		// The stored pause table was not read at start-up: reload it before
		// lifting the global pause so stored project pauses stay held. If
		// this read fails too, keep the global pause in memory.
		rows, err := o.st.ListPauses(ctx)
		if err != nil {
			o.pauseMu.Unlock()
			return model.PauseState{}, fmt.Errorf("reload stored pauses: %w", err)
		}
		reloadedRows = rows
		reloaded = true
		for _, p := range rows {
			if p.ProjectID == "" {
				was = p
				inMemory = true
				break
			}
		}
	}
	ev := model.TimelineEvent{Type: store.ResumedEvent, Payload: req.eventPayload(), CreatedAt: time.Now().UTC()}
	if inMemory {
		ev.Payload["paused_at"] = was.PausedAt
	}
	removed, err := o.st.ClearPause(ctx, req.projectID, ev)
	if err != nil {
		o.pauseMu.Unlock()
		return model.PauseState{}, err
	}
	if !removed && inMemory {
		// A pause held only in memory (its row could not be read at boot):
		// the resume is still recorded.
		if err := o.st.AppendEvent(ctx, ev); err != nil {
			o.log.Warn("pause: record resume", "err", err)
		}
	}
	changed := removed || inMemory
	if reloaded {
		o.pauses.Store(pauseSetFromRows(reloadedRows).without(""))
	} else if changed {
		o.pauses.Store(cur.without(req.projectID))
	}
	o.pauseMu.Unlock()

	if changed {
		o.log.Info("pause: resumed", "project", req.projectID, "source", req.source)
		o.bus.Publish(events.Event{Type: events.PauseUpdated})
		o.webhookPause(pauseActionResumed, model.Pause{
			ProjectID: req.projectID, ProjectName: req.projectName, PausedAt: was.PausedAt, Source: req.source,
		}, nil)
		o.kickQueue()
		o.kickSchedule()
		o.followUpsResumed()
		o.planStartsResumed()
	}
	return o.PauseState(ctx), nil
}

// StopAllPreview lists the tasks a stop-all in projectID ("" for every
// project) would stop now, and how many queued tasks it would leave held.
func (o *Orchestrator) StopAllPreview(ctx context.Context, projectID string) (*StopAllPreview, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID != "" {
		if _, err := o.getProject(ctx, projectID); err != nil {
			return nil, err
		}
	}
	tasks, err := o.stopAllTargets(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var queued []model.Task
	if projectID == "" {
		queued, err = o.st.QueuedTasks(ctx)
	} else {
		queued, err = o.st.QueuedTasksFor(ctx, projectID)
	}
	if err != nil {
		return nil, err
	}
	targeted := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		targeted[t.ID] = true
	}
	n := 0
	for _, t := range queued {
		if !targeted[t.ID] {
			n++
		}
	}
	return &StopAllPreview{Tasks: o.stopAllViews(ctx, tasks), Queued: n}, nil
}

// StopAll is the emergency stop: it pauses the scope, so nothing new starts,
// then stops every task in it that is starting, running, waiting for input
// or waiting on background work. Queued tasks stay queued behind the pause;
// tasks in review are idle and keep their pane. Each stopped task gets a
// task.stop_all timeline row; the stop-all itself is recorded as
// platform.stopped and sent as one pause webhook.
func (o *Orchestrator) StopAll(ctx context.Context, in PauseInput) (*StopAllResult, error) {
	req, err := o.pauseScope(ctx, in)
	if err != nil {
		return nil, err
	}
	// The stop must finish even when the caller goes away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopAllTimeout)
	defer cancel()
	pause, err := o.setPause(ctx, req, false)
	if err != nil {
		return nil, err
	}
	if req.projectID == "" {
		o.cancelThreadTurns("", "")
	}
	targets, err := o.stopAllTargets(ctx, req.projectID)
	if err != nil {
		return nil, err
	}
	result := &StopAllResult{Stopped: make([]StopAllTask, 0, len(targets)), Failed: make([]StopAllFailure, 0)}
	views := o.stopAllViews(ctx, targets)
	// One at a time: each stop closes a workspace through herdr, which caps
	// its control connections.
	for i, t := range targets {
		if _, err := o.StopTaskAs(ctx, Human, t.ID); err != nil {
			o.log.Warn("stop-all: stop task", "task", t.ID, "err", err)
			result.Failed = append(result.Failed, StopAllFailure{ID: t.ID, Title: t.Title, Error: err.Error()})
			continue
		}
		o.timeline(ctx, t.ID, "", eventTaskStopAll, map[string]any{"source": req.source})
		view := views[i]
		view.Status = model.TaskStopped
		result.Stopped = append(result.Stopped, view)
	}
	payload := req.eventPayload()
	payload["stopped"] = len(result.Stopped)
	payload["failed"] = len(result.Failed)
	o.timeline(ctx, "", "", store.StoppedAllEvent, payload)
	o.log.Warn("stop-all: active tasks stopped", "project", req.projectID, "source", req.source,
		"stopped", len(result.Stopped), "failed", len(result.Failed))
	o.bus.Publish(events.Event{Type: events.PauseUpdated})
	o.webhookPause(pauseActionStopped, pause, &stopAllCounts{
		Stopped: len(result.Stopped), Failed: len(result.Failed), Reason: req.reason, Source: req.source,
	})
	result.Pause = o.PauseState(ctx)
	return result, nil
}

// stopAllTargets returns the tasks a stop-all stops: those starting, running,
// needs_input or waiting in projectID ("" for every project), and any whose
// start attempt is already under way.
func (o *Orchestrator) stopAllTargets(ctx context.Context, projectID string) ([]model.Task, error) {
	tasks, err := o.st.ListTasks(ctx, store.TaskFilter{
		Statuses: []model.TaskStatus{
			model.TaskStarting, model.TaskRunning, model.TaskNeedsInput, model.TaskWaiting,
		},
		ProjectID: projectID,
	})
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		seen[t.ID] = true
	}
	o.mu.Lock()
	starting := make([]string, 0, len(o.starting))
	for id := range o.starting {
		if !seen[id] {
			starting = append(starting, id)
		}
	}
	o.mu.Unlock()
	slices.Sort(starting)
	for _, id := range starting {
		t, err := o.st.GetTask(ctx, id)
		if err != nil || t == nil {
			continue
		}
		if projectID != "" && t.ProjectID != projectID {
			continue
		}
		tasks = append(tasks, *t)
	}
	return tasks, nil
}

// stopAllViews names each task's project, one read per project.
func (o *Orchestrator) stopAllViews(ctx context.Context, tasks []model.Task) []StopAllTask {
	names := make(map[string]string)
	out := make([]StopAllTask, 0, len(tasks))
	for _, t := range tasks {
		name, ok := names[t.ProjectID]
		if !ok {
			name = o.projectName(ctx, t.ProjectID)
			names[t.ProjectID] = name
		}
		title := t.Title
		if title == "" {
			title = t.ID
		}
		out = append(out, StopAllTask{
			ID: t.ID, Title: title, Status: t.Status,
			ProjectID: t.ProjectID, ProjectName: name, AgentKind: t.AgentKind,
		})
	}
	return out
}

// Pause webhook actions.
const (
	pauseActionPaused  = "paused"
	pauseActionResumed = "resumed"
	pauseActionStopped = "stopped"
)

// stopAllCounts is what a stop-all adds to its webhook.
type stopAllCounts struct {
	Stopped, Failed int
	Reason, Source  string
}

// genericWebhookPause is the pause object of a generic pause delivery.
type genericWebhookPause struct {
	// Action is paused, resumed or stopped (a stop-all, which also pauses).
	Action string `json:"action"`
	// Scope is global or project.
	Scope       string    `json:"scope"`
	ProjectID   string    `json:"project_id,omitempty"`
	ProjectName string    `json:"project_name,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	Source      string    `json:"source"`
	PausedAt    time.Time `json:"paused_at,omitzero"`
	Stopped     *int      `json:"stopped,omitempty"`
	Failed      *int      `json:"failed,omitempty"`
}

type genericPausePayload struct {
	Event string              `json:"event"`
	Pause genericWebhookPause `json:"pause"`
	URL   string              `json:"url"`
	At    time.Time           `json:"at"`
}

// webhookPause sends one pause delivery to every destination that
// subscribes to it. The delivery log row has no task; its title says what
// happened.
func (o *Orchestrator) webhookPause(action string, p model.Pause, stop *stopAllCounts) {
	chans := o.channelsFor(config.WebhookEventPause)
	if len(chans) == 0 || !o.hooks.begin() {
		return
	}
	pseudo := &model.Task{ProjectID: p.ProjectID, Title: pauseHeadline(action, p, stop)}
	go func() {
		defer o.hooks.done()
		ctx, cancel := context.WithTimeout(o.schedCtx, webhookStoreTimeout)
		defer cancel()
		// A global pause concerns every project, so every project filter
		// lets it through.
		o.dispatch(ctx, config.WebhookEventPause, "", pseudo, chans, o.pauseOutbound(action, p, stop), p.ProjectID == "")
	}()
}

// pauseHeadline is the one-line summary of a pause change: "Delta Agent
// paused", "Project Foo resumed", "Stop everything: 3 tasks stopped".
func pauseHeadline(action string, p model.Pause, stop *stopAllCounts) string {
	scope := "Delta Agent"
	if p.ProjectID != "" {
		name := p.ProjectName
		if name == "" {
			name = p.ProjectID
		}
		scope = "Project " + name
	}
	switch action {
	case pauseActionStopped:
		n := 0
		if stop != nil {
			n = stop.Stopped
		}
		line := fmt.Sprintf("%s stopped: %d task%s stopped, new work paused", scope, n, pluralSuffix(n))
		if stop != nil && stop.Failed > 0 {
			line += fmt.Sprintf(", %d could not be stopped", stop.Failed)
		}
		return line
	case pauseActionResumed:
		return scope + " resumed"
	}
	return scope + " paused: new agent work is held"
}

// pausePayload is the pause body in one format: the generic shape or a
// message.
func (o *Orchestrator) pausePayload(format, action string, p model.Pause, stop *stopAllCounts) any {
	return o.pauseOutbound(action, p, stop).payload(webhookFormat(format))
}

// pauseOutbound is a pause, resume or stop-all as a notification.
func (o *Orchestrator) pauseOutbound(action string, p model.Pause, stop *stopAllCounts) outbound {
	reason, source := p.Reason, p.Source
	if stop != nil {
		reason, source = stop.Reason, stop.Source
	}
	link := o.publicBaseURL()
	body := genericWebhookPause{
		Action: action, Scope: "global", ProjectID: p.ProjectID, ProjectName: p.ProjectName,
		Reason: reason, Source: source,
	}
	if p.ProjectID != "" {
		body.Scope = "project"
	}
	if action != pauseActionResumed {
		body.PausedAt = p.PausedAt
	}
	if stop != nil {
		body.Stopped, body.Failed = &stop.Stopped, &stop.Failed
	}
	generic := genericPausePayload{Event: config.WebhookEventPause, Pause: body, URL: link, At: time.Now().UTC()}

	var lines []string
	if reason != "" {
		lines = append(lines, "Reason: "+reason)
	}
	lines = append(lines, "From: "+pauseSourceLabel(source))
	headline := pauseHeadline(action, p, stop)
	summary := "From " + pauseSourceLabel(source) + "."
	if reason != "" {
		summary = reason
	}
	return outbound{
		notice: notice{
			Event: config.WebhookEventPause, Title: headline, Lines: lines,
			Link: link, Path: "/", Summary: summary,
		},
		generic: generic,
	}
}

// pauseSourceLabel words a pause source for a message.
func pauseSourceLabel(source string) string {
	switch source {
	case model.PauseSourceUI:
		return "the web UI"
	case model.PauseSourceCLI:
		return "the command line"
	}
	return "the API"
}
