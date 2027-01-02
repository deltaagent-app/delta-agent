package orchestrator

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// UsageSource reads the plan usage of the agent accounts. *limits.Collector
// satisfies it; cmd/delta-agent injects the collector the API serves, so the
// queue and the top bar share one provider cache.
type UsageSource interface {
	Snapshot(ctx context.Context) limits.Snapshot
}

const (
	// usageCacheTTL is how long the queue reuses one usage snapshot. The
	// collector keeps its own per-provider windows; this keeps the 2 s queue tick from even
	// asking it more than once a minute.
	usageCacheTTL = time.Minute
	// usageReadTimeout bounds one snapshot read from the queue or a manual
	// start. A read that times out fails open.
	usageReadTimeout = 10 * time.Second
	// usageStaleAfter is the oldest provider reading the queue trusts as
	// current. An older one (a Claude account without a run since, the Codex
	// transcript fallback) never holds a task, with one exception
	// (trustedProvider).
	usageStaleAfter = 15 * time.Minute
)

// Timeline event types written by the limit-aware queue.
const (
	eventQueueHeld           = "queue.held"
	eventQueueReleased       = "queue.released"
	eventQueueHoldOverridden = "queue.hold_overridden"
)

// UsageExhaustedError refuses a manual start of a queued task whose account
// is out of plan usage. It unwraps to ErrConflict so the API answers 409 with
// the usage_exhausted code; StartOptions.Force starts the task anyway.
type UsageExhaustedError struct {
	Message string
	Hold    model.QueueHold
}

func (e *UsageExhaustedError) Error() string { return "usage_exhausted: " + e.Message }
func (e *UsageExhaustedError) Unwrap() error { return ErrConflict }

// usageGate caches usage snapshots for the queue. It never holds its lock
// while reading the source: concurrent callers wait for the read in flight.
type usageGate struct {
	mu       sync.Mutex
	src      UsageSource
	snap     limits.Snapshot
	at       time.Time
	inflight chan struct{}

	// holdMu serialises hold and usage-limit transitions so a scheduler pass
	// and a manual start never record the same one twice. It is held only
	// around store reads and writes.
	holdMu sync.Mutex
}

// SetUsageSource connects the plan-usage reader the queue consults before
// admitting a task. Nil turns limit awareness off: nothing is held.
func (o *Orchestrator) SetUsageSource(src UsageSource) {
	o.usage.mu.Lock()
	o.usage.src = src
	o.usage.snap = limits.Snapshot{}
	o.usage.at = time.Time{}
	o.usage.mu.Unlock()
	o.kickQueue()
}

// snapshot returns a usage snapshot no older than usageCacheTTL. ok is false
// when there is no source or nothing could be read; the caller fails open.
func (g *usageGate) snapshot(ctx context.Context) (limits.Snapshot, bool) {
	g.mu.Lock()
	if g.src == nil {
		g.mu.Unlock()
		return limits.Snapshot{}, false
	}
	if !g.at.IsZero() && time.Since(g.at) < usageCacheTTL {
		snap := g.snap
		g.mu.Unlock()
		return snap, true
	}
	if wait := g.inflight; wait != nil {
		g.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.snap, !g.at.IsZero()
	}
	done := make(chan struct{})
	g.inflight = done
	src := g.src
	g.mu.Unlock()

	readCtx, cancel := context.WithTimeout(ctx, usageReadTimeout)
	snap := src.Snapshot(readCtx)
	cancel()

	g.mu.Lock()
	defer g.mu.Unlock()
	g.inflight = nil
	close(done)
	if ctx.Err() != nil {
		// The caller went away (shutdown); keep the previous reading.
		return g.snap, !g.at.IsZero()
	}
	g.snap, g.at = snap, time.Now()
	return snap, true
}

// enabled reports whether the gate has a source: limit awareness is on.
func (g *usageGate) enabled() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.src != nil
}

// put stores a reading made outside the gate (a refresh the panel asked
// for), so the queue uses it.
func (g *usageGate) put(snap limits.Snapshot) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.snap, g.at = snap, time.Now()
}

// peek returns the last reading without reading again: empty before the
// queue's first one. For hints that must not wait on a provider.
func (g *usageGate) peek() limits.Snapshot {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.snap
}

