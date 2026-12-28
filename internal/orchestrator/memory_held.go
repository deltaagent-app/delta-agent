package orchestrator

import (
	"context"
	"strconv"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// A run's memory cgroup has two limits (taskscope.go). At memory_max the
// kernel's OOM killer ends one of the run's processes. At memory_high it
// never ends anything: it reclaims what it can, and once nothing is left to
// reclaim it makes each process that asks for memory sleep, for longer the
// further the run is over. That is meant to slow down a burst. A runaway
// build whose swap is used up is held there instead: it creeps from
// memory_high towards memory_max for hours (from 4G to 5.3G in six, with the
// default limits), the agent sleeps with it, and nothing on the task says so.
//
// The sweep therefore reads the cgroup of every live run. One that stays
// over memory_high for memoryHeldAfter, throttled all the while and waiting
// for memory a real part of the time, has its memory.high lifted: memory_max
// alone bounds it from then on. A run that needed a little more than
// memory_high goes on. A runaway one reaches memory_max within seconds,
// where the kernel ends a child before the agent (the OOM ranks), and the
// agent sees its command fail and reports it. The kernel picks and kills, so
// this works whatever user the processes run as, and Delta Agent never signals
// one. Both the lift and a kill after it are on the task's timeline and in
// its conversation.
//
// A run that merely fills its cache sits at memory_high too, but the kernel
// frees that at once: such a run is not over the limit from one sweep to the
// next and waits for memory less than 1% of the time.
//
// The limit stays lifted for the rest of the run, and the next run starts
// with it again. A systemd that writes its scopes' limits again puts it
// back; the run is then watched as before. With memory_high equal to
// memory_max, or without a memory cgroup (a container, which the engine
// bounds at memory_max alone), there is nothing to lift.
//
// The run's cgroup is found by its name, the run's unit, through the
// processes in its pane. A run on a remote runner is watched the same way:
// the runner reads and lifts (runnerapi.PathScopeMemory), the decision and
// its timer stay here.

// memoryHeldAfter is how long a run must be held over memory_high before the
// limit is lifted. A burst that ends sooner is what the throttle is for.
var memoryHeldAfter = time.Minute

const (
	// memoryHeldShare is the least part of that time some process must have
	// waited for memory (memory.pressure's "some"). The kernel averages it
	// over the CPUs the run keeps busy: a runaway process alone measures
	// 0.55 to 0.9, next to one that computes 0.3, and a run that only
	// churns its cache less than 0.01.
	memoryHeldShare = 0.1
	// memoryScopeMisses is how many sweeps may find the processes in a
	// run's pane outside its scope before the run counts as one without a
	// scope and its pane is not asked about again.
	memoryScopeMisses = 3
	// memoryLookTimeout bounds one call to a runner.
	memoryLookTimeout = 5 * time.Second
)

var (
	msgMemoryLifted = i18n.Define("server.status.memoryLifted",
		"This task was stuck at memory_high ({high}) for {seconds} seconds: the kernel slows a task down there but never ends it. "+
			"Delta Agent lifted that limit for this run, so the work goes on, or the kernel ends one of its processes at memory_max ({max}).",
		"Status line in a task's conversation. memory_high and memory_max are settings: keep their names. "+
			"{high} and {max} are sizes such as 4G.")
	msgMemoryHeld = i18n.Define("server.status.memoryHeld",
		"This task has been stuck at memory_high ({high}) for {seconds} seconds: the kernel slows a task down there but never ends it. "+
			"Delta Agent could not lift that limit: {error}. Stop the task, or set memory_high to the same size as memory_max ({max}) and retry it.",
		"Status line in a task's conversation. memory_high and memory_max are settings: keep their names. "+
			"{high} and {max} are sizes such as 4G; {error} is in English.")
	msgMemoryKilled = i18n.Define("server.status.memoryKilled",
		"The kernel ended {count, plural, one {# process} other {# processes}} of this task for using too much memory (memory_max is {max}).",
		"Status line in a task's conversation, after the one that says memory_high was lifted. "+
			"memory_max is a setting: keep its name. {max} is a size such as 6G.")
)

// memoryWatch is the sweep's view of one run's memory cgroup. Only the sweep
// goroutine touches it.
type memoryWatch struct {
	runID string
	// path is the run's cgroup once found; misses counts the sweeps that
	// found the pane's processes outside it.
	path   string
	misses int
	// clock times how long the run has been over memory_high.
	clock heldClock
	// lifted is set from a lift until a kill after it is reported, with the
	// OOM kills counted before it. refused is set once a lift failed.
	lifted, refused bool
	kills           int64
}

// memoryMachine reads and lifts the limits of runs on one machine.
type memoryMachine struct {
	look func(ctx context.Context, unit, path string, pids []int) (agentproc.ScopeMemory, bool)
	lift func(ctx context.Context, unit, path string) error
}

// memoryMachineOf is the machine the runs of runnerID are on ("" for this
// one). ok is false for a runner that is away or of an older build.
func (o *Orchestrator) memoryMachineOf(runnerID string) (memoryMachine, bool) {
	if runnerID == "" {
		return memoryMachine{
			look: func(_ context.Context, unit, path string, pids []int) (agentproc.ScopeMemory, bool) {
				return agentproc.LookScope(agentProcRoot, agentCgroupRoot, unit, path, pids)
			},
			lift: func(_ context.Context, unit, path string) error {
				return agentproc.LiftMemoryHigh(agentCgroupRoot, unit, path)
			},
		}, true
	}
	rc := o.runnerConn(runnerID)
	if rc == nil || !rc.hello.Has(runnerapi.FeatureScopeMemory) {
		return memoryMachine{}, false
	}
	return memoryMachine{
		look: func(ctx context.Context, unit, path string, pids []int) (agentproc.ScopeMemory, bool) {
			var out runnerapi.ScopeMemoryResponse
			req := runnerapi.ScopeMemoryRequest{Unit: unit, Path: path, PIDs: pids}
			if err := rc.callWithin(ctx, memoryLookTimeout, runnerapi.PathScopeMemory, req, &out); err != nil {
				return agentproc.ScopeMemory{}, false
			}
			return agentproc.ScopeMemory{
				Path: out.Path, Current: out.Current, High: out.High, Max: out.Max,
				HighEvents: out.HighEvents, OOMKills: out.OOMKills, StalledMicros: out.StalledMicros,
			}, out.Found
		},
		lift: func(ctx context.Context, unit, path string) error {
			req := runnerapi.ScopeMemoryLiftRequest{Unit: unit, Path: path}
			return rc.callWithin(ctx, memoryLookTimeout, runnerapi.PathScopeMemoryLift, req, &struct{}{})
		},
	}, true
}

// watchMemory reads the memory cgroup of every live run, lifts the
// memory.high of one that is held there, and reports what the kernel ended
// afterwards. runs is the sweep's snapshot.
func (o *Orchestrator) watchMemory(ctx context.Context, runs []sweepRun, now time.Time) {
	probe, err := o.runProbe()
	if err != nil {
		return
	}
	if o.memoryWatches == nil {
		o.memoryWatches = make(map[string]*memoryWatch)
	}
	watched := make(map[string]bool, len(runs))
	for _, r := range runs {
		watched[r.taskID] = true
		w := o.memoryWatches[r.taskID]
		if w == nil || w.runID != r.runID {
			w = &memoryWatch{runID: r.runID}
			o.memoryWatches[r.taskID] = w
		}
		if machine, ok := o.memoryMachineOf(r.runnerID); ok {
			o.watchRunMemory(ctx, probe, machine, r, w, now)
		}
	}
	for id := range o.memoryWatches {
		if !watched[id] {
			delete(o.memoryWatches, id)
		}
	}
}

// watchRunMemory is one sweep's look at one run.
func (o *Orchestrator) watchRunMemory(ctx context.Context, probe serverProbe, machine memoryMachine, r sweepRun, w *memoryWatch, now time.Time) {
	unit := taskScopeUnit(r.taskID, r.runID)
	m, ok := lookRunMemory(ctx, probe, machine, r.paneID, unit, w)
	if !ok {
		return
	}
	if w.lifted && m.OOMKills > w.kills {
		killed := m.OOMKills - w.kills
		w.lifted = false
		o.log.Info("sweep: process killed after memory_high was lifted", "task", r.taskID, "kills", killed)
		o.timeline(ctx, r.taskID, r.runID, "memory.killed", map[string]any{"oom_kills": killed, "max": m.Max})
		o.appendRunStatus(ctx, r.taskID, r.runID, msgMemoryKilled, i18n.Args{"count": killed, "max": memorySize(m.Max)})
	}
	held, stuck := w.judge(m, now)
	if !stuck || w.refused || !o.runStillActive(r.taskID, r.runID) {
		return
	}
	w.clock.reset()
	liftErr := machine.lift(ctx, unit, w.path)
	if liftErr != nil {
		if _, ok := machine.look(ctx, unit, w.path, nil); !ok {
			// The run ended, or its runner went away, meanwhile.
			return
		}
	}
	seconds := int64(held / time.Second)
	payload := map[string]any{
		"current": m.Current, "high": m.High, "max": m.Max, "seconds": seconds, "lifted": liftErr == nil,
	}
	args := i18n.Args{"high": memorySize(m.High), "max": memorySize(m.Max), "seconds": seconds}
	msg := msgMemoryLifted
	if liftErr != nil {
		w.refused = true
		payload["error"] = liftErr.Error()
		args["error"] = liftErr.Error()
		msg = msgMemoryHeld
	} else {
		w.lifted, w.kills = true, m.OOMKills
	}
	o.log.Warn("sweep: run held at memory_high", "task", r.taskID, "current", m.Current, "high", m.High,
		"held", held.String(), "lift_err", liftErr)
	o.timeline(ctx, r.taskID, r.runID, "memory.held", payload)
	o.appendRunStatus(ctx, r.taskID, r.runID, msg, args)
}

// lookRunMemory reads the cgroup named unit: where w found it earlier, or
// else as the cgroup of a process in the run's pane. A run whose pane's
// processes are repeatedly in no such cgroup has none, and is not asked
// about again.
func lookRunMemory(ctx context.Context, probe serverProbe, machine memoryMachine, paneID, unit string, w *memoryWatch) (agentproc.ScopeMemory, bool) {
	if w.path != "" {
		if m, ok := machine.look(ctx, unit, w.path, nil); ok {
			return m, true
		}
		w.path = ""
		w.clock.reset()
	}
	if w.misses >= memoryScopeMisses {
		return agentproc.ScopeMemory{}, false
	}
	info, err := probe.processInfo(ctx, paneID)
	if err != nil || len(info.ForegroundProcesses) == 0 {
		return agentproc.ScopeMemory{}, false
	}
	pids := make([]int, 0, len(info.ForegroundProcesses))
	for _, p := range info.ForegroundProcesses {
		pids = append(pids, p.PID)
	}
	m, ok := machine.look(ctx, unit, "", pids)
	if !ok {
		w.misses++
		return agentproc.ScopeMemory{}, false
	}
	w.path, w.misses = m.Path, 0
	return m, true
}

// judge updates w from a reading and reports whether the run is stuck at
// memory.high, and for how long (heldClock.judge). With memory.high at
// memory.max, or no memory.max, there is nothing to lift.
func (w *memoryWatch) judge(m agentproc.ScopeMemory, now time.Time) (held time.Duration, stuck bool) {
	return w.clock.judge(m, m.High < m.Max && m.Max != agentproc.Unlimited, now)
}

// heldClock times how long a memory cgroup (a run's scope, or the task
// slice, taskslice.go) has been held at its memory.high. Only the sweep
// goroutine touches one.
type heldClock struct {
	// since is when the cgroup was first seen over memory.high without a
	// break since, zero while it is not; start is the reading then and
	// throttled the latest count of memory.high events.
	since     time.Time
	start     agentproc.ScopeMemory
	throttled int64
}

func (c *heldClock) reset() { c.since = time.Time{} }

// judge updates c from a reading and reports whether the cgroup is stuck at
// memory.high, and for how long: over it at every reading for
// memoryHeldAfter, throttled between each two, and waiting for memory for
// memoryHeldShare of that time (not asked of a kernel without pressure
// information). throttles is false for a cgroup whose memory.high is not a
// limit worth lifting. A throttled process sleeps for up to 2 s at a time
// and counts nothing meanwhile, so readings must be further apart than
// that; sweepInterval is.
func (c *heldClock) judge(m agentproc.ScopeMemory, throttles bool, now time.Time) (held time.Duration, stuck bool) {
	if !throttles || m.Current <= m.High || (!c.since.IsZero() && m.HighEvents <= c.throttled) {
		c.since = time.Time{}
		return 0, false
	}
	c.throttled = m.HighEvents
	if c.since.IsZero() {
		c.since, c.start = now, m
		return 0, false
	}
	held = now.Sub(c.since)
	if held < memoryHeldAfter {
		return held, false
	}
	if m.StalledMicros >= 0 && c.start.StalledMicros >= 0 {
		stalled := time.Duration(m.StalledMicros-c.start.StalledMicros) * time.Microsecond
		if stalled.Seconds() < memoryHeldShare*held.Seconds() {
			// Over the limit, but getting on: judge the next minute anew.
			c.since, c.start = now, m
			return 0, false
		}
	}
	return held, true
}

// memorySize is n bytes the way [task_scope] writes a size: "4G", "1536M".
func memorySize(n int64) string {
	if n == agentproc.Unlimited {
		return "max"
	}
	for _, u := range []struct {
		suffix string
		shift  uint
	}{{"T", 40}, {"G", 30}, {"M", 20}, {"K", 10}} {
		if n >= 1<<u.shift && n%(1<<u.shift) == 0 {
			return strconv.FormatInt(n>>u.shift, 10) + u.suffix
		}
	}
	return strconv.FormatInt(n, 10)
}
