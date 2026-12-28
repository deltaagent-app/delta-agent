//go:build linux

package orchestrator

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// With a real kernel: an agent started by its run's own wrapper leaves two
// processes that are out of its pane's reach (setsid), one of which ignores
// SIGTERM, and exits. They stay in the run's scope until the sweep ends
// them; a live run's scope beside it, and one of another data directory,
// are left alone. Once in systemd scopes and once in cgroups of Delta Agent's
// own, as in its container image:
//
//	LEFTOVERS_LIVE=1 go test -v -run TestLiveLeftovers ./internal/orchestrator
func TestLiveLeftovers(t *testing.T) {
	if os.Getenv("LEFTOVERS_LIVE") != "1" {
		t.Skip("set LEFTOVERS_LIVE=1 to leave processes in real scopes")
	}
	systemdRun, why := TaskScopeRunner()
	if systemdRun == "" {
		t.Skip(why.Text(nil))
	}
	t.Run("systemd scope", func(t *testing.T) { liveLeftovers(t, boundSystemd) })
	t.Run("own cgroup", func(t *testing.T) {
		// A delegated scope stands in for the container: the test goes on
		// inside it.
		cmd := exec.Command(systemdRun, "--user", "--scope", "--quiet", "--collect", "-p", "Delegate=yes",
			"--slice", "platform-test.slice", "--unit", fmt.Sprintf("platform-test-cgroup-%d.scope", os.Getpid()),
			"--", os.Args[0], "-test.v", "-test.timeout=150s", "-test.run=^TestLiveLeftoversOwnCgroup$")
		cmd.Env = append(os.Environ(), "LEFTOVERS_LIVE=delegated")
		out, err := cmd.CombinedOutput()
		t.Logf("%s", out)
		if err != nil || !strings.Contains(string(out), "--- PASS: TestLiveLeftoversOwnCgroup") {
			t.Fatalf("in the delegated scope: %v", err)
		}
	})
}

// TestLiveLeftoversOwnCgroup is TestLiveLeftovers' second half, in the
// delegated scope that starts it.
func TestLiveLeftoversOwnCgroup(t *testing.T) {
	if os.Getenv("LEFTOVERS_LIVE") != "delegated" {
		t.Skip("run by TestLiveLeftovers")
	}
	splitDelegatedScope(t)
	// Without a user manager in reach, as in the container.
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	liveLeftovers(t, boundCgroup)
}

// liveLeftoverAgent leaves a process that goes on SIGTERM and one that
// ignores it, each in a session of its own, writes their pids and exits, or
// stays when told to.
const liveLeftoverAgent = `#!/bin/sh
setsid sh -c 'echo $$ >>"$PIDS"; exec sleep 300' >/dev/null 2>&1 </dev/null &
setsid sh -c 'trap "" TERM; echo $$ >>"$PIDS"; while :; do sleep 1; done' >/dev/null 2>&1 </dev/null &
while [ "$(wc -l 2>/dev/null <"$PIDS")" != 2 ]; do sleep 0.05; done
[ -z "$STAY" ] || exec sleep 300
`

func liveLeftovers(t *testing.T, kind taskBoundKind) {
	data := t.TempDir()
	bin := t.TempDir()
	// A slice of its own: run from a task's shell, the wrapper would take a
	// scope in the tasks' slice for a nested call.
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Storage.DataDir = data
		c.TaskScope.Enabled = boolp(true)
		c.TaskScope.Slice = "platform-test.slice"
	})
	ctx := context.Background()
	if err := writeTaskScopeFile(filepath.Join(bin, "claude"), liveLeftoverAgent); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := o.local().WaitReady(wctx); err != nil {
		t.Fatal(err)
	}

	alive := func(pid int) bool { return syscall.Kill(pid, 0) == nil }
	start := func(taskID string, ago time.Duration, stay string) (unit string, pids []int) {
		t.Helper()
		runID := strings.Replace(taskID, "tsk", "run", 1)
		addEndedRun(t, st, taskID, runID, "", ago)
		scope, err := o.prepareTaskScope(ctx, model.Task{ID: taskID}, model.Run{ID: runID, AgentKind: "claude"})
		if err != nil || scope == nil || scope.Bound != kind {
			t.Fatalf("prepareTaskScope = %+v, %v; want %s", scope, err, kind)
		}
		list := filepath.Join(t.TempDir(), "pids")
		cmd := exec.Command(filepath.Join(scope.Dir, "claude"))
		cmd.Env = append(os.Environ(), "PIDS="+list, "STAY="+stay, taskWrappedEnv+"=")
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exited) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
		for i := 0; i < 200 && len(pids) < 2; i++ {
			time.Sleep(50 * time.Millisecond)
			b, _ := os.ReadFile(list)
			pids = nil
			for _, f := range strings.Fields(string(b)) {
				if pid, err := strconv.Atoi(f); err == nil {
					pids = append(pids, pid)
				}
			}
		}
		if len(pids) != 2 {
			t.Fatalf("%s: left %v, want two", taskID, pids)
		}
		for _, pid := range pids {
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
			if !agentproc.InScope(agentproc.Root, pid, scope.Unit) {
				t.Fatalf("%s: %d is not in %s", taskID, pid, scope.Unit)
			}
		}
		if stay == "" {
			<-exited
		}
		return scope.Unit, pids
	}
	_, left := start("tsk_livegone", time.Minute, "")
	_, live := start("tsk_livestay", 0, "1")
	foreign, others := start("tsk_liveother", time.Minute, "")
	if err := os.RemoveAll(filepath.Join(data, taskScopeRootName, "tsk_liveother")); err != nil {
		t.Fatal(err)
	}

	began := time.Now()
	o.sweepLeftovers(ctx, time.Now())
	t.Logf("swept in %s", time.Since(began).Round(time.Millisecond))
	for _, m := range runStatusRows(t, o, "run_livegone") {
		t.Log(m.Content)
	}
	ev := lastEvent(t, o, "tsk_livegone", "run.leftovers")
	if ev == nil || ev.Payload["ended"] != true {
		t.Fatalf("run.leftovers = %+v", ev)
	}
	t.Logf("%v", ev.Payload)
	for _, pid := range left {
		if alive(pid) {
			t.Errorf("%d of the ended run is still there", pid)
		}
	}
	for _, pid := range append(live, others...) {
		if !alive(pid) {
			t.Errorf("%d of a live run, or of %s, was ended", pid, foreign)
		}
	}
}
