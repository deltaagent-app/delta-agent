//go:build linux

package orchestrator

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// fakeSystemdRun stands in for systemd-run in a check's scope. The probe
// (--expand-environment=no --version) succeeds unless <dir>/old exists, and
// OOMPolicy= is refused when <dir>/no-oom-policy does. A
// scope call records its argv (NUL-separated) and environment, makes a fake
// cgroup for its --unit under cgroot with an empty cgroup.kill, points the
// fake proc's self/cgroup at it, and execs the command after "--" in place,
// as systemd-run --scope does.
type fakeSystemdRun struct {
	dir, bin, proc, cgroot string
}

func newFakeSystemdRun(t *testing.T) *fakeSystemdRun {
	t.Helper()
	dir := t.TempDir()
	f := &fakeSystemdRun{dir: dir, bin: filepath.Join(dir, "systemd-run"),
		proc: filepath.Join(dir, "proc"), cgroot: filepath.Join(dir, "cgroup")}
	if err := os.MkdirAll(filepath.Join(f.proc, "self"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.cgroot, 0o755); err != nil {
		t.Fatal(err)
	}
	q := func(name string) string { return shellQuote(filepath.Join(dir, name)) }
	script := "#!/bin/sh\n" +
		"if [ $# -eq 2 ] && [ \"$2\" = --version ]; then\n" +
		"  echo probe >>" + q("probes") + "\n" +
		"  if [ -e " + q("old") + " ]; then echo \"systemd-run: unrecognized option '$1'\" >&2; exit 1; fi\n" +
		"  echo 'systemd 262'; exit 0\n" +
		"fi\n" +
		"if [ -e " + q("no-oom-policy") + " ]; then\n" +
		"  case \"$*\" in *OOMPolicy=*) echo 'Unknown assignment: OOMPolicy=continue' >&2; exit 1;; esac\n" +
		"fi\n" +
		"printf '%s\\0' \"$@\" >" + q("argv") + "\n" +
		"env >" + q("env") + "\n" +
		"unit=\n" +
		"while [ $# -gt 0 ]; do\n" +
		"  case \"$1\" in\n" +
		"    --) shift; break;;\n" +
		"    --unit) unit=$2; shift 2;;\n" +
		"    --slice|--description|-p) shift 2;;\n" +
		"    *) shift;;\n" +
		"  esac\n" +
		"done\n" +
		"mkdir -p " + q("cgroup") + "/fake.slice/\"$unit\"\n" +
		": >" + q("cgroup") + "/fake.slice/\"$unit\"/cgroup.kill\n" +
		"printf '0::/fake.slice/%s\\n' \"$unit\" >" + q("proc") + "/self/cgroup\n" +
		"exec \"$@\"\n"
	if err := os.WriteFile(f.bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	oldProc, oldRoot, oldLook := checkScopeProc, checkCgroupRoot, taskScopeLookPath
	t.Cleanup(func() { checkScopeProc, checkCgroupRoot, taskScopeLookPath = oldProc, oldRoot, oldLook })
	checkScopeProc, checkCgroupRoot = f.proc, f.cgroot
	taskScopeLookPath = func(name string) (string, error) {
		if name == "systemd-run" {
			return f.bin, nil
		}
		return oldLook(name)
	}
	stubTaskScopeRuntime(t)
	return f
}

// ubuntu2204 makes systemd-run refuse what Ubuntu 22.04's 249 refuses:
// --expand-environment=no, and OOMPolicy= on a scope.
func (f *fakeSystemdRun) ubuntu2204(t *testing.T) {
	t.Helper()
	for _, name := range []string{"old", "no-oom-policy"} {
		if err := os.WriteFile(filepath.Join(f.dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// assertUbuntu2204Scope checks that a check started in a scope with the
// memory limits and without what that systemd-run refuses.
func assertUbuntu2204Scope(t *testing.T, argv []string) {
	t.Helper()
	for _, want := range []string{"--scope", "MemoryHigh=4G", "MemoryMax=6G", "MemorySwapMax=1G"} {
		if !containsString(argv, want) {
			t.Errorf("argv lacks %s: %q", want, argv)
		}
	}
	for _, bad := range []string{"OOMPolicy=continue", "--expand-environment=no"} {
		if containsString(argv, bad) {
			t.Errorf("argv passes %s, which this systemd-run refuses: %q", bad, argv)
		}
	}
}

// argv is the last scope call's arguments, without the program.
func (f *fakeSystemdRun) argv(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dir, "argv"))
	if err != nil {
		t.Fatalf("systemd-run was not called: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
}

func (f *fakeSystemdRun) read(t *testing.T, name string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(f.dir, name))
	return string(b)
}

// killed is what was written to unit's fake cgroup.kill.
func (f *fakeSystemdRun) killed(t *testing.T, unit string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.cgroot, "fake.slice", unit, "cgroup.kill"))
	if err != nil {
		t.Fatalf("no cgroup for %s: %v", unit, err)
	}
	return string(b)
}

// scopedCheckOrchestrator is an orchestrator whose runs, and so checks, get
// a task scope, with a stopped task tsk_sc in a project.
func scopedCheckOrchestrator(t *testing.T) (*Orchestrator, string) {
	t.Helper()
	dataDir := t.TempDir()
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Storage.DataDir = dataDir
		c.TaskScope.Enabled = boolp(true)
	})
	project := createCheckProject(t, st)
	createCheckTask(t, st, project, "tsk_sc", model.TaskStopped, nil)
	return o, project
}

func runScopedChecks(t *testing.T, o *Orchestrator) {
	t.Helper()
	if _, err := o.RunChecks(context.Background(), "tsk_sc", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
}

// A host check runs through systemd-run in a scope of its own with
// [task_scope]'s limits, the expansion switch and the check's command
// passed through as written; the prelude ranks it for the OOM killer, and
// after the exit what is left of the scope is killed through cgroup.kill.
func TestHostCheckRunsInTaskScope(t *testing.T) {
	f := newFakeSystemdRun(t)
	o, project := scopedCheckOrchestrator(t)
	command := `v=shell; echo "[${v}] $$"; exit 3`
	createCheck(t, o, project, "unit tests", command, testCheckTimeoutSeconds, true)

	runScopedChecks(t, o)
	runs := waitChecks(t, o.st, "tsk_sc", allStatus(model.CheckFailed, 1))
	if runs[0].ExitCode == nil || *runs[0].ExitCode != 3 || !strings.Contains(runs[0].Output, "[shell] ") {
		t.Fatalf("result = %+v, want exit 3 with the command's output", runs[0])
	}
	ts := o.conf().TaskScope
	unit := "delta-agent-check-tsk_sc-" + runs[0].ID + ".scope"
	want := []string{"--user", "--scope", "--quiet", "--collect", "--expand-environment=no",
		"--slice", ts.Slice, "--unit", unit, "--description", checkScopeDescription(runs[0])}
	for _, prop := range taskScopeProperties(ts, allSystemdRun) {
		want = append(want, "-p", prop)
	}
	want = append(want, "--", "/bin/sh", "-c", checkScopePrelude(ts.OOMScoreAdjust, nil), checkScopeName,
		"sh", "-c", command)
	if got := f.argv(t); !equalStrings(got, want) {
		t.Fatalf("systemd-run argv =\n%q\nwant\n%q", got, want)
	}
	for _, prop := range []string{"MemoryHigh=4G", "MemoryMax=6G", "MemorySwapMax=1G", "OOMPolicy=continue"} {
		if !containsString(want, prop) {
			t.Errorf("scope lacks %s: %q", prop, want)
		}
	}
	if got := f.read(t, "proc/self/oom_score_adj"); got != strconv.Itoa(ts.OOMScoreAdjust) {
		t.Errorf("oom_score_adj = %q, want %d", got, ts.OOMScoreAdjust)
	}
	if got := f.killed(t, unit); got != "1" {
		t.Errorf("cgroup.kill after the exit = %q, want 1", got)
	}
	if f.read(t, "probes") == "" {
		t.Error("systemd-run was not probed for --expand-environment")
	}
}

// A systemd-run that does not know --expand-environment (before systemd
// 254, which does not expand in scope mode) is called without it.
func TestCheckScopeWithoutExpandSwitch(t *testing.T) {
	f := newFakeSystemdRun(t)
	if err := os.WriteFile(filepath.Join(f.dir, "old"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	o, project := scopedCheckOrchestrator(t)
	createCheck(t, o, project, "verify", "true", testCheckTimeoutSeconds, true)

	runScopedChecks(t, o)
	waitChecks(t, o.st, "tsk_sc", allStatus(model.CheckPassed, 1))
	argv := f.argv(t)
	if containsString(argv, "--expand-environment=no") {
		t.Errorf("argv passes a switch this systemd-run refused: %q", argv)
	}
	if !containsString(argv, "--scope") {
		t.Errorf("argv = %q, want a scope", argv)
	}
}

// A systemd-run that refuses OOMPolicy= on a scope still runs a check.
func TestCheckScopeWithoutOOMPolicy(t *testing.T) {
	f := newFakeSystemdRun(t)
	f.ubuntu2204(t)
	o, project := scopedCheckOrchestrator(t)
	createCheck(t, o, project, "verify", "true", testCheckTimeoutSeconds, true)

	runScopedChecks(t, o)
	waitChecks(t, o.st, "tsk_sc", allStatus(model.CheckPassed, 1))
	assertUbuntu2204Scope(t, f.argv(t))
}

// A timeout terminates the check's group and kills its scope.
func TestCheckTimeoutKillsTaskScope(t *testing.T) {
	f := newFakeSystemdRun(t)
	o, project := scopedCheckOrchestrator(t)
	createCheck(t, o, project, "slow", "sleep 30", 1, true)

	runScopedChecks(t, o)
	runs := waitChecks(t, o.st, "tsk_sc", allStatus(model.CheckTimeout, 1))
	if strings.Contains(runs[0].Reason, "could not be stopped") {
		t.Errorf("reason = %q", runs[0].Reason)
	}
	if got := f.killed(t, "delta-agent-check-tsk_sc-"+runs[0].ID+".scope"); got != "1" {
		t.Errorf("cgroup.kill = %q, want 1", got)
	}
}

// Without a systemd user manager, or with task scopes off, a check runs
// without systemd-run (the first is bounded otherwise:
// TestCheckWithoutSystemd).
func TestCheckWithoutTaskScopeRunsUnscoped(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, c *config.Config)
	}{
		{"no user manager", func(t *testing.T, c *config.Config) {
			t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
		}},
		{"task scope off", func(t *testing.T, c *config.Config) { c.TaskScope.Enabled = boolp(false) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSystemdRun(t)
			dataDir := t.TempDir()
			o, st, _ := newPhase3Test(t, func(c *config.Config) {
				c.Storage.DataDir = dataDir
				c.TaskScope.Enabled = boolp(true)
				tc.setup(t, c)
			})
			project := createCheckProject(t, st)
			createCheckTask(t, st, project, "tsk_sc", model.TaskStopped, nil)
			createCheck(t, o, project, "verify", "echo ran", testCheckTimeoutSeconds, true)

			runScopedChecks(t, o)
			runs := waitChecks(t, st, "tsk_sc", allStatus(model.CheckPassed, 1))
			if !strings.Contains(runs[0].Output, "ran") {
				t.Errorf("output = %q", runs[0].Output)
			}
			if _, err := os.Stat(filepath.Join(f.dir, "argv")); err == nil {
				t.Errorf("systemd-run was called: %q", f.argv(t))
			}
		})
	}
}

// Without a systemd user manager a check gets what a run there gets:
// a cgroup of Delta Agent's own beside the runs', made and joined by
// its prelude with [task_scope]'s limits, or only its rank.
func TestCheckWithoutSystemd(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	cgroot := stubTaskBoundTree(t, "/platform/server", true)
	o, project := scopedCheckOrchestrator(t)
	createCheck(t, o, project, "verify", "echo ran; cat /proc/self/oom_score_adj", testCheckTimeoutSeconds, true)

	tasks := filepath.Join(cgroot, "platform", "tasks")
	runScopedChecks(t, o)
	runs := waitChecks(t, o.st, "tsk_sc", allStatus(model.CheckPassed, 1))
	if !strings.Contains(runs[0].Output, "ran") || !strings.Contains(runs[0].Output, "500") {
		t.Errorf("output = %q, want the check ranked at 500", runs[0].Output)
	}
	cg := filepath.Join(tasks, checkScopeUnit("tsk_sc", runs[0].ID))
	if got, err := os.ReadFile(filepath.Join(cg, "memory.max")); err != nil || string(got) != "6442450944" {
		t.Errorf("check cgroup memory.max = %q, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(cg, "cgroup.procs")); err != nil || strings.TrimSpace(string(got)) == "" {
		t.Errorf("check never joined its cgroup: %q, %v", got, err)
	}
	p := o.scopeCheck(context.Background(), runs[0], hostCheckProcess("/tmp", "true"))
	if len(p.argv) < 4 || p.argv[0] != "/bin/sh" || p.argv[3] != checkScopeName || p.scopeUnit != checkScopeUnit("tsk_sc", runs[0].ID) || !p.scopeRemove {
		t.Errorf("cgroup check process = %+v", p)
	}
	if plain := hostCheckProcess("/tmp", "true"); len(p.env) != len(plain.env) {
		t.Errorf("a check without systemd got variables for systemd-run: %d, want %d", len(p.env), len(plain.env))
	}

	// OOM ranks alone: the rank, no cgroup, no unit to stop through.
	stubTaskBoundTree(t, "/", false)
	p = o.scopeCheck(context.Background(), runs[0], hostCheckProcess("/tmp", "true"))
	if len(p.argv) < 4 || p.argv[0] != "/bin/sh" || !strings.Contains(p.argv[2], "printf '%s' 500 >") || p.scopeUnit != "" || p.scopeRemove {
		t.Errorf("ranked check process = %+v", p)
	}
}

// agentScopeSetup is agentCheckSetup with task scopes on.
func agentScopeSetup(t *testing.T) (*Orchestrator, *fakeSudo, string) {
	t.Helper()
	stubAgentUser(t, true)
	sudo := newFakeSudo(t)
	agentLookPath = func(name string) (string, error) {
		if name == "sudo" {
			return sudo.bin, nil
		}
		return "/usr/bin/" + name, nil
	}
	dataDir := t.TempDir()
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		agentUserConfig(dataDir)(c)
		c.TaskScope.Enabled = boolp(true)
	})
	project := createCheckProject(t, st)
	createCheckTask(t, st, project, "tsk_ac", model.TaskStopped, nil)
	return o, sudo, project
}

// A check run as the agent user runs sudo inside the scope. systemd-run
// gets XDG_RUNTIME_DIR to reach the user manager, the check never sees it,
// and a timeout's SIGKILL is the cgroup's, not a kill run through sudo.
func TestAgentCheckRunsInTaskScope(t *testing.T) {
	f := newFakeSystemdRun(t)
	o, sudo, project := agentScopeSetup(t)
	envFile := filepath.Join(t.TempDir(), "check.env")
	createCheck(t, o, project, "slow", "env > "+shellQuote(envFile)+"; sleep 30", 1, true)

	runAgentChecks(t, o)
	runs := waitChecks(t, o.st, "tsk_ac", allStatus(model.CheckTimeout, 1))
	unit := "delta-agent-check-tsk_ac-" + runs[0].ID + ".scope"
	if strings.Contains(runs[0].Reason, "could not be stopped") {
		t.Errorf("reason = %q", runs[0].Reason)
	}

	argv := f.argv(t)
	sep := -1
	for i, a := range argv {
		if a == "--" {
			sep = i
			break
		}
	}
	ts := o.conf().TaskScope
	if sep < 0 || len(argv) < sep+6 || argv[sep+3] != checkScopePrelude(ts.OOMScoreAdjust, []string{"XDG_RUNTIME_DIR"}) ||
		argv[sep+5] != sudo.bin {
		t.Fatalf("systemd-run argv = %q, want the prelude unsetting XDG_RUNTIME_DIR, then sudo", argv)
	}
	if !strings.Contains(f.read(t, "env"), "XDG_RUNTIME_DIR="+os.Getenv("XDG_RUNTIME_DIR")+"\n") {
		t.Errorf("systemd-run's environment lacks XDG_RUNTIME_DIR:\n%s", f.read(t, "env"))
	}
	raw, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("the command did not run: %v", err)
	}
	if strings.Contains(string(raw), "XDG_RUNTIME_DIR") {
		t.Errorf("the check's environment holds XDG_RUNTIME_DIR:\n%s", raw)
	}

	if got := f.killed(t, unit); got != "1" {
		t.Errorf("cgroup.kill = %q, want 1", got)
	}
	var term, kill bool
	for _, c := range sudo.calls(t) {
		term = term || strings.Contains(c, "platform-check-kill TERM")
		kill = kill || strings.Contains(c, "platform-check-kill KILL")
	}
	if !term || kill {
		t.Errorf("sudo calls = %q, want a TERM pass and no KILL pass", sudo.calls(t))
	}
}

