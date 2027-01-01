package orchestrator

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// Every run's scope on a machine sits in one slice ([task_scope] slice,
// taskscope.go). Each scope bounds its own run, but nothing bounds them
// together: a few builds at once, or many agents idle in review, push the
// desktop into swap before any of them reaches its own limit. [task_scope]
// slice_memory_high gives the slice a memory.high of its own, so the kernel
// reclaims and throttles all task agents together before the rest of the
// machine.
//
// The limit is set on the slice unit (systemctl --user set-property
// --runtime: it lasts until the user manager stops) on the machine of every
// run that starts in a systemd scope, and by the sweep on each machine with
// live runs once per server start, which covers an upgrade with runs
// already live. A share of memory ("50%") is worked out from that machine's
// /proc/meminfo, so the value systemd gets is always bytes and lands in one
// drop-in. An empty slice_memory_high leaves the slice alone.
//
// A slice limit can hold runs the way memory_high holds one
// (memory_held.go): once nothing in the slice can be reclaimed, every task
// process that asks for memory sleeps, and lifting a run's own memory.high
// frees nothing, because its own limit is not the one it is over. The sweep
// therefore reads the slice too, on every machine whose live runs it found
// in it (the parent of their scopes, memory_held.go), and lifts
// its memory.high (MemoryHigh=infinity) when the slice is held there the way
// a run would be: over the limit at every look for memoryHeldAfter,
// throttled by its own limit between each two looks (memory.events.local),
// and waiting for memory memoryHeldShare of the time. The machine then runs
// as it did without the option, every run still bounded by its own
// memory_max, until the next run starts there and sets the limit again.
// Nothing is signalled. A slice memory.high Delta Agent did not set (one left
// after slice_memory_high was emptied, or set by hand) is lifted the same
// way when it holds the tasks.

// sliceCallTimeout bounds one systemctl call on a machine.
const sliceCallTimeout = 10 * time.Second

var (
	msgSliceLifted = i18n.Define("server.status.sliceMemoryLifted",
		"All tasks on this machine together were stuck at slice_memory_high ({high}) for {seconds} seconds: the kernel slows them down there but never ends anything. "+
			"Delta Agent lifted that limit until the next task starts here, so the work goes on, each task still bounded by its own memory_max.",
		"Status line in a running task's conversation. slice_memory_high and memory_max are settings: keep their names. "+
			"{high} is a size such as 16G.")
	msgSliceHeld = i18n.Define("server.status.sliceMemoryHeld",
		"All tasks on this machine together have been stuck at slice_memory_high ({high}) for {seconds} seconds: the kernel slows them down there but never ends anything. "+
			"Delta Agent could not lift that limit: {error}. Stop a task to free memory.",
		"Status line in a running task's conversation. slice_memory_high is a setting: keep its name. "+
			"{high} is a size such as 16G; {error} is in English.")
)

