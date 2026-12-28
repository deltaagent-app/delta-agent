//go:build unix

package runner

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// The server reads a run's memory cgroup on this machine, first through a
// process of its pane and then where that led, and takes the throttle off
// it; no other cgroup is written.
func TestScopeMemory(t *testing.T) {
	r := testRunner(t)
	root := t.TempDir()
	proc, cg := filepath.Join(root, "proc"), filepath.Join(root, "cgroup")
	setSeam(t, &procRoot, proc)
	setSeam(t, &cgroupRoot, cg)
	const unit = "delta-agent-task-tsk_r-run_r.scope"
	writeProc(t, proc, 200, "5000", []string{"/usr/bin/claude"})
	if err := os.WriteFile(filepath.Join(proc, "200", "cgroup"), []byte("0::/platform.slice/"+unit+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(cg, "platform.slice", unit)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"memory.current": "500\n", "memory.high": "400\n", "memory.max": "max\n",
		"memory.events":   "low 0\nhigh 12\nmax 0\noom 0\noom_kill 1\n",
		"memory.pressure": "some avg10=1.00 avg60=1.00 avg300=1.00 total=77\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=5\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	want := runnerapi.ScopeMemoryResponse{
		Found: true, Path: "/platform.slice/" + unit, Current: 500, High: 400, Max: agentproc.Unlimited,
		HighEvents: 12, OOMKills: 1, StalledMicros: 77,
	}
	var out runnerapi.ScopeMemoryResponse
	postOK(t, r, runnerapi.PathScopeMemory, runnerapi.ScopeMemoryRequest{Unit: unit, PIDs: []int{1, 200}}, &out)
	if out != want {
		t.Fatalf("by process = %+v, want %+v", out, want)
	}
	out = runnerapi.ScopeMemoryResponse{}
	postOK(t, r, runnerapi.PathScopeMemory, runnerapi.ScopeMemoryRequest{Unit: unit, Path: want.Path}, &out)
	if out != want {
		t.Fatalf("by path = %+v, want %+v", out, want)
	}
	out = runnerapi.ScopeMemoryResponse{}
	postOK(t, r, runnerapi.PathScopeMemory, runnerapi.ScopeMemoryRequest{Unit: "delta-agent-task-other.scope", PIDs: []int{200}}, &out)
	if out.Found {
		t.Fatalf("another run's scope = %+v", out)
	}

	if status, _ := call(t, r, runnerapi.PathScopeMemoryLift, runnerapi.ScopeMemoryLiftRequest{Unit: "platform.slice", Path: "/platform.slice"}); status == http.StatusOK {
		t.Error("lifted a cgroup that is not a run's")
	}
	postOK(t, r, runnerapi.PathScopeMemoryLift, runnerapi.ScopeMemoryLiftRequest{Unit: unit, Path: want.Path}, &struct{}{})
	b, err := os.ReadFile(filepath.Join(dir, "memory.high"))
	if err != nil || !strings.HasPrefix(string(b), "max") {
		t.Errorf("memory.high = %q %v, want max", b, err)
	}
}
