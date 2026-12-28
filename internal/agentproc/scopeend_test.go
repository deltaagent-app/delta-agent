package agentproc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// scopeKernel plays the kernel and the processes of one scope in the tree:
// a process in polite leaves on SIGTERM, and cgroup.kill empties the scope
// unless stuck.
type scopeKernel struct {
	*procTree
	polite []int
	stuck  bool
	termed []int
}

// newScopeKernel makes the scope with pids in it.
func newScopeKernel(t *testing.T, pids ...int) *scopeKernel {
	k := &scopeKernel{procTree: newProcTree(t, 0)}
	k.memory(treeScope, "5690831667", "max", "max", "0", "")
	for _, pid := range pids {
		k.in(treeScope, pid, fmt.Sprintf("prog%d", pid))
	}
	k.write(filepath.Join(k.dir(), "cgroup.kill"), "")

	old, oldGrace, oldWait := terminate, scopeTermGrace, scopeKillWait
	t.Cleanup(func() { terminate, scopeTermGrace, scopeKillWait = old, oldGrace, oldWait })
	scopeTermGrace, scopeKillWait = 150*time.Millisecond, 500*time.Millisecond
	// The pids are made up: never signal the process that has one here.
	terminate = func(pid int, still func() bool) {
		if !still() {
			return
		}
		k.termed = append(k.termed, pid)
		if slices.Contains(k.polite, pid) {
			k.procs(treeScope, slices.DeleteFunc(scopePIDs(k.dir()), func(p int) bool { return p == pid })...)
		}
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	t.Cleanup(func() { close(stop); <-done })
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
			if k.killed() && !k.stuck {
				_ = filepath.WalkDir(k.dir(), func(path string, _ os.DirEntry, _ error) error {
					if filepath.Base(path) == "cgroup.procs" {
						_ = os.WriteFile(path, nil, 0o644)
					}
					return nil
				})
			}
		}
	}()
	return k
}

func (k *scopeKernel) dir() string { return filepath.Join(k.cgroot, filepath.FromSlash(treeScope)) }

func (k *scopeKernel) procs(cg string, pids ...int) {
	var b strings.Builder
	for _, pid := range pids {
		fmt.Fprintln(&b, pid)
	}
	k.write(filepath.Join(k.cgroot, filepath.FromSlash(cg), "cgroup.procs"), b.String())
}

// in puts pid in the cgroup cg beside those already there.
func (k *scopeKernel) in(cg string, pid int, comm string) {
	dir := filepath.Join(k.cgroot, filepath.FromSlash(cg))
	b, _ := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	k.write(filepath.Join(dir, "cgroup.procs"), string(b)+strconv.Itoa(pid)+"\n")
	k.write(filepath.Join(k.proc, strconv.Itoa(pid), "cgroup"), "0::/"+cg+"\n")
	k.write(filepath.Join(k.proc, strconv.Itoa(pid), "comm"), comm+"\n")
}

func (k *scopeKernel) killed() bool {
	b, _ := os.ReadFile(filepath.Join(k.dir(), "cgroup.kill"))
	return strings.TrimSpace(string(b)) == "1"
}

func (k *scopeKernel) end(protect ...int) (ScopeEnd, error) {
	return EndScope(context.Background(), k.proc, k.cgroot, treeUnit, "/"+treeScope, protect)
}

// What leaves on SIGTERM is not killed.
func TestEndScopeTerminates(t *testing.T) {
	k := newScopeKernel(t, 100, 101)
	k.polite = []int{100, 101}
	end, err := k.end(7)
	want := []ScopeProcess{{100, "prog100"}, {101, "prog101"}}
	if err != nil || !slices.Equal(end.Processes, want) || end.Memory != 5690831667 || end.Kept || len(end.Left) != 0 {
		t.Fatalf("end = %+v, %v", end, err)
	}
	if !slices.Equal(k.termed, []int{100, 101}) || k.killed() {
		t.Errorf("termed %v, killed %v; want both asked and no kill", k.termed, k.killed())
	}
}

// What stays is killed through the cgroup, with what runs in a cgroup the
// run made below its scope.
func TestEndScopeKills(t *testing.T) {
	k := newScopeKernel(t, 100, 101)
	k.polite = []int{100}
	k.in(treeScope+"/inner", 102, "nested")
	end, err := k.end()
	if err != nil || len(end.Processes) != 3 || len(end.Left) != 0 {
		t.Fatalf("end = %+v, %v", end, err)
	}
	if !k.killed() || !slices.Contains(k.termed, 102) {
		t.Errorf("killed %v, termed %v", k.killed(), k.termed)
	}
}