// sliceSystemctl runs `systemctl --user` with args on the machine h and
// returns its output. A test replaces it.
var sliceSystemctl = func(ctx context.Context, h *host, args ...string) ([]byte, error) {
	systemctl, err := h.lookPath(ctx, "systemctl", taskScopeLookPath)
	if err != nil {
		return nil, err
	}
	stdout, stderr, err := h.run(ctx, hostCmd{argv: append([]string{systemctl, "--user"}, args...), timeout: sliceCallTimeout})
	if err != nil {
		if msg := strings.TrimSpace(string(stderr)); msg != "" {
			return nil, fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	return stdout, nil
}

// machineRoots are /proc and the cgroup2 mount on the machine h: a test
// points this machine's at a fake tree.
func machineRoots(h *host) (procRoot, cgroupRoot string) {
	if h.remote() {
		return agentproc.Root, agentproc.CgroupRoot
	}
	return agentProcRoot, agentCgroupRoot
}

// applySliceLimit sets slice_memory_high on the task slice of the machine
// h. It does nothing while the option is empty.
func (o *Orchestrator) applySliceLimit(ctx context.Context, h *host) error {
	return o.applySliceLimitTo(ctx, h, o.conf().TaskScope.Slice)
}
func (o *Orchestrator) applySliceLimitTo(ctx context.Context, h *host, slice string) error {
	ts := o.conf().TaskScope
	if ts.SliceMemoryHigh == "" {
		return nil
	}
	var total uint64
	if strings.HasSuffix(ts.SliceMemoryHigh, "%") {
		procRoot, _ := machineRoots(h)
		b, err := h.readFile(ctx, path.Join(procRoot, "meminfo"), 64<<10)
		if err != nil {
			return fmt.Errorf("read the machine's memory: %w", err)
		}
		if total = memTotal(b); total == 0 {
			return errors.New("read the machine's memory: no MemTotal")
		}
	}
	n, ok := ts.SliceMemoryHighBytes(total)
	if !ok {
		return fmt.Errorf("slice_memory_high %q names no size", ts.SliceMemoryHigh)
	}
	_, err := sliceSystemctl(ctx, h, "set-property", "--runtime", "--", slice, "MemoryHigh="+strconv.FormatUint(n, 10))
	return err
}

// applySliceLimitAt is applySliceLimit as a launch step: a failure is
// logged and never fails the start, like the scope it belongs to. A runner
// that cannot report its runs' memory is left alone: the sweep could not
// see, and so not lift, a slice that holds them.
func (o *Orchestrator) applySliceLimitAt(ctx context.Context, h *host, taskID string) {
	if h.remote() && !h.rc.hello.Has(runnerapi.FeatureScopeMemory) {
		return
	}
	if err := o.applySliceLimit(ctx, h); err != nil {
		o.log.Warn("task scope: set slice_memory_high", "task", taskID, "runner", h.runnerID(), "err", err)
	}
}

// memTotal is MemTotal of a /proc/meminfo, in bytes; 0 when it has none.
func memTotal(meminfo []byte) uint64 {
	s := bufio.NewScanner(strings.NewReader(string(meminfo)))
	for s.Scan() {
		rest, ok := strings.CutPrefix(s.Text(), "MemTotal:")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			return 0
		}
		n, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			return 0
		}
		if len(f) > 1 && f[1] == "kB" {
			n <<= 10
		}
		return n
	}
	return 0
}

// sliceWatch is the sweep's view of the task slice on one machine. Only a
// sweep pass touches it (sweepMu).
type sliceWatch struct {
	// applied is set once this server set slice_memory_high there.
	applied bool
	clock   heldClock
	// refused is the memory.high a lift failed for: it is not tried again
	// while the slice keeps that limit.
	refused int64
}

// watchSlices reads the task slice of every machine with live runs in it
// and lifts its memory.high when the slice holds them there. runs is the
// sweep's snapshot; the slice is the parent of the scopes watchMemory found
// for them, so a machine whose runs have no systemd scope is not asked.
func (o *Orchestrator) watchSlices(ctx context.Context, runs []sweepRun, now time.Time) {
	ts := o.conf().TaskScope
	if !ts.TaskScopeEnabled() {
		o.sliceWatches = nil
		return
	}
	type machine struct {
		dir  string
		runs []sweepRun
	}
	machines := make(map[string]*machine)
	for _, r := range runs {
		id := r.runnerID
		dir := ""
		if w := o.memoryWatches[r.taskID]; w != nil && w.runID == r.runID && w.path != "" {
			parent := path.Dir(w.path)
			if path.Base(parent) == ts.Slice {
				dir = parent
			}
		}
		m := machines[id]
		if m == nil {
			m = &machine{}
			machines[id] = m
		}
		m.runs = append(m.runs, r)
		if dir != "" {
			m.dir = dir
		}
	}
	if o.sliceWatches == nil {
		o.sliceWatches = make(map[string]*sliceWatch)
	}
	// A machine keeps its watch while it has live runs, so a sweep that
	// misses their scopes once does not set a lifted limit again.
	for id := range o.sliceWatches {
		if _, ok := machines[id]; !ok {
			delete(o.sliceWatches, id)
		}
	}
	for id, m := range machines {
		if m.dir == "" {
			continue
		}
		h, err := o.hostFor(m.runs[0].runnerID)
		if err != nil {
			continue
		}
		w := o.sliceWatches[id]
		if w == nil {
			w = &sliceWatch{}
			o.sliceWatches[id] = w
		}
		o.watchSlice(ctx, h, w, m.dir, m.runs, now)
	}
}

