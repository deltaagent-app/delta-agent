package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/instancelock"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runtimebackend"
)

// runtimeBackendChange is a prepared Settings switch: the new runtime's client
// and lock are ready, but nothing is published until the override is stored.
type runtimeBackendChange struct {
	client *herdr.Client
	locks  *instancelock.RuntimeChange
	from   string
	to     string
}

// runtimeChanging reports whether a backend switch is being prepared.
func (o *Orchestrator) runtimeChanging() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.runtimeSwitching
}

// prepareRuntimeBackend validates the switch, takes the new runtime's lock and
// builds its client while no task is live. Starts are refused until the
// configuration is stored or the change is aborted.
func (o *Orchestrator) prepareRuntimeBackend(cfg config.Config) (*runtimeBackendChange, error) {
	o.mu.Lock()
	if o.closed || o.startsStopped {
		o.mu.Unlock()
		return nil, conflict("orchestrator is shutting down")
	}
	if o.runtimeSwitching {
		o.mu.Unlock()
		return nil, conflict("another runtime backend change is in progress")
	}
	active, starting := len(o.active), len(o.starting)
	admitted := len(o.admitted)
	if active+starting+admitted > 0 {
		o.mu.Unlock()
		return nil, conflict("cannot switch the runtime backend while %s; finish or stop them first",
			runtimeBusy(countsText(active, "active task", "active tasks"), countsText(starting, "starting task", "starting tasks"),
				countsText(admitted, "queued reservation", "queued reservations")))
	}
	o.runtimeSwitching = true
	from := o.conf().Runtime.Backend
	o.mu.Unlock()

	var locks *instancelock.RuntimeChange
	if o.locks != nil {
		var err error
		locks, err = o.locks.PrepareRuntime(cfg)
		if err != nil {
			o.finishRuntimeSwitch()
			return nil, conflict("%v", err)
		}
	}
	client, err := o.newRuntimeClient(cfg)
	if err != nil {
		if locks != nil {
			locks.Abort()
		}
		o.finishRuntimeSwitch()
		if errors.Is(err, runtimebackend.ErrUnsupported) {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		return nil, fmt.Errorf("%w: the %s runtime is not available: %v", ErrUnavailable,
			runtimebackend.DisplayName(cfg.Runtime.Backend), err)
	}
	return &runtimeBackendChange{client: client, locks: locks, from: from, to: cfg.Runtime.Backend}, nil
}

// installRuntimeBackend publishes a prepared client. The generation bump makes
// a reconcile of the previous runtime stop before it can attach a run.
func (o *Orchestrator) installRuntimeBackend(change *runtimeBackendChange) {
	if change == nil {
		return
	}
	o.mu.Lock()
	if o.closed {
		o.runtimeSwitching = false
		o.mu.Unlock()
		if change.locks != nil {
			change.locks.Abort()
		}
		_ = change.client.Close()
		return
	}
	old := o.h.Swap(change.client)
	o.runtimeGen++
	o.runtimeSwitching = false
	o.mu.Unlock()
	if change.locks != nil {
		change.locks.Commit()
	}
	select {
	case o.runtimeKick <- struct{}{}:
	default:
	}
	if old != nil {
		_ = old.Close()
	}
	o.log.Info("runtime backend switched", "from", change.from, "to", change.to,
		"session", o.conf().RuntimeSession())
	o.startRuntimeLoops(o.schedCtx)
	o.failDetachedRuns(change.from, change.to)
	o.publish(events.HerdrStatus, "", "", 0)
	o.kickQueue()
}

// abortRuntimeBackend drops a prepared switch and lets the current runtime
// continue.
func (o *Orchestrator) abortRuntimeBackend(change *runtimeBackendChange) {
	if change == nil {
		o.finishRuntimeSwitch()
		return
	}
	if change.locks != nil {
		change.locks.Abort()
	}
	if change.client != nil {
		_ = change.client.Close()
	}
	o.finishRuntimeSwitch()
}

func (o *Orchestrator) finishRuntimeSwitch() {
	o.mu.Lock()
	o.runtimeSwitching = false
	o.mu.Unlock()
}

// failDetachedRuns ends runs the previous runtime held. A switch is only
// allowed with no live run, so every DB-active row belongs to the runtime
// being left (or to a server that stopped without settling it). Leaving them
// active would keep their queue slots held forever.
func (o *Orchestrator) failDetachedRuns(from, to string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	active, err := o.st.ActiveRuns(ctx)
	if err != nil {
		o.log.Warn("runtime switch: list active runs", "err", err)
		return
	}
	if len(active) == 0 {
		return
	}
	reason := fmt.Sprintf("the runtime backend changed from %s to %s; retry to resume the task there",
		runtimebackend.DisplayName(from), runtimebackend.DisplayName(to))
	now := time.Now().UTC()
	for _, run := range active {
		run.Status = model.RunEnded
		run.EndedAt = &now
		run.ExitReason = "runtime_switched"
		run.LastActivityAt = now
		if err := o.st.UpdateRun(ctx, run); err != nil {
			o.log.Warn("runtime switch: end run", "run", run.ID, "err", err)
			continue
		}
		task, err := o.st.GetTask(ctx, run.TaskID)
		if err != nil || task == nil {
			continue
		}
		if !task.Status.Terminal() {
			_ = o.st.SetTaskStatus(ctx, task.ID, model.TaskFailed, reason)
			o.notifyTask(task.ID, run.ID, task.Title, model.TaskFailed, reason)
			o.notifyWebhook(task.ID, run.ID, task.Title, model.TaskFailed, reason)
			o.reportSubtaskStatus(task.ID, run.ID, model.TaskFailed, reason)
		}
		o.timeline(ctx, task.ID, run.ID, "runtime.switched", map[string]any{
			"from": from, "to": to, "session": run.HerdrSession,
		})
		o.publish(events.TaskUpdated, task.ID, run.ID, 0)
		o.publish(events.RunUpdated, task.ID, run.ID, 0)
	}
}

// countsText renders "1 active task" or "2 active tasks", omitting zero.
func countsText(n int, one, many string) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "1 " + one
	default:
		return fmt.Sprintf("%d %s", n, many)
	}
}

// runtimeBusy joins the non-empty parts of a busy explanation.
func runtimeBusy(parts ...string) string {
	out := ""
	for _, part := range parts {
		if part == "" {
			continue
		}
		if out != "" {
			out += " and "
		}
		out += part
	}
	return out
}
