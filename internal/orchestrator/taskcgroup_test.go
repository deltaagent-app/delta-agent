package orchestrator

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// stubTaskBoundTree points the probe at a fake proc and cgroup tree whose
// process is in cg. With delegated the cgroup's parent is the user's, with
// a tasks folder that hands the memory controller to its children: the
// layout the image's entrypoint makes. It returns the cgroup v2 root.
func stubTaskBoundTree(t *testing.T, cg string, delegated bool) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("cgroups and OOM ranks are Linux only")
	}
	root := t.TempDir()
	proc, cgroot := filepath.Join(root, "proc"), filepath.Join(root, "cgroup")
	writeTestFile(t, filepath.Join(proc, "self", "cgroup"), "0::"+cg+"\n")
	writeTestFile(t, filepath.Join(proc, "self", "oom_score_adj"), "0")
	if delegated {
		up := filepath.Join(cgroot, filepath.FromSlash(filepath.Dir(cg)))
		writeTestFile(t, filepath.Join(up, "cgroup.procs"), "")
		writeTestFile(t, filepath.Join(up, "tasks", "cgroup.subtree_control"), "memory pids\n")
	}
	oldProc, oldRoot := taskBoundProc, taskBoundCgroupRoot
	t.Cleanup(func() { taskBoundProc, taskBoundCgroupRoot = oldProc, oldRoot })
	taskBoundProc, taskBoundCgroupRoot = proc, cgroot
	return cgroot
}

