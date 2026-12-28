package orchestrator

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
)

// Where a bake-off stands outside its comparison page, and the one
// notification that says it can be compared.
//
// Progress is read, never stored: a bake-off is running while any contender
// is in an active state (queued, starting, running, needs input, waiting),
// ready once none is, and kept or closed once a human decided. The list, the
// dashboard (and through it the rail) and Waiting on me all render it.
//
// The notification is stored, as bake_off.ready_at: publish nudges the loop
// below on every task change, and a pass announces each undecided bake-off
// whose contenders have all stayed settled for the grace. The claim on
// ready_at makes it once per bake-off, across restarts and even when a
// contender works again and settles a second time. A bake-off that a human
// is deciding is left alone: keeping a contender stops its rivals, which
// would look like the last of them settling.

const (
	// bakeOffIdle is the longest the loop sleeps between passes. A task
	// change wakes it earlier; the slow pass covers a status that was
	// written without one.
	bakeOffIdle = time.Minute
	// maxDashboardBakeOffs bounds the undecided bake-offs of a dashboard.
	maxDashboardBakeOffs = 20

	eventBakeOffReady = "bake_off.ready"
)

// bakeOffPath is the comparison page, relative to Delta Agent's origin.
func bakeOffPath(id string) string { return "/bake-offs/" + url.PathEscape(id) }

// bakeOffProgress words where b stands from its remaining contender tasks.
// accounts are the Claude accounts' labels by id.
func bakeOffProgress(b model.BakeOff, tasks []model.Task, accounts map[string]string) model.BakeOffProgress {
	byID := make(map[string]model.Task, len(tasks))
	for _, t := range tasks {
		byID[t.ID] = t
	}
	p := model.BakeOffProgress{Contenders: make([]model.BakeOffContenderStatus, 0, len(b.TaskIDs))}
	for _, id := range b.TaskIDs {
		c := model.BakeOffContenderStatus{TaskID: id}
		t, ok := byID[id]
		if !ok {
			c.Deleted = true
			c.Label, c.LabelMsg = msgContenderDeleted.Say(nil)
			p.Settled++
			p.Contenders = append(p.Contenders, c)
			continue
		}
		c.AgentKind, c.Status = t.AgentKind, t.Status
		c.Label, c.LabelMsg = msgContenderLabel.Say(contenderArgs(t, accounts[t.AgentAccount]))
		if contenderSettled(t.Status) {
			p.Settled++
		}
		p.Contenders = append(p.Contenders, c)
	}
	switch {
	case b.Decision != nil && b.KeptTaskID != "":
		p.State = model.BakeOffKept
	case b.Decision != nil:
		p.State = model.BakeOffClosed
	case p.Settled == len(b.TaskIDs):
		p.State = model.BakeOffReady
	default:
		p.State = model.BakeOffRunning
	}
	return p
}

// contenderSettled reports whether a contender left the active states: its
// turn is in review, or it ended. One waiting on its own background work or
// for a person's answer is still under way, as an open subtask is.
func contenderSettled(s model.TaskStatus) bool { return !s.OpenSubtask() }