// The prelude holds nothing systemd-run expands (${…}, $$ or a word that is
// only $NAME), so it survives a systemd-run that expands.
func TestCheckScopePreludeHasNothingToExpand(t *testing.T) {
	for _, unset := range [][]string{nil, {"XDG_RUNTIME_DIR"}} {
		p := checkScopePrelude(500, unset)
		if strings.Contains(p, "${") || strings.Contains(p, "$$") {
			t.Errorf("prelude holds an expandable form:\n%s", p)
		}
		if strings.HasPrefix(strings.TrimSpace(p), "$") {
			t.Errorf("prelude is a lone variable:\n%s", p)
		}
	}
}

// --- live: a real systemd user manager --------------------------------------

// requireLiveCheckScope skips unless this machine can run a check in a real
// scope: a systemd user manager, systemd-run, and cgroup v2 with cgroup.kill
// (Linux 5.14+). The scopes it starts are collected when their check ends.
func requireLiveCheckScope(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("-short: no live systemd scope")
	}
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if info, err := os.Stat(filepath.Join(rt, "systemd", "private")); rt == "" || err != nil || info.Mode()&os.ModeSocket == 0 {
		t.Skip("no systemd user manager")
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		t.Skip("no systemd-run")
	}
	raw, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Skip("no /proc/self/cgroup")
	}
	var own string
	for _, line := range strings.Split(string(raw), "\n") {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			own = p
		}
	}
	if _, err := os.Stat(filepath.Join("/sys/fs/cgroup", own, "cgroup.kill")); own == "" || err != nil {
		t.Skip("no cgroup v2 cgroup.kill")
	}
	out, err := exec.Command("systemd-run", "--user", "--scope", "--quiet", "--collect", "--", "true").CombinedOutput()
	if err != nil {
		t.Skipf("systemd-run --user --scope does not work here: %v: %s", err, out)
	}
}

