package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/sandbox"
)

// An MCP program in bubblewrap has the memory limit that one in a container
// has: [task_scope] memory_max and memory_swap_max, for the program and all it
// starts together. It runs in a systemd scope of its own, or in a cgroup of
// Delta Agent's own where there is no systemd user manager (taskBoundOn). Two
// things differ from a task's scope:
//
//   - No memory_high. It slows a process down for minutes before the limit is
//     reached, and the agent's call would wait all that time.
//   - At the limit everything in the scope ends (memory.oom.group). A task's
//     agent goes on without the child it lost; a program that lost a process
//     may never answer again.
//
// Where neither is there, the program does not start: a limit for each process
// (setrlimit) does not hold what several use together. With [task_scope]
// enabled = false a person chose to have no limits, in containers too.
//
// bubblewrap ends with the server (--die-with-parent). What is left in a scope
// all the same is ended by the sweep, which only looks at the scopes that this
// data directory has a mark of.

// toolScopePrefix starts the name of each program's scope.
const toolScopePrefix = "delta-agent-mcp-"

var toolScopeRE = regexp.MustCompile(`^` + toolScopePrefix + `[0-9a-f]{16}\.scope$`)

// whyNoToolLimit is why a program does not start on this machine.
const whyNoToolLimit = "it is a program, and this server has no way to limit its memory: there is no systemd user manager, " +
	"and no cgroup that Delta Agent may write"

// toolEndTimeout bounds ending what a program left.
const toolEndTimeout = 10 * time.Second

// toolLimit is the scope of one program.
type toolLimit struct {
	o    *Orchestrator
	unit string
	// max is the limit as the configuration has it.
	max string
	// before is the command line that starts the launcher in the scope, and env
	// what that needs, nil when the launcher moves there itself.
	before, env []string
	// own is the folder of a cgroup that Delta Agent made, "" for a scope.
	own string

	cancel  context.CancelFunc
	watched chan struct{}
	mu      sync.Mutex
	// at is the scope's cgroup, below the cgroup v2 mount, once the launcher
	// said that it is in it.
	at   string
	seen agentproc.OOMEvents
}

// toolBound is what bounds the memory of programs here. limited is false when
// [task_scope] is off.
func (o *Orchestrator) toolBound(ctx context.Context) (bound taskBound, limited bool, err error) {
	if !o.conf().TaskScope.TaskScopeEnabled() {
		return taskBound{}, false, nil
	}
	bound = o.taskBoundOn(ctx, o.localHost(), "")
	if bound.kind != boundSystemd && bound.kind != boundCgroup {
		return taskBound{}, true, errors.New(whyNoToolLimit)
	}
	return bound, true, nil
}

// prepareToolLimit makes the scope of the program with the gateway key, or
// returns nil when a person switched limits off. The caller ends it.
func (o *Orchestrator) prepareToolLimit(ctx context.Context, c model.Connection, key string) (*toolLimit, error) {
	bound, limited, err := o.toolBound(ctx)
	if err != nil || !limited {
		return nil, err
	}
	if bound.kind == boundSystemd {
		for name := range c.Env {
			if scopeEnvRefused(name) {
				return nil, fmt.Errorf("its variable %s cannot be set for a program in a sandbox", name)
			}
		}
	}
	ts := o.conf().TaskScope
	l := &toolLimit{o: o, unit: toolScopePrefix + strings.TrimPrefix(key, toolGatewayPrefix) + ".scope", max: ts.MemoryMax,
		cancel: func() {}, watched: make(chan struct{})}
	close(l.watched) // until watch
	o.tools.scope(l.unit, true)
	mark := o.toolScopeMark(l.unit)
	if err := errors.Join(os.MkdirAll(o.toolScopeMarks(), 0o700), os.WriteFile(mark, []byte(mark+"\n"), 0o600)); err != nil {
		l.end()
		return nil, fmt.Errorf("write the mark of its scope: %w", err)
	}
	if bound.kind == boundCgroup {
		l.own = path.Join(bound.cgroupDir, l.unit)
		l.at = path.Join(bound.nested, l.unit)
		if err := makeToolCgroup(l.own, ts); err != nil {
			l.end()
			return nil, fmt.Errorf("limit its memory: %w", err)
		}
		return l, nil
	}
	h := o.localHost()
	o.applySliceLimitAt(ctx, h, "")
	support := systemdRunSupportOn(ctx, h, bound.systemdRun)
	l.before = []string{bound.systemdRun, "--user", "--scope", "--quiet", "--collect"}
	if support.noExpand {
		l.before = append(l.before, "--expand-environment=no")
	}
	// Without a description systemd would record the command line.
	l.before = append(l.before, "--slice", ts.Slice, "--unit", l.unit, "--description", "Delta Agent MCP program of connection "+unitSafe(c.ID),
		"-p", "MemoryMax="+ts.MemoryMax)
	if ts.MemorySwapMax != "" {
		l.before = append(l.before, "-p", "MemorySwapMax="+ts.MemorySwapMax)
	}
	if support.oomPolicy {
		l.before = append(l.before, "-p", "OOMPolicy=kill")
	}
	l.before = append(l.before, "--")
	l.env = []string{checkScopeRuntimeVar + "=" + os.Getenv(checkScopeRuntimeVar)}
	return l, nil
}

