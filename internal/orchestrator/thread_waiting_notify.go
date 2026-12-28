package orchestrator

import (
	"context"
	"strconv"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
)

// agent_waiting for every reason of "Needs you"
// ([notifications] agent_waiting_every_reason, off by default). What a thread
// needs its person for is decided on each read (thread_state.go), so there is
// no moment to hook: this looks again after a change and reports a reason it
// has not seen before.
//
// What was seen is kept in memory. The first look, at boot or when the setting
// is switched on, tells nothing: what waits then is in the inbox already.

const (
	// waitingSettle lets the writes of one change land before they are read.
	waitingSettle = 500 * time.Millisecond
	// waitingScan finds what no event announces, as a usage limit's reset.
	waitingScan = time.Minute
)

// waitingWatch is, per owner, the reasons of their threads at the last look;
// nil while the setting is off.
type waitingWatch struct {
	mu   sync.Mutex
	seen map[string]map[string]bool

	// changedMu guards changed alone: it is taken inside a publish.
	changedMu sync.Mutex
	changed   map[string]bool
}

func (o *Orchestrator) startWaitingWatch() {
	if o.st == nil {
		return
	}
	w := &o.waiting
	kick := make(chan struct{}, 1)
	o.bus.Tap(func(ev events.Event) {
		switch {
		case ev.Type == events.ThreadUpdated && ev.ThreadOwner != "":
			w.note(ev.ThreadOwner)
		case ev.Type == events.SettingsUpdated:
			w.note("")
		default:
			return
		}
		select {
		case kick <- struct{}{}:
		default:
		}
	})
	go func() {
		scan := time.NewTicker(waitingScan)
		defer scan.Stop()
		o.lookForWaiting(o.schedCtx, nil)
		for {
			var owners map[string]bool
			select {
			case <-o.schedCtx.Done():
				return
			case <-kick:
				select {
				case <-o.schedCtx.Done():
					return
				case <-time.After(waitingSettle):
				}
				owners = w.take()
			case <-scan.C:
			}
			o.lookForWaiting(o.schedCtx, owners)
		}
	}()
}

// note records whose threads changed; "" means everyone's.
func (w *waitingWatch) note(owner string) {
	w.changedMu.Lock()
	defer w.changedMu.Unlock()
	if w.changed == nil {
		w.changed = map[string]bool{}
	}
	w.changed[owner] = true
}

// take returns who to look at, nil for everyone.
func (w *waitingWatch) take() map[string]bool {
	w.changedMu.Lock()
	defer w.changedMu.Unlock()
	owners := w.changed
	w.changed = nil
	if owners[""] {
		return nil
	}
	if owners == nil {
		return map[string]bool{}
	}
	return owners
}

// lookForWaiting reads the threads of the owners, of everyone with nil or
// before the first look, and tells about what is new.
func (o *Orchestrator) lookForWaiting(ctx context.Context, owners map[string]bool) {
	w := &o.waiting
	w.mu.Lock()
	defer w.mu.Unlock()
	if !o.conf().Notifications.AgentWaitingEveryReason {
		w.seen = nil
		return
	}
	if ctx.Err() != nil || o.isClosed() {
		return
	}
	first := w.seen == nil
	if first || owners == nil {
		all, err := o.st.ThreadOwners(ctx)
		if err != nil {
			o.followUpProblem(ctx, "read who has threads", err)
			return
		}
		owners = map[string]bool{}
		for _, owner := range all {
			owners[owner] = true
		}
	}
	if first {
		w.seen = map[string]map[string]bool{}
	}
	for owner := range owners {
		threads, err := o.st.ListThreads(ctx, owner, "", false)
		refs := make([]*model.AgentThread, len(threads))
		for i := range threads {
			refs[i] = &threads[i]
		}
		if err == nil {
			err = o.describeThreads(ctx, owner, "", refs...)
		}
		if err != nil {
			o.followUpProblem(ctx, "read what threads wait for", err)
			continue
		}
		now := map[string]bool{}
		for _, t := range threads {
			if t.NeedsYou == nil {
				continue
			}
			why := ""
			for _, r := range append([]model.ThreadReason{t.NeedsYou.ThreadReason}, t.NeedsYou.Others...) {
				key := waitingKey(t.ID, r)
				now[key] = true
				if why == "" && !w.seen[owner][key] {
					why = r.Reason
				}
			}
			if why != "" && !first {
				o.tellAgentWaits(owner, t.ID, why)
			}
		}
		w.seen[owner] = now
	}
}

// waitingKey names one wait. A task's is the same whatever is read of what it
// asks: "input" becomes "question" once its dialog was parsed.
func waitingKey(thread string, r model.ThreadReason) string {
	what := r.Reason
	if r.Task != nil {
		what = r.Task.ID
	}
	return thread + "|" + what + "|" + strconv.FormatInt(r.Since.UnixMilli(), 10)
}