// bakeOffTasks reads the remaining contenders of the bake-offs, and the
// labels of the Claude accounts they run on.
func (o *Orchestrator) bakeOffTasks(ctx context.Context, list []model.BakeOff) (map[string][]model.Task, map[string]string, error) {
	ids := make([]string, 0, len(list))
	for _, b := range list {
		ids = append(ids, b.ID)
	}
	tasks, err := o.st.BakeOffTasks(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	named := false
	for _, group := range tasks {
		named = named || slices.ContainsFunc(group, func(t model.Task) bool { return t.AgentAccount != "" })
	}
	labels := map[string]string{}
	if named {
		accounts, err := o.st.ListClaudeAccounts(ctx)
		if err != nil {
			return nil, nil, err
		}
		for _, a := range accounts {
			labels[a.ID] = strings.TrimSpace(a.Label)
		}
	}
	return tasks, labels, nil
}

// openBakeOffs lists the undecided bake-offs of a project (projectID empty:
// every project), ready ones first, then newest first, with the contender
// tasks they are read from.
func (o *Orchestrator) openBakeOffs(ctx context.Context, projectID string, limit int) ([]model.OpenBakeOff, map[string][]model.Task, error) {
	list, err := o.st.OpenBakeOffs(ctx, projectID, limit)
	if err != nil {
		return nil, nil, err
	}
	out := make([]model.OpenBakeOff, 0, len(list))
	if len(list) == 0 {
		return out, nil, nil
	}
	tasks, accounts, err := o.bakeOffTasks(ctx, list)
	if err != nil {
		return nil, nil, err
	}
	for _, b := range list {
		open := model.OpenBakeOff{
			ID: b.ID, ProjectID: b.ProjectID, Title: b.Title, RepoPath: b.RepoPath,
			ReadyAt: b.ReadyAt, CreatedAt: b.CreatedAt, LastActivityAt: b.CreatedAt,
			BakeOffProgress: bakeOffProgress(b, tasks[b.ID], accounts),
		}
		if at := lastChange(tasks[b.ID]); at.After(open.LastActivityAt) {
			open.LastActivityAt = at
		}
		out = append(out, open)
	}
	slices.SortStableFunc(out, func(a, b model.OpenBakeOff) int {
		return bakeOffRank(a.State) - bakeOffRank(b.State)
	})
	return out, tasks, nil
}

// lastChange is the latest update of the tasks.
func lastChange(tasks []model.Task) time.Time {
	var at time.Time
	for _, t := range tasks {
		if t.UpdatedAt.After(at) {
			at = t.UpdatedAt
		}
	}
	return at
}

func bakeOffRank(s model.BakeOffState) int {
	if s == model.BakeOffReady {
		return 0
	}
	return 1
}

// --- who a bake-off concerns ---------------------------------------------------

// bakeOffAudience is the people a bake-off concerns: whoever started it (the
// owner of its contenders) and everyone who watches one of them.
func (o *Orchestrator) bakeOffAudience(ctx context.Context, bakeOffID, projectID string) audience {
	a := audience{watchers: map[string]bool{}, inProject: true, project: projectID}
	tasks, err := o.st.BakeOffTasks(ctx, []string{bakeOffID})
	if err != nil {
		o.log.Warn("notify: bake-off contenders", "bake_off", bakeOffID, "err", err)
		return a
	}
	for _, t := range tasks[bakeOffID] {
		one := o.taskAudience(ctx, t)
		if a.owner == "" {
			a.owner = one.owner
		}
		for id := range one.watchers {
			a.watchers[id] = true
		}
	}
	return a
}

// --- the notification ------------------------------------------------------------

// kickBakeOffs wakes the ready loop. publish calls it on every task change,
// often under o.mu.
func (o *Orchestrator) kickBakeOffs() {
	select {
	case o.bakeOffKick <- struct{}{}:
	default:
	}
}

// startBakeOffLoop runs SyncBakeOffs from construction until Close. The
// first pass announces what became ready while no server ran.
func (o *Orchestrator) startBakeOffLoop() {
	if o.st == nil {
		return
	}
	o.bakeOffOnce.Do(func() {
		go func() {
			timer := time.NewTimer(0)
			defer timer.Stop()
			for {
				select {
				case <-o.schedCtx.Done():
					return
				case <-o.bakeOffKick:
				case <-timer.C:
				}
				timer.Reset(o.SyncBakeOffs(o.schedCtx, time.Now()))
			}
		}()
	})
}

// SyncBakeOffs announces every undecided bake-off whose contenders have all
// been settled and unchanged for the grace at now, and returns how long the
// loop may sleep before the next one can be due. The claim in the store makes
// two passes at once harmless.
func (o *Orchestrator) SyncBakeOffs(ctx context.Context, now time.Time) time.Duration {
	if ctx.Err() != nil || o.isClosed() {
		return bakeOffIdle
	}
	list, err := o.st.UnannouncedBakeOffs(ctx)
	if err != nil {
		if ctx.Err() == nil {
			o.log.Warn("bake-off: list unannounced", "err", err)
		}
		return bakeOffIdle
	}
	if len(list) == 0 {
		return bakeOffIdle
	}
	tasks, accounts, err := o.bakeOffTasks(ctx, list)
	if err != nil {
		if ctx.Err() == nil {
			o.log.Warn("bake-off: contenders", "err", err)
		}
		return bakeOffIdle
	}
	wait := bakeOffIdle
	for _, b := range list {
		progress := bakeOffProgress(b, tasks[b.ID], accounts)
		if progress.State != model.BakeOffReady || len(tasks[b.ID]) == 0 {
			continue
		}
		if left := o.timing.bakeOffReadyGrace - now.Sub(lastChange(tasks[b.ID])); left > 0 {
			wait = min(wait, left)
			continue
		}
		// Read after the contenders' statuses: a decision that stopped them
		// is either still in progress here or already written, and the claim
		// refuses a decided bake-off.
		if o.bakeOffDeciding(b.ID) {
			continue
		}
		claimed, err := o.st.ClaimBakeOffReady(ctx, b.ID, now.UTC())
		if err != nil {
			o.log.Warn("bake-off: claim ready", "bake_off", b.ID, "err", err)
			continue
		}
		if claimed {
			o.announceBakeOffReady(ctx, b, progress, tasks[b.ID])
		}
	}
	return wait
}

// bakeOffDeciding reports whether a keep or close of the bake-off is in
// progress.
func (o *Orchestrator) bakeOffDeciding(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.bakeOffDecisions[id]
}

// announceBakeOffReady writes the moment on each contender's timeline and
// raises its alerts: an open Delta Agent tab's (bake_off.ready), herdr's popup,
// and the channels that subscribe to bake_off_ready.
func (o *Orchestrator) announceBakeOffReady(ctx context.Context, b model.BakeOff, p model.BakeOffProgress, tasks []model.Task) {
	for _, t := range tasks {
		o.timeline(ctx, t.ID, "", eventBakeOffReady, map[string]any{"bake_off": b.ID, "title": b.Title})
	}
	o.log.Info("bake-off ready to compare", "bake_off", b.ID, "contenders", len(p.Contenders))
	o.bus.Publish(events.Event{Type: events.BakeOffReady, TaskID: tasks[0].ID, BakeOffID: b.ID})
	o.popupBakeOffReady(b, p)
	o.webhookBakeOffReady(b, p)
	// A thread whose agent created it hears it too (noteReadyBakeOffs).
	o.noteAgentTask(tasks[0].ID)
}

// popupBakeOffReady raises the herdr desktop notification, under the same
// [ui] notifications flag, desktop routing and fire-and-forget rules as a
// task's.
func (o *Orchestrator) popupBakeOffReady(b model.BakeOff, p model.BakeOffProgress) {
	cfg := o.conf()
	if !cfg.UI.Notifications || o.client() == nil {
		return
	}
	if !o.desktopShows(cfg, b.ProjectID, false, "bake_off", b.ID) {
		return
	}
	heading := eventLabel(config.WebhookEventBakeOffReady) + ": " + b.Title
	body := bakeOffSummary(p)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), notificationTimeout)
		defer cancel()
		if err := o.client().NotificationShow(ctx, heading, truncate(body, 240), herdr.NotificationSoundDone); err != nil {
			o.log.Debug("herdr notification", "bake_off", b.ID, "err", err)
		}
	}()
}

