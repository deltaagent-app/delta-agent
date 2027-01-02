package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
)

// Runner pools and each runner's plan usage.
//
// A runner carries labels an admin gives it ("gpu", "macos"). A project or
// task may ask for a pool instead of one runner: any connected runner that
// carries every label it names (any runner when it names none). The queue
// places a pooled task when it admits it: among the runners of its pool that
// are connected, have its agent and its folder, whose own sign-in has plan
// usage left and that are not under memory pressure, it takes the one with
// the most free slots, and the task keeps that runner from then on (its
// worktree and agent session live there).
//
// Plan usage is read per machine: this server's collector for its own
// tasks, each runner's own collector (runnerapi.PathLimits) for the tasks on
// it, so a runner whose account is at its limit holds its own tasks and a
// pool passes it over. Memory pressure is per machine too
// (queue_memory.go): a pool passes over a runner under pressure, and is held
// only when every runner that could take it is.

const (
	// maxRunnerLabels bounds the labels of one runner or pool.
	maxRunnerLabels = 16
	// maxRunnerLabelLen bounds one label.
	maxRunnerLabelLen = 32
	// runnerFolderTTL is how long a runner's answer about a folder is
	// reused; a missing folder is asked again sooner, so a clone shows up.
	runnerFolderTTL     = time.Minute
	runnerFolderMissTTL = 15 * time.Second
	// runnerProbeTimeout bounds one folder probe from the queue or a
	// project listing.
	runnerProbeTimeout = 5 * time.Second
	// runnerListProbeBudget bounds all the runner probes of one project list.
	runnerListProbeBudget = 2 * time.Second
	// maxRunnerFolderProbes bounds the folder cache.
	maxRunnerFolderProbes = 1024
)

// eventRunnerPlaced is the timeline event of a pooled task's placement.
const eventRunnerPlaced = "runner.placed"

// poolState caches what placing pooled tasks asks the runners. Its mutex is
// a leaf lock.
type poolState struct {
	mu      sync.Mutex
	usage   map[string]*usageGate
	folders map[string]folderProbe
}

// folderProbe is a runner's answer about one folder.
type folderProbe struct {
	exists, git bool
	at          time.Time
	ttl         time.Duration
}

// cleanRunnerLabels lowercases, checks, de-duplicates and sorts labels.
// Empty entries are dropped.
func cleanRunnerLabels(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, raw := range in {
		label := strings.ToLower(strings.TrimSpace(raw))
		if label == "" {
			continue
		}
		if !validRunnerLabel(label) {
			return nil, fmt.Errorf("%w: runner label %q: use lowercase letters, digits, '.', '_' or '-', starting with a letter or digit, at most %d characters",
				ErrInvalid, raw, maxRunnerLabelLen)
		}
		if !slices.Contains(out, label) {
			out = append(out, label)
		}
	}
	if len(out) > maxRunnerLabels {
		return nil, fmt.Errorf("%w: at most %d runner labels", ErrInvalid, maxRunnerLabels)
	}
	slices.Sort(out)
	return out, nil
}

func validRunnerLabel(label string) bool {
	if label == "" || len(label) > maxRunnerLabelLen {
		return false
	}
	for i, r := range label {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case i > 0 && (r == '-' || r == '_' || r == '.'):
		default:
			return false
		}
	}
	return true
}

// carriesLabels reports whether a runner with labels have belongs to a pool
// that asks for want.
func carriesLabels(have, want []string) bool {
	for _, label := range want {
		if !slices.Contains(have, label) {
			return false
		}
	}
	return true
}

// poolWords names a pool in an error or log line.
func poolWords(labels []string) string {
	if len(labels) == 0 {
		return "any runner"
	}
	return "a runner labelled " + strings.Join(labels, ", ")
}

// onRunner reports a task that runs, or will run, on a remote runner: one
// named, or a pool not placed yet.
func onRunner(t model.Task) bool { return t.RunnerID != "" || t.RunnerPool }

// unplaced reports a pooled task the queue has not placed yet.
func unplaced(t model.Task) bool { return t.RunnerPool && t.RunnerID == "" }

// placement is where a new task runs: this machine (zero), one runner, or a
// pool.
type placement struct {
	runnerID string
	pool     bool
	labels   []string
}

