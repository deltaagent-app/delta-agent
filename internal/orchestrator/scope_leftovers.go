package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
)

// A run's workspace is closed when the run ends, which hangs up and then
// kills the process groups of its pane. A process that left them (setsid, a
// daemon, a shell's background job in its own group) is not reached: it goes
// on in the run's scope, holding its memory, with no run to show it. One was
// found holding 5.3G of memory and 1G of swap after its task's next attempt
// had started.
//
// Nothing a run started outlives it, a dev server started on purpose
// included: closing the workspace is documented to end background work, the
// question before Mark done says so, and what is left would keep its port
// and memory while no page shows it. A process that must stay is started
// outside the task's scope (systemd-run --user).
//
// So the sweep lists the scopes on this machine and on every connected
// runner, and ends what is left in the scope of each run that ended at least
// leftoverAfter ago: SIGTERM, then the scope's cgroup.kill
// (agentproc.EndScope). What it found is on the task, as a timeline event
// and a status line. Listing the scopes rather than following each way a run
// can end covers them all, a crash of this server included. A cgroup of
// Delta Agent's own (taskcgroup.go) has the scope's name and is swept alike. A
// container is removed with its run, and a run bounded by OOM ranks alone
// has no scope to look in.
//
// Two things are never touched:
//
//   - A scope this data directory did not start. The tasks' slice is the
//     user's, so a second Delta Agent's scopes are in it too, and one started
//     on a copy of this database (a restored backup, a development server)
//     knows this one's runs and takes the live ones for ended. A scope is
//     only ended when this data directory holds its run's mark (ownsScope).
//   - A scope this server, a runner or a terminal runtime runs in. It gets
//     there when Delta Agent is started from a task's shell, and every agent
//     started since then may be in that scope as well.

const (
	// leftoverAfter is how long after its end a run's scope is left alone.
	// The agent saves its session when its terminal hangs up, and the
	// built-in host sends what does not leave SIGTERM after 10 s and SIGKILL
	// after 30.
	leftoverAfter = 45 * time.Second
	// leftoverAgain is when a scope that is not this Delta Agent's, could not
	// be ended or was empty is looked at again.
	leftoverAgain = time.Hour
	// leftoverEndTimeout bounds ending one scope; agentproc's own waits are
	// well within it.
	leftoverEndTimeout = 20 * time.Second
	// scopeFolderAgain is when a machine on which no scopes' folder was
	// found is asked again: systemd makes the slice with its first scope.
	scopeFolderAgain = 5 * time.Minute
	// maxScopeMark bounds the files ownsScope reads.
	maxScopeMark = 256 << 10
	// maxLeftoverNames is how many programs a status line names.
	maxLeftoverNames = 4
)

var (
	msgLeftoversEnded = i18n.Define("server.status.leftoversEnded",
		"{count, plural, one {A process} other {# processes}} this run had started {count, plural, one {was} other {were}} still running after it ended: {names}, using {size} of memory. "+
			"Delta Agent ended {count, plural, one {it} other {them}}.",
		"Status line in a task's conversation. {names} lists program names, such as \"node, brave ×9\"; {size} is a size such as 5.3G.")
	msgLeftoversKept = i18n.Define("server.status.leftoversKept",
		"{count, plural, one {A process} other {# processes}} this run had started {count, plural, one {is} other {are}} still running: {names}, using {size} of memory. "+
			"Delta Agent did not end {count, plural, one {it} other {them}}, because its own server or terminal runtime was started from this task and runs among them. Start Delta Agent from a terminal outside the task.",
		"Status line in a task's conversation. {names} lists program names, such as \"node, brave ×9\"; {size} is a size such as 5.3G.")
	msgLeftoversStuck = i18n.Define("server.status.leftoversStuck",
		"{count, plural, one {A process} other {# processes}} this run had started {count, plural, one {is} other {are}} still running: {names}, using {size} of memory. "+
			"Delta Agent could not end {count, plural, one {it} other {them}}: {error}.",
		"Status line in a task's conversation. {names} lists program names, such as \"node, brave ×9\"; {size} is a size such as 5.3G; {error} is in English.")
)

