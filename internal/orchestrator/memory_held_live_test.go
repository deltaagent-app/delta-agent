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

// TestMemoryHog is not a test: TestLiveMemoryHeld runs it in a scope as the
// process that takes memory without end. Should it ever run where nothing
// ends it, it stops taking at twice the scope's memory_max and leaves after
// two minutes.
func TestMemoryHog(t *testing.T) {
	if os.Getenv("PLATFORM_TEST_MEMORY_HOG") == "" {
		t.Skip("run by TestLiveMemoryHeld")
	}
	var held [][]byte
	for start := time.Now(); time.Since(start) < 2*time.Minute; time.Sleep(20 * time.Millisecond) {
		if len(held) >= 25 {
			continue
		}
		b := make([]byte, 16<<20)
		for i := 0; i < len(b); i += 512 {
			b[i] = byte(i >> 9)
		}
		held = append(held, b)
	}
}

// With a real kernel: a run started by its wrapper whose child takes memory
// without end is held at memory_high with no OOM kill; the watch lifts the
// limit, and the kernel then ends the child at memory_max while the agent,
// ranked below it, lives on to see it fail. Once in a systemd scope and once
// in a cgroup of Delta Agent's own, as in its container image. Each takes up to
// 200M for some seconds, so it runs only when asked:
//
//	MEMORY_HELD_LIVE=1 go test -v -run TestLiveMemoryHeld ./internal/orchestrator
func TestLiveMemoryHeld(t *testing.T) {
	if os.Getenv("MEMORY_HELD_LIVE") != "1" {
		t.Skip("set MEMORY_HELD_LIVE=1 to run a memory hog in a real scope")
	}
	systemdRun, why := TaskScopeRunner()
	if systemdRun == "" {
		t.Skip(why.Text(nil))
	}
	t.Run("systemd scope", func(t *testing.T) {
		liveMemoryHeld(t, taskBound{kind: boundSystemd, systemdRun: systemdRun})
	})
	t.Run("own cgroup", func(t *testing.T) {
		// A delegated scope stands in for the container: the test goes on
		// inside it.
		cmd := exec.Command(systemdRun, "--user", "--scope", "--quiet", "--collect", "-p", "Delegate=yes",
			"--slice", "platform-test.slice", "--unit", fmt.Sprintf("platform-test-cgroup-%d.scope", os.Getpid()),
			"--", os.Args[0], "-test.v", "-test.timeout=150s", "-test.run=^TestLiveMemoryHeldOwnCgroup$")
		cmd.Env = append(os.Environ(), "MEMORY_HELD_LIVE=delegated")
		out, err := cmd.CombinedOutput()
		t.Logf("%s", out)
		if err != nil || !strings.Contains(string(out), "--- PASS: TestLiveMemoryHeldOwnCgroup") {
			t.Fatalf("in the delegated scope: %v", err)
		}
	})
}

// TestLiveMemoryHeldOwnCgroup is TestLiveMemoryHeld's second half, in the
// delegated scope that starts it.
func TestLiveMemoryHeldOwnCgroup(t *testing.T) {
	if os.Getenv("MEMORY_HELD_LIVE") != "delegated" {
		t.Skip("run by TestLiveMemoryHeld")
	}
	liveMemoryHeld(t, splitDelegatedScope(t))
}