// checkPoolExists refuses a pool no registered runner belongs to: a task
// there would wait forever.
func (o *Orchestrator) checkPoolExists(ctx context.Context, labels []string) error {
	recs, err := o.st.ListRunners(ctx)
	if err != nil {
		return err
	}
	for _, r := range recs {
		if carriesLabels(r.Labels, labels) {
			return nil
		}
	}
	if len(labels) == 0 {
		return fmt.Errorf("%w: there is no remote runner to place the task on; add one in Settings › Remote runners", ErrInvalid)
	}
	return fmt.Errorf("%w: no remote runner is labelled %s", ErrInvalid, strings.Join(labels, ", "))
}

// expandRunnerHome resolves "~" in a folder of a pool against one runner's
// home. ok is false when the folder is not absolute there.
func expandRunnerHome(path, home string) (string, bool) {
	path = strings.TrimSpace(path)
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home == "" {
			return "", false
		}
		path = strings.TrimRight(home, "/") + strings.TrimPrefix(path, "~")
	}
	if !strings.HasPrefix(path, "/") && !(len(path) > 2 && path[1] == ':') {
		return "", false
	}
	return path, true
}

// runnerHasAgentKind reports whether a connected runner can start kind: a
// custom agent is trusted to be there, a built-in one must be on its PATH.
func (o *Orchestrator) runnerHasAgentKind(rc *runnerConn, kind string) bool {
	if _, custom := o.conf().CustomAgent(kind); custom {
		return true
	}
	return slices.Contains(rc.hello.Agents, kind)
}

// --- plan usage per runner ---

// runnerUsageSource reads one runner's plan usage through its tunnel. A
// runner that is away or cannot answer (an older build) reads as nothing,
// which never holds a task.
type runnerUsageSource struct {
	o  *Orchestrator
	id string
}

func (s runnerUsageSource) Snapshot(ctx context.Context) limits.Snapshot {
	snap, err := s.o.readRunnerLimits(ctx, s.id, false)
	if err != nil {
		if ctx.Err() == nil {
			s.o.log.Debug("queue: read runner plan usage", "runner", s.id, "err", err)
		}
		return limits.Snapshot{}
	}
	return snap
}

// readRunnerLimits is a connected runner's plan usage: what it reads itself,
// and the Claude rows from what its runs reported. It is never asked about
// Claude and never sent a sign-in: an older runner would read its session
// token, or take the one sent, and ask Anthropic with it.
func (o *Orchestrator) readRunnerLimits(ctx context.Context, id string, refresh bool) (limits.Snapshot, error) {
	if o.Offline() {
		return limits.Snapshot{}, ErrOffline
	}
	rc, err := o.runnerFor(id)
	if err != nil {
		return limits.Snapshot{}, err
	}
	kinds := o.ConfiguredAgentKinds()
	claude := slices.Contains(kinds, limits.KindClaude) && o.runnerHasAgentKind(rc, limits.KindClaude)
	kinds = slices.DeleteFunc(slices.Clone(kinds), func(kind string) bool { return kind == limits.KindClaude })
	snap := limits.Snapshot{GeneratedAt: time.Now().UTC()}
	if len(kinds) > 0 {
		if err := rc.callWithin(ctx, usageReadTimeout, runnerapi.PathLimits, runnerapi.LimitsRequest{Kinds: kinds, Refresh: refresh}, &snap); err != nil {
			return limits.Snapshot{}, err
		}
	}
	rows := []limits.Provider{}
	if claude && rc.facts != nil {
		rows = append(rows, o.claudeUsageRows(ctx, &host{o: o, rc: rc})...)
	}
	for _, p := range snap.Providers {
		if p.Kind != limits.KindClaude {
			rows = append(rows, p)
		}
	}
	snap.Providers = rows
	return snap, nil
}

// runnerUsageGate is the queue's cache of one runner's plan usage.
func (o *Orchestrator) runnerUsageGate(id string) *usageGate {
	o.pools.mu.Lock()
	defer o.pools.mu.Unlock()
	if o.pools.usage == nil {
		o.pools.usage = make(map[string]*usageGate)
	}
	g := o.pools.usage[id]
	if g == nil {
		g = &usageGate{src: runnerUsageSource{o: o, id: id}}
		o.pools.usage[id] = g
	}
	return g
}

