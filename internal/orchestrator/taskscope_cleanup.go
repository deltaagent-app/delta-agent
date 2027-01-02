package orchestrator

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// A run's wrapper folder, <data dir>/task-scope/<task>/bin (prepareTaskScope,
// and the container wrapper beside it), belongs to its task and holds no
// state of its own: every run writes it afresh. Beside it, acp holds the logs
// of a custom agent's ACP sessions (acpLogDir). All of it goes with the task:
// DELETE /api/tasks/{id}, retention and a deleted sample project
// remove it once the task's rows are gone, and sweepTaskScopeDirs removes
// any a deletion left behind. It also holds a mark per run's scope
// (scopeMark): while the task still has a scope on the machine, the folder
// waits there until the leftover sweep has ended what is in it.
//
// A task's own home, <data dir>/task-homes/<task> (internal/taskhome), lives
// as long as the task and goes the same way. It does hold state, the agent's
// conversation among it, so nothing else removes it.
//
// A run on a remote runner has both in the runner's data directory.
// A deletion removes it there too while the runner is connected;
// a runner that was away is swept once it connects again, and every
// connected runner with the daily sweep.

// taskScopeRootName is the folder under the data directory that holds each
// task's wrapper folder.
const taskScopeRootName = "task-scope"

// taskFolderRoots are the folders under the data directory that hold a folder
// per task, named for its id.
var taskFolderRoots = []string{taskScopeRootName, taskhome.RootName}

// removeTaskScopeDir removes the folders of a deleted task on this machine.
// Best effort: the sweep removes one left behind.
func (o *Orchestrator) removeTaskScopeDir(taskID string) {
	data := strings.TrimSpace(o.conf().Storage.DataDir)
	name := fsSafe(taskID)
	if data == "" || name != taskID {
		// Another id could map to the same folder name.
		return
	}
	if o.tasksWithScope(context.Background(), o.localHost())[unitSafe(taskID)] {
		return
	}
	for _, root := range taskFolderRoots {
		if err := homefs.RemoveAll(filepath.Join(data, root, name)); err != nil {
			o.log.Warn("remove a deleted task's folder", "task", taskID, "folder", root, "err", err)
		}
	}
}

// scopeRunners is the runners a task's wrapper folders may be on: the
// task's own and each its runs went on (a task moved between machines left
// one on each), every id once.
func scopeRunners(task model.Task, runs []model.Run) []string {
	var out []string
	seen := make(map[string]bool)
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	add(task.RunnerID)
	for _, r := range runs {
		add(r.RunnerID)
	}
	return out
}

// removeRunnerTaskScopeDirs removes the wrapper folder of a deleted task on
// each of runners that is connected; one that is away keeps it until it
// connects again and is swept. Each removal is bounded by runnerCallTimeout.
// A runner whose removal fails is added to failed, when failed is not nil,
// and not asked again: a retention pass over many tasks would otherwise wait
// out every call on a runner that does not answer.
func (o *Orchestrator) removeRunnerTaskScopeDirs(ctx context.Context, taskID string, runners []string, failed map[string]bool) {
	name := fsSafe(taskID)
	if name != taskID {
		// Another id could map to the same folder name.
		return
	}
	for _, id := range runners {
		if ctx.Err() != nil {
			return
		}
		if failed[id] {
			continue
		}
		rc := o.runnerConn(id)
		if rc == nil || rc.facts == nil {
			// Away, or an older runner without the machine operations,
			// which never had a wrapper written.
			continue
		}
		h := &host{o: o, rc: rc}
		data := strings.TrimSpace(h.dataDir())
		if data == "" || o.tasksWithScope(ctx, h)[unitSafe(taskID)] {
			continue
		}
		for _, root := range taskFolderRoots {
			if err := h.remove(ctx, filepath.Join(data, root, name), true); err != nil {
				if failed != nil {
					failed[id] = true
				}
				o.log.Warn("remove a deleted task's folder on its runner", "task", taskID, "runner", id, "folder", root, "err", err)
				break
			}
		}
	}
}

// sweepTaskScopeDirs removes the wrapper folders and homes that no task owns on this
// machine and on every connected runner: those of tasks deleted before
// deletion removed them, while their runner was away, or whose removal
// failed. On a machine whose runs get cgroups of Delta Agent's own it also
// removes the empty ones of ended runs and checks (sweepTaskCgroupsOn).
func (o *Orchestrator) sweepTaskScopeDirs(ctx context.Context) {
	o.sweepLocalTaskScopeDirs(ctx)
	o.sweepTaskCgroupsOn(ctx, o.localHost())
	for _, rc := range o.connectedRunners() {
		if ctx.Err() != nil {
			return
		}
		if rc.facts != nil {
			h := &host{o: o, rc: rc}
			o.sweepRunnerTaskScopeDirs(ctx, h)
			o.sweepTaskCgroupsOn(ctx, h)
		}
	}
}

