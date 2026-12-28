package orchestrator

import (
	"context"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
)

// eventTaskUsageLimited records a task's usage-limit marker changing. The
// payload carries limited (true when it was set, false when cleared) and the
// source that decided it.
const eventTaskUsageLimited = "task.usage_limited"

// markUsageLimited marks taskID as having hit a plan usage limit. It is
// skipped while the task is being switched, unless runID names the run the
// switch created.
func (o *Orchestrator) markUsageLimited(ctx context.Context, taskID, source, reason string) bool {
	return o.markUsageLimitedForRun(ctx, taskID, "", source, reason)
}

// markUsageLimitedRun marks taskID from a live run's transcript or screen.
// Switching the task suppresses markers from the old run, but not from the
// run the switch started.
func (o *Orchestrator) markUsageLimitedRun(ctx context.Context, taskID, runID, source, reason string) bool {
	return o.markUsageLimitedForRun(ctx, taskID, runID, source, reason)
}

func (o *Orchestrator) markUsageLimitedForRun(ctx context.Context, taskID, runID, source, reason string) bool {
	if taskID == "" {
		return false
	}
	o.usage.holdMu.Lock()
	defer o.usage.holdMu.Unlock()
	return o.markUsageLimitedHeld(ctx, taskID, runID, source, reason)
}

// markUsageLimitedHeld is markUsageLimitedForRun with usage.holdMu held. It
// takes o.mu only to read the switching guard; the lock order is holdMu -> mu.
func (o *Orchestrator) markUsageLimitedHeld(ctx context.Context, taskID, runID, source, reason string) bool {
	if taskID == "" {
		return false
	}
	o.mu.Lock()
	switchRun, switching := o.switching[taskID]
	o.mu.Unlock()
	if switching && (runID == "" || switchRun != runID) {
		return false
	}
	changed, err := o.st.SetTaskUsageLimited(ctx, taskID, true)
	if err != nil {
		o.log.Warn("usage limit: mark task", "task", taskID, "err", err)
		return false
	}
	if !changed {
		return false
	}
	payload := map[string]any{"limited": true, "source": source}
	if reason != "" {
		payload["reason"] = reason
	}
	o.timeline(ctx, taskID, runID, eventTaskUsageLimited, payload)
	o.publish(events.TaskUpdated, taskID, runID, 0)
	return true
}

// clearUsageLimited clears a task's usage-limit marker. Clearing is always
// allowed, including while a switch is in progress.
func (o *Orchestrator) clearUsageLimited(ctx context.Context, taskID, source string) bool {
	if taskID == "" {
		return false
	}
	o.usage.holdMu.Lock()
	defer o.usage.holdMu.Unlock()
	return o.clearUsageLimitedHeld(ctx, taskID, source)
}

// clearUsageLimitedHeld is clearUsageLimited with usage.holdMu held.
func (o *Orchestrator) clearUsageLimitedHeld(ctx context.Context, taskID, source string) bool {
	if taskID == "" {
		return false
	}
	changed, err := o.st.SetTaskUsageLimited(ctx, taskID, false)
	if err != nil {
		o.log.Warn("usage limit: clear task", "task", taskID, "err", err)
		return false
	}
	if !changed {
		return false
	}
	o.timeline(ctx, taskID, "", eventTaskUsageLimited, map[string]any{"limited": false, "source": source})
	o.publish(events.TaskUpdated, taskID, "", 0)
	return true
}