// usageSnapshotFor reads the plan usage of the machine a task runs on:
// this server's, or its runner's. ok is false when nothing could be read,
// limit awareness is off, or the runner is not connected; the caller then
// fails open.
func (o *Orchestrator) usageSnapshotFor(ctx context.Context, runnerID string) (limits.Snapshot, bool) {
	if o.Offline() {
		return limits.Snapshot{}, false
	}
	if runnerID == "" {
		return o.usage.snapshot(ctx)
	}
	// SetUsageSource(nil) turns limit awareness off for every machine.
	if !o.usage.enabled() || o.runnerConn(runnerID) == nil {
		return limits.Snapshot{}, false
	}
	return o.runnerUsageGate(runnerID).snapshot(ctx)
}

// RunnerLimits reads a connected runner's plan usage for the panel, and
// keeps it for the queue. refresh asks the runner to read its providers
// again (within their own spacing).
func (o *Orchestrator) RunnerLimits(ctx context.Context, id string, refresh bool) (*limits.Snapshot, error) {
	if _, err := o.st.GetRunner(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: runner %s", ErrNotFound, id)
		}
		return nil, err
	}
	snap, err := o.readRunnerLimits(ctx, id, refresh)
	if err != nil {
		var offline *RunnerOfflineError
		if errors.As(err, &offline) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: runner %s did not report its plan usage: %v", ErrUnavailable, o.runnerName(ctx, id), err)
	}
	o.runnerUsageGate(id).put(snap)
	return &snap, nil
}

// forgetRunnerProbes drops what was cached about a runner: it connected
// again (perhaps after a sign-in or a clone) or was removed.
func (o *Orchestrator) forgetRunnerProbes(id string) {
	o.pools.mu.Lock()
	defer o.pools.mu.Unlock()
	delete(o.pools.usage, id)
	o.runUsage.mu.Lock()
	maps.DeleteFunc(o.runUsage.identities, func(k claudeUsageKey, _ claudeIdentityRead) bool { return k.runner == id })
	o.runUsage.mu.Unlock()
	prefix := id + "\x00"
	for key := range o.pools.folders {
		if strings.HasPrefix(key, prefix) {
			delete(o.pools.folders, key)
		}
	}
}

// --- folders on runners ---

// runnerFolder reports whether a folder exists on a connected runner and is
// a git checkout with a commit, reusing a recent answer.
func (o *Orchestrator) runnerFolder(ctx context.Context, runnerID, path string) (exists, git bool, err error) {
	key := runnerID + "\x00" + path
	now := time.Now()
	if p, ok := o.cachedRunnerFolder(key, now); ok {
		return p.exists, p.git, nil
	}
	rc, err := o.runnerFor(runnerID)
	if err != nil {
		return false, false, err
	}
	var resp runnerapi.ExistsResponse
	if err := rc.callWithin(ctx, runnerProbeTimeout, runnerapi.PathPathExists, runnerapi.PathRequest{Path: path}, &resp); err != nil {
		return false, false, err
	}
	ttl := runnerFolderTTL
	if !resp.Exists {
		ttl = runnerFolderMissTTL
	}
	o.pools.mu.Lock()
	if o.pools.folders == nil {
		o.pools.folders = make(map[string]folderProbe)
	}
	if len(o.pools.folders) >= maxRunnerFolderProbes {
		for k, p := range o.pools.folders {
			if now.Sub(p.at) >= p.ttl {
				delete(o.pools.folders, k)
			}
		}
		if len(o.pools.folders) >= maxRunnerFolderProbes {
			clear(o.pools.folders)
		}
	}
	o.pools.folders[key] = folderProbe{exists: resp.Exists, git: resp.Git, at: now, ttl: ttl}
	o.pools.mu.Unlock()
	return resp.Exists, resp.Git, nil
}

// cachedRunnerFolder returns a fresh cached answer, without asking.
func (o *Orchestrator) cachedRunnerFolder(key string, now time.Time) (folderProbe, bool) {
	o.pools.mu.Lock()
	defer o.pools.mu.Unlock()
	p, ok := o.pools.folders[key]
	if !ok || now.Sub(p.at) >= p.ttl {
		return folderProbe{}, false
	}
	return p, true
}