// scopeEnvRefused reports whether a variable would steer systemd-run, which has
// the program's variables in its environment.
func scopeEnvRefused(name string) bool {
	upper := strings.ToUpper(name)
	for _, prefix := range []string{"SYSTEMD_", "GCONV_", "GLIBC_", "LOCPATH"} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

// makeToolCgroup makes the cgroup dir with ts's hard limits.
func makeToolCgroup(dir string, ts config.TaskScopeConfig) error {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	ts.MemoryHigh = ""
	for _, l := range taskCgroupLimits(ts) {
		f, err := os.OpenFile(filepath.Join(dir, l[0]), os.O_WRONLY, 0)
		if errors.Is(err, os.ErrNotExist) && l[0] == "memory.swap.max" {
			continue // swap accounting is off
		}
		if err != nil {
			return err
		}
		_, err = f.WriteString(l[1])
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	return nil
}

// box is what the launcher checks.
func (l *toolLimit) box() *sandbox.Limit {
	if l == nil {
		return nil
	}
	return &sandbox.Limit{Unit: l.unit, Join: l.own, OOMScoreAdjust: l.o.conf().TaskScope.OOMScoreAdjust}
}

// watch follows the scope from the launcher's report on.
func (l *toolLimit) watch(report io.ReadCloser) {
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel, l.watched = cancel, make(chan struct{})
	go func() {
		defer close(l.watched)
		raw, _ := io.ReadAll(io.LimitReader(report, 4096))
		_ = report.Close()
		at, ok := strings.CutPrefix(string(bytes.TrimSpace(raw)), "0::")
		if !ok || path.Base(at) != l.unit {
			return
		}
		l.mu.Lock()
		l.at = at
		l.mu.Unlock()
		if err := agentproc.WatchOOM(ctx, agentCgroupRoot, l.unit, at, func(e agentproc.OOMEvents) {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.seen = e
		}); err != nil {
			l.o.log.Debug("mcp program: watch its memory", "scope", l.unit, "err", err)
		}
	}()
}

// why is the reason that the kernel ended the program, nil when it did not.
// exit is how the program ended, and told whether Delta Agent had signalled it.
func (l *toolLimit) why(exit error, told bool) error {
	if l == nil {
		return nil // limits are off
	}
	l.cancel()
	<-l.watched
	l.mu.Lock()
	defer l.mu.Unlock()
	var status *exec.ExitError
	switch {
	case l.seen.Limit > 0 && l.seen.Kills > 0:
		return overToolLimit(l.max)
	case l.seen.Kills > 0:
		return machineOutOfMemory()
	case !told && errors.As(exit, &status) && status.String() == "signal: killed":
		// The scope was gone before its counts were read.
		return likelyOverToolLimit(l.max)
	}
	return nil
}

// containerToolWhy is why for a program in the container name, which has ended
// and is still there. limit is its memory limit, "" for none. The engine does
// not tell the limit from a machine without memory.
func (o *Orchestrator) containerToolWhy(rt container.Runtime, name, limit string, exit error, told bool) error {
	killed, err := container.OOMKilled(context.Background(), rt, name)
	if err != nil {
		o.log.Debug("mcp program: read how its container ended", "container", name, "err", err)
	}
	var status *exec.ExitError
	switch {
	case killed && limit != "":
		return overToolLimit(limit)
	case killed:
		return machineOutOfMemory()
	case limit != "" && !told && (err != nil || rt.Name == container.Podman) && errors.As(exit, &status) && status.ExitCode() == 128+9:
		// Podman did not see it in time.
		return likelyOverToolLimit(limit)
	}
	return nil
}

// toolOOM is why the kernel ended a program.
type toolOOM struct{ text string }

func (e *toolOOM) Error() string { return e.text }

func overToolLimit(limit string) *toolOOM {
	return &toolOOM{"its program was stopped because it used more memory than " + toolLimitWords(limit)}
}

func likelyOverToolLimit(limit string) *toolOOM {
	return &toolOOM{"the system stopped its program, most likely because it used more memory than " + toolLimitWords(limit)}
}

func machineOutOfMemory() *toolOOM {
	return &toolOOM{"the system stopped its program because this machine ran out of memory"}
}

func toolLimitWords(limit string) string {
	return fmt.Sprintf("its limit of %s ([task_scope] memory_max)", limit)
}

// A program that fails starts again with the next call, but not
// in a tight loop: from the second failure in a row on it has to wait, longer
// each time. One that ran for toolHoldForget before it failed starts anew.
var toolHolds = []time.Duration{0, 10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}

const toolHoldForget = 10 * time.Minute

// toolHold is how often the program of a run's connection failed in a row.
type toolHold struct {
	conn  model.Connection
	fails int
	until time.Time
}

// heldLocked is an error while the program of key has to wait. The caller holds
// g.mu.
func (g *toolGateways) heldLocked(key linkKey, c model.Connection, now time.Time) error {
	h := g.holds[key]
	if h == nil {
		return nil
	}
	if !sameConnection(h.conn, c) {
		delete(g.holds, key)
		return nil
	}
	if wait := h.until.Sub(now); wait > 0 {
		return fmt.Errorf("its program failed %d times in a row, so Delta Agent waits before it starts it again; try again in %s",
			h.fails, max(wait.Round(time.Second), time.Second))
	}
	return nil
}

// failedProgramLocked counts a failure of l's program and is when the next call
// may start it. The caller holds o.tools.mu.
func (o *Orchestrator) failedProgramLocked(key linkKey, l *toolLink, now time.Time) time.Duration {
	g := &o.tools
	if g.closed {
		return 0
	}
	h := g.holds[key]
	if h == nil || !sameConnection(h.conn, l.conn) || now.Sub(l.program.started) >= toolHoldForget {
		h = &toolHold{conn: l.conn}
		if g.holds == nil {
			g.holds = map[linkKey]*toolHold{}
		}
		g.holds[key] = h
	}
	wait := toolHolds[min(h.fails, len(toolHolds)-1)]
	h.fails, h.until = h.fails+1, now.Add(wait)
	o.sweepToolsLocked()
	return wait
}

// toolStopped is the error of a call whose program the kernel ended, with when
// it runs again.
type toolStopped struct {
	*toolOOM
	wait time.Duration
}

func (e *toolStopped) Error() string {
	if e.wait > 0 {
		return fmt.Sprintf("%s; it has failed before, so it can start again in %s", e.text, e.wait)
	}
	return e.text + "; the next call starts it again"
}

func (e *toolStopped) Unwrap() error { return e.toolOOM }

// end ends what the program left in its scope, and forgets the scope. What it
// cannot end is left to the sweep.
func (l *toolLimit) end() {
	l.cancel()
	<-l.watched
	defer l.o.tools.scope(l.unit, false)
	l.mu.Lock()
	at := l.at
	l.mu.Unlock()
	if at != "" {
		ctx, cancel := context.WithTimeout(context.Background(), toolEndTimeout)
		defer cancel()
		end, err := agentproc.EndScope(ctx, agentProcRoot, agentCgroupRoot, l.unit, at, []int{os.Getpid()})
		if err != nil || len(end.Left) > 0 {
			l.o.log.Warn("mcp program: processes are left in its scope", "scope", l.unit, "left", len(end.Left), "err", err)
			return
		}
	}
	if l.own != "" {
		removeToolCgroup(l.own)
	}
	_ = os.Remove(l.o.toolScopeMark(l.unit))
}

// removeToolCgroup removes an empty cgroup. A process that ended holds it until
// it is reaped.
func removeToolCgroup(dir string) {
	for range 50 {
		if err := os.Remove(dir); err == nil || errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// toolScopeMark is the file that says that a program's scope was started from
// this data directory. It holds its own path, so a copy of the directory owns
// none.
func (o *Orchestrator) toolScopeMark(unit string) string {
	return filepath.Join(o.toolScopeMarks(), unit)
}

func (o *Orchestrator) toolScopeMarks() string { return filepath.Join(o.sandboxDir(), "scopes") }

// scope notes that a program of this process has the scope unit, or no longer.
func (g *toolGateways) scope(unit string, live bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !live {
		delete(g.scopes, unit)
		return
	}
	if g.scopes == nil {
		g.scopes = map[string]bool{}
	}
	g.scopes[unit] = true
}

// sweepToolScopes ends what programs of an earlier server left in their scopes.
func (o *Orchestrator) sweepToolScopes(ctx context.Context, now time.Time) {
	if strings.TrimSpace(o.conf().Storage.DataDir) == "" {
		return
	}
	marks, err := os.ReadDir(o.toolScopeMarks())
	if err != nil {
		return // no program has had a scope yet
	}
	for _, e := range marks {
		unit := e.Name()
		if ctx.Err() != nil {
			return
		}
		if !toolScopeRE.MatchString(unit) {
			continue
		}
		o.tools.mu.Lock()
		live := o.tools.scopes[unit]
		o.tools.mu.Unlock()
		mark := o.toolScopeMark(unit)
		if said, err := readBoundedRegular(mark, maxScopeMark); live || err != nil || strings.TrimSpace(string(said)) != mark {
			continue
		}
		folder := o.scopeFolderOn(ctx, o.localHost(), now)
		if folder == "" {
			return
		}
		end, why, err := o.endScopeOn(ctx, o.localHost(), unit, path.Join(folder, unit))
		if err != nil || len(end.Left) > 0 {
			o.log.Debug("leftovers: end a program's scope", "scope", unit, "left", len(end.Left), "why", why, "err", err)
			continue
		}
		if len(end.Processes) > 0 {
			o.log.Info("leftovers: ended an MCP program of an earlier server", "scope", unit, "processes", len(end.Processes))
		}
		_ = os.Remove(mark)
	}
}