// usageAccount is the agent account a task runs as: its agent kind, plus the
// Claude account ("default" for the implicit one) for a Claude task. The
// plan its work counts against is planAccount's.
func usageAccount(task model.Task) (kind, account string) {
	if task.AgentKind != transcript.AgentClaude {
		return task.AgentKind, ""
	}
	return task.AgentKind, claudeAccountID(task)
}

// claudeAccountID is the Claude account a task runs on ("default" for the
// implicit one), or "" for a task on none (runsOnClaudeAccount).
func claudeAccountID(task model.Task) string {
	if !runsOnClaudeAccount(task.AgentKind, task.AgentModel) {
		return ""
	}
	if task.AgentAccount == "" {
		return DefaultClaudeAccountID
	}
	return task.AgentAccount
}

// trustedProvider finds the provider for kind/account and reports whether
// its reading may hold a task: available and fresh. Anything else fails open.
//
// Claude's reading is as old as the account's last run in Delta Agent. Use
// only grows until a window resets, so an older reading still proves one thing:
// a window that was used up and has not reset yet. Such a reading is trusted
// with those windows alone; what it says of the others is no longer known.
// "Start anyway" covers a reset the person used in Claude since.
func trustedProvider(snap limits.Snapshot, kind, account string, now time.Time) (limits.Provider, bool) {
	for _, p := range snap.Providers {
		if p.Kind != kind || p.Account != account {
			continue
		}
		if p.Status != limits.StatusOK || p.UpdatedAt == nil {
			return p, false
		}
		if now.Sub(*p.UpdatedAt) > usageStaleAfter {
			if kind != limits.KindClaude {
				return p, false
			}
			full := limits.StillFull(p.Windows, now)
			if len(full) == 0 {
				return p, false
			}
			p.Windows = full
		}
		return p, true
	}
	return limits.Provider{}, false
}

// windowsFor returns the windows of p that work on mdl draws on. The queue,
// the start check, a pool's runners, the switch options, the automatic choice
// and Agent chat all judge a plan by them (limits.Provider.WindowsForModel).
func windowsFor(p limits.Provider, mdl string) []limits.Window {
	return p.WindowsForModel(mdl, shippedModelCatalog)
}

// exhaustedWindow returns the window that keeps a plan used up: of those at
// their limit that have not reset yet, the one that resets last, or one whose
// reset is not known. Nil when there is room. A window whose reset time has
// passed no longer counts, even while the cached reading still says 100%.
func exhaustedWindow(windows []limits.Window, now time.Time) *limits.Window {
	var last *limits.Window
	for _, w := range windows {
		if !w.Limited && w.Percent < 100 {
			continue
		}
		if w.ResetsAt == nil {
			return &w
		}
		if !w.ResetsAt.After(now) {
			continue
		}
		if last == nil || w.ResetsAt.After(*last.ResetsAt) {
			at := w.ResetsAt.UTC()
			w.ResetsAt = &at
			last = &w
		}
	}
	return last
}

// usageAssessment is the queue's reading of one task's account.
type usageAssessment struct {
	// known is false when usage was unavailable, unknown or stale.
	known bool
	// hold is non-nil when the account is exhausted.
	hold *model.QueueHold
	// extra is true when the task's project may use the plan's extra usage,
	// so the plan's own limits do not hold it.
	extra bool
}

// allowsExtraUsage reports whether policy lets task spend extra usage of the
// plan that pays for its model.
func allowsExtraUsage(policy model.ProjectCostPolicy, task model.Task) bool {
	kind, account := planAccount(task)
	return slices.Contains(policy.ExtraUsage, model.UsagePlan{Kind: kind, Account: account})
}

// extraUsage returns allowsExtraUsage by each task's own project policy, read
// once per project. An unfiled task has no policy, and a policy that cannot
// be read allows nothing: extra usage costs money.
func (o *Orchestrator) extraUsage(ctx context.Context) func(model.Task) bool {
	policies := make(map[string]model.ProjectCostPolicy)
	return func(task model.Task) bool {
		if task.ProjectID == "" {
			return false
		}
		policy, seen := policies[task.ProjectID]
		if !seen {
			var err error
			if policy, _, err = o.st.ProjectCostPolicy(ctx, task.ProjectID); err != nil {
				o.log.Warn("usage: read project policy", "project", task.ProjectID, "err", err)
				policy = model.ProjectCostPolicy{}
			}
			policies[task.ProjectID] = policy
		}
		return allowsExtraUsage(policy, task)
	}
}

