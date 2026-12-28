package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// queueTick is how often the scheduler re-evaluates queued work. Terminal
// transitions and task creation nudge it earlier.
const queueTick = 2 * time.Second

// QueueFullError reports that a manual start cannot run because the global or
// per-repository queue limit is already in use. It unwraps to ErrConflict so
// the API answers 409 and can expose the queue_full code.
type QueueFullError struct{ Message string }

func (e *QueueFullError) Error() string { return "queue_full: " + e.Message }
func (e *QueueFullError) Unwrap() error { return ErrConflict }

// startScheduler starts the queue loop exactly once. It runs independently of
// herdr readiness: drainQueue simply waits until the client is ready.
func (o *Orchestrator) startScheduler() {
	o.queueOnce.Do(func() {
		go o.queueLoop(o.schedCtx)
	})
}

// kickQueue nudges the scheduler without ever blocking a caller.
func (o *Orchestrator) kickQueue() {
	if o.queueKick == nil {
		return
	}
	select {
	case o.queueKick <- struct{}{}:
	default:
	}
}

func (o *Orchestrator) queueLoop(ctx context.Context) {
	ticker := time.NewTicker(queueTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			o.drainQueue(ctx)
		case <-o.queueKick:
			o.drainQueue(ctx)
		}
	}
}

// drainQueue admits as many queued autostart tasks as the global and per-repo
// limits allow, in admission order (issue priority band, manual rank, then
// age). A pass has three steps:
//
//  1. dependencyStatuses: a task waits until the task it depends on is done.
//  2. applyUsageHolds: a task disallowed by project policy is held. A task
//     whose account is out of plan usage is held and marked usage-limited.
//     Unknown or stale plan usage never holds.
//     applySecretsHolds: while the secrets key is locked, a task whose
//     project holds sealed values waits for it.
//  3. placePooled: a pooled task finds the connected runners of its pool
//     that have its agent, its folder, plan usage left and are not under
//     memory pressure.
//  4. admitQueued: count the slots in use and reserve free ones, under o.mu.
//     Dependency-blocked, held, paused or per-repo-full tasks are skipped so
//     later tasks can still run, and so is a task whose machine is full. A
//     pooled task is placed on its choice with the most free slots. While a
//     machine's memory is under pressure (queue_memory.go), a task there that
//     would get a slot is held instead, with a visible reason.
//
// A global pause skips the pass altogether; a project pause holds only that
// project's tasks (pause.go).
//
// An edit, delete or reorder of a queued task while the pass runs voids it
// (see queueEpoch): nothing is admitted from the stale copy and the pass runs
// again at once.
func (o *Orchestrator) drainQueue(ctx context.Context) {
	// This machine's runtime not answering holds only its own tasks: a
	// connected runner's still start (admitQueued).
	if o.client() == nil || o.startsRefused() || o.runtimeChanging() {
		return
	}
	if !o.client().Ready() && len(o.connectedRunners()) == 0 {
		return
	}
	if o.globallyPaused() {
		return
	}
	epoch := o.currentQueueEpoch()
	queued, err := o.st.QueuedTasks(ctx)
	if err != nil {
		if ctx.Err() == nil && !o.isClosed() {
			o.log.Warn("queue: list queued tasks", "err", err)
		}
		return
	}
	if len(queued) == 0 {
		return
	}
	deps := o.dependencyStatuses(ctx, queued)
	held := o.applyUsageHolds(ctx, queued, deps)
	held = o.applySecretsHolds(ctx, queued, held)
	// Memory pressure is read per machine for this pass before pooled
	// placement asks its candidates, and before admission takes o.mu.
	gates := o.memoryGatesFor(ctx, queued)
	// Pooled tasks learn which runners could take them: that asks the
	// runners, so it happens before the slots are counted.
	pass, held := o.placePooledGated(ctx, queued, deps, held, gates)
	// admitQueued counts slots after the usage read, which may have waited on
	// a provider.
	admitted, pressured, stale, err := o.admitQueuedGated(ctx, epoch, queued, deps, held, pass, gates)
	if err != nil {
		if ctx.Err() == nil && !o.isClosed() {
			o.log.Warn("queue: count active runs", "err", err)
		}
		return
	}
	if stale {
		o.kickQueue()
		return
	}
	o.applyMemoryHolds(ctx, queued, pressured, gates)
	for _, t := range admitted {
		go o.runAdmitted(t)
	}
}