// leftoverSweep is the state of the sweep of ended runs' scopes.
type leftoverSweep struct {
	// running admits one pass at a time; wg is what Close waits for. Add
	// happens under o.mu while the orchestrator is open.
	running atomic.Bool
	wg      sync.WaitGroup
	// folders is where each machine's scopes are, by its connection (nil
	// for this machine). mu guards it.
	mu      sync.Mutex
	folders map[*runnerConn]scopeFolder
	// again is when a scope seen before is looked at again, by its machine
	// and unit: a runner on this machine has its scopes in the same slice,
	// and each of the two owns its own. Only the running pass touches it.
	again map[string]time.Time
}

// scopeFolder is the cgroup a machine's scopes are made in, below the
// cgroup2 mount, "" when none was found at the time looked.
type scopeFolder struct {
	path   string
	looked time.Time
}

// startLeftoverSweep runs sweepLeftovers on its own goroutine, one pass at a
// time: ending a scope takes seconds, which must not hold up the sweep of
// the runs themselves.
func (o *Orchestrator) startLeftoverSweep(ctx context.Context) {
	if o.st == nil || !o.leftovers.running.CompareAndSwap(false, true) {
		return
	}
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		o.leftovers.running.Store(false)
		return
	}
	o.leftovers.wg.Add(1)
	o.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	// Close cancels schedCtx and waits for the pass.
	stop := context.AfterFunc(o.schedCtx, cancel)
	go func() {
		defer o.leftovers.wg.Done()
		defer o.leftovers.running.Store(false)
		defer cancel()
		defer stop()
		o.sweepLeftovers(ctx, time.Now())
	}()
}

// sweepLeftovers is one pass over this machine and every connected runner
// that can end a scope.
func (o *Orchestrator) sweepLeftovers(ctx context.Context, now time.Time) {
	if o.leftovers.again == nil {
		o.leftovers.again = make(map[string]time.Time)
	}
	for key, at := range o.leftovers.again {
		if now.Sub(at) > leftoverAgain {
			delete(o.leftovers.again, key)
		}
	}
	runners := o.connectedRunners()
	o.forgetScopeFolders(runners)
	o.sweepLeftoversOn(ctx, o.localHost(), now)
	o.sweepToolScopes(ctx, now)
	for _, rc := range runners {
		if rc.facts != nil && rc.hello.Has(runnerapi.FeatureScopeEnd) {
			o.sweepLeftoversOn(ctx, &host{o: o, rc: rc}, now)
		}
	}
}

// sweepLeftoversOn ends what ended runs left in their scopes on the machine
// h. The scopes are listed before any run is read: a run has its row before
// its scope exists.
func (o *Orchestrator) sweepLeftoversOn(ctx context.Context, h *host, now time.Time) {
	for _, folder := range o.scopeFolders(ctx, h, now) {
		o.sweepFolder(ctx, h, now, folder)
	}
}

func (o *Orchestrator) sweepFolder(ctx context.Context, h *host, now time.Time, folder string) {
	for _, unit := range o.listScopes(ctx, h, folder) {
		if ctx.Err() != nil {
			return
		}
		key := h.runnerID() + "/" + unit
		at, seen := o.leftovers.again[key]
		if seen && now.Before(at) {
			continue
		}
		taskID, runID, _ := parseTaskScopeUnit(unit)
		run, over := o.scopeRunOver(ctx, taskID, runID, now)
		if !over {
			continue
		}
		if !o.ownsScope(ctx, h, taskID, unit) {
			if ctx.Err() == nil && (h.rc == nil || h.rc.ctx.Err() == nil) {
				o.log.Debug("leftovers: a scope this data directory did not start", "scope", unit, "runner", h.runnerID())
				o.leftovers.again[key] = now.Add(leftoverAgain)
			}
			continue
		}
		if run == nil && !seen {
			// Its task was deleted, and with it the time the run ended.
			o.leftovers.again[key] = now.Add(leftoverAfter)
			continue
		}
		end, why, err := o.endScopeOn(ctx, h, unit, path.Join(folder, unit))
		if err != nil {
			// Nothing is known about the scope: the next pass asks again.
			o.log.Debug("leftovers: end a scope", "scope", unit, "runner", h.runnerID(), "err", err)
			continue
		}
		if ctx.Err() != nil && len(end.Left) > 0 {
			// Shutting down: the next server's sweep goes on.
			return
		}
		o.leftovers.again[key] = now.Add(leftoverAgain)
		if len(end.Processes) == 0 {
			continue
		}
		o.log.Info("leftovers: an ended run left processes in its scope", "scope", unit, "runner", h.runnerID(),
			"processes", len(end.Processes), "memory", end.Memory, "left", len(end.Left), "kept", end.Kept, "err", why)
		if run != nil {
			o.reportLeftovers(context.WithoutCancel(ctx), *run, end, why)
		}
	}
}