// ListRunnerFolders lists the folders in one directory of a connected
// runner, for the project folder picker. "" is the runner's home.
func (o *Orchestrator) ListRunnerFolders(ctx context.Context, runnerID, path string) (*runnerapi.FoldersResponse, error) {
	if _, err := o.st.GetRunner(ctx, runnerID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: runner %s", ErrNotFound, runnerID)
		}
		return nil, err
	}
	rc, err := o.runnerFor(runnerID)
	if err != nil {
		return nil, err
	}
	var resp runnerapi.FoldersResponse
	if err := rc.call(ctx, runnerapi.PathFolders, runnerapi.FoldersRequest{Path: path}, &resp); err != nil {
		var re *runnerapi.Error
		if errors.As(err, &re) && re.Status == 400 {
			return nil, fmt.Errorf("%w: %s", ErrInvalid, re.Message)
		}
		return nil, fmt.Errorf("%w: runner %s: %v", ErrUnavailable, o.runnerName(ctx, runnerID), err)
	}
	if resp.Entries == nil {
		resp.Entries = []runnerapi.Folder{}
	}
	return &resp, nil
}

// --- placing pooled tasks ---

// poolRunner is a connected runner with its stored labels.
type poolRunner struct {
	id     string
	labels []string
	conn   *runnerConn
}

// poolRunners lists the connected runners with their labels, by name.
func (o *Orchestrator) poolRunners(ctx context.Context) []poolRunner {
	recs, err := o.st.ListRunners(ctx)
	if err != nil {
		o.log.Warn("queue: list runners", "err", err)
		return nil
	}
	out := make([]poolRunner, 0, len(recs))
	for _, r := range recs {
		if rc := o.runnerConn(r.ID); rc != nil {
			out = append(out, poolRunner{id: r.ID, labels: r.Labels, conn: rc})
		}
	}
	return out
}

// poolChoice is a runner a pooled task may be placed on, with its folder
// there.
type poolChoice struct {
	runnerID string
	repo     string
	// extra marks a runner whose sign-in is out of plan usage, taken only
	// because the task's project may use extra usage.
	extra bool
}

// poolPass maps each pooled task a queue pass could place to its choices.
type poolPass map[string][]poolChoice

// poolOptions is what the runners of a task's pool offer it now: those it
// may go to, and, when none is left but some are out of plan usage or under
// memory pressure, the hold that explains it (and for a memory hold, the
// highest reading behind it).
type poolOptions struct {
	choices []poolChoice
	hold    *model.QueueHold
	gate    memoryGate
}

// poolChoicesFor finds the connected runners of a task's pool that have its
// agent and folder, and sets aside those whose sign-in is out of plan usage
// (unless the task's project may use extra usage) or that are under memory pressure (unless force). It asks the runners for
// usage, folders and pressure, so it never runs under o.mu.
func (o *Orchestrator) poolChoicesFor(ctx context.Context, t model.Task, runners []poolRunner, now time.Time, force bool, gates *memoryGates) poolOptions {
	var (
		out       poolOptions
		exhausted []*model.QueueHold
		pressured []string
	)
	mayUseExtra := !force && o.extraUsage(ctx)(t)
	sandboxed, err := o.projectSandboxed(ctx, t.ProjectID)
	if err != nil {
		o.log.Warn("queue: read a pooled task's project", "task", t.ID, "err", err)
		return out
	}
	for _, r := range runners {
		if !carriesLabels(r.labels, t.RunnerLabels) || !o.runnerHasAgentKind(r.conn, t.AgentKind) {
			continue
		}
		repo, ok := expandRunnerHome(t.RepoPath, r.conn.hello.Home)
		if !ok {
			continue
		}
		exists, _, err := o.runnerFolder(ctx, r.id, repo)
		if err != nil {
			o.log.Debug("queue: probe pool folder", "task", t.ID, "runner", r.id, "repo", repo, "err", err)
			continue
		}
		if !exists || sandboxed && o.cannotIsolate(ctx, r.conn) {
			continue
		}
		extra := false
		if !force {
			snap, ok := o.usageSnapshotFor(ctx, r.id)
			if a := assessUsage(t, snap, ok, now); a.hold != nil && mayUseExtra {
				extra = true
			} else if a.hold != nil {
				a.hold.Runner = r.id
				exhausted = append(exhausted, a.hold)
				continue
			}
			if g := gates.gate(ctx, r.id); g.over {
				pressured = append(pressured, r.id)
				if out.gate.threshold == 0 || g.avg10 > out.gate.avg10 {
					out.gate = g
				}
				continue
			}
		}
		out.choices = append(out.choices, poolChoice{runnerID: r.id, repo: repo, extra: extra})
	}
	if len(out.choices) == 0 {
		switch {
		case len(pressured) > 0:
			out.hold = o.poolMemoryHold(ctx, t, pressured, out.gate, now)
		case len(exhausted) > 0:
			out.hold = poolHold(exhausted, now)
		}
	}
	return out
}