// sweepConnectedRunnerTaskScope sweeps a runner's wrapper folders once it
// has connected: its tasks may have been deleted while it was away, and the
// boot sweep ran before it connected. It ends with the connection.
func (o *Orchestrator) sweepConnectedRunnerTaskScope(rc *runnerConn) {
	if rc.facts == nil {
		return
	}
	o.sweepRunnerTaskScopeDirs(rc.ctx, &host{o: o, rc: rc})
}

// sweepLocalTaskScopeDirs is sweepTaskScopeDirs on this machine.
func (o *Orchestrator) sweepLocalTaskScopeDirs(ctx context.Context) {
	data := strings.TrimSpace(o.conf().Storage.DataDir)
	if data == "" || o.st == nil {
		return
	}
	for _, root := range taskFolderRoots {
		o.sweepLocalTaskFolders(ctx, filepath.Join(data, root))
	}
}

// sweepLocalTaskFolders removes the folders of deleted tasks in root.
func (o *Orchestrator) sweepLocalTaskFolders(ctx context.Context, root string) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		// No run has written one yet.
		return
	}
	if err != nil {
		o.log.Warn("list the tasks' folders", "folder", root, "err", err)
		return
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	stale := o.unownedScopeDirs(ctx, o.localHost(), names)
	removed := 0
	for _, name := range stale {
		if ctx.Err() != nil {
			break
		}
		if err := homefs.RemoveAll(filepath.Join(root, name)); err != nil {
			o.log.Warn("remove a deleted task's folder", "folder", filepath.Join(root, name), "err", err)
			continue
		}
		removed++
	}
	if removed > 0 {
		o.log.Info("removed the folders of deleted tasks", "folder", root, "count", removed)
	}
}

// sweepRunnerTaskScopeDirs is sweepTaskScopeDirs on runner h. The runner
// lists at most runnerapi.MaxListEntries folders, in name order; a sweep
// removes the stale ones among them. The first removal that fails ends the
// sweep, which the next one picks up again.
func (o *Orchestrator) sweepRunnerTaskScopeDirs(ctx context.Context, h *host) {
	data := strings.TrimSpace(h.dataDir())
	if data == "" || o.st == nil {
		return
	}
	for _, root := range taskFolderRoots {
		o.sweepRunnerTaskFolders(ctx, h, filepath.Join(data, root))
	}
}

// sweepRunnerTaskFolders removes the folders of deleted tasks in root on the
// runner h.
func (o *Orchestrator) sweepRunnerTaskFolders(ctx context.Context, h *host, root string) {
	entries, err := h.readDir(ctx, root)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) && ctx.Err() == nil {
			o.log.Debug("list the tasks' folders on a runner", "runner", h.runnerID(), "folder", root, "err", err)
		}
		return
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.dir {
			names = append(names, e.name)
		}
	}
	stale := o.unownedScopeDirs(ctx, h, names)
	removed := 0
	for _, name := range stale {
		if ctx.Err() != nil {
			break
		}
		if err := h.remove(ctx, filepath.Join(root, name), true); err != nil {
			if ctx.Err() == nil {
				o.log.Warn("remove a deleted task's folder on a runner", "runner", h.runnerID(), "folder", filepath.Join(root, name), "err", err)
			}
			break
		}
		removed++
	}
	if removed > 0 {
		o.log.Info("removed the folders of deleted tasks on a runner", "runner", h.runnerID(), "folder", root, "count", removed)
	}
}

// unownedScopeDirs returns the folder names among names, on the machine h,
// that no task owns and no scope needs (tasksWithScope).
// The caller lists the folders before this reads the task ids, and a folder
// is only written for a task whose row exists, so a task created meanwhile
// is never taken for a deleted one; task ids are never reused. A folder
// stays while any task's id maps to its name (fsSafe), whether or not the
// name is that id, and a name fsSafe would change is no task's folder at
// all.
func (o *Orchestrator) unownedScopeDirs(ctx context.Context, h *host, names []string) []string {
	if len(names) == 0 {
		return nil
	}
	ids, err := o.st.TaskIDs(ctx)
	if err != nil {
		if ctx.Err() == nil {
			o.log.Warn("task scope: list the tasks for the wrapper folder sweep", "runner", h.runnerID(), "err", err)
		}
		return nil
	}
	owned := make(map[string]bool, len(ids))
	for _, id := range ids {
		owned[fsSafe(id)] = true
	}
	var stale []string
	for _, name := range names {
		if fsSafe(name) == name && !owned[name] {
			stale = append(stale, name)
		}
	}
	if len(stale) == 0 {
		return nil
	}
	scoped := o.tasksWithScope(ctx, h)
	return slices.DeleteFunc(stale, func(name string) bool { return scoped[unitSafe(name)] })
}