// The probe finds the tasks folder beside its own cgroup only when that
// folder hands memory to its children and both it and the parent's
// cgroup.procs are this user's to write. Anything less ranks.
func TestTaskBoundProbe(t *testing.T) {
	ctx := context.Background()
	cgroot := stubTaskBoundTree(t, "/platform/server", true)
	b := probeTaskBound(ctx, thisMachine)
	want := taskBound{kind: boundCgroup, cgroupDir: filepath.Join(cgroot, "platform", "tasks"), nested: "/platform/tasks"}
	if b != want {
		t.Fatalf("delegated: %+v, want %+v", b, want)
	}

	// Memory not handed to the tasks folder's children.
	writeTestFile(t, filepath.Join(cgroot, "platform", "tasks", "cgroup.subtree_control"), "pids\n")
	if b := probeTaskBound(ctx, thisMachine); b.kind != boundRanks {
		t.Errorf("tasks without memory: %+v, want ranks", b)
	}
	writeTestFile(t, filepath.Join(cgroot, "platform", "tasks", "cgroup.subtree_control"), "memory\n")
	if os.Geteuid() != 0 {
		// The parent's cgroup.procs is not this user's: the wrapper could
		// not move itself out of the server's cgroup.
		procs := filepath.Join(cgroot, "platform", "cgroup.procs")
		if err := os.Chmod(procs, 0o444); err != nil {
			t.Fatal(err)
		}
		if b := probeTaskBound(ctx, thisMachine); b.kind != boundRanks {
			t.Errorf("parent not writable: %+v, want ranks", b)
		}
		if err := os.Chmod(procs, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if b := probeTaskBound(ctx, thisMachine); b.kind != boundCgroup {
		t.Errorf("restored: %+v, want cgroup", b)
	}

	// A systemd user tree: no tasks folder beside the cgroup.
	stubTaskBoundTree(t, "/user.slice/user-1000.slice/user@1000.service/app.slice/x.scope", false)
	if b := probeTaskBound(ctx, thisMachine); b.kind != boundRanks {
		t.Errorf("systemd user tree: %+v, want ranks", b)
	}
	// The container's own cgroup, not yet split (a read-only cgroup).
	stubTaskBoundTree(t, "/", false)
	if b := probeTaskBound(ctx, thisMachine); b.kind != boundRanks {
		t.Errorf("container root: %+v, want ranks", b)
	}
	// No proc file system to rank in.
	stubTaskBoundTree(t, "/", false)
	taskBoundProc = filepath.Join(t.TempDir(), "none")
	if b := probeTaskBound(ctx, thisMachine); b.kind != boundNone {
		t.Errorf("no /proc: %+v, want none", b)
	}
}

func TestParseTaskBound(t *testing.T) {
	for _, tc := range []struct {
		out  string
		want taskBound
	}{
		{"cgroup /platform/tasks\n", taskBound{kind: boundCgroup, cgroupDir: "/sys/fs/cgroup/platform/tasks", nested: "/platform/tasks"}},
		{"cgroup /tasks", taskBound{kind: boundCgroup, cgroupDir: "/sys/fs/cgroup/tasks", nested: "/tasks"}},
		{"cgroup /a/../../tasks", taskBound{kind: boundCgroup, cgroupDir: "/sys/fs/cgroup/tasks", nested: "/tasks"}},
		{"cgroup /", taskBound{}},
		{"cgroup ", taskBound{}},
		{"ranks\n", taskBound{kind: boundRanks}},
		{"", taskBound{}},
		{"something else", taskBound{}},
	} {
		if got := parseTaskBound(tc.out, "/sys/fs/cgroup"); got != tc.want {
			t.Errorf("parseTaskBound(%q) = %+v, want %+v", tc.out, got, tc.want)
		}
	}
}

// The limits go to the cgroup's files in bytes, the swap limit only when
// set; the wrapper refuses a cgroup it could not give memory.max.
func TestTaskCgroupLimits(t *testing.T) {
	ts := config.Defaults().TaskScope
	got := taskCgroupLimits(ts)
	want := [][2]string{{"memory.high", "4294967296"}, {"memory.max", "6442450944"}, {"memory.swap.max", "1073741824"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("limits = %v, want %v", got, want)
	}
	ts.MemorySwapMax = ""
	if got := taskCgroupLimits(ts); len(got) != 2 {
		t.Errorf("no swap limit: %v", got)
	}
	ts.MemoryMax = "lots"
	if !strings.Contains(taskCgroupMake(ts), "  if false; then\n") {
		t.Errorf("a cgroup without memory.max is not refused:\n%s", taskCgroupMake(ts))
	}
}

// The wrapper without a systemd scope: nested calls first, then (with a
// cgroup) the cgroup and its limits, the marker, the agent's rank, the
// keeper outside the cgroup, the move into it, and the agent.
func TestTaskOwnWrapperScript(t *testing.T) {
	ts := config.Defaults().TaskScope
	b := taskBound{kind: boundCgroup, cgroupDir: "/sys/fs/cgroup/platform/tasks", nested: "/platform/tasks"}
	keeper := taskScopeKeeperCommand("/data/task-scope/tsk_a/bin/.oomwatch", "u.scope", ts.OOMScoreAdjust, nil, b.keeperMode())
	got := taskOwnWrapperScript(ts, b, "u.scope", "", "'/bin/claude'", keeper)
	order := []string{
		"#!/bin/sh\n" + taskScopeHeader,
		"case \"${DELTA_AGENT_TASK_WRAPPED-}\" in\n  'u.scope')\n    printf '%s' 500 >/proc/self/oom_score_adj 2>/dev/null || true\n    exec '/bin/claude' \"$@\";;\nesac\n",
		taskCgroupReadSh + "case \"$cg\" in\n  *'/platform/tasks/delta-agent-task-'*.scope*)\n",
		"cg='/sys/fs/cgroup/platform/tasks/u.scope'\n",
		"keep=tree\nif mkdir \"$cg\" 2>/dev/null; then\n",
		"printf '%s' 4294967296 2>/dev/null >\"$cg/memory.high\" &&\n",
		"printf '%s' 6442450944 2>/dev/null >\"$cg/memory.max\" &&\n",
		"{ [ ! -e \"$cg/memory.swap.max\" ] || printf '%s' 1073741824 2>/dev/null >\"$cg/memory.swap.max\"; }; then\n",
		"    keep=cgroup\n  else\n    rmdir \"$cg\" 2>/dev/null\n",
		"DELTA_AGENT_TASK_WRAPPED='u.scope'; export DELTA_AGENT_TASK_WRAPPED\n",
		"printf '%s' 0 >/proc/self/oom_score_adj 2>/dev/null || true\n",
		"ss=\ncommand -v setsid >/dev/null 2>&1 && ss=setsid\n",
		"( $ss '/data/task-scope/tsk_a/bin/.oomwatch' \"$$\" 'u.scope' 500 \"$keep\" \"$cg\" </dev/null >/dev/null 2>&1 & ) &\n",
		"wait \"$!\" 2>/dev/null || true\n",
		"if [ \"$keep\" = cgroup ] && ! printf '%s' \"$$\" 2>/dev/null >\"$cg/cgroup.procs\"; then\n  rmdir \"$cg\" 2>/dev/null\nfi\n",
		"exec '/bin/claude' \"$@\"\n",
	}
	at := 0
	for _, want := range order {
		i := strings.Index(got[at:], want)
		if i < 0 {
			t.Fatalf("wrapper lacks %q after offset %d:\n%s", want, at, got)
		}
		at += i + len(want)
	}
	for _, bad := range []string{"systemd-run", "OOMScoreAdjust"} {
		if strings.Contains(got, bad) {
			t.Errorf("wrapper names %s:\n%s", bad, got)
		}
	}
	// An agent user's keeper runs through sudo and cannot remove the
	// cgroup: it stays with the agent, as it does under systemd.
	if got := taskOwnWrapperScript(ts, b, "u.scope", agentKeepPrelude(), "'/bin/claude'", keeper); strings.Contains(got, "setsid") {
		t.Errorf("agent user's keeper in a session of its own:\n%s", got)
	}

	// OOM ranks alone: no cgroup, the keeper ranks by tree.
	r := taskBound{kind: boundRanks}
	keeper = taskScopeKeeperCommand("/k/.oomwatch", "u.scope", ts.OOMScoreAdjust, nil, r.keeperMode())
	got = taskOwnWrapperScript(ts, r, "u.scope", "", "'/bin/claude'", keeper)
	for _, want := range []string{
		"( '/k/.oomwatch' \"$$\" 'u.scope' 500 tree </dev/null >/dev/null 2>&1 & ) &\n",
		"DELTA_AGENT_TASK_WRAPPED='u.scope'; export DELTA_AGENT_TASK_WRAPPED\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("ranks wrapper lacks %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{"mkdir", "cgroup.procs", "/proc/self/cgroup", "memory.max", "setsid"} {
		if strings.Contains(got, bad) {
			t.Errorf("ranks wrapper touches cgroups (%q):\n%s", bad, got)
		}
	}
	// Without a keeper the whole tree inherits the descendants' rank.
	got = taskOwnWrapperScript(ts, r, "u.scope", "", "'/bin/claude'", "")
	if !strings.HasPrefix(got, "#!/bin/sh\n"+taskScopeHeader+"# Ranks") ||
		!strings.Contains(got, "and the server for the OOM killer (no systemd or cgroup to bound it here).\nprintf '%s' 500 >/proc/self/oom_score_adj") ||
		strings.Contains(got, "printf '%s' 0 ") {
		t.Errorf("keeperless ranks wrapper:\n%s", got)
	}
}

// ownWrapperRun is what a fake agent and keeper saw when a wrapper without
// a systemd scope started them.
type ownWrapperRun struct {
	agentPID, wrapped, args string
	keeper                  []string
	// The sessions the agent and the keeper ran in.
	agentSID, keeperSID string
}

// runOwnWrapper writes the wrapper for b into dir with a fake agent and
// keeper that record what they got, runs it with args under env and waits
// for both.
func runOwnWrapper(t *testing.T, sh string, b taskBound, env []string, args ...string) ownWrapperRun {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	agent := filepath.Join(dir, "agent")
	// sid: this process's session, the stat field after state, ppid and pgrp.
	const sid = "st=$(cat /proc/$$/stat 2>/dev/null); st=${st##*') '}; set -- $st; printf '%s\\n' \"${4-}\""
	writeTestFile(t, agent, "#!/bin/sh\n"+
		"printf '%s\\n' \"$$\" >'"+out+"/agent.pid'\n"+
		"( "+sid+" ) >'"+out+"/agent.sid'\n"+
		"printf '%s\\n' \"${DELTA_AGENT_TASK_WRAPPED-}\" >'"+out+"/agent.env'\n"+
		"for a; do printf '[%s]' \"$a\"; done >'"+out+"/agent.args'\n")
	keeper := filepath.Join(dir, "keeper")
	writeTestFile(t, keeper, "#!/bin/sh\n( "+sid+" ) >'"+out+"/keeper.sid'\n"+
		"for a; do printf '%s\\n' \"$a\"; done >'"+out+"/keeper.args.tmp'\n"+
		"mv '"+out+"/keeper.args.tmp' '"+out+"/keeper.args'\n")
	for _, f := range []string{agent, keeper} {
		if err := os.Chmod(f, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	ts := config.Defaults().TaskScope
	unit := "delta-agent-task-tsk_w-run_w.scope"
	body := taskOwnWrapperScript(ts, b, unit, "", shellQuote(agent),
		taskScopeKeeperCommand(keeper, unit, ts.OOMScoreAdjust, nil, b.keeperMode()))
	wrapper := filepath.Join(dir, "claude")
	writeTestFile(t, wrapper, body)
	cmd := exec.Command(sh, append([]string{wrapper}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	if o, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wrapper: %v\n%s\n%s", err, o, body)
	}
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(out, name))
		return strings.TrimSpace(string(b))
	}
	run := ownWrapperRun{agentPID: read("agent.pid"), wrapped: read("agent.env"), args: read("agent.args"), agentSID: read("agent.sid")}
	if strings.Contains(strings.Join(env, " "), taskWrappedEnv+"="+unit) {
		// A nested call starts no keeper; give a wrong one time to show.
		time.Sleep(200 * time.Millisecond)
		if k := read("keeper.args"); k != "" {
			t.Fatalf("nested call started a keeper: %q", k)
		}
		return run
	}
	deadline := time.Now().Add(10 * time.Second)
	for read("keeper.args") == "" {
		if time.Now().After(deadline) {
			t.Fatal("keeper never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	run.keeper = strings.Split(read("keeper.args"), "\n")
	run.keeperSID = read("keeper.sid")
	return run
}

// The wrapper really makes, limits and joins the cgroup, and starts the
// keeper with the cgroup before it moves in; a cgroup it cannot make leaves
// the keeper ranking by tree; a nested call runs the agent in place. Each
// passes the agent's arguments as given and sets the marker.
func TestTaskOwnWrapperRuns(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell on this host")
	}
	tasks := filepath.Join(t.TempDir(), "platform", "tasks")
	if err := os.MkdirAll(tasks, 0o755); err != nil {
		t.Fatal(err)
	}
	unit := "delta-agent-task-tsk_w-run_w.scope"
	cg := filepath.Join(tasks, unit)
	b := taskBound{kind: boundCgroup, cgroupDir: tasks, nested: "/platform/tasks"}
	args := []string{"--model", "a b", "$HOME", `${X}`, "$$", ""}
	wantArgs := "[--model][a b][$HOME][${X}][$$][]"

	run := runOwnWrapper(t, sh, b, nil, args...)
	if run.args != wantArgs || run.wrapped != unit {
		t.Errorf("agent got args %s and marker %q", run.args, run.wrapped)
	}
	if procs, _ := os.ReadFile(filepath.Join(cg, "cgroup.procs")); strings.TrimSpace(string(procs)) != run.agentPID {
		t.Errorf("cgroup.procs = %q, want the agent's pid %s", procs, run.agentPID)
	}
	for file, want := range map[string]string{"memory.high": "4294967296", "memory.max": "6442450944"} {
		if got, _ := os.ReadFile(filepath.Join(cg, file)); string(got) != want {
			t.Errorf("%s = %q, want %s", file, got, want)
		}
	}
	if want := []string{run.agentPID, unit, "500", "cgroup", cg}; strings.Join(run.keeper, " ") != strings.Join(want, " ") {
		t.Errorf("keeper args = %q, want %q", run.keeper, want)
	}
	// It removes the cgroup after the run, so the pane's signals to the
	// agent's group must not reach it: a session of its own.
	if _, err := exec.LookPath("setsid"); err == nil && runtime.GOOS == "linux" &&
		(run.keeperSID == "" || run.keeperSID == run.agentSID) {
		t.Errorf("cgroup keeper in session %q, the agent's is %q", run.keeperSID, run.agentSID)
	}

	if os.Geteuid() != 0 {
		// A cgroup that cannot be made: tree ranks, no cgroup left behind.
		if err := os.RemoveAll(cg); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(tasks, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(tasks, 0o755) })
		run = runOwnWrapper(t, sh, b, nil, args...)
		if run.args != wantArgs || len(run.keeper) != 5 || run.keeper[3] != "tree" {
			t.Errorf("unmade cgroup: args %s, keeper %q", run.args, run.keeper)
		}
		if _, err := os.Stat(cg); err == nil {
			t.Errorf("unmade cgroup exists")
		}
		if err := os.Chmod(tasks, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// A nested call under this run: the agent in place, no keeper, no
	// cgroup.
	if err := os.RemoveAll(cg); err != nil {
		t.Fatal(err)
	}
	run = runOwnWrapper(t, sh, b, []string{taskWrappedEnv + "=" + unit}, args...)
	if run.args != wantArgs || run.wrapped != unit {
		t.Errorf("nested: args %s, marker %q", run.args, run.wrapped)
	}
	if _, err := os.Stat(cg); err == nil {
		t.Errorf("nested call made a cgroup")
	}
	// Another run's marker (a server restarted from a task's pane) is not
	// this run's: a full start.
	run = runOwnWrapper(t, sh, b, []string{taskWrappedEnv + "=delta-agent-task-other-run.scope"}, args...)
	if run.wrapped != unit || len(run.keeper) != 5 || run.keeper[3] != "cgroup" {
		t.Errorf("another run's marker: marker %q, keeper %q", run.wrapped, run.keeper)
	}

	// OOM ranks alone.
	run = runOwnWrapper(t, sh, taskBound{kind: boundRanks}, nil, args...)
	if run.args != wantArgs || strings.Join(run.keeper, " ") != run.agentPID+" "+unit+" 500 tree" {
		t.Errorf("ranks: args %s, keeper %q", run.args, run.keeper)
	}
}

// fakeOwnProc writes a fake /proc for procs with a full stat line (the
// start time is field 22) and returns its root.
func fakeOwnProc(t *testing.T, root string, self int, procs []keeperProc, cg map[int]string) string {
	t.Helper()
	proc := filepath.Join(root, "proc")
	status := func(name string, uid int) string {
		return fmt.Sprintf("Name:\t%s\nUid:\t%d\t%d\t%d\t%d\n", name, uid, uid, uid, uid)
	}
	writeTestFile(t, filepath.Join(proc, "self", "status"), status("sh", self))
	for _, p := range procs {
		dir := filepath.Join(proc, strconv.Itoa(p.pid))
		writeTestFile(t, filepath.Join(dir, "status"), status(p.comm, p.euid))
		// pid (comm) state ppid pgrp session tty tpgid flags minflt cminflt
		// majflt cmajflt utime stime cutime cstime priority nice threads
		// itrealvalue starttime ...
		writeTestFile(t, filepath.Join(dir, "stat"), fmt.Sprintf(
			"%d (%s) S %d %d %d 0 -1 4194560 100 0 0 0 1 1 0 0 20 0 1 0 %d 1000 100\n",
			p.pid, p.comm, p.ppid, p.pid, p.pid, 7000+p.pid))
		writeTestFile(t, filepath.Join(dir, "oom_score_adj"), "0")
		if c, ok := cg[p.pid]; ok {
			writeTestFile(t, filepath.Join(dir, "cgroup"), "0::"+c+"\n")
		}
		if p.exe != "" {
			bin := filepath.Join(root, "bin", p.exe)
			if _, err := os.Stat(bin); err != nil {
				writeTestFile(t, bin, "#!/bin/sh\n")
			}
			if err := os.Symlink(bin, filepath.Join(dir, "exe")); err != nil {
				t.Fatal(err)
			}
		}
	}
	return proc
}

// startKeeper runs the keeper on fake roots with args after the wrapper's
// pid, unit and rank.
func startKeeper(t *testing.T, sh, proc, cgroot string, args ...string) (*exec.Cmd, chan error) {
	t.Helper()
	keeper := filepath.Join(filepath.Dir(proc), "keeper")
	writeTestFile(t, keeper, taskScopeKeeperScriptAt(proc, cgroot))
	cmd := exec.Command(sh, append([]string{keeper}, args...)...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
	})
	return cmd, done
}

// waitRanks waits until every pid of want is at 500 in proc.
func waitRanks(t *testing.T, proc string, want []int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		raised := true
		for _, p := range want {
			raised = raised && rankOf(proc, p) == "500"
		}
		if raised {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("keeper did not raise %v in time", want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func rankOf(proc string, pid int) string {
	b, _ := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "oom_score_adj"))
	return string(b)
}

func waitExit(t *testing.T, done chan error, what string) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("keeper exited with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("keeper did not exit after %s", what)
	}
}

// Without a cgroup the keeper ranks the wrapper pid's descendants by parent
// pid: the agent and its own server stay at 0, a process outside the tree
// is never touched, and the keeper ends with the agent.
func TestTaskScopeKeeperTreeMode(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell on this host")
	}
	if _, err := exec.LookPath("awk"); err != nil {
		t.Skip("no awk on this host")
	}
	const me = 1000
	procs := []keeperProc{
		{pid: 100, ppid: 50, euid: me, comm: "opencode", exe: "opencode"},
		{pid: 101, ppid: 100, euid: me, comm: "opencode", exe: "opencode"},
		{pid: 102, ppid: 100, euid: me, comm: "bash", exe: "bash"},
		{pid: 9, ppid: 102, euid: me, comm: "x) S 100 (y", exe: "node"},
		{pid: 1003, ppid: 9, euid: me, comm: "node", exe: "node"},
		{pid: 104, ppid: 1, euid: me, comm: "other agent", exe: "claude"},
		{pid: 50, ppid: 1, euid: me, comm: "zsh", exe: "zsh"},
	}
	root := t.TempDir()
	proc := fakeOwnProc(t, root, me, procs, nil)
	_, done := startKeeper(t, sh, proc, filepath.Join(root, "cgroup"), "100", "u.scope", "500", "tree")
	waitRanks(t, proc, []int{102, 9, 1003})
	for _, p := range []int{100, 101, 104, 50} {
		if got := rankOf(proc, p); got != "0" {
			t.Errorf("process %d raised to %q", p, got)
		}
	}
	// A pid reused by another process is not the agent.
	writeTestFile(t, filepath.Join(proc, "100", "stat"), "100 (new) S 1 100 100 0 -1 4194560 100 0 0 0 1 1 0 0 20 0 1 0 99999 1000 100\n")
	waitExit(t, done, "the agent's pid was reused")
}

// With Delta Agent's own cgroup the keeper ranks the cgroup's processes and
// ends once the cgroup is empty; when the wrapper could not join it (the
// folder is gone) it ranks by tree instead.
func TestTaskScopeKeeperCgroupMode(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell on this host")
	}
	if _, err := exec.LookPath("awk"); err != nil {
		t.Skip("no awk on this host")
	}
	const me = 1000
	const unit = "delta-agent-task-tsk_c-run_c.scope"
	procs := []keeperProc{
		{pid: 100, ppid: 50, euid: me, comm: "claude", exe: "claude"},
		{pid: 101, ppid: 100, euid: me, comm: "bash", exe: "bash"},
		// Left the tree (a double fork) but not the cgroup.
		{pid: 102, ppid: 1, euid: me, comm: "vite", exe: "node"},
	}
	t.Run("joined", func(t *testing.T) {
		root := t.TempDir()
		cgroot := filepath.Join(root, "cgroup")
		cg := filepath.Join(cgroot, "platform", "tasks", unit)
		proc := fakeOwnProc(t, root, me, procs, map[int]string{100: "/platform/tasks/" + unit})
		writeTestFile(t, filepath.Join(cg, "cgroup.procs"), "100\n101\n102\n")
		_, done := startKeeper(t, sh, proc, cgroot, "100", unit, "500", "cgroup", cg)
		waitRanks(t, proc, []int{101, 102})
		if got := rankOf(proc, 100); got != "0" {
			t.Errorf("agent raised to %q", got)
		}
		// Emptied, the cgroup goes (here a plain folder whose files the
		// kernel would not have: removed by the test after a try or two,
		// as the kernel lets go of an ended process not yet reaped).
		writeTestFile(t, filepath.Join(cg, "cgroup.procs"), "")
		select {
		case err := <-done:
			t.Fatalf("keeper gave up on a cgroup it could not remove yet: %v", err)
		case <-time.After(300 * time.Millisecond):
		}
		if err := os.RemoveAll(cg); err != nil {
			t.Fatal(err)
		}
		waitExit(t, done, "the cgroup emptied")
	})
	t.Run("not joined", func(t *testing.T) {
		root := t.TempDir()
		cgroot := filepath.Join(root, "cgroup")
		proc := fakeOwnProc(t, root, me, procs, map[int]string{100: "/platform/server"})
		_, done := startKeeper(t, sh, proc, cgroot, "100", unit, "500", "cgroup",
			filepath.Join(cgroot, "platform", "tasks", unit))
		waitRanks(t, proc, []int{101})
		if got := rankOf(proc, 102); got != "0" {
			t.Errorf("a process outside the tree was raised by tree: %q", got)
		}
		if err := os.RemoveAll(filepath.Join(proc, "100")); err != nil {
			t.Fatal(err)
		}
		waitExit(t, done, "the agent ended")
	})
}

// The keeper ends when its wrapper/agent pid is gone, even while the scope's
// cgroup.procs is still readable and holds a child.
func TestTaskScopeKeeperEndsWhenAgentPidIsGone(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell on this host")
	}
	if _, err := exec.LookPath("awk"); err != nil {
		t.Skip("no awk on this host")
	}
	const me = 1000
	const unit = "delta-agent-task-tsk_g-run_g.scope"
	nested := "/platform/tasks/" + unit
	root := t.TempDir()
	cgroot := filepath.Join(root, "cgroup")
	procs := []keeperProc{
		{pid: 100, ppid: 50, euid: me, comm: "claude", exe: "claude"},
		{pid: 101, ppid: 100, euid: me, comm: "node", exe: "node"},
	}
	proc := fakeOwnProc(t, root, me, procs, map[int]string{100: nested, 101: nested})
	writeTestFile(t, filepath.Join(cgroot, filepath.FromSlash(nested), "cgroup.procs"), "100\n101\n")
	_, done := startKeeper(t, sh, proc, cgroot, "100", unit, "500")
	waitRanks(t, proc, []int{101})
	if err := os.RemoveAll(filepath.Join(proc, "100")); err != nil {
		t.Fatal(err)
	}
	waitExit(t, done, "the agent pid was gone")
}

// A keeper that finds itself inside its own scope exits instead of ranking or
// holding the scope open.
func TestTaskScopeKeeperExitsInsideItsOwnScope(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell on this host")
	}
	const me = 1000
	const unit = "delta-agent-task-tsk_h-run_h.scope"
	nested := "/platform/tasks/" + unit
	root := t.TempDir()
	cgroot := filepath.Join(root, "cgroup")
	procs := []keeperProc{
		{pid: 100, ppid: 50, euid: me, comm: "claude", exe: "claude"},
		{pid: 101, ppid: 100, euid: me, comm: "node", exe: "node"},
	}
	proc := fakeOwnProc(t, root, me, procs, map[int]string{100: nested, 101: nested})
	writeTestFile(t, filepath.Join(proc, "self", "cgroup"), "0::"+nested+"\n")
	writeTestFile(t, filepath.Join(cgroot, filepath.FromSlash(nested), "cgroup.procs"), "100\n101\n")
	_, done := startKeeper(t, sh, proc, cgroot, "100", unit, "500")
	waitExit(t, done, "the keeper was inside its own scope")
	if got := rankOf(proc, 101); got != "0" {
		t.Errorf("a process in the keeper's scope was raised to %q", got)
	}
}

// A keeper whose watched cgroup holds only itself and its descendants cannot
// keep that cgroup alive: it exits instead of spinning forever.
func TestTaskScopeKeeperDoesNotKeepItselfAlive(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell on this host")
	}
	const me = 1000
	const unit = "delta-agent-task-tsk_i-run_i.scope"
	nested := "/platform/tasks/" + unit
	root := t.TempDir()
	cgroot := filepath.Join(root, "cgroup")
	proc := fakeOwnProc(t, root, me, []keeperProc{
		{pid: 100, ppid: 50, euid: me, comm: "claude", exe: "claude"},
		{pid: 101, ppid: 100, euid: me, comm: "node", exe: "node"},
	}, map[int]string{100: nested, 101: nested})
	keeper := filepath.Join(root, "keeper")
	writeTestFile(t, keeper, taskScopeKeeperScriptAt(proc, cgroot))
	cg := filepath.Join(cgroot, filepath.FromSlash(nested))
	pidfile, gofile := filepath.Join(root, "pid"), filepath.Join(root, "go")
	launcher := filepath.Join(root, "launch.sh")
	writeTestFile(t, launcher, "#!/bin/sh\nprintf '%s\\n' \"$$\" >'"+pidfile+"'\n"+
		"while [ ! -e '"+gofile+"' ]; do sleep 0.02; done\n"+
		"exec "+shellQuote(sh)+" "+shellQuote(keeper)+" 100 "+shellQuote(unit)+" 500 cgroup "+shellQuote(cg)+"\n")
	if err := os.Chmod(launcher, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sh, launcher)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var keeperPID int
	deadline := time.Now().Add(10 * time.Second)
	for keeperPID == 0 {
		if b, err := os.ReadFile(pidfile); err == nil {
			keeperPID, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		if time.Now().After(deadline) {
			t.Fatal("launcher did not write its pid")
		}
		time.Sleep(10 * time.Millisecond)
	}
	status := func(name string, uid int) string {
		return fmt.Sprintf("Name:\t%s\nUmask:\t0022\nState:\tS (sleeping)\nUid:\t%d\t%d\t%d\t%d\nGid:\t%d\t%d\t%d\t%d\n",
			name, uid, uid, uid, uid, uid, uid, uid, uid)
	}
	writeProc := func(pid, ppid int, name string) {
		dir := filepath.Join(proc, strconv.Itoa(pid))
		writeTestFile(t, filepath.Join(dir, "status"), status(name, me))
		writeTestFile(t, filepath.Join(dir, "stat"), fmt.Sprintf(
			"%d (%s) S %d %d %d 0 -1 4194560 100 0 0 0 1 1 0 0 20 0 1 0 %d 1000 100\n",
			pid, name, ppid, pid, pid, 7000+pid))
		writeTestFile(t, filepath.Join(dir, "cgroup"), "0::"+nested+"\n")
		writeTestFile(t, filepath.Join(dir, "oom_score_adj"), "0")
	}
	writeProc(keeperPID, 1, ".oomwatch")
	const child = 999999
	writeProc(child, keeperPID, "sleep")
	writeTestFile(t, filepath.Join(cg, "cgroup.procs"), fmt.Sprintf("%d\n%d\n", keeperPID, child))
	writeTestFile(t, gofile, "")
	waitExit(t, done, "the keeper and its child were all that was left in the cgroup")
}

// The keeper parses as POSIX sh in every mode it is started in; dash is
// what Debian's /bin/sh is, the image's included.
func TestTaskOwnScriptsParseWithSh(t *testing.T) {
	ts := config.Defaults().TaskScope
	dir := t.TempDir()
	scripts := map[string]string{
		"cgroup": taskOwnWrapperScript(ts, taskBound{kind: boundCgroup, cgroupDir: "/sys/fs/cgroup/platform/tasks", nested: "/platform/tasks"},
			"u.scope", agentKeepPrelude(), "'/bin/claude'", taskScopeKeeperCommand("/k", "u.scope", 500, nil, ` "$keep" "$cg"`)),
		"ranks":       taskOwnWrapperScript(ts, taskBound{kind: boundRanks}, "u.scope", "", "'/bin/claude'", ""),
		"check":       checkCgroupPrelude(ts, "", "/sys/fs/cgroup/platform/tasks/c.scope"),
		"check-ranks": checkRanksPrelude(500),
		"probe":       taskBoundProbeScript,
	}
	for _, name := range []string{"sh", "dash", "bash"} {
		shell, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		for script, body := range scripts {
			path := filepath.Join(dir, script)
			writeTestFile(t, path, body)
			if out, err := exec.Command(shell, "-n", path).CombinedOutput(); err != nil {
				t.Errorf("%s: %s does not parse: %v\n%s\n%s", name, script, err, out, body)
			}
		}
	}
}

// A run started where no systemd user manager runs gets the cgroup wrapper
// when the machine delegates a cgroup, and the start event names it.
func TestPrepareTaskScopeWithoutSystemd(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	cgroot := stubTaskBoundTree(t, "/platform/server", true)
	dataDir := t.TempDir()
	o, _ := newTestOrchestrator(t)
	setConfig(o, func(c *config.Config) {
		c.Storage.DataDir = dataDir
		c.TaskScope.Enabled = boolp(true)
	})
	if _, err := exec.LookPath("claude"); err != nil {
		bin := t.TempDir()
		writeTestFile(t, filepath.Join(bin, "claude"), "#!/bin/sh\n")
		if err := os.Chmod(filepath.Join(bin, "claude"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	task, run := model.Task{ID: "tsk_own"}, model.Run{ID: "run_own", AgentKind: "claude"}
	scope, err := o.prepareTaskScope(context.Background(), task, run)
	if err != nil || scope == nil {
		t.Fatalf("prepareTaskScope = %+v, %v", scope, err)
	}
	unit := taskScopeUnit(task.ID, run.ID)
	if scope.Bound != boundCgroup || scope.Unit != unit {
		t.Fatalf("scope = %+v, want Delta Agent's own cgroup %s", scope, unit)
	}
	body, err := os.ReadFile(filepath.Join(scope.Dir, "claude"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"cg=" + shellQuote(filepath.Join(cgroot, "platform", "tasks", unit)),
		filepath.Join(scope.Dir, taskScopeKeeperName),
		" 500 \"$keep\" \"$cg\" ",
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("wrapper lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(string(body), "systemd-run") {
		t.Errorf("wrapper runs systemd-run:\n%s", body)
	}

	// Without the delegated folder: OOM ranks, no unit.
	stubTaskBoundTree(t, "/", false)
	scope, err = o.prepareTaskScope(context.Background(), task, run)
	if err != nil || scope == nil || scope.Bound != boundRanks || scope.Unit != "" {
		t.Fatalf("ranks: scope = %+v, %v", scope, err)
	}
}

// The sweep removes the empty cgroups ended runs and checks left in the
// tasks folder, never one younger than a minute (a wrapper may be about to
// join it), one that still holds something, or one Delta Agent did not name.
func TestSweepTaskCgroups(t *testing.T) {
	cgroot := stubTaskBoundTree(t, "/platform/server", true)
	tasks := filepath.Join(cgroot, "platform", "tasks")
	o, _ := newTestOrchestrator(t)
	setConfig(o, func(c *config.Config) {
		c.Storage.DataDir = t.TempDir()
		c.TaskScope.Enabled = boolp(true)
	})
	old := time.Now().Add(-2 * time.Minute)
	mk := func(name string, at time.Time) string {
		dir := filepath.Join(tasks, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	ended := mk("delta-agent-task-tsk_a-run_a.scope", old)
	check := mk("delta-agent-check-tsk_a-chr_a.scope", old)
	fresh := mk("delta-agent-task-tsk_b-run_b.scope", time.Now())
	foreign := mk("build.scope", old)
	busy := mk("delta-agent-task-tsk_c-run_c.scope", old)
	writeTestFile(t, filepath.Join(busy, "cgroup.procs"), "42\n")
	if err := os.Chtimes(busy, old, old); err != nil {
		t.Fatal(err)
	}

	o.sweepTaskCgroupsOn(context.Background(), o.localHost())
	for _, gone := range []string{ended, check} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s not removed: %v", filepath.Base(gone), err)
		}
	}
	for _, kept := range []string{fresh, foreign, busy} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%s removed: %v", filepath.Base(kept), err)
		}
	}

	// Task scopes off: nothing is touched.
	setConfig(o, func(c *config.Config) { c.TaskScope.Enabled = boolp(false) })
	again := mk("delta-agent-task-tsk_d-run_d.scope", old)
	o.sweepTaskCgroupsOn(context.Background(), o.localHost())
	if _, err := os.Stat(again); err != nil {
		t.Errorf("swept with task scopes off: %v", err)
	}
}
