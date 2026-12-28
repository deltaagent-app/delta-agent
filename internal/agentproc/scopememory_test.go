package agentproc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const treeUnit = "delta-agent-task-tsk_s-run_s.scope"

// memory writes the memory files of the cgroup at cg.
func (p *procTree) memory(cg, current, high, max, highEvents, pressure string) {
	dir := filepath.Join(p.cgroot, filepath.FromSlash(cg))
	p.write(filepath.Join(dir, "memory.current"), current+"\n")
	p.write(filepath.Join(dir, "memory.high"), high+"\n")
	p.write(filepath.Join(dir, "memory.max"), max+"\n")
	p.write(filepath.Join(dir, "memory.events"), "low 0\nhigh "+highEvents+"\nmax 0\noom 0\noom_kill 3\noom_group_kill 0\n")
	if pressure != "" {
		p.write(filepath.Join(dir, "memory.pressure"), pressure)
	}
}

const somePressure = "some avg10=71.18 avg60=43.21 avg300=12.80 total=41948246\nfull avg10=71.18 avg60=43.21 avg300=12.80 total=41949732\n"

// A run's cgroup is found through a process of its pane and read again
// where it was found, without the process.
func TestLookScope(t *testing.T) {
	p := newProcTree(t, 0)
	p.add(50, "1", []string{"/usr/bin/zsh"})
	p.write(filepath.Join(p.proc, "50", "cgroup"), "0::/user.slice/session.scope\n")
	p.add(100, "2", []string{"/usr/bin/claude"})
	p.memory(treeScope, "360710144", "335544320", "419430400", "4859", somePressure)

	if _, ok := LookScope(p.proc, p.cgroot, treeUnit, "", []int{50, 999}); ok {
		t.Error("found a scope through processes outside it")
	}
	want := ScopeMemory{
		Path: "/" + treeScope, Current: 360710144, High: 335544320, Max: 419430400,
		HighEvents: 4859, OOMKills: 3, StalledMicros: 41948246,
	}
	m, ok := LookScope(p.proc, p.cgroot, treeUnit, "", []int{50, 100})
	if !ok || m != want {
		t.Fatalf("by process = %+v %v, want %+v", m, ok, want)
	}
	if err := os.RemoveAll(filepath.Join(p.proc, "100")); err != nil {
		t.Fatal(err)
	}
	if m, ok := LookScope(p.proc, p.cgroot, treeUnit, m.Path, nil); !ok || m != want {
		t.Fatalf("by path = %+v %v, want %+v", m, ok, want)
	}

	// No limit, and a kernel without pressure information.
	p.memory(treeScope, "1", "max", "max", "0", "")
	if err := os.Remove(filepath.Join(p.cgroot, filepath.FromSlash(treeScope), "memory.pressure")); err != nil {
		t.Fatal(err)
	}
	if m, ok := LookScope(p.proc, p.cgroot, treeUnit, m.Path, nil); !ok || m.High != Unlimited || m.Max != Unlimited || m.StalledMicros != -1 {
		t.Errorf("without limits = %+v %v", m, ok)
	}
	if _, ok := LookScope(p.proc, p.cgroot, "delta-agent-task-tsk_s-run_2.scope", m.Path, nil); ok {
		t.Error("read another run's scope")
	}
}

// Only a run's own scope is ever written, and one that ended is not made
// again.
func TestLiftMemoryHigh(t *testing.T) {
	p := newProcTree(t, 0)
	p.memory(treeScope, "1", "335544320", "419430400", "1", "")
	const session = "user.slice/session-2.scope"
	p.memory(session, "1", "500", "600", "1", "")
	high := func(cg string) string {
		b, err := os.ReadFile(filepath.Join(p.cgroot, filepath.FromSlash(cg), "memory.high"))
		if err != nil {
			return err.Error()
		}
		return strings.TrimSpace(string(b))
	}
	for _, c := range []struct{ unit, path string }{
		{"session-2.scope", "/" + session},
		{treeUnit, "/" + session},
		{treeUnit, ""},
		{treeUnit, "/"},
		{"delta-agent-task-x/../../../user.slice/session-2.scope", "/" + session},
	} {
		if err := LiftMemoryHigh(p.cgroot, c.unit, c.path); err == nil {
			t.Errorf("lifted %q at %q", c.unit, c.path)
		}
	}
	if got := high(session); got != "500" {
		t.Fatalf("another cgroup's memory.high = %q", got)
	}
	if err := LiftMemoryHigh(p.cgroot, treeUnit, "/"+treeScope); err != nil {
		t.Fatal(err)
	}
	if got := high(treeScope); !strings.HasPrefix(got, "max") {
		t.Errorf("memory.high = %q, want max", got)
	}
	gone := "delta-agent-task-tsk_s-run_9.scope"
	if err := LiftMemoryHigh(p.cgroot, gone, "/platform.slice/"+gone); err == nil {
		t.Error("lifted a scope that is gone")
	}
	if _, err := os.Stat(filepath.Join(p.cgroot, "platform.slice", gone)); err == nil {
		t.Error("made the cgroup of an ended run")
	}
}

// The machine's memory pressure is the "some" line's avg10; a file without
// one, or none at all, is no reading.
func TestMemoryPressure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "memory")
	if err := os.WriteFile(path, []byte("some avg10=34.56 avg60=12.00 avg300=7.70 total=139646937135\n"+
		"full avg10=30.00 avg60=10.00 avg300=6.00 total=121640253589\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, ok := MemoryPressure(path); !ok || got != 34.56 {
		t.Fatalf("MemoryPressure = %v, %t; want 34.56", got, ok)
	}
	if err := os.WriteFile(path, []byte("full avg10=30.00 avg60=10.00 avg300=6.00 total=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := MemoryPressure(path); ok {
		t.Fatal("a file without a some line gave a reading")
	}
	if _, ok := MemoryPressure(filepath.Join(dir, "absent")); ok {
		t.Fatal("a missing file gave a reading")
	}
}