// assertEscapedChildKilled waits a few seconds for the pid in path to be
// gone. The child sleeps far longer, so only a kill ends it in time; one
// still running is killed and fails the test.
func assertEscapedChildKilled(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid file: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		t.Fatalf("pid %q: %v", raw, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if processMissing(pid) || (err == nil && strings.Contains(string(stat), ") Z ")) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	killPID(pid)
	t.Fatalf("the escaped child %d survived the check", pid)
}

// liveScopeCommand records the check's cgroup, its memory.max and its
// oom_score_adj in dir, prints what systemd-run would have expanded, starts
// a child that leaves the check's group and session with setsid and ignores
// SIGTERM, waits until it has left, creates the file escaped, and then runs
// tail.
func liveScopeCommand(dir, tail string) string {
	q := func(name string) string { return shellQuote(filepath.Join(dir, name)) }
	return `v=shell; echo "[${v}] pid=$$"; ` +
		"cat /proc/self/cgroup > " + q("cgroup") + "; " +
		"cat /proc/self/oom_score_adj > " + q("adj") + "; " +
		`cat "/sys/fs/cgroup$(sed -n 's/^0:://p' /proc/self/cgroup)/memory.max" > ` + q("max") + "; " +
		`setsid sh -c 'trap "" TERM; exec sleep 300' >/dev/null 2>&1 & p=$!; echo $p > ` + q("escaped.pid") + "; " +
		// Go on only once the child leads a session of its own (stat field
		// 6), so it has left the check's process group before the stop.
		`i=0; while [ "$(cut -d' ' -f6 /proc/$p/stat)" != "$p" ] && [ $i -lt 200 ]; do sleep 0.05; i=$((i+1)); done; ` +
		`[ "$(cut -d' ' -f6 /proc/$p/stat)" != "$p" ] || : > ` + q("escaped") + "; " +
		tail
}

// timeOutEscapedChild runs a check of liveScopeCommand, after prefix, until
// one times out with its child escaped, and returns that run and the folder
// it recorded in. A busy machine can reach a short limit before the command
// has started the child; that run says nothing about the kill, so the next
// one gets twice the limit.
func timeOutEscapedChild(t *testing.T, o *Orchestrator, project, taskID string, prefix func(dir string) string, runChecks func()) (string, model.CheckRun) {
	t.Helper()
	const runsFor = 60 * time.Second // how long the command would run
	var check *model.Check
	for limit := 1; limit <= 32; limit *= 2 {
		dir := t.TempDir()
		command := prefix(dir) + liveScopeCommand(dir, fmt.Sprintf("sleep %d", int(runsFor.Seconds())))
		if check == nil {
			check = createCheck(t, o, project, "slow", command, limit, true)
		} else if _, err := o.UpdateCheck(context.Background(), check.ID, CheckInput{Command: strp(command), TimeoutSeconds: intp(limit)}); err != nil {
			t.Fatalf("UpdateCheck: %v", err)
		}
		start := time.Now()
		runChecks()
		runs := waitChecks(t, o.st, taskID, allStatus(model.CheckTimeout, 1))
		elapsed := time.Since(start)
		if _, err := os.Stat(filepath.Join(dir, "escaped")); err != nil {
			t.Logf("the child had not escaped within %ds; trying a longer limit", limit)
			continue
		}
		if elapsed > time.Duration(limit)*time.Second+runsFor/2 {
			t.Fatalf("a timeout of %ds took %s", limit, elapsed)
		}
		return dir, runs[0]
	}
	t.Fatal("the child never escaped before the check timed out")
	return "", model.CheckRun{}
}

// checkLiveScope asserts what liveScopeCommand recorded: the check ran in
// its own scope with [task_scope]'s memory.max and rank, and its command
// reached the shell unexpanded.
func checkLiveScope(t *testing.T, o *Orchestrator, dir string, run model.CheckRun) {
	t.Helper()
	ts := o.conf().TaskScope
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("the check did not record %s: %v (output %q)", name, err, run.Output)
		}
		return strings.TrimSpace(string(b))
	}
	unit := checkScopeUnit(run.TaskID, run.ID)
	if cg := read("cgroup"); !strings.HasSuffix(cg, "/"+ts.Slice+"/"+unit) {
		t.Errorf("the check ran in %q, want %s/%s", cg, ts.Slice, unit)
	}
	if want, _ := config.SizeBytes(ts.MemoryMax); read("max") != strconv.FormatUint(want, 10) {
		t.Errorf("memory.max = %s, want %d", read("max"), want)
	}
	if read("adj") != strconv.Itoa(ts.OOMScoreAdjust) {
		t.Errorf("oom_score_adj = %s, want %d", read("adj"), ts.OOMScoreAdjust)
	}
	if !regexp.MustCompile(`\[shell\] pid=[0-9]+\n`).MatchString(run.Output) {
		t.Errorf("systemd-run rewrote the command: %q", run.Output)
	}
}