// poolMemoryHold is the hold of a pooled task whose every available runner
// is under memory pressure. It names the runner when there is only one
// candidate, and the pool otherwise. Its message names only the machine(s)
// and threshold, so a reading that moves rewrites nothing.
func (o *Orchestrator) poolMemoryHold(ctx context.Context, t model.Task, pressured []string, g memoryGate, now time.Time) *model.QueueHold {
	kind, account := usageAccount(t)
	where := "every runner of the task's pool"
	h := &model.QueueHold{
		Reason: model.QueueHoldMemoryPressure,
		Kind:   kind, Account: account, Pool: true, Since: now.UTC(),
	}
	if len(pressured) == 1 {
		h.Runner = pressured[0]
		where = "runner " + o.runnerName(ctx, pressured[0])
	}
	h.Message = fmt.Sprintf("Memory pressure on %s is above %d%% "+
		"([queue] hold_above_memory_pressure); the task starts once it eases", where, g.threshold)
	return h
}

// poolHold is the hold of a pooled task whose every possible runner is out
// of plan usage: it lasts until the first of them resets. It names the
// runner when there is only one, and the window when it is the same on all.
func poolHold(exhausted []*model.QueueHold, now time.Time) *model.QueueHold {
	first := exhausted[0]
	h := &model.QueueHold{
		Reason:  model.QueueHoldUsageExhausted,
		Kind:    first.Kind,
		Account: first.Account,
		Pool:    true,
		Window:  first.Window,
		Since:   now.UTC(),
	}
	if len(exhausted) == 1 {
		h.Runner = first.Runner
	}
	for _, e := range exhausted {
		if e.Window != h.Window {
			h.Window = ""
		}
		if e.ResetsAt != nil && (h.ResetsAt == nil || e.ResetsAt.Before(*h.ResetsAt)) {
			at := *e.ResetsAt
			h.ResetsAt = &at
		}
	}
	return h
}

// placePooled is placePooledGated with a fresh set of memory readings for a
// caller that has no queue pass.
func (o *Orchestrator) placePooled(ctx context.Context, queued []model.Task, deps map[string]model.TaskStatus, held map[string]bool) (poolPass, map[string]bool) {
	return o.placePooledGated(ctx, queued, deps, held, o.memoryGatesFor(ctx, queued))
}