// assessUsage decides whether a task may start on its account now. snap is
// the plan usage of the machine the task runs on: this server's, or its
// runner's own (usageSnapshotFor).
func assessUsage(task model.Task, snap limits.Snapshot, ok bool, now time.Time) usageAssessment {
	if !ok {
		return usageAssessment{}
	}
	// The plan that pays for the task's model holds its usage.
	kind, account := planAccount(task)
	p, trusted := trustedProvider(snap, kind, account, now)
	if !trusted {
		return usageAssessment{}
	}
	full := exhaustedWindow(windowsFor(p, task.AgentModel), now)
	if full == nil {
		return usageAssessment{known: true}
	}
	return usageAssessment{known: true, hold: &model.QueueHold{
		Reason:   model.QueueHoldUsageExhausted,
		Kind:     kind,
		Account:  account,
		Runner:   task.RunnerID,
		Window:   cmp.Or(full.Label, full.Key),
		ResetsAt: full.ResetsAt,
		Since:    now.UTC(),
	}}
}

// applyUsageHolds evaluates every queued task the scheduler could admit
// (autostart, dependency done, not already being started) against the plan
// usage of its account. It records new holds, releases holds whose account
// has headroom again, and returns the tasks that stay held this pass. Usage
// is read once per pass through the cache and only when there is a
// candidate.
func (o *Orchestrator) applyUsageHolds(ctx context.Context, queued []model.Task, deps map[string]model.TaskStatus) map[string]bool {
	o.mu.Lock()
	candidates := make([]model.Task, 0, len(queued))
	for _, t := range queued {
		if !t.AutoStart || (t.DependsOn != "" && deps[t.ID] != model.TaskDone) {
			continue
		}
		if _, ok := o.admitted[t.ID]; ok {
			continue
		}
		if _, ok := o.starting[t.ID]; ok {
			continue
		}
		if _, ok := o.switching[t.ID]; ok {
			continue
		}
		candidates = append(candidates, t)
	}
	o.mu.Unlock()
	if len(candidates) == 0 {
		return nil
	}

	// Plan usage is read per machine, once per pass and only for a
	// candidate that passed the spend checks: this server's own, or a
	// runner's.
	type reading struct {
		snap limits.Snapshot
		ok   bool
	}
	readings := make(map[string]reading)
	usageOf := func(runnerID string) (limits.Snapshot, bool) {
		if r, seen := readings[runnerID]; seen {
			return r.snap, r.ok
		}
		snap, ok := o.usageSnapshotFor(ctx, runnerID)
		readings[runnerID] = reading{snap: snap, ok: ok}
		return snap, ok
	}
	now := time.Now()
	// A mode that cannot be read counts like an API key, as before modes.
	modes, err := o.billingModes(ctx)
	if err != nil {
		o.log.Warn("queue: read billing modes", "err", err)
	}
	type projectAssessment struct {
		status model.ProjectCostStatus
		err    error
	}
	projects := make(map[string]projectAssessment)
	// The platform's limits are read once per pass, and only when a
	// candidate passed its project's policy.
	var platform *model.SpendStatus
	var platformErr error
	held := make(map[string]bool)
	for _, t := range candidates {
		p, seen := projects[t.ProjectID]
		if !seen {
			p.status, p.err = o.projectAdmission(ctx, t.ProjectID, now)
			projects[t.ProjectID] = p
			if p.err != nil {
				o.log.Warn("queue: check project policy", "project", t.ProjectID, "err", p.err)
			}
		}
		if p.err != nil {
			held[t.ID] = true
			continue
		}
		if platform == nil && platformErr == nil {
			var status model.SpendStatus
			status, platformErr = o.platformSpend(ctx, now, false)
			platform = &status
			if platformErr != nil {
				o.log.Warn("queue: check spend limits", "err", platformErr)
			}
		}
		if platformErr != nil {
			held[t.ID] = true
			continue
		}
		if hold := o.costHold(ctx, costAdmission{project: p.status, platform: *platform}, t, modes.of(t), now); hold != nil {
			held[t.ID] = true
			o.recordQueueHold(ctx, t, hold)
			continue
		}
		// A pooled task's plan usage is its runner's, read as it is placed
		// (placePooled). A task on a runner that is away is neither held
		// nor released: it waits for the runner either way.
		if unplaced(t) || (t.RunnerID != "" && o.runnerConn(t.RunnerID) == nil) {
			continue
		}
		a := usageAssessment{extra: allowsExtraUsage(p.status.ProjectCostPolicy, t)}
		if !a.extra {
			snap, ok := usageOf(t.RunnerID)
			if ctx.Err() != nil || o.isClosed() {
				return held
			}
			a = assessUsage(t, snap, ok, now)
		}
		if a.hold == nil {
			// A memory hold is the memory gate's to release (queue_memory.go).
			if t.QueueHold != nil && t.QueueHold.Reason != model.QueueHoldMemoryPressure {
				o.releaseQueueHold(ctx, t.ID, a, now)
			}
			continue
		}
		held[t.ID] = true
		o.recordQueueHold(ctx, t, a.hold)
	}
	return held
}