// webhookBakeOffReady sends one bake_off_ready notification to every
// destination and push device that subscribes to it. The delivery has no
// task: its title is the bake-off's, and its stand-in names the bake-off, so
// a personal device takes it only when the bake-off concerns its owner
// (audienceFor).
func (o *Orchestrator) webhookBakeOffReady(b model.BakeOff, p model.BakeOffProgress) {
	chans := o.channelsFor(config.WebhookEventBakeOffReady)
	if len(chans) == 0 || !o.hooks.begin() {
		return
	}
	pseudo := &model.Task{ProjectID: b.ProjectID, Title: b.Title, BakeOffID: b.ID}
	go func() {
		defer o.hooks.done()
		ctx, cancel := context.WithTimeout(o.schedCtx, webhookStoreTimeout)
		defer cancel()
		o.dispatch(ctx, config.WebhookEventBakeOffReady, "", pseudo, chans, o.bakeOffReadyOutbound(b, p), false)
	}()
}

// genericBakeOff is the bake-off object of a bake_off_ready payload.
type genericBakeOff struct {
	ID         string                    `json:"id"`
	Title      string                    `json:"title"`
	ProjectID  string                    `json:"project_id,omitempty"`
	RepoPath   string                    `json:"repo_path"`
	Contenders []genericBakeOffContender `json:"contenders"`
}

