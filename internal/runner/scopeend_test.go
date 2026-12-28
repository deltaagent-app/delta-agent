//go:build unix

package runner

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"deltaagent.app/delta-agent/internal/runnerapi"
)

// The server has what an ended run left ended on this machine: not before
// the terminal runtime's process is known, never in a scope that holds it or
// this runner, and in no cgroup but a run's.
func TestScopeEnd(t *testing.T) {
	r := testRunner(t)
	root := t.TempDir()
	proc, cg := filepath.Join(root, "proc"), filepath.Join(root, "cgroup")
	setSeam(t, &procRoot, proc)
	setSeam(t, &cgroupRoot, cg)
	const unit = "delta-agent-task-tsk_r-run_r.scope"
	path := "/platform.slice/" + unit
	dir := filepath.Join(cg, "platform.slice", unit)
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A real process, for it is really signalled.
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		_ = os.WriteFile(filepath.Join(dir, "cgroup.procs"), nil, 0o644)
		close(exited)
	}()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
	pid := cmd.Process.Pid
	write(filepath.Join(dir, "cgroup.procs"), strconv.Itoa(pid)+"\n")
	write(filepath.Join(dir, "memory.current"), "4096\n")
	write(filepath.Join(proc, strconv.Itoa(pid), "cgroup"), "0::"+path+"\n")
	write(filepath.Join(proc, strconv.Itoa(pid), "comm"), "sleep\n")

	req := runnerapi.ScopeEndRequest{Unit: unit, Path: path}
	if status, _ := call(t, r, runnerapi.PathScopeEnd, req); status != http.StatusServiceUnavailable {
		t.Fatalf("without a known runtime: %d, want it refused", status)
	}
	for name, protected := range map[string]int{"runner": os.Getpid(), "terminal runtime": 999999} {
		r.hostPID.Store(999999)
		write(filepath.Join(proc, strconv.Itoa(protected), "cgroup"), "0::"+path+"\n")
		var out runnerapi.ScopeEndResponse
		postOK(t, r, runnerapi.PathScopeEnd, req, &out)
		if !out.Kept || len(out.Left) != 1 {
			t.Fatalf("with the %s in it: %+v, want it kept", name, out)
		}
		if err := os.RemoveAll(filepath.Join(proc, strconv.Itoa(protected))); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-exited:
		t.Fatal("ended a process of a scope that is kept")
	default:
	}

	var out runnerapi.ScopeEndResponse
	postOK(t, r, runnerapi.PathScopeEnd, req, &out)
	if len(out.Processes) != 1 || out.Processes[0] != (runnerapi.ScopeProcess{PID: pid, Name: "sleep"}) ||
		out.Memory != 4096 || out.Kept || len(out.Left) != 0 || out.Error != "" {
		t.Fatalf("end = %+v", out)
	}
	<-exited

	out = runnerapi.ScopeEndResponse{}
	postOK(t, r, runnerapi.PathScopeEnd, runnerapi.ScopeEndRequest{Unit: "platform.slice", Path: "/platform.slice"}, &out)
	if out.Error == "" || len(out.Processes) != 0 {
		t.Errorf("another cgroup: %+v, want it refused", out)
	}
}