// scopeRunOver reports whether the run a scope is named after is over for
// good and its agent has had its time to leave. run is nil for a run whose
// task was deleted.
func (o *Orchestrator) scopeRunOver(ctx context.Context, taskID, runID string, now time.Time) (run *model.Run, over bool) {
	if o.runStillActive(taskID, runID) {
		return nil, false
	}
	run, err := o.st.GetRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, true
	}
	if err != nil || run.TaskID != taskID {
		return nil, false
	}
	if run.Status == model.RunEnded && run.EndedAt != nil {
		return run, now.Sub(*run.EndedAt) >= leftoverAfter
	}
	// A terminal task whose run row was never closed (an older build, or a
	// crash between the task and run writes) still owns its scope: count the
	// grace from the moment the task ended. A live run is already excluded
	// above, so a scope being used now is never ended here.
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil || !task.Status.Terminal() {
		return nil, false
	}
	ended := task.UpdatedAt
	if task.FinishedAt != nil && !task.FinishedAt.IsZero() {
		ended = *task.FinishedAt
	}
	if ended.IsZero() {
		return nil, false
	}
	return run, now.Sub(ended) >= leftoverAfter
}

// endScopeOn ends what is in the scope unit at path on the machine h. why
// is the reason processes are still there ("" when none is, or they were
// kept); err means the machine could not be asked.
func (o *Orchestrator) endScopeOn(ctx context.Context, h *host, unit, path string) (end agentproc.ScopeEnd, why string, err error) {
	ctx, cancel := context.WithTimeout(ctx, leftoverEndTimeout)
	defer cancel()
	if h.remote() {
		if agentproc.InScope(agentProcRoot, os.Getpid(), unit) {
			// A runner on this machine, whose task started this server. The
			// runner does not know that.
			return end, "", errors.New("this server runs in it")
		}
		var out runnerapi.ScopeEndResponse
		req := runnerapi.ScopeEndRequest{Unit: unit, Path: path}
		if err := h.call(ctx, leftoverEndTimeout, runnerapi.PathScopeEnd, req, &out); err != nil {
			return end, "", err
		}
		return agentproc.ScopeEnd{
			Processes: runnerScopeProcesses(out.Processes), Memory: out.Memory, Kept: out.Kept, Left: runnerScopeProcesses(out.Left),
		}, out.Error, nil
	}
	runtime := 0
	if c := o.local(); c != nil {
		runtime = c.ServerPID()
	}
	if runtime == 0 {
		// Every agent runs under it, so it has to be known that it is not
		// in the scope.
		return end, "", errors.New("the terminal runtime's process is not known")
	}
	end, err = agentproc.EndScope(ctx, agentProcRoot, agentCgroupRoot, unit, path, []int{os.Getpid(), runtime})
	if err != nil {
		why = err.Error()
	}
	return end, why, nil
}

func runnerScopeProcesses(in []runnerapi.ScopeProcess) []agentproc.ScopeProcess {
	out := make([]agentproc.ScopeProcess, 0, len(in))
	for _, p := range in {
		out = append(out, agentproc.ScopeProcess(p))
	}
	return out
}