// releaseReason names why a hold ended, for the timeline.
func releaseReason(prev *model.QueueHold, a usageAssessment, now time.Time) string {
	switch {
	case prev != nil && prev.ResetsAt != nil && !now.Before(*prev.ResetsAt):
		return "reset_passed"
	case prev != nil && (prev.Reason == model.QueueHoldPlatformBudgetReached || prev.Reason == model.QueueHoldAutomationBudgetReached):
		return "spend_limit_allows"
	case prev != nil && prev.Reason != model.QueueHoldUsageExhausted:
		return "project_policy_allows"
	case a.extra:
		return "extra_usage"
	case !a.known:
		return "usage_unknown"
	default:
		return "headroom"
	}
}

// recordQueueHold persists a hold. A new hold writes one timeline event; a
// hold that only moved its reset time is updated quietly, keeping its start.
// The decision is re-made against the stored task under holdMu: t may be a
// stale copy from the start of the pass.
func (o *Orchestrator) recordQueueHold(ctx context.Context, t model.Task, hold *model.QueueHold) {
	o.recordQueueHoldWith(ctx, t, hold, nil)
}

// recordQueueHoldWith is recordQueueHold with extra fields for the timeline
// event of a new hold.
func (o *Orchestrator) recordQueueHoldWith(ctx context.Context, t model.Task, hold *model.QueueHold, extra map[string]any) {
	if sameHold(t.QueueHold, hold) {
		return
	}
	o.usage.holdMu.Lock()
	defer o.usage.holdMu.Unlock()
	cur, err := o.st.GetTask(ctx, t.ID)
	if err != nil {
		o.log.Warn("queue: record usage hold", "task", t.ID, "err", err)
		return
	}
	if cur.Status != model.TaskQueued || sameHold(cur.QueueHold, hold) {
		return
	}
	// The task may have moved to another account since it was assessed. A
	// plan's usage holds the account the task's model spends (planAccount),
	// every other hold the agent account.
	kind, account := usageAccount(*cur)
	if hold.Reason == model.QueueHoldUsageExhausted {
		kind, account = planAccount(*cur)
	}
	if kind != hold.Kind || account != hold.Account {
		return
	}
	// Or to a model that draws on other windows of the same plan.
	if hold.Reason == model.QueueHoldUsageExhausted && cur.AgentModel != t.AgentModel {
		return
	}
	prev := cur.QueueHold
	isNew := prev == nil || prev.Reason != hold.Reason || prev.Kind != hold.Kind || prev.Account != hold.Account ||
		prev.Runner != hold.Runner || prev.Pool != hold.Pool
	if !isNew {
		hold.Since = prev.Since
	}
	changed, err := o.st.SetTaskQueueHold(ctx, t.ID, hold)
	if err != nil {
		o.log.Warn("queue: record usage hold", "task", t.ID, "err", err)
		return
	}
	if !changed {
		return
	}
	if isNew {
		o.timeline(ctx, t.ID, "", eventQueueHeld, holdPayload(hold, extra))
		o.log.Info("queue: holding task", "task", t.ID, "reason", hold.Reason,
			"kind", hold.Kind, "account", hold.Account, "resets_at", hold.ResetsAt)
	}
	if hold.Reason == model.QueueHoldUsageExhausted {
		o.markUsageLimitedHeld(ctx, t.ID, "", "queue_hold", hold.Reason)
	}
	o.publish(events.TaskUpdated, t.ID, "", 0)
}

// releaseQueueHold clears the stored hold of a task the queue no longer holds
// and records why. A hold another pass already released writes nothing, and
// a memory hold is left to the memory gate (queue_memory.go).
func (o *Orchestrator) releaseQueueHold(ctx context.Context, taskID string, a usageAssessment, now time.Time) {
	o.releaseQueueHoldIf(ctx, taskID, func(prev *model.QueueHold) (string, bool) {
		return releaseReason(prev, a, now), prev.Reason != model.QueueHoldMemoryPressure
	})
}