// currentQueueEpoch reads queueEpoch under o.mu.
func (o *Orchestrator) currentQueueEpoch() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.queueEpoch
}

// bumpQueueEpochLocked voids scheduler passes that read the queue before a
// queued task changed. Callers hold o.mu.
func (o *Orchestrator) bumpQueueEpochLocked() {
	o.queueEpoch++
}

// dependencyStatuses returns the status of each queued task's dependency, for
// the tasks that have one that still exists.
func (o *Orchestrator) dependencyStatuses(ctx context.Context, queued []model.Task) map[string]model.TaskStatus {
	deps := make(map[string]model.TaskStatus, len(queued))
	for _, t := range queued {
		if t.DependsOn == "" {
			continue
		}
		status, found, err := o.st.DependencyStatus(ctx, t.DependsOn)
		if err != nil {
			o.log.Warn("queue: dependency status", "task", t.ID, "depends_on", t.DependsOn, "err", err)
			continue
		}
		if found {
			deps[t.ID] = status
		}
	}
	return deps
}

// admitQueued reserves a slot for every admissible task, in queue order, and
// returns them. stale reports that a queued task was edited, deleted or
// reordered since the pass read the queue at epoch; nothing is admitted then.
// err reports that the slots in use could not be counted. A pooled task is
// placed here on the choice in pass with the most free slots: the copy it
// returns names that runner and its folder there, which runAdmitted records
// before the start.
func (o *Orchestrator) admitQueued(ctx context.Context, epoch uint64, queued []model.Task, deps map[string]model.TaskStatus, held map[string]bool, pass poolPass) (admitted []model.Task, stale bool, err error) {
	admitted, _, stale, err = o.admitQueuedGated(ctx, epoch, queued, deps, held, pass, &memoryGates{})
	return admitted, stale, err
}

// admitQueuedGated is admitQueued with each machine's memory gate: while a
// task's machine is over it, the task that would get a slot there is returned
// in pressured instead of admitted. It takes the slot for the rest of the
// pass, so only the tasks that would have started are held for it; a hold on
// a runner names the runner. Pooled tasks arrive in pass with only runners
// that are not under pressure.
func (o *Orchestrator) admitQueuedGated(ctx context.Context, epoch uint64, queued []model.Task, deps map[string]model.TaskStatus, held map[string]bool, pass poolPass, gates *memoryGates) (admitted, pressured []model.Task, stale bool, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.startsStopped {
		return nil, nil, false, nil
	}
	if o.runtimeSwitching {
		return nil, nil, false, nil
	}
	if o.queueEpoch != epoch {
		return nil, nil, true, nil
	}
	slots, err := o.machineSlotsLocked(ctx, "")
	if err != nil {
		return nil, nil, false, err
	}
	limits := o.machineLimits(ctx)
	// drainQueue lets a pass through while this machine's runtime is down
	// only for a connected runner's sake; this machine's tasks wait for it.
	localDown := o.local() != nil && !o.local().Ready()
	for _, t := range queued {
		if !t.AutoStart || held[t.ID] || o.pausedFor(t.ProjectID) != nil {
			continue
		}
		if _, ok := o.admitted[t.ID]; ok {
			continue
		}
		if _, ok := o.switching[t.ID]; ok {
			continue
		}
		if unplaced(t) {
			if _, ok := o.starting[t.ID]; ok {
				continue
			}
			if t.DependsOn != "" && deps[t.ID] != model.TaskDone {
				continue
			}
			choice, ok := pickRunner(pass[t.ID], slots, limits, o.conf().Queue.MaxPerRepo)
			if !ok {
				// No runner of its pool can take it now, or every one
				// is full.
				continue
			}
			t.RunnerID, t.RepoPath = choice.runnerID, choice.repo
			m := slots.of(t.RunnerID)
			o.admitted[t.ID] = slotKey(t.RunnerID, t.RepoPath)
			m.used++
			m.byRepo[t.RepoPath]++
			admitted = append(admitted, t)
			continue
		}
		// A task waits for its machine: this server's runtime, or its
		// runner, connected.
		if t.RunnerID == "" && localDown {
			continue
		}
		if t.RunnerID != "" && o.runnerConn(t.RunnerID) == nil {
			continue
		}
		if _, ok := o.starting[t.ID]; ok {
			continue
		}
		if t.DependsOn != "" && deps[t.ID] != model.TaskDone {
			continue
		}
		m := slots.of(t.RunnerID)
		if max := limits.of(t.RunnerID); max > 0 && m.used >= max {
			// This machine is full; another may still have room.
			continue
		}
		if max := o.conf().Queue.MaxPerRepo; max > 0 && m.byRepo[t.RepoPath] >= max {
			continue
		}
		m.used++
		m.byRepo[t.RepoPath]++
		if gates.of(t.RunnerID).over {
			pressured = append(pressured, t)
			continue
		}
		o.admitted[t.ID] = slotKey(t.RunnerID, t.RepoPath)
		admitted = append(admitted, t)
	}
	return admitted, pressured, false, nil
}