// splitDelegatedScope splits the delegated scope a live test runs in as the
// image's entrypoint splits the container's cgroup, and returns the cgroup
// of Delta Agent's own that gives.
func splitDelegatedScope(t *testing.T) taskBound {
	t.Helper()
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(agentproc.CgroupRoot, strings.TrimPrefix(strings.TrimSpace(string(b)), "0::"))
	if !strings.HasPrefix(filepath.Base(root), "platform-test-cgroup-") {
		t.Fatalf("not in the scope made for this test: %s", root)
	}
	server, tasks := filepath.Join(root, "platform", "server"), filepath.Join(root, "platform", "tasks")
	for _, dir := range []string{server, tasks} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, w := range [][2]string{
		{filepath.Join(server, "cgroup.procs"), fmt.Sprint(os.Getpid())},
		{filepath.Join(root, "cgroup.subtree_control"), "+memory"},
		{filepath.Join(root, "platform", "cgroup.subtree_control"), "+memory"},
		{filepath.Join(tasks, "cgroup.subtree_control"), "+memory"},
	} {
		if err := os.WriteFile(w[0], []byte(w[1]), 0); err != nil {
			t.Fatal(err)
		}
	}
	bound := probeTaskBound(context.Background(), thisMachine)
	if bound.kind != boundCgroup {
		t.Fatalf("bound = %+v, want a cgroup of Delta Agent's own", bound)
	}
	return bound
}

func liveMemoryHeld(t *testing.T, bound taskBound) {
	setVar(t, &memoryHeldAfter, 10*time.Second)
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	r := addMemoryRun(t, o, "")

	dir := t.TempDir()
	outcome := filepath.Join(dir, "outcome")
	agent := filepath.Join(dir, "agent")
	keeper := filepath.Join(dir, taskScopeKeeperName)
	wrapper := filepath.Join(dir, "wrapper")
	// A slice of its own: run from a task's shell, the wrapper would take a
	// scope in the tasks' slice for a nested call and start the hog in that
	// task's own scope.
	ts := config.TaskScopeConfig{
		MemoryHigh: "150M", MemoryMax: "200M", MemorySwapMax: "16M", OOMScoreAdjust: 500, Slice: "platform-test.slice",
	}
	unit := taskScopeUnit(r.taskID, r.runID)
	var script string
	if bound.kind == boundSystemd {
		script = taskScopeScript(ts, bound.systemdRun, agent, keeper, unit, "Delta Agent memory_high live test", systemdRunSupportOn(ctx, thisMachine, bound.systemdRun))
	} else {
		script = taskOwnWrapperScript(ts, bound, unit, "", shellQuote(agent),
			taskScopeKeeperCommand(keeper, unit, ts.OOMScoreAdjust, nil, bound.keeperMode()))
	}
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

	// Further apart than the kernel's longest throttle (judge).
	const between = 5 * time.Second
	lifted := time.Time{}
	for start := time.Now(); time.Since(start) < 90*time.Second; time.Sleep(between) {
		select {
		case err := <-exited:
			exited <- err
			t.Fatalf("the agent ended early, or got no scope of its own: %v", err)
		default:
		}
		o.watchMemory(ctx, []sweepRun{r}, time.Now())
		w := o.memoryWatches[r.taskID]
		if m, ok := agentproc.LookScope(agentProcRoot, agentCgroupRoot, unit, w.path, nil); ok {
			t.Logf("%4.0fs current %s high %s events %d kills %d stalled %s", time.Since(start).Seconds(), memorySize(m.Current>>20<<20),
				memorySize(m.High), m.HighEvents, m.OOMKills, time.Duration(m.StalledMicros)*time.Microsecond)
			if lifted.IsZero() && m.OOMKills > 0 {
				t.Fatal("killed before the limit was lifted: nothing was held")
			}
		}
		if lifted.IsZero() && lastEvent(t, o, r.taskID, "memory.held") != nil {
			lifted = time.Now()
		}
		if lastEvent(t, o, r.taskID, "memory.killed") != nil {
			break
		}
	}
	for _, m := range runStatusRows(t, o, r.runID) {
		t.Log(m.Content)
	}
	if lifted.IsZero() || lastEvent(t, o, r.taskID, "memory.killed") == nil {
		t.Fatalf("held %v, killed %v; want both", !lifted.IsZero(), lastEvent(t, o, r.taskID, "memory.killed") != nil)
	}
	var got string
	for range 50 {
		b, _ := os.ReadFile(outcome)
		if got = strings.TrimSpace(string(b)); got != "" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got != "137" {
		t.Errorf("the agent saw its child exit %q, want 137 (SIGKILL)", got)
	}
}