// A timeout kills the whole scope: a child that left the check's process
// group and session and ignores SIGTERM, which the process-group kill never
// reaches, dies with it.
func TestLiveCheckScopeTimeoutKillsEscapedChild(t *testing.T) {
	requireLiveCheckScope(t)
	o, project := scopedCheckOrchestrator(t)
	dir, run := timeOutEscapedChild(t, o, project, "tsk_sc",
		func(string) string { return "" }, func() { runScopedChecks(t, o) })
	if strings.Contains(run.Reason, "could not be stopped") {
		t.Errorf("reason = %q", run.Reason)
	}
	assertEscapedChildKilled(t, filepath.Join(dir, "escaped.pid"))
	checkLiveScope(t, o, dir, run)
}

// After a normal exit a child that left the check's group is killed too.
func TestLiveCheckScopeKillsEscapedChildAfterExit(t *testing.T) {
	requireLiveCheckScope(t)
	o, project := scopedCheckOrchestrator(t)
	dir := t.TempDir()
	createCheck(t, o, project, "stray", liveScopeCommand(dir, "exit 0"), testCheckTimeoutSeconds, true)

	runScopedChecks(t, o)
	runs := waitChecks(t, o.st, "tsk_sc", allStatus(model.CheckPassed, 1))
	assertEscapedChildKilled(t, filepath.Join(dir, "escaped.pid"))
	checkLiveScope(t, o, dir, runs[0])
}