// runAdmitted runs one scheduler reservation. The reservation is held until the
// start call returns, which is what prevents two ticks from over-admitting
// before the run row exists; once it does, the store counts the slot and the
// reservation no longer does (see inFlightByKeyLocked).
func (o *Orchestrator) runAdmitted(task model.Task) {
	defer func() {
		o.mu.Lock()
		if key, ok := o.admitted[task.ID]; ok && key == slotKey(task.RunnerID, task.RepoPath) {
			delete(o.admitted, task.ID)
		}
		o.mu.Unlock()
		o.kickQueue()
	}()
	if task.RunnerPool {
		// The queue placed it on a runner of its pool (or an earlier pass
		// did): the task keeps that runner from now on.
		if err := o.placeAdmitted(o.schedCtx, task); err != nil {
			if o.schedCtx.Err() == nil {
				o.log.Info("queue: placement skipped", "task", task.ID, "runner", task.RunnerID, "reason", err)
			}
			return
		}
	}
	_, err := o.startTask(o.schedCtx, task.ID, startOptions{RequireQueued: true})
	if o.schedCtx.Err() != nil || o.startsRefused() {
		return
	}
	switch {
	case err == nil:
	case errors.Is(err, ErrConflict):
		o.log.Info("queue: admission skipped", "task", task.ID, "reason", err)
	case errors.Is(err, ErrUnavailable):
		// Leave the task queued; the next scheduler tick retries once herdr is
		// reachable again.
		o.log.Warn("queue: herdr not ready", "task", task.ID, "err", err)
	default:
		o.log.Error("queue: start failed", "task", task.ID, "err", err)
	}
}

// Queue slots are counted per machine: this server ("") and each remote
// runner. A slot key is the repository on this server and
// "<runner id>\x00<repository>" on a runner, so a reservation or start
// attempt names its machine as well as its repository.

func slotKey(runnerID, repo string) string {
	if runnerID == "" {
		return repo
	}
	return runnerID + "\x00" + repo
}

func splitSlotKey(key string) (runnerID, repo string) {
	if i := strings.IndexByte(key, 0); i >= 0 {
		return key[:i], key[i+1:]
	}
	return "", key
}

// machineSlots is one machine's slots in use, in all and per repository.
type machineSlots struct {
	used   int
	byRepo map[string]int
}

// slotsByMachine is every machine's slots in use; of never returns nil.
type slotsByMachine map[string]*machineSlots

func (s slotsByMachine) of(runnerID string) *machineSlots {
	m := s[runnerID]
	if m == nil {
		m = &machineSlots{byRepo: make(map[string]int)}
		s[runnerID] = m
	}
	return m
}

// machineLimitsMap is each machine's max_concurrent (0 = no limit).
type machineLimitsMap struct {
	local   int
	runners map[string]int
}

func (l machineLimitsMap) of(runnerID string) int {
	if runnerID == "" {
		return l.local
	}
	if n, ok := l.runners[runnerID]; ok {
		return n
	}
	return l.local
}

// machineLimits reads each machine's concurrency limit: [queue]
// max_concurrent for this server, a runner's own, which is 0 for the same.
func (o *Orchestrator) machineLimits(ctx context.Context) machineLimitsMap {
	l := machineLimitsMap{local: o.conf().Queue.MaxConcurrent, runners: map[string]int{}}
	recs, err := o.st.ListRunners(ctx)
	if err != nil {
		o.log.Debug("queue: read runner limits", "err", err)
		return l
	}
	for _, r := range recs {
		if r.MaxConcurrent > 0 {
			l.runners[r.ID] = r.MaxConcurrent
		}
	}
	return l
}