// A scope with a protected process in it, or below it, is left as it is.
func TestEndScopeKeepsProtected(t *testing.T) {
	for _, cg := range []string{treeScope, treeScope + "/inner"} {
		k := newScopeKernel(t, 100)
		k.in(cg, 4242, "platform")
		end, err := k.end(1, 4242)
		if err != nil || !end.Kept || len(end.Left) != 2 {
			t.Fatalf("%s: end = %+v, %v", cg, end, err)
		}
		if len(k.termed) != 0 || k.killed() {
			t.Errorf("%s: termed %v, killed %v", cg, k.termed, k.killed())
		}
	}
	// A protected process in a scope whose name starts alike is elsewhere.
	k := newScopeKernel(t, 100)
	k.in(treeScope+"2", 4242, "platform")
	if end, err := k.end(4242); err != nil || end.Kept || !k.killed() {
		t.Errorf("another scope: end = %+v, %v", end, err)
	}
}

// What cannot be ended is named.
func TestEndScopeLeavesWhatItCannotEnd(t *testing.T) {
	k := newScopeKernel(t, 100)
	k.stuck = true
	end, err := k.end()
	if err == nil || len(end.Left) != 1 || end.Left[0].PID != 100 {
		t.Errorf("stuck: end = %+v, %v", end, err)
	}

	k = newScopeKernel(t, 100)
	if err := os.Remove(filepath.Join(k.dir(), "cgroup.kill")); err != nil {
		t.Fatal(err)
	}
	end, err = k.end()
	if err == nil || !strings.Contains(err.Error(), "5.14") || len(end.Left) != 1 {
		t.Errorf("without cgroup.kill: end = %+v, %v", end, err)
	}
	if _, serr := os.Stat(filepath.Join(k.dir(), "cgroup.kill")); serr == nil {
		t.Error("made a cgroup.kill")
	}
}

// Nothing but a run's own scope is ended, and an empty or ended one has
// nothing in it.
func TestEndScopeRefusesOtherCgroups(t *testing.T) {
	k := newScopeKernel(t, 100)
	const session = "user.slice/session-2.scope"
	k.in(session, 200, "shell")
	k.write(filepath.Join(k.cgroot, filepath.FromSlash(session), "cgroup.kill"), "")
	for _, c := range []struct{ unit, path string }{
		{"session-2.scope", "/" + session},
		{treeUnit, "/" + session},
		{treeUnit, "/"},
		{"deltaagent-tasks.slice", "/deltaagent.slice/deltaagent-tasks.slice"},
	} {
		if _, err := EndScope(context.Background(), k.proc, k.cgroot, c.unit, c.path, nil); err == nil {
			t.Errorf("ended %q at %q", c.unit, c.path)
		}
	}
	if len(k.termed) != 0 || k.killed() {
		t.Fatalf("termed %v, killed %v", k.termed, k.killed())
	}
	gone := "delta-agent-task-tsk_s-run_9.scope"
	if end, err := EndScope(context.Background(), k.proc, k.cgroot, gone, "/platform.slice/"+gone, nil); err != nil || len(end.Processes) != 0 {
		t.Errorf("gone: end = %+v, %v", end, err)
	}
	k.procs(treeScope)
	if end, err := k.end(); err != nil || len(end.Processes) != 0 || k.killed() {
		t.Errorf("empty: end = %+v, %v", end, err)
	}
}

func TestProcessName(t *testing.T) {
	p := newProcTree(t, 0)
	p.write(filepath.Join(p.proc, "1", "comm"), "tmux: server\n")
	p.write(filepath.Join(p.proc, "2", "comm"), "MainThread\n")
	if err := os.Symlink("/opt/node/bin/node (deleted)", filepath.Join(p.proc, "2", "exe")); err != nil {
		t.Fatal(err)
	}
	p.write(filepath.Join(p.proc, "3", "comm"), "a`b\x1b[1m\n")
	for pid, want := range map[int]string{1: "tmux: server", 2: "node", 3: "a?b??1m", 4: "?"} {
		if got := processName(p.proc, pid); got != want {
			t.Errorf("processName(%d) = %q, want %q", pid, got, want)
		}
	}
}