// watchSlice is one sweep's look at the task slice of the machine h.
func (o *Orchestrator) watchSlice(ctx context.Context, h *host, w *sliceWatch, dir string, runs []sweepRun, now time.Time) {
	ts := o.conf().TaskScope
	ts.Slice = path.Base(dir)
	if ts.SliceMemoryHigh != "" && !w.applied {
		// Once per server start: a failure is not tried every sweep.
		w.applied = true
		if err := o.applySliceLimitTo(ctx, h, ts.Slice); err != nil {
			o.log.Warn("sweep: set slice_memory_high", "runner", h.runnerID(), "err", err)
		}
	}
	m, ok := lookSlice(ctx, h, dir)
	if !ok {
		w.clock.reset()
		return
	}
	held, stuck := w.clock.judge(m, m.High != agentproc.Unlimited && m.High != w.refused, now)
	if !stuck {
		return
	}
	w.clock.reset()
	_, liftErr := sliceSystemctl(ctx, h, "set-property", "--runtime", "--", ts.Slice, "MemoryHigh=infinity")
	seconds := int64(held / time.Second)
	payload := map[string]any{
		"slice": ts.Slice, "current": m.Current, "high": m.High, "seconds": seconds, "lifted": liftErr == nil,
	}
	args := i18n.Args{"high": memorySize(m.High), "seconds": seconds}
	msg := msgSliceLifted
	if liftErr != nil {
		w.refused = m.High
		payload["error"] = liftErr.Error()
		args["error"] = liftErr.Error()
		msg = msgSliceHeld
	}
	o.log.Warn("sweep: task slice held at its memory.high", "runner", h.runnerID(), "slice", ts.Slice,
		"current", m.Current, "high", m.High, "held", held.String(), "lift_err", liftErr)
	// The runs that are working are the ones the slice slowed down; one
	// idle in review or waiting for an answer asked for nothing.
	for _, r := range runs {
		if r.taskStatus != model.TaskRunning || !o.runStillActive(r.taskID, r.runID) {
			continue
		}
		o.timeline(ctx, r.taskID, r.runID, "memory.slice_held", payload)
		o.appendRunStatus(ctx, r.taskID, r.runID, msg, args)
	}
}

// lookSlice reads the task slice's memory cgroup at dir on the machine h:
// memory.high, and while that is a limit, memory.current, the slice's own
// memory.events.local (throttles by its own limit, not its scopes') and
// memory.pressure. ok is false when it cannot be read.
func lookSlice(ctx context.Context, h *host, dir string) (agentproc.ScopeMemory, bool) {
	_, cgroupRoot := machineRoots(h)
	full := path.Join(cgroupRoot, dir)
	read := func(name string) ([]byte, error) { return h.readFile(ctx, path.Join(full, name), 64<<10) }
	m := agentproc.ScopeMemory{Path: dir, Max: agentproc.Unlimited, StalledMicros: -1}
	b, err := read("memory.high")
	if err != nil {
		return agentproc.ScopeMemory{}, false
	}
	if m.High, err = agentproc.ParseLimit(b); err != nil {
		return agentproc.ScopeMemory{}, false
	}
	if m.High == agentproc.Unlimited {
		return m, true
	}
	if b, err = read("memory.current"); err != nil {
		return agentproc.ScopeMemory{}, false
	}
	if m.Current, err = agentproc.ParseLimit(b); err != nil {
		return agentproc.ScopeMemory{}, false
	}
	if b, err = read("memory.events.local"); err != nil {
		return agentproc.ScopeMemory{}, false
	}
	m.HighEvents = agentproc.ParseCounts(b)["high"]
	if b, err = read("memory.pressure"); err == nil {
		if n, ok := agentproc.ParseStalled(b); ok {
			m.StalledMicros = n
		}
	}
	return m, true
}