// machineSlotsLocked returns every machine's queue slots in use: the runs
// the store counts plus the start attempts it does not count yet, leaving
// out exceptTaskID's own attempt. The store counts non-ended runs whose task
// is starting, running or needs_input; a task in review has settled its
// turn and frees its slot even though its pane stays live for a follow-up.
//
// Callers hold o.mu, which keeps the two halves consistent: a start attempt
// creates and ends its run row under o.mu (startCreateRun, startUpdateRun),
// so it cannot move from the in-flight half to the store half between the
// two reads and be counted twice or not at all.
func (o *Orchestrator) machineSlotsLocked(ctx context.Context, exceptTaskID string) (slotsByMachine, error) {
	counts, err := o.st.CountSlotRunsByMachine(ctx)
	if err != nil {
		return nil, err
	}
	out := make(slotsByMachine)
	if o.turnSlots > 0 {
		out.of("").used = o.turnSlots
	}
	for runner, byRepo := range counts {
		m := out.of(runner)
		for repo, n := range byRepo {
			m.used += n
			m.byRepo[repo] += n
		}
	}
	for key, n := range o.inFlightByKeyLocked(exceptTaskID) {
		runner, repo := splitSlotKey(key)
		m := out.of(runner)
		m.used += n
		if repo != "" {
			m.byRepo[repo] += n
		}
	}
	return out, nil
}

// slotsInUseLocked is machineSlotsLocked for this server's own tasks: the
// slots in use and the per-repository breakdown.
func (o *Orchestrator) slotsInUseLocked(ctx context.Context, exceptTaskID string) (int, map[string]int, error) {
	slots, err := o.machineSlotsLocked(ctx, exceptTaskID)
	if err != nil {
		return 0, nil, err
	}
	m := slots.of("")
	return m.used, m.byRepo, nil
}

// inFlightByKeyLocked counts the in-flight start attempts that the store
// does not count, per slot key: scheduler reservations whose start has not
// created its run row, and manual attempts before theirs. An attempt whose
// row exists (counted) is left to the store. Scheduler reservations and
// manual attempts that share a task id are counted once. Callers hold o.mu.
func (o *Orchestrator) inFlightByKeyLocked(exceptTaskID string) map[string]int {
	byKey := make(map[string]int)
	for id, key := range o.admitted {
		if id == exceptTaskID {
			continue
		}
		if att, ok := o.starting[id]; ok && att.counted {
			continue
		}
		byKey[key]++
	}
	for id, att := range o.starting {
		if id == exceptTaskID || att.counted {
			continue
		}
		if _, reserved := o.admitted[id]; reserved {
			continue
		}
		byKey[att.repo]++
	}
	return byKey
}

// checkQueueLimits refuses a manual start when every global or per-repository
// slot is in use. A failed count query logs and allows the start: an accounting
// error must not wedge the platform, while the scheduler keeps enforcing the
// limits from its own view.
func (o *Orchestrator) checkQueueLimits(ctx context.Context, taskID, runnerID, repo string) error {
	limits := o.machineLimits(ctx)
	o.mu.Lock()
	slots, err := o.machineSlotsLocked(ctx, taskID)
	o.mu.Unlock()
	if err != nil {
		o.log.Warn("queue: count active runs", "err", err)
		return nil
	}
	m := slots.of(runnerID)
	used, byRepo := m.used, m.byRepo
	if max := limits.of(runnerID); max > 0 && used >= max {
		if runnerID != "" {
			return &QueueFullError{Message: fmt.Sprintf(
				"%d/%d slots of runner %s in use", used, max, o.runnerName(ctx, runnerID))}
		}
		return &QueueFullError{Message: fmt.Sprintf(
			"%d/%d global slots in use", used, max)}
	}
	if max := o.conf().Queue.MaxPerRepo; max > 0 && byRepo[repo] >= max {
		return &QueueFullError{Message: fmt.Sprintf(
			"repository %s has %d/%d slots in use", repo, byRepo[repo], max)}
	}
	return nil
}