// releaseQueueHoldIf clears the stored hold of a queued task when decide,
// given that hold as it is stored now, says so, and records the reason it
// names.
func (o *Orchestrator) releaseQueueHoldIf(ctx context.Context, taskID string, decide func(prev *model.QueueHold) (reason string, release bool)) {
	o.usage.holdMu.Lock()
	defer o.usage.holdMu.Unlock()
	cur, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		o.log.Warn("queue: release usage hold", "task", taskID, "err", err)
		return
	}
	prev := cur.QueueHold
	if prev == nil || cur.Status != model.TaskQueued {
		return
	}
	reason, release := decide(prev)
	if !release {
		return
	}
	changed, err := o.st.SetTaskQueueHold(ctx, taskID, nil)
	if err != nil {
		o.log.Warn("queue: release usage hold", "task", taskID, "err", err)
		return
	}
	if !changed {
		return
	}
	o.timeline(ctx, taskID, "", eventQueueReleased,
		holdPayload(prev, map[string]any{"reason": reason}))
	o.clearUsageLimitedHeld(ctx, taskID, "hold_released")
	o.publish(events.TaskUpdated, taskID, "", 0)
}

// checkUsageHold guards a manual start of a queued task: an exhausted account
// refuses with UsageExhaustedError. Unknown usage allows the start, and so
// does a project that may use the plan's extra usage. A refused
// task is marked usage-limited so the task page offers to switch it, even
// when it was created without autostart.
func (o *Orchestrator) checkUsageHold(ctx context.Context, task model.Task) error {
	if o.extraUsage(ctx)(task) {
		return nil
	}
	snap, ok := o.usageSnapshotFor(ctx, task.RunnerID)
	a := assessUsage(task, snap, ok, time.Now())
	if a.hold == nil {
		return nil
	}
	if task.AutoStart {
		o.recordQueueHold(ctx, task, a.hold)
	}
	o.markUsageLimited(ctx, task.ID, "usage_check", a.hold.Reason)
	return &UsageExhaustedError{Message: o.holdMessageFor(ctx, a.hold), Hold: *a.hold}
}

// holdMessageFor is holdMessage naming the runner, or the pool, whose
// sign-in is out of plan usage.
func (o *Orchestrator) holdMessageFor(ctx context.Context, h *model.QueueHold) string {
	msg := holdMessage(h)
	switch {
	case h.Pool && h.Runner == "":
		return "on every runner of the task's pool, " + msg
	case h.Runner != "":
		return "on runner " + o.runnerName(ctx, h.Runner) + ", " + msg
	}
	return msg
}

// holdMessage is the human-readable refusal for a manual start.
func holdMessage(h *model.QueueHold) string {
	out := planName(h.Kind, h.Account) + " is out of plan usage"
	if h.Window != "" {
		out += " (" + h.Window + ")"
	}
	if h.ResetsAt != nil {
		out += " until " + h.ResetsAt.UTC().Format(time.RFC3339)
	}
	return out + "; start with force to run it anyway"
}

// holdPayload is the timeline payload describing a hold.
func holdPayload(h *model.QueueHold, extra map[string]any) map[string]any {
	payload := map[string]any{}
	if h != nil {
		payload["kind"] = h.Kind
		if h.Message != "" {
			payload["hold_reason"] = h.Reason
			payload["message"] = h.Message
		}
		if h.Account != "" {
			payload["account"] = h.Account
		}
		if h.Runner != "" {
			payload["runner"] = h.Runner
		}
		if h.Pool {
			payload["pool"] = true
		}
		if h.Window != "" {
			payload["window"] = h.Window
		}
		if h.ResetsAt != nil {
			payload["resets_at"] = h.ResetsAt.UTC().Format(time.RFC3339)
		}
	}
	for k, v := range extra {
		payload[k] = v
	}
	return payload
}

// sameHold reports whether two holds describe the same account, window and
// reset.
func sameHold(a, b *model.QueueHold) bool {
	return a != nil && b != nil && a.Reason == b.Reason && a.Message == b.Message && a.Kind == b.Kind && a.Account == b.Account &&
		a.Runner == b.Runner && a.Pool == b.Pool && a.Window == b.Window && timesEqual(a.ResetsAt, b.ResetsAt)
}

func timesEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}
