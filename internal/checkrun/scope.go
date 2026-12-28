package checkrun

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A check in a transient systemd scope (Process.ScopeUnit) is stopped
// through its cgroup. The scope's first process reports its cgroup on fd 3
// (/proc/self/cgroup), and when a timeout or a cancel comes to SIGKILL, 1 is
// written to that cgroup's cgroup.kill (cgroup v2, Linux 5.14+). The kernel
// kills every process in it, whatever its uid, process group or session,
// and a process cannot leave a cgroup its user does not own: the agent
// user's processes are reached without sudo, and so is a process that left
// both the check's process tree and its group (setsid). After a normal exit
// the same write kills what the check left behind. The process-group or
// AgentStop kill stays as the fallback when the cgroup is unknown, has no
// cgroup.kill or refuses the write.

const (
	// DefaultCgroupRoot is the cgroup v2 mount.
	DefaultCgroupRoot = "/sys/fs/cgroup"
	// ScopeReportWait bounds how long a check that exited is waited on for
	// its scope's report before what it left is killed. The report is
	// written before the check's own command starts, so it is normally in.
	ScopeReportWait = time.Second
	// ScopeRemoveWait bounds how long a check's own cgroup is waited on to
	// empty after its cgroup.kill before it is removed (Process.ScopeRemove).
	ScopeRemoveWait = 2 * time.Second
)

// scopeWatch is the scope of one started check: the cgroup its first
// process reported on fd 3.
type scopeWatch struct {
	unit string
	// done is closed once the report is read (or cannot be); kill is set
	// before that.
	done chan struct{}
	// kill is the scope's cgroup.kill, "" when the report did not name the
	// check's own unit or the cgroup has no cgroup.kill.
	kill string
}

// watchScope reads the report from r until the scope's first process closes
// fd 3 (it execs the check's command) or the process ends. The caller
// closes r once the check is over, which also ends a read that is still
// waiting. root is the cgroup v2 mount ("" for DefaultCgroupRoot).
func watchScope(unit string, r io.Reader, root string) *scopeWatch {
	if root == "" {
		root = DefaultCgroupRoot
	}
	w := &scopeWatch{unit: unit, done: make(chan struct{})}
	go func() {
		defer close(w.done)
		b, _ := io.ReadAll(io.LimitReader(r, 64<<10))
		w.kill = scopeCgroupKill(string(b), unit, root)
	}()
	return w
}

// scopeCgroupKill is the cgroup.kill under root of the cgroup v2 path in
// report (a /proc/<pid>/cgroup), or "" unless that path ends in unit and
// its cgroup.kill exists. Checking the unit keeps a stop from ever killing
// the cgroup the caller runs in, should the report come from outside the
// scope.
func scopeCgroupKill(report, unit, root string) string {
	for _, line := range strings.Split(report, "\n") {
		path, ok := strings.CutPrefix(line, "0::")
		if !ok {
			continue
		}
		path = filepath.Clean("/" + path)
		if filepath.Base(path) != unit {
			return ""
		}
		kill := filepath.Join(root, path, "cgroup.kill")
		if info, err := os.Stat(kill); err != nil || !info.Mode().IsRegular() {
			return ""
		}
		return kill
	}
	return ""
}

// reported waits up to d for the report.
func (w *scopeWatch) reported(d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-w.done:
	case <-t.C:
	}
}

// killAll writes 1 to the scope's cgroup.kill: SIGKILL to every process in
// it. handled reports that nothing is left in the scope: the write was
// taken, or the cgroup is gone, which it only is once empty. It is false,
// with nothing done, while the cgroup is not known yet or has no
// cgroup.kill, and false with the error when the write fails; the caller
// then stops the check the old way.
func (w *scopeWatch) killAll() (handled bool, err error) {
	select {
	case <-w.done:
	default:
		return false, nil
	}
	if w.kill == "" {
		return false, nil
	}
	f, err := os.OpenFile(w.kill, os.O_WRONLY, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return true, nil
		}
		return false, fmt.Errorf("kill scope %s: %w", w.unit, err)
	}
	_, err = f.Write([]byte("1"))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return false, fmt.Errorf("kill scope %s: %w", w.unit, err)
	}
	return true, nil
}

// remove removes the scope's cgroup once it is empty, waiting up to d for
// the processes its cgroup.kill ended to go: the kernel refuses to remove a
// cgroup that holds one. Best effort: a cgroup left behind holds nothing,
// and the server's sweep removes it later.
func (w *scopeWatch) remove(d time.Duration) {
	select {
	case <-w.done:
	default:
		return
	}
	if w.kill == "" {
		return
	}
	dir := filepath.Dir(w.kill)
	deadline := time.Now().Add(d)
	for {
		b, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		if err == nil && strings.TrimSpace(string(b)) == "" {
			break
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = removeCgroup(dir)
}

// removeCgroup removes an empty cgroup: rmdir, which cgroup v2 allows while
// its interface files are there. A test records the call instead.
var removeCgroup = os.Remove