// placePooledGated finds the choices of every pooled task this pass could
// admit. A task whose every possible runner is out of plan usage or under
// memory pressure is held; one that has a choice again is released. Tasks
// that find no runner now (none connected, none has the folder or agent)
// simply wait, and their advisory says why (taskWarnings).
func (o *Orchestrator) placePooledGated(ctx context.Context, queued []model.Task, deps map[string]model.TaskStatus, held map[string]bool, gates *memoryGates) (poolPass, map[string]bool) {
	var pooled []model.Task
	o.mu.Lock()
	for _, t := range queued {
		if !unplaced(t) || !t.AutoStart || held[t.ID] {
			continue
		}
		if t.DependsOn != "" && deps[t.ID] != model.TaskDone {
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
		if o.pausedFor(t.ProjectID) != nil {
			continue
		}
		pooled = append(pooled, t)
	}
	o.mu.Unlock()
	if len(pooled) == 0 {
		return nil, held
	}
	if held == nil {
		held = make(map[string]bool)
	}
	runners := o.poolRunners(ctx)
	pass := make(poolPass, len(pooled))
	now := time.Now()
	for _, t := range pooled {
		if ctx.Err() != nil || o.isClosed() {
			return nil, held
		}
		usageHeld := t.QueueHold != nil && t.QueueHold.Reason == model.QueueHoldUsageExhausted
		memoryHeld := t.QueueHold != nil && t.QueueHold.Reason == model.QueueHoldMemoryPressure
		opts := o.poolChoicesFor(ctx, t, runners, now, false, gates)
		releaseMemory := func() {
			o.releaseQueueHoldIf(ctx, t.ID, func(prev *model.QueueHold) (string, bool) {
				return "memory_pressure_eased", prev.Reason == model.QueueHoldMemoryPressure
			})
		}
		switch {
		case len(opts.choices) > 0:
			pass[t.ID] = opts.choices
			if usageHeld {
				onlyExtra := !slices.ContainsFunc(opts.choices, func(c poolChoice) bool { return !c.extra })
				o.releaseQueueHold(ctx, t.ID, usageAssessment{known: true, extra: onlyExtra}, now)
			}
			if memoryHeld {
				releaseMemory()
			}
		case opts.hold != nil:
			held[t.ID] = true
			if opts.hold.Reason == model.QueueHoldMemoryPressure {
				o.recordQueueHoldWith(ctx, t, opts.hold, memoryHoldExtra(opts.gate))
			} else {
				o.recordQueueHold(ctx, t, opts.hold)
			}
		default:
			// No runner of its pool is left to be out of usage or under
			// pressure (gone, or without its folder): the advisory explains
			// the wait instead.
			if usageHeld {
				o.releaseQueueHold(ctx, t.ID, usageAssessment{}, now)
			}
			if memoryHeld {
				releaseMemory()
			}
		}
	}
	return pass, held
}

// pickRunner chooses among a task's choices the runner with the most free
// slots that still has room for it, by the slots counted so far in this
// pass (a tie goes to the one with fewer tasks, then the first listed). One
// that would spend extra usage is taken only when no other has room.
func pickRunner(choices []poolChoice, slots slotsByMachine, limits machineLimitsMap, maxPerRepo int) (poolChoice, bool) {
	var (
		best     poolChoice
		bestFree = math.MinInt
		bestUsed int
		found    bool
	)
	for _, c := range choices {
		m := slots.of(c.runnerID)
		limit := limits.of(c.runnerID)
		if limit > 0 && m.used >= limit {
			continue
		}
		if maxPerRepo > 0 && m.byRepo[c.repo] >= maxPerRepo {
			continue
		}
		free := math.MaxInt32 - m.used
		if limit > 0 {
			free = limit - m.used
		}
		better := free > bestFree || (free == bestFree && m.used < bestUsed)
		if c.extra != best.extra {
			better = best.extra
		}
		if !found || better {
			best, bestFree, bestUsed, found = c, free, m.used, true
		}
	}
	return best, found
}

// placeAdmitted records the runner the queue placed a pooled task on before
// it starts there. A task an earlier pass placed on the same runner is
// fine; one placed elsewhere, edited or no longer queued is a conflict and
// does not start.
func (o *Orchestrator) placeAdmitted(ctx context.Context, task model.Task) error {
	if o.runnerConn(task.RunnerID) == nil {
		return o.runnerOfflineError(task.RunnerID)
	}
	err := o.st.PlaceTask(ctx, task.ID, task.RunnerID, task.RepoPath)
	if err == nil {
		o.recordPlacement(ctx, task)
		return nil
	}
	if !errors.Is(err, store.ErrAlreadyPlaced) {
		return err
	}
	cur, gerr := o.st.GetTask(ctx, task.ID)
	if gerr != nil {
		return gerr
	}
	if cur.RunnerID == task.RunnerID && cur.RepoPath == task.RepoPath {
		return nil
	}
	return conflict("task %s was placed or changed while the queue placed it", task.ID)
}

// recordPlacement writes the placement to the timeline and tells the panel.
func (o *Orchestrator) recordPlacement(ctx context.Context, task model.Task) {
	o.timeline(ctx, task.ID, "", eventRunnerPlaced, map[string]any{
		"runner": task.RunnerID, "runner_name": o.runnerName(ctx, task.RunnerID),
		"labels": nonNilLabels(task.RunnerLabels), "repo": task.RepoPath,
	})
	o.publish(events.TaskUpdated, task.ID, "", 0)
	o.bus.Publish(events.Event{Type: events.RunnerUpdated})
}

func nonNilLabels(labels []string) []string {
	if labels == nil {
		return []string{}
	}
	return labels
}

// placeForStart places a pooled task a person starts by hand: on the runner
// of its pool with the most free slots among those that can take it now.
// force passes over plan usage, as it does for a task with one machine.
// Memory pressure never keeps a person's start waiting.
func (o *Orchestrator) placeForStart(ctx context.Context, t model.Task, force bool) (*model.Task, error) {
	runners := o.poolRunners(ctx)
	opts := o.poolChoicesFor(ctx, t, runners, time.Now(), force, &memoryGates{})
	if len(opts.choices) == 0 {
		if opts.hold != nil {
			if t.AutoStart {
				o.recordQueueHold(ctx, t, opts.hold)
			}
			return nil, &UsageExhaustedError{Message: o.holdMessageFor(ctx, opts.hold), Hold: *opts.hold}
		}
		return nil, &RunnerOfflineError{Message: fmt.Sprintf(
			"no connected runner can take the task: it needs %s with %s and the folder %s",
			poolWords(t.RunnerLabels), t.AgentKind, t.RepoPath)}
	}
	limits := o.machineLimits(ctx)
	o.mu.Lock()
	slots, err := o.machineSlotsLocked(ctx, t.ID)
	o.mu.Unlock()
	if err != nil {
		return nil, err
	}
	choice, ok := pickRunner(opts.choices, slots, limits, o.conf().Queue.MaxPerRepo)
	if !ok {
		return nil, &QueueFullError{Message: "every runner of the task's pool is at its limit of tasks at once"}
	}
	if err := o.st.PlaceTask(ctx, t.ID, choice.runnerID, choice.repo); err != nil {
		if errors.Is(err, store.ErrAlreadyPlaced) {
			return nil, conflict("task %s was placed or changed meanwhile; try again", t.ID)
		}
		return nil, err
	}
	t.RunnerID, t.RepoPath = choice.runnerID, choice.repo
	o.recordPlacement(ctx, t)
	return &t, nil
}

// poolWarning says why a queued pooled task is not placed when its pool
// cannot take it at all now: no runner of it is connected, or none that is
// has its agent and folder (by the folders the queue has already asked
// about, so it never waits on a runner). Waiting for a free slot is normal
// queueing and says nothing.
func (o *Orchestrator) poolWarning(ctx context.Context, t model.Task) (i18n.Message, i18n.Args, bool) {
	labels := strings.Join(t.RunnerLabels, ", ")
	connected, fits, open := 0, 0, 0
	now := time.Now()
	sandboxed, _ := o.projectSandboxed(ctx, t.ProjectID)
	for _, r := range o.poolRunners(ctx) {
		if !carriesLabels(r.labels, t.RunnerLabels) {
			continue
		}
		connected++
		if !o.runnerHasAgentKind(r.conn, t.AgentKind) {
			continue
		}
		repo, ok := expandRunnerHome(t.RepoPath, r.conn.hello.Home)
		if !ok {
			continue
		}
		if p, cached := o.cachedRunnerFolder(r.id+"\x00"+repo, now); cached && !p.exists {
			continue
		}
		if sandboxed {
			if v := o.runnerSandboxView(r.conn); v != nil && v.Problem != "" {
				open++
				continue
			}
		}
		fits++
	}
	switch {
	case connected == 0 && labels == "":
		return msgWarnPoolOffline, nil, true
	case connected == 0:
		return msgWarnPoolOfflineLabels, i18n.Args{"labels": labels}, true
	case fits > 0:
		return i18n.Message{}, nil, false
	case open > 0:
		return msgWarnPoolNoSandbox, nil, true
	case labels == "":
		return msgWarnPoolNoFit, i18n.Args{"agent": t.AgentKind, "path": t.RepoPath}, true
	default:
		return msgWarnPoolNoFitLabels, i18n.Args{"labels": labels, "agent": t.AgentKind, "path": t.RepoPath}, true
	}
}
