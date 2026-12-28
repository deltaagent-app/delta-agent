//go:build unix

package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// runCheck posts a check to the runner's handler and returns its answer;
// ctx ends the request as the server ending the call does.
func runCheck(t *testing.T, ctx context.Context, r *Runner, req runnerapi.CheckRunRequest) runnerapi.CheckRunResponse {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, runnerapi.PathCheckRun, bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("check: status %d: %s", rec.Code, rec.Body)
	}
	var out runnerapi.CheckRunResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// gone reports whether the process whose pid is in path ends within a few
// seconds.
func gone(t *testing.T, path string) bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("pid %q: %v", raw, err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
	}
	return false
}

// An isolated check's request that mixes its forms, or names a relative
// directory, a scope that is not one or an agent user without sudo, is
// refused.
func TestCheckRunIsolatedValidation(t *testing.T) {
	r := testRunner(t)
	dir := t.TempDir()
	for _, req := range []runnerapi.CheckRunRequest{
		{Argv: []string{"true"}, Container: &runnerapi.CheckContainer{Name: "delta-agent-check-x"}},
		{Session: true},
		{EnvKeep: []string{"PATH"}},
		{Argv: []string{"true"}, Cwd: "relative"},
		{Argv: []string{""}},
		{Argv: []string{"true"}, ScopeUnit: "../x.scope"},
		{Argv: []string{"true"}, ScopeUnit: "delta-agent-check-x.service"},
		{Argv: []string{"true"}, AgentUser: &runnerapi.CheckAgentUser{User: "agent", Sudo: "sudo"}},
	} {
		req.Dir, req.Command, req.TimeoutMS = dir, "true", 1000
		if status, code := call(t, r, runnerapi.PathCheckRun, req); status != http.StatusBadRequest || code != runnerapi.CodeInvalid {
			t.Errorf("%+v: status %d code %q", req, status, code)
		}
	}
}

// A prepared process gets only the variables it keeps of the runner's
// environment, never the runner's token even when it is named, and starts
// in Cwd; a check without a directory never runs.
func TestCheckRunPreparedProcess(t *testing.T) {
	r := testRunner(t)
	t.Setenv(TokenEnv, "runner-secret")
	t.Setenv("LANG", "C.UTF-8")
	t.Setenv("OPERATOR_KEY", "operator")
	dir := t.TempDir()
	out := runCheck(t, context.Background(), r, runnerapi.CheckRunRequest{
		Dir: dir, Command: "env", TimeoutMS: 5000,
		Argv: []string{"/bin/sh", "-c", "pwd; env"}, Cwd: "/", EnvKeep: []string{"PATH", "LANG", TokenEnv},
		Session: true,
	})
	if out.Status != string(model.CheckPassed) || !strings.HasPrefix(out.Output, "/\n") || !strings.Contains(out.Output, "LANG=C.UTF-8") {
		t.Fatalf("check = %+v", out)
	}
	if strings.Contains(out.Output, "runner-secret") || strings.Contains(out.Output, "OPERATOR_KEY") {
		t.Fatalf("the check saw more than it keeps:\n%s", out.Output)
	}
	out = runCheck(t, context.Background(), r, runnerapi.CheckRunRequest{
		Dir: filepath.Join(dir, "gone"), Command: "true", TimeoutMS: 5000, Argv: []string{"true"},
	})
	if out.Status != string(model.CheckError) || !strings.Contains(out.Reason, "does not exist") {
		t.Fatalf("missing directory = %+v", out)
	}
}