// reportLeftovers puts what run left running on its task. Processes that are
// still there are reported once, not at each look or server start.
func (o *Orchestrator) reportLeftovers(ctx context.Context, run model.Run, end agentproc.ScopeEnd, why string) {
	ended := len(end.Left) == 0
	if !ended && o.leftoversReported(ctx, run) {
		return
	}
	payload := map[string]any{"processes": end.Processes, "memory": end.Memory, "ended": ended}
	args := i18n.Args{"count": len(end.Processes), "names": leftoverNames(end.Processes), "size": leftoverSize(end.Memory)}
	msg := msgLeftoversEnded
	switch {
	case end.Kept:
		payload["kept"] = true
		msg = msgLeftoversKept
	case !ended:
		payload["left"] = end.Left
		payload["error"] = why
		args["count"], args["names"], args["error"] = len(end.Left), leftoverNames(end.Left), why
		msg = msgLeftoversStuck
	}
	o.timeline(ctx, run.TaskID, run.ID, "run.leftovers", payload)
	o.appendRunStatus(ctx, run.TaskID, run.ID, msg, args)
}

// leftoversReported reports whether the task already says that run left
// processes that could not be ended.
func (o *Orchestrator) leftoversReported(ctx context.Context, run model.Run) bool {
	list, err := o.st.ListEvents(ctx, run.TaskID, 0)
	if err != nil {
		return false
	}
	for _, e := range list {
		if e.Type == "run.leftovers" && e.RunID == run.ID && e.Payload["ended"] == false {
			return true
		}
	}
	return false
}

// leftoverNames lists the programs of procs, each once with how often it
// runs: "node, brave ×9".
func leftoverNames(procs []agentproc.ScopeProcess) string {
	count := make(map[string]int)
	var names []string
	for _, p := range procs {
		if count[p.Name]++; count[p.Name] == 1 {
			names = append(names, p.Name)
		}
	}
	more := len(names) > maxLeftoverNames
	if more {
		names = names[:maxLeftoverNames]
	}
	for i, name := range names {
		if n := count[name]; n > 1 {
			names[i] = fmt.Sprintf("%s ×%d", name, n)
		}
	}
	out := strings.Join(names, ", ")
	if more {
		out += ", …"
	}
	return out
}

// leftoverSize is n bytes as a person reads them: "5.3G", "48M".
func leftoverSize(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1fG", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%dM", max(1, (n+1<<19)>>20))
}

// scopeFolderOn is the cgroup the machine h makes its runs' scopes in, below
// the cgroup2 mount: the tasks' slice of its systemd user manager, or the
// folder of Delta Agent's own cgroups. "" when there is none, or task scopes
// are off. It stays the same while the machine is connected.
func (o *Orchestrator) scopeFolderOn(ctx context.Context, h *host, now time.Time) string {
	if h.goos() != "linux" || !o.conf().TaskScope.TaskScopeEnabled() || strings.TrimSpace(h.dataDir()) == "" {
		// Without a data directory (a config that never went through
		// config.finalize) no run got a scope: see prepareTaskScopeOn.
		return ""
	}
	o.leftovers.mu.Lock()
	f, ok := o.leftovers.folders[h.rc]
	o.leftovers.mu.Unlock()
	if ok && (f.path != "" || now.Sub(f.looked) < scopeFolderAgain) {
		return f.path
	}
	f = scopeFolder{looked: now}
	if systemdRun, _ := hostTaskScopeRunner(ctx, h); systemdRun != "" {
		slice := o.conf().TaskScope.Slice
		out, _, err := h.run(ctx, hostCmd{
			argv:    []string{"systemctl", "--user", "show", "--property=ControlGroup", "--value", "--", slice},
			timeout: taskBoundProbeTimeout,
		})
		if cg := path.Clean("/" + strings.TrimSpace(string(out))); err == nil && path.Base(cg) == slice {
			f.path = cg
		}
	} else if b := probeTaskBound(ctx, h); b.kind == boundCgroup {
		f.path = b.nested
	}
	if ctx.Err() != nil {
		return f.path
	}
	o.leftovers.mu.Lock()
	defer o.leftovers.mu.Unlock()
	if o.leftovers.folders == nil {
		o.leftovers.folders = make(map[*runnerConn]scopeFolder)
	}
	o.leftovers.folders[h.rc] = f
	return f.path
}

