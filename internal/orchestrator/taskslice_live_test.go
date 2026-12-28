//go:build linux

package orchestrator

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/herdr"
)

// With a real systemd user manager: slice_memory_high shows on the slice
// unit, and a run whose hog the slice holds (its own memory_high is far
// above) is set free by lifting the slice's limit, which a lift of the run's
// own could not do. The slice is one of the test's own, never the tasks'.
// The hog takes up to 400M for some seconds, so it runs only when asked:
//
//	SLICE_HELD_LIVE=1 go test -v -run TestLiveSliceHeld ./internal/orchestrator
func TestLiveSliceHeld(t *testing.T) {
	if os.Getenv("SLICE_HELD_LIVE") != "1" {
		t.Skip("set SLICE_HELD_LIVE=1 to hold a memory hog at a real slice's limit")
	}
	systemdRun, why := TaskScopeRunner()
	if systemdRun == "" {
		t.Skip(why.Text(nil))
	}
	const slice = "platform-test-slicelimit.slice"
	systemctl := func(args ...string) string {
		out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("systemctl %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	t.Cleanup(func() {
		_ = exec.Command("systemctl", "--user", "revert", slice).Run()
		_ = exec.Command("systemctl", "--user", "stop", slice).Run()
	})

	setVar(t, &memoryHeldAfter, 10*time.Second)
	o, _ := newTestOrchestrator(t)
	setConfig(o, func(c *config.Config) {
		c.TaskScope.Slice = slice
		c.TaskScope.SliceMemoryHigh = "100M"
	})
	ctx := context.Background()
	if err := o.applySliceLimit(ctx, o.localHost()); err != nil {
		t.Fatal(err)
	}
	if got := systemctl("show", "--property=MemoryHigh", "--value", slice); got != fmt.Sprint(100<<20) {
		t.Fatalf("slice MemoryHigh = %s, want %d", got, 100<<20)
	}

	r := addMemoryRun(t, o, "")
	dir := t.TempDir()
	outcome := filepath.Join(dir, "outcome")
	agent := filepath.Join(dir, "agent")
	keeper := filepath.Join(dir, taskScopeKeeperName)
	wrapper := filepath.Join(dir, "wrapper")
	ts := config.TaskScopeConfig{
		MemoryHigh: "300M", MemoryMax: "450M", MemorySwapMax: "16M", OOMScoreAdjust: 500, Slice: slice,
	}
	unit := taskScopeUnit(r.taskID, r.runID)
	script := taskScopeScript(ts, systemdRun, agent, keeper, unit, "Delta Agent slice_memory_high live test", systemdRunSupportOn(ctx, thisMachine, systemdRun))
	for path, body := range map[string]string{
		agent: fmt.Sprintf("#!/bin/sh\ngrep -q %s /proc/self/cgroup || exit 3\n"+
			"PLATFORM_TEST_MEMORY_HOG=1 %s -test.run='^TestMemoryHog$' >/dev/null 2>&1\necho \"$?\" >%s\nsleep 60\n",
			shellQuote(unit), shellQuote(os.Args[0]), shellQuote(outcome)),
		keeper:  taskScopeKeeperScript(),
		wrapper: script,
	} {
		if err := writeTaskScopeFile(path, body); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(wrapper)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		if w := o.memoryWatches[r.taskID]; w != nil && w.path != "" {
			_ = os.WriteFile(filepath.Join(agentproc.CgroupRoot, w.path, "cgroup.kill"), []byte("1"), 0)
		}
		_ = cmd.Process.Kill()
		<-exited
	})
	p := &stubProbe{pgid: cmd.Process.Pid, fg: []herdr.Process{{PID: cmd.Process.Pid, Name: "agent"}}}
	o.serverProbe = p.probe()

	const between = 5 * time.Second
	for start := time.Now(); time.Since(start) < 90*time.Second; time.Sleep(between) {
		select {
		case err := <-exited:
			exited <- err
			t.Fatalf("the agent ended early, or got no scope of its own: %v", err)
		default:
		}
		runs := []sweepRun{r}
		o.watchMemory(ctx, runs, time.Now())
		o.watchSlices(ctx, runs, time.Now())
		if w := o.memoryWatches[r.taskID]; w != nil && w.path != "" {
			if m, ok := lookSlice(ctx, o.localHost(), filepath.Dir(w.path)); ok {
				t.Logf("%4.0fs slice high %s current %s own events %d stalled %s", time.Since(start).Seconds(),
					memorySize(m.High), memorySize(m.Current>>20<<20), m.HighEvents, time.Duration(m.StalledMicros)*time.Microsecond)
			}
		}
		if lastEvent(t, o, r.taskID, "memory.slice_held") != nil {
			break
		}
	}
	ev := lastEvent(t, o, r.taskID, "memory.slice_held")
	if ev == nil || ev.Payload["lifted"] != true {
		t.Fatalf("memory.slice_held = %+v, want the slice lifted", ev)
	}
	if got := systemctl("show", "--property=MemoryHigh", "--value", slice); got != "infinity" {
		t.Fatalf("slice MemoryHigh after the lift = %s, want infinity", got)
	}
	if lastEvent(t, o, r.taskID, "memory.held") != nil {
		t.Fatal("the run's own memory_high was lifted: the slice, not the run, held it")
	}
	for _, m := range runStatusRows(t, o, r.runID) {
		t.Log(m.Content)
	}
	// Set again, as the next start would.
	if err := o.applySliceLimit(ctx, o.localHost()); err != nil {
		t.Fatal(err)
	}
	if got := systemctl("show", "--property=MemoryHigh", "--value", slice); got != fmt.Sprint(100<<20) {
		t.Fatalf("slice MemoryHigh after setting it again = %s, want %d", got, 100<<20)
	}
}