// isUsageLimitText reports whether text carries one of the strong plan or
// rate limit messages the agent CLIs print. It is deliberately narrow so an
// ordinary error mentioning limits is not mistaken for exhaustion.
func isUsageLimitText(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	lower := strings.ToLower(text)
	lower = strings.NewReplacer(
		"\u2019", "'", "\u2018", "'", "`", "'", "\u00a0", " ",
		"-", " ", "_", "_",
	).Replace(lower)
	flat := strings.Join(strings.Fields(lower), " ")
	switch {
	case strings.Contains(flat, "you've hit your limit"),
		strings.Contains(flat, "usage limit reached"),
		strings.Contains(flat, "usage limit exceeded"),
		strings.Contains(flat, "out of plan usage"),
		strings.Contains(flat, "plan usage limit"),
		strings.Contains(flat, "rate limit exceeded"),
		strings.Contains(flat, "rate limited"),
		strings.Contains(flat, "quota exceeded"),
		strings.Contains(flat, "insufficient_quota"):
		return true
	case strings.Contains(flat, "too many requests") && strings.Contains(flat, "429"):
		return true
	}
	return false
}

// usageLimitSnippet is the short reason a usage-limit timeline event keeps.
func usageLimitSnippet(text string) string {
	flat := strings.Join(strings.Fields(text), " ")
	return clipText(flat, 240)
}

// activeRunTarget returns the herdr target of runID while it is still the
// task's active run, preferring the agent name to its pane.
func (o *Orchestrator) activeRunTarget(taskID, runID string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID {
		return ""
	}
	if ar.run.AgentName != "" {
		return ar.run.AgentName
	}
	return ar.run.PaneID
}

// markUsageLimitedFromScreen reads the live screen of target and marks taskID
// when it shows a usage-limit message.
func (o *Orchestrator) markUsageLimitedFromScreen(ctx context.Context, taskID, runID, target, source string) bool {
	if target == "" || o.client() == nil {
		return false
	}
	raw, err := o.readVisible(ctx, target)
	if err != nil {
		return false
	}
	plain := prompt.Plain(raw)
	if !isUsageLimitText(plain) {
		return false
	}
	return o.markUsageLimitedRun(ctx, taskID, runID, source, usageLimitSnippet(plain))
}

// markUsageLimitedFromStoredTranscript scans the stored messages of runID for
// a CLI error that reports a usage limit.
func (o *Orchestrator) markUsageLimitedFromStoredTranscript(ctx context.Context, taskID, runID, source string) bool {
	if runID == "" {
		return false
	}
	msgs, _, err := o.st.ListMessages(ctx, runID, 0, 0)
	if err != nil {
		return false
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Kind == model.KindError && (m.Role == model.RoleSystem || m.Role == model.RoleAssistant) && isUsageLimitText(m.Content) {
			return o.markUsageLimitedRun(ctx, taskID, runID, source, usageLimitSnippet(m.Content))
		}
	}
	return false
}

// PutUsageSnapshot stores a usage reading made outside the queue (the limits
// panel's poll or refresh), so lazy usage-limit marking and the queue use it.
func (o *Orchestrator) PutUsageSnapshot(snap limits.Snapshot) {
	o.usage.put(snap)
}

// cachedUsageSnapshot returns the latest cached reading for the machine a
// task runs on without reading its providers.
func (o *Orchestrator) cachedUsageSnapshot(runnerID string) limits.Snapshot {
	if runnerID == "" {
		return o.usage.peek()
	}
	o.pools.mu.Lock()
	g := o.pools.usage[runnerID]
	o.pools.mu.Unlock()
	if g == nil {
		return limits.Snapshot{}
	}
	return g.peek()
}

// markUsageLimitedFromSnapshot lazily marks task when its cached plan usage
// reading says its account is exhausted and extra (extraUsage) does not let
// the task go past that. It never clears a marker.
func (o *Orchestrator) markUsageLimitedFromSnapshot(ctx context.Context, task model.Task, extra func(model.Task) bool) bool {
	if task.ID == "" || task.UsageLimited || task.Status == model.TaskDone {
		return false
	}
	snap := o.cachedUsageSnapshot(task.RunnerID)
	if len(snap.Providers) == 0 {
		return false
	}
	a := assessUsage(task, snap, true, time.Now())
	if a.hold == nil || extra(task) {
		return false
	}
	return o.markUsageLimited(ctx, task.ID, "limits", a.hold.Reason)
}