type genericBakeOffContender struct {
	TaskID string `json:"task_id"`
	Label  string `json:"label"`
	// Status is the contender's task status, or "deleted".
	Status string `json:"status"`
}

type genericBakeOffPayload struct {
	Event   string         `json:"event"`
	BakeOff genericBakeOff `json:"bake_off"`
	URL     string         `json:"url"`
	At      time.Time      `json:"at"`
}

// bakeOffReadyOutbound is a bake-off that is ready to compare as a
// notification. It links the comparison.
func (o *Orchestrator) bakeOffReadyOutbound(b model.BakeOff, p model.BakeOffProgress) outbound {
	path := bakeOffPath(b.ID)
	link := o.publicBaseURL() + path
	generic := genericBakeOffPayload{
		Event: config.WebhookEventBakeOffReady,
		BakeOff: genericBakeOff{
			ID: b.ID, Title: b.Title, ProjectID: b.ProjectID, RepoPath: b.RepoPath,
			Contenders: make([]genericBakeOffContender, 0, len(p.Contenders)),
		},
		URL: link,
		At:  time.Now().UTC(),
	}
	summary := bakeOffSummary(p)
	lines := []string{summary}
	for _, c := range p.Contenders {
		status := string(c.Status)
		if c.Deleted {
			status = "deleted"
		} else {
			lines = append(lines, c.Label+": "+webhookStatusLabel(c.Status))
		}
		generic.BakeOff.Contenders = append(generic.BakeOff.Contenders, genericBakeOffContender{
			TaskID: c.TaskID, Label: c.Label, Status: status,
		})
	}
	if b.RepoPath != "" {
		lines = append(lines, "Repo: "+b.RepoPath)
	}
	return outbound{
		notice: notice{
			Event: config.WebhookEventBakeOffReady, Title: b.Title, Lines: lines,
			Link: link, Path: path, Summary: summary, Tag: b.ID,
		},
		generic: generic,
	}
}

// bakeOffSummary is the one line both alerts carry: "All 3 contenders have
// settled: compare them and keep one." A settled turn is in review, never
// finished. When no contender left work to review it says so.
func bakeOffSummary(p model.BakeOffProgress) string {
	total, work := len(p.Contenders), 0
	for _, c := range p.Contenders {
		if c.Status == model.TaskReview || c.Status == model.TaskDone {
			work++
		}
	}
	switch work {
	case 0:
		return fmt.Sprintf("None of the %d contenders has work to review: each failed, was stopped or was deleted.", total)
	case total:
		return fmt.Sprintf("All %d contenders have settled: compare them and keep one.", total)
	}
	return fmt.Sprintf("All %d contenders have settled, %d with work to review: compare them and keep one.", total, work)
}