// forgetScopeFolders drops the folders of runners that are not in connected.
func (o *Orchestrator) forgetScopeFolders(connected []*runnerConn) {
	keep := map[*runnerConn]bool{nil: true}
	for _, rc := range connected {
		keep[rc] = true
	}
	o.leftovers.mu.Lock()
	defer o.leftovers.mu.Unlock()
	for rc := range o.leftovers.folders {
		if !keep[rc] {
			delete(o.leftovers.folders, rc)
		}
	}
}

// scopeFolders are the folders that hold run scopes on the machine h.
func (o *Orchestrator) scopeFolders(ctx context.Context, h *host, now time.Time) []string {
	return []string{o.scopeFolderOn(ctx, h, now)}
}

// listScopes are the units of the runs that have a scope in folder on the
// machine h.
func (o *Orchestrator) listScopes(ctx context.Context, h *host, folder string) []string {
	if folder == "" {
		return nil
	}
	entries, err := h.readDir(ctx, path.Join(agentCgroupRoot, folder))
	if err != nil {
		// The slice is gone with its last scope.
		return nil
	}
	var units []string
	for _, e := range entries {
		if _, _, ok := parseTaskScopeUnit(e.name); e.dir && ok {
			units = append(units, e.name)
		}
	}
	return units
}

// tasksWithScope are the tasks, named as taskScopeUnit names them, that have
// a scope on the machine h. Their wrapper folders hold the marks that let
// the sweep end what is in it, so they stay until it has.
func (o *Orchestrator) tasksWithScope(ctx context.Context, h *host) map[string]bool {
	tasks := make(map[string]bool)
	for _, folder := range o.scopeFolders(ctx, h, time.Now()) {
		for _, unit := range o.listScopes(ctx, h, folder) {
			taskID, _, _ := parseTaskScopeUnit(unit)
			tasks[taskID] = true
		}
	}
	return tasks
}

// parseTaskScopeUnit is the task and run taskScopeUnit named unit after. An
// id with a dash, which Delta Agent does not make, comes out cut short and
// leads to no run and no mark.
func parseTaskScopeUnit(unit string) (taskID, runID string, ok bool) {
	ids, found := strings.CutPrefix(unit, taskScopePrefix)
	if !found {
		return "", "", false
	}
	if ids, found = strings.CutSuffix(ids, ".scope"); !found {
		return "", "", false
	}
	taskID, runID, ok = strings.Cut(ids, "-")
	return taskID, runID, ok && taskID != "" && runID != ""
}

// scopeMark is the file that says the scope unit of task taskID was started
// from the machine h's data directory, beside the wrapper's folder. It holds
// its own path, so a copy of the data directory owns none.
func scopeMark(h *host, taskID, unit string) string {
	return filepath.Join(h.dataDir(), taskScopeRootName, fsSafe(taskID), unit)
}

// markScope writes the scope's mark before the run starts.
func (o *Orchestrator) markScope(ctx context.Context, h *host, taskID, unit string) {
	mark := scopeMark(h, taskID, unit)
	if err := h.writeFile(ctx, mark, []byte(mark+"\n"), 0o600); err != nil {
		o.log.Warn("task scope: what this run leaves running will not be ended: write its mark", "task", taskID, "err", err)
	}
}

// ownsScope reports whether the scope unit of task taskID was started from
// the machine h's data directory: by its mark, or, for a run of a build
// without them, by the task's wrapper while that is still the run's. The
// wrapper names its unit and the keeper beside it.
func (o *Orchestrator) ownsScope(ctx context.Context, h *host, taskID, unit string) bool {
	mark := scopeMark(h, taskID, unit)
	if b, err := h.readFile(ctx, mark, maxScopeMark); err == nil {
		return strings.TrimSpace(string(b)) == mark
	}
	bin := filepath.Join(filepath.Dir(mark), "bin")
	entries, err := h.readDir(ctx, bin)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.regular || strings.HasPrefix(e.name, ".") {
			continue
		}
		b, err := h.readFile(ctx, filepath.Join(bin, e.name), maxScopeMark)
		if err == nil && strings.Contains(string(b), shellQuote(unit)) &&
			strings.Contains(string(b), shellQuote(filepath.Join(bin, taskScopeKeeperName))) {
			return true
		}
	}
	return false
}