// As the agent user (sudo faked as the same user) the scope wraps sudo:
// the escaped child dies by the cgroup's kill, with no KILL pass through
// sudo, and the check never sees XDG_RUNTIME_DIR.
func TestLiveAgentCheckScopeTimeoutKillsEscapedChild(t *testing.T) {
	requireLiveCheckScope(t)
	o, sudo, project := agentScopeSetup(t)
	earlier := 0 // sudo calls before the run that counts
	dir, run := timeOutEscapedChild(t, o, project, "tsk_ac",
		func(dir string) string { return "env > " + shellQuote(filepath.Join(dir, "env")) + "; " },
		func() { earlier = len(sudo.calls(t)); runAgentChecks(t, o) })
	if strings.Contains(run.Reason, "could not be stopped") {
		t.Errorf("reason = %q", run.Reason)
	}
	assertEscapedChildKilled(t, filepath.Join(dir, "escaped.pid"))
	checkLiveScope(t, o, dir, run)
	for _, c := range sudo.calls(t)[earlier:] {
		if strings.Contains(c, "platform-check-kill KILL") {
			t.Errorf("SIGKILL went through sudo: %q", c)
		}
	}
	env, err := os.ReadFile(filepath.Join(dir, "env"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(env), "XDG_RUNTIME_DIR") {
		t.Errorf("the check's environment holds XDG_RUNTIME_DIR:\n%s", env)
	}
}