// A check in a scope is stopped through the scope's cgroup.kill: a
// timeout writes it and leaves no process behind.
func TestCheckRunScopeKillsItsCgroup(t *testing.T) {
	r := testRunner(t)
	root := t.TempDir()
	old := checkCgroupRoot
	checkCgroupRoot = root
	t.Cleanup(func() { checkCgroupRoot = old })
	unit := "delta-agent-check-tsk_r-chr_1.scope"
	cg := filepath.Join(root, "fake.slice", unit)
	if err := os.MkdirAll(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cg, "cgroup.kill"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// A stand-in for systemd-run's scope: report the cgroup on fd 3, then
	// run the check.
	prelude := `printf '0::/fake.slice/%s\n' "$0" >&3; exec 3>&-; exec "$@"`
	out := runCheck(t, context.Background(), r, runnerapi.CheckRunRequest{
		Dir: dir, Command: "sleep", TimeoutMS: 300,
		Argv:      []string{"/bin/sh", "-c", prelude, unit, "sh", "-c", "sleep 30 & echo $! > child.pid; wait"},
		ScopeUnit: unit,
	})
	if out.Status != string(model.CheckTimeout) {
		t.Fatalf("check = %+v", out)
	}
	if b, _ := os.ReadFile(filepath.Join(cg, "cgroup.kill")); string(b) != "1" {
		t.Fatalf("cgroup.kill = %q, want 1", b)
	}
	if !gone(t, filepath.Join(dir, "child.pid")) {
		t.Fatal("the timed-out check's child is still running")
	}
}

// A check run as the agent user is stopped by kill run through sudo as that
// account, with only the variables it keeps; a cancel (the server ending
// the call) stops it as a timeout does.
func TestCheckRunAgentUserStop(t *testing.T) {
	r := testRunner(t)
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	sudo := filepath.Join(dir, "sudo")
	script := "#!/bin/sh\nprintf '%s|%s\\n' \"$*\" \"${OPERATOR_KEY:-}\" >>" + calls + "\n" +
		"while [ $# -gt 0 ]; do case \"$1\" in --) shift; break;; -u) shift 2;; *) shift;; esac; done\nexec \"$@\"\n"
	if err := os.WriteFile(sudo, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPERATOR_KEY", "operator")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(500*time.Millisecond, cancel)
	out := runCheck(t, ctx, r, runnerapi.CheckRunRequest{
		Dir: dir, Command: "sleep", TimeoutMS: 60_000,
		Argv: []string{sudo, "-n", "-u", "platform-agent", "--", "/bin/sh", "-c", "trap '' TERM; echo $$ > check.pid; sleep 30 & wait"},
		Cwd:  dir, EnvKeep: []string{"PATH"}, Session: true,
		AgentUser: &runnerapi.CheckAgentUser{User: "platform-agent", Sudo: sudo, EnvKeep: []string{"PATH"}},
	})
	if out.Status != string(model.CheckCancelled) || strings.Contains(out.Reason, "could not be stopped") {
		t.Fatalf("check = %+v", out)
	}
	if !gone(t, filepath.Join(dir, "check.pid")) {
		t.Fatal("the cancelled check is still running")
	}
	raw, _ := os.ReadFile(calls)
	log := string(raw)
	if !strings.Contains(log, "-n -u platform-agent -- /bin/sh -c "+`sig=$1`) || !strings.Contains(log, "platform-check-kill TERM") ||
		!strings.Contains(log, "platform-check-kill KILL") {
		t.Fatalf("sudo calls:\n%s", log)
	}
	if strings.Contains(log, "|operator") {
		t.Fatalf("sudo got the runner's other variables:\n%s", log)
	}
}

// checkEngine is a docker stand-in for a check's container: image inspect
// finds every image, run records its arguments and runs the command after
// the image in place, in its --workdir, and rm records what it removed.
func checkEngine(t *testing.T, r *Runner, vm bool) (dir string) {
	t.Helper()
	dir = t.TempDir()
	bin := filepath.Join(dir, "docker")
	q := func(name string) string { return filepath.Join(dir, name) }
	script := "#!/bin/sh\n" +
		"case \"$1\" in\n" +
		"  image) echo sha256:feed; exit 0;;\n" +
		"  rm) shift; printf '%s\\n' \"$*\" >>" + q("removed") + "; exit 0;;\n" +
		"  run) printf '%s\\0' \"$@\" >" + q("run") + "\n" +
		"    while [ $# -gt 0 ] && [ \"$1\" != test-image:1 ]; do\n" +
		"      if [ \"$1\" = --workdir ]; then cd \"$2\" || exit 125; fi; shift\n" +
		"    done; shift; exec \"$@\";;\n" +
		"esac\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r.ctr.rt, r.ctr.rtKey, r.ctr.found = container.Runtime{Name: container.Docker, Binary: bin, VM: vm}, "", time.Now()
	return dir
}

// A check in a container runs the engine's client with the task's options
// (name, labels, mounts, limits, variables by name) and the image, and the
// container is removed once the check ends: after a pass and after a
// timeout, which also stops the client.
func TestCheckRunContainer(t *testing.T) {
	r := testRunner(t)
	r.opts.DataDir = t.TempDir()
	engine := checkEngine(t, r, false)
	dir := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	c := &runnerapi.CheckContainer{
		Policy: runnerapi.ContainerPolicy{DefaultImage: "test-image:1", Home: home, Memory: "6g", Instance: "inst"},
		Name:   "platform-check-chr_1",
		Labels: map[string]string{"dev.platform.instance": "inst", "dev.platform.check_run": "chr_1"},
		Env:    []string{"TERM"},
	}
	out := runCheck(t, context.Background(), r, runnerapi.CheckRunRequest{
		Dir: dir, Command: "echo in-container; exit 3", TimeoutMS: 5000, Container: c,
	})
	if out.Status != string(model.CheckFailed) || out.ExitCode == nil || *out.ExitCode != 3 || !strings.Contains(out.Output, "in-container") {
		t.Fatalf("check = %+v", out)
	}
	raw, err := os.ReadFile(filepath.Join(engine, "run"))
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	joined := strings.Join(args, " ")
	for _, want := range []string{"run --rm --init", "--name platform-check-chr_1", "--label dev.platform.check_run=chr_1",
		"--memory 6g", "--env TERM", "--workdir " + dir, "source=" + dir + ",target=" + dir, "test-image:1 /bin/sh -c echo in-container; exit 3"} {
		if !strings.Contains(joined, want) {
			t.Errorf("engine run lacks %q:\n%s", want, joined)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(engine, "removed")); !strings.Contains(string(b), "-f platform-check-chr_1") {
		t.Fatalf("removed after the exit = %q", b)
	}

	_ = os.Remove(filepath.Join(engine, "removed"))
	c.Name = "platform-check-chr_2"
	out = runCheck(t, context.Background(), r, runnerapi.CheckRunRequest{
		Dir: dir, Command: "echo $$ > client.pid; sleep 30", TimeoutMS: 300, Container: c,
	})
	if out.Status != string(model.CheckTimeout) {
		t.Fatalf("check = %+v", out)
	}
	if b, _ := os.ReadFile(filepath.Join(engine, "removed")); !strings.Contains(string(b), "-f platform-check-chr_2") {
		t.Fatalf("removed after the timeout = %q", b)
	}
	if !gone(t, filepath.Join(dir, "client.pid")) {
		t.Fatal("the timed-out check's client is still running")
	}

	// A container that cannot be prepared refuses the check with the
	// reason, and nothing runs.
	_ = os.Remove(filepath.Join(engine, "run"))
	c.Name = "not-a-check"
	if status, code := call(t, r, runnerapi.PathCheckRun, runnerapi.CheckRunRequest{
		Dir: dir, Command: "true", TimeoutMS: 5000, Container: c,
	}); status != http.StatusConflict || code != runnerapi.CodeCheckStart {
		t.Fatalf("a bad container name: status %d code %q", status, code)
	}
	if _, err := os.Stat(filepath.Join(engine, "run")); err == nil {
		t.Fatal("the engine ran a check whose container was refused")
	}
}

// A check's container on the full network of an engine in a VM, while the
// server's listener takes no token, is refused as any container there is
// (refuseOpenListener): it would reach the server through this
// runner's loopback and use Delta Agent as the operator.
func TestCheckRunContainerRefusesOpenListener(t *testing.T) {
	r := testRunner(t)
	r.opts.DataDir = t.TempDir()
	engine := checkEngine(t, r, true)
	dir := t.TempDir()
	c := &runnerapi.CheckContainer{
		Policy: runnerapi.ContainerPolicy{
			DefaultImage: "test-image:1", Home: filepath.Join(t.TempDir(), "home"), Instance: "inst",
			Network: "full", OpenListener: true,
		},
		Name: "platform-check-chr_open",
	}
	if status, code := call(t, r, runnerapi.PathCheckRun, runnerapi.CheckRunRequest{
		Dir: dir, Command: "true", TimeoutMS: 5000, Container: c,
	}); status != http.StatusConflict || code != runnerapi.CodeCheckStart {
		t.Fatalf("status %d code %q; want 409 %s", status, code, runnerapi.CodeCheckStart)
	}
	if _, err := os.Stat(filepath.Join(engine, "run")); err == nil {
		t.Fatal("the engine ran a check whose container was refused")
	}
	// With a token on the server the same container runs.
	c.Policy.OpenListener = false
	out := runCheck(t, context.Background(), r, runnerapi.CheckRunRequest{
		Dir: dir, Command: "echo ran", TimeoutMS: 5000, Container: c,
	})
	if out.Status != string(model.CheckPassed) || !strings.Contains(out.Output, "ran") {
		t.Fatalf("check = %+v", out)
	}
}
