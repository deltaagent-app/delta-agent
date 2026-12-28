package orchestrator

import (
	"context"
	"fmt"
	"math"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// [queue] hold_above_memory_pressure keeps the queue from adding work to a
// machine that is already short of memory. Each pass reads the memory
// pressure of every machine it may start on: this server's
// /proc/pressure/memory, and each connected runner's through its own
// runnerapi.PathPressure. While "some avg10", the share of the last ten
// seconds in which at least one process waited for memory, is above the
// threshold on a machine, a task there that would get a slot is held with
// the memory_pressure reason instead of started, and released once the
// pressure is back at or under it. A runner's hold names the runner
// (queue_hold.runner); a pooled task passes over runners under pressure, and
// is held (queue_hold.pool) only when every runner that could take it is.
// Only tasks that would have started are held: one that waits for a slot
// anyway shows no memory hold.
//
// A manual start is never held, and records that it overrode the hold. A
// kernel without pressure information, a runner of an older build, and one
// that cannot answer never hold.

// memoryPressurePath is this machine's memory pressure file. A test gives
// its orchestrator a file of its own (Orchestrator.pressureFile): the queue
// loop reads it from its own goroutine.
const memoryPressurePath = "/proc/pressure/memory"

// memoryPressureTimeout bounds one runner's memory pressure read; a runner
// that does not answer in time fails open.
const memoryPressureTimeout = 5 * time.Second

// memoryGate is one machine's reading of memory pressure for a queue pass.
type memoryGate struct {
	// threshold is hold_above_memory_pressure (0: never hold), avg10 the
	// reading and over whether it holds this pass.
	threshold int
	avg10     float64
	over      bool
}

// memoryGates holds one queue pass's readings by machine ("" is this
// server), each read at most once when the option is on. A machine without a
// reading fails open.
type memoryGates struct {
	o         *Orchestrator
	threshold int
	byMachine map[string]memoryGate
}

// memoryGatesFor starts a queue pass's readings: this server's and those of
// the machines the placed queued tasks run on. Pooled placement reads the
// pressure of its candidates as it considers them (placePooledGated), before
// admission takes o.mu.
func (o *Orchestrator) memoryGatesFor(ctx context.Context, queued []model.Task) *memoryGates {
	gs := &memoryGates{o: o, threshold: o.conf().Queue.HoldAboveMemoryPressure, byMachine: make(map[string]memoryGate)}
	if gs.threshold <= 0 {
		return gs
	}
	gs.gate(ctx, "")
	for _, t := range queued {
		if t.RunnerID != "" {
			gs.gate(ctx, t.RunnerID)
		}
	}
	return gs
}

// gate returns one machine's reading, reading it on first use this pass.
func (gs *memoryGates) gate(ctx context.Context, runnerID string) memoryGate {
	if gs == nil || gs.threshold <= 0 {
		return memoryGate{}
	}
	if g, ok := gs.byMachine[runnerID]; ok {
		return g
	}
	g := gs.read(ctx, runnerID)
	gs.byMachine[runnerID] = g
	return g
}

// read reads one machine's pressure: this server's file, or a connected
// runner's answer. An older runner, one that is away or cannot answer, and a
// kernel without pressure information read as no hold.
func (gs *memoryGates) read(ctx context.Context, runnerID string) memoryGate {
	g := memoryGate{threshold: gs.threshold}
	if runnerID == "" {
		file := memoryPressurePath
		if p := gs.o.pressureFile.Load(); p != nil {
			file = *p
		}
		if avg10, ok := agentproc.MemoryPressure(file); ok {
			g.avg10 = avg10
			g.over = avg10 > float64(gs.threshold)
		}
		return g
	}
	rc := gs.o.runnerConn(runnerID)
	if rc == nil || !rc.hello.Has(runnerapi.FeaturePressure) {
		return g
	}
	var resp runnerapi.PressureResponse
	if err := rc.callWithin(ctx, memoryPressureTimeout, runnerapi.PathPressure, nil, &resp); err != nil {
		if ctx.Err() == nil && !gs.o.isClosed() {
			gs.o.log.Debug("queue: read runner memory pressure", "runner", runnerID, "err", err)
		}
		return g
	}
	if !resp.Available {
		return g
	}
	g.avg10 = resp.Avg10
	g.over = resp.Avg10 > float64(gs.threshold)
	return g
}

// of returns a machine's reading without reading again: a machine not read
// this pass has no hold.
func (gs *memoryGates) of(runnerID string) memoryGate {
	if gs == nil {
		return memoryGate{}
	}
	if g, ok := gs.byMachine[runnerID]; ok {
		return g
	}
	return memoryGate{threshold: gs.threshold}
}

// memoryHold is the hold the gate puts on t. Its message names only the
// machine and the threshold, so a hold whose reading moves is not rewritten
// every pass.
func (o *Orchestrator) memoryHold(ctx context.Context, t model.Task, g memoryGate, now time.Time) *model.QueueHold {
	kind, account := usageAccount(t)
	where := "this server"
	if t.RunnerID != "" {
		where = "runner " + o.runnerName(ctx, t.RunnerID)
	}
	return &model.QueueHold{
		Reason: model.QueueHoldMemoryPressure,
		Message: fmt.Sprintf("Memory pressure on %s is above %d%% "+
			"([queue] hold_above_memory_pressure); the task starts once it eases", where, g.threshold),
		Kind: kind, Account: account, Runner: t.RunnerID, Since: now.UTC(),
	}
}

// memoryHoldExtra is the timeline payload beside a memory hold: the reading
// and threshold, which the hold itself leaves out.
func memoryHoldExtra(g memoryGate) map[string]any {
	return map[string]any{
		"memory_pressure": math.Round(g.avg10*100) / 100,
		"threshold":       g.threshold,
	}
}

// applyMemoryHolds records the hold of each placed task the gate kept from
// starting this pass (pressured) and releases the memory hold of every other
// queued placed task. A pooled task's memory hold belongs to placePooled,
// which knows its candidate runners.
func (o *Orchestrator) applyMemoryHolds(ctx context.Context, queued, pressured []model.Task, gates *memoryGates) {
	now := time.Now()
	kept := make(map[string]bool, len(pressured))
	for _, t := range pressured {
		kept[t.ID] = true
		g := gates.of(t.RunnerID)
		o.recordQueueHoldWith(ctx, t, o.memoryHold(ctx, t, g, now), memoryHoldExtra(g))
	}
	for _, t := range queued {
		if kept[t.ID] || unplaced(t) || t.QueueHold == nil || t.QueueHold.Reason != model.QueueHoldMemoryPressure {
			continue
		}
		reason := "memory_pressure_eased"
		if gates.of(t.RunnerID).over {
			// Still over, but the task would not have started anyway.
			reason = "no_slot"
		}
		o.releaseQueueHoldIf(ctx, t.ID, func(prev *model.QueueHold) (string, bool) {
			return reason, prev.Reason == model.QueueHoldMemoryPressure
		})
	}
}
