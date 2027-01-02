package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// allSystemdRun is a current systemd-run, which accepts all a scope is given.
var allSystemdRun = systemdRunSupport{noExpand: true, oomPolicy: true}

// The wrapper starts systemd-run in the foreground, so the pane keeps its
// terminal, sets the agent's OOM rank before the scope exists, and starts the
// keeper that ranks its descendants above it.
func TestTaskScopeScript(t *testing.T) {
	ts := config.Defaults().TaskScope
	got := taskScopeScript(ts, "/usr/bin/systemd-run", "/usr/local/bin/claude",
		"/data/task-scope/tsk_a/bin/.oomwatch", "delta-agent-task-tsk_a-run_b.scope",
		"Delta Agent task tsk_a run run_b (claude)", allSystemdRun)
	for _, want := range []string{
		"#!/bin/sh\n",
		taskCgroupReadSh + "case \"$cg\" in\n  *deltaagent-tasks.slice/delta-agent-task-*.scope*)\n",
		"    printf '%s' 500 >/proc/self/oom_score_adj 2>/dev/null || true\n",
		"    exec '/usr/local/bin/claude' \"$@\";;\n",
		"printf '%s' 0 >/proc/self/oom_score_adj 2>/dev/null || true\n",
		"( '/data/task-scope/tsk_a/bin/.oomwatch' \"$$\" 'delta-agent-task-tsk_a-run_b.scope' 500 </dev/null >/dev/null 2>&1 & ) &\n",
		"wait \"$!\" 2>/dev/null || true\n",
		"exec '/usr/bin/systemd-run' --user --scope --quiet --collect --expand-environment=no --slice 'deltaagent-tasks.slice'",
		"--unit 'delta-agent-task-tsk_a-run_b.scope'",
		"-p 'MemoryHigh=4G' -p 'MemoryMax=6G' -p 'MemorySwapMax=1G' -p 'OOMPolicy=continue'",
		"-- '/usr/local/bin/claude' \"$@\"\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("script missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "OOMScoreAdjust") {
		t.Errorf("script uses the unsupported scope property:\n%s", got)
	}

	// An empty swap limit omits the property rather than passing an empty one.
	ts.MemorySwapMax = ""
	got = taskScopeScript(ts, "/usr/bin/systemd-run", "/bin/claude", "/tmp/.oomwatch", "u.scope", "d", systemdRunSupport{oomPolicy: true})
	if strings.Contains(got, "MemorySwapMax") {
		t.Errorf("empty memory_swap_max should be omitted:\n%s", got)
	}
	// A systemd-run that does not know the switch (before systemd 254, which
	// does not expand in scope mode) is not given it.
	if strings.Contains(got, "expand-environment") {
		t.Errorf("switch passed to a systemd-run without it:\n%s", got)
	}
	// The OOM policy does not depend on the optional swap limit.
	if !strings.Contains(got, "-p 'OOMPolicy=continue' -- '/bin/claude'") {
		t.Errorf("OOMPolicy=continue missing without a swap limit:\n%s", got)
	}
}

// A wrapper shadows the configured binary's name for the built-in host and,
// on herdr, the kind too: herdr types the kind's canonical executable.
func TestAgentWrapperNames(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kind      string
		binary    string
		kindTyped bool
		want      string
	}{
		{"direct binary", "sleeper", "sleep", false, "sleep"},
		{"herdr binary and kind", "sleeper", "sleep", true, "sleep,sleeper"},
		{"herdr binary path", "sleeper", "/opt/bin/sleep", true, "sleep,sleeper"},
		{"herdr same name", "sleeper", "sleeper", true, "sleeper"},
		{"built-in", "claude", "claude", true, "claude"},
		{"herdr cursor", "cursor", "my-cursor", true, "my-cursor,cursor,cursor-agent"},
		{"herdr kiro", "kiro", "my-kiro", true, "my-kiro,kiro,kiro-cli"},
		{"herdr cursor canonical binary", "cursor", "cursor-agent", true, "cursor-agent,cursor"},
		{"unsafe kind", "../sleep", "sleep", true, "sleep"},
	} {
		if got := strings.Join(agentWrapperNames(tc.kind, tc.binary, tc.kindTyped), ","); got != tc.want {
			t.Errorf("%s: agentWrapperNames(%q, %q, %v) = %q, want %q", tc.name, tc.kind, tc.binary, tc.kindTyped, got, tc.want)
		}
	}
}

// The agent must rank below its own children inside the scope. The
// nested-call branch stays at the descendants' rank; the scope-start branch
// sets the agent low, starts the keeper with the agent's pid and unit, and
// only then execs systemd-run.
func TestTaskScopeScriptRanksAgentBelowChildren(t *testing.T) {
	ts := config.Defaults().TaskScope
	got := taskScopeScript(ts, "/usr/bin/systemd-run", "/bin/claude", "/tmp/.oomwatch", "u.scope", "d", allSystemdRun)
	caseIdx := strings.Index(got, taskCgroupReadSh)
	agentIdx := strings.Index(got, "printf '%s' 0 >/proc/self/oom_score_adj")
	keeperIdx := strings.Index(got, "( '/tmp/.oomwatch' \"$$\" 'u.scope' 500")
	scopeIdx := strings.Index(got, "exec '/usr/bin/systemd-run'")
	if caseIdx < 0 || agentIdx < 0 || keeperIdx < 0 || scopeIdx < 0 {
		t.Fatalf("script lacks one of the rank steps:\n%s", got)
	}
	if !(caseIdx < agentIdx && agentIdx < keeperIdx && keeperIdx < scopeIdx) {
		t.Errorf("agent rank, keeper and systemd-run are out of order:\n%s", got)
	}
	if strings.Contains(got[caseIdx:agentIdx], "printf '%s' 0") {
		t.Errorf("the nested-call branch lowers a descendant to the agent rank:\n%s", got)
	}
	if n := strings.Count(got, "printf '%s' 0 >/proc/self/oom_score_adj"); n != 1 {
		t.Errorf("agent rank written %d times, want once:\n%s", n, got)
	}
	if !strings.Contains(got[:agentIdx], "printf '%s' 500 >/proc/self/oom_score_adj") {
		t.Errorf("the nested-call branch does not set the descendants' rank:\n%s", got)
	}
	if taskScopeAgentOOMScoreAdjust >= ts.OOMScoreAdjust {
		t.Errorf("agent rank %d is not below the descendants' rank %d",
			taskScopeAgentOOMScoreAdjust, ts.OOMScoreAdjust)
	}
}

// The keeper skips the wrapper's pid and the agent's, raises everyone else in
// the scope's cgroup, and loops until that cgroup is gone. It runs outside
// the scope, so it never execs the agent and never starts a second scope.
func TestTaskScopeKeeperScript(t *testing.T) {
	got := taskScopeKeeperScript()
	for _, want := range []string{
		"pid=$1\n",
		"unit=$2\n",
		"adj=$3\n",
		"proc='/proc'\n",
		"cgroot='/sys/fs/cgroup'\n",
		"trap '' INT QUIT\n",
		`printf '%s' 0 >"$proc/self/oom_score_adj"`,
		`done 2>/dev/null <"$proc/$pid/cgroup"`,
		`*/"$unit") scope="$cgroot/$cg"`,
		`done 2>/dev/null <"$proc/$1/status"`,
		"euid self\nme=$u\n",
		`[ "$p" = "$pid" ] || [ "$p" = "$agent" ] || own "$p" || printf '%s' "$adj" 2>/dev/null >"$proc/$p/oom_score_adj"`,
		`[ "$pp" = "$agent" ] || return 1`,
		`[ "$proc/$1/exe" -ef "$proc/$agent/exe" ] && return 0`,
		"done 2>/dev/null <\"$procs\"",
		"[ -r \"$procs\" ]",
		"while alive; do",
		"mode=${4:-scope}\n",
		"tick=0.1\n",
		"sleep \"$tick\"",
		"  else\n    exit 0\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("keeper missing %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{"exec '$", "\nexec /", "systemctl"} {
		if strings.Contains(got, bad) {
			t.Errorf("keeper must not start anything (%q):\n%s", bad, got)
		}
	}
	for _, want := range []string{
		"watched()",
		"mine()",
		"other()",
		`[ "$scope" = "$cgroot/$self" ]`,
		"if [ \"$mode\" = scope ] && ! watched; then",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("keeper lacks %q:\n%s", want, got)
		}
	}
}

// A wrapper can run with a PATH that holds no cat (a doctor check ran one
// under a minimal PATH and missed the nested-call branch, starting a keeper
// inside its own scope). The cgroup read uses shell builtins.
func TestTaskScopeCgroupReadUsesBuiltins(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell on this host")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "read.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+taskCgroupReadSh+"printf '%s\\n' \"$cg\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// No PATH at all: cat would fail and leave cg empty.
	cmd := exec.Command(sh, script)
	cmd.Env = []string{"PATH=" + filepath.Join(dir, "nothing")}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	want := ""
	if raw, err := os.ReadFile("/proc/self/cgroup"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if rest, ok := strings.CutPrefix(line, "0::"); ok {
				want = strings.TrimPrefix(rest, "/")
			}
		}
	}
	if got := strings.TrimSpace(string(out)); got != want {
		t.Errorf("builtin cgroup read = %q, want %q", got, want)
	}
	for name, body := range map[string]string{
		"systemd": taskScopeScript(config.Defaults().TaskScope, "/usr/bin/systemd-run", "/bin/claude",
			"/tmp/.oomwatch", "u.scope", "d", allSystemdRun),
		"cgroup": taskOwnWrapperScript(config.Defaults().TaskScope,
			taskBound{kind: boundCgroup, cgroupDir: "/sys/fs/cgroup/platform/tasks", nested: "/platform/tasks"},
			"u.scope", "", "'/bin/claude'", taskScopeKeeperCommand("/tmp/.oomwatch", "u.scope", 500, nil, ` "$keep" "$cg"`)),
	} {
		if strings.Contains(body, "cat /proc/self/cgroup") || strings.Contains(body, "$(cat") {
			t.Errorf("%s wrapper reads cgroup with cat:\n%s", name, body)
		}
		if !strings.Contains(body, taskCgroupReadSh) {
			t.Errorf("%s wrapper lacks the builtin cgroup read:\n%s", name, body)
		}
	}
}

// keeperProc is one process in a fake /proc for the rank keeper.
type keeperProc struct {
	pid, ppid  int
	ruid, euid int
	comm       string
	// exe names the fake executable /proc/<pid>/exe links to; empty leaves
	// the link out.
	exe string
}

// runKeeperOnFakeTree writes a fake /proc and cgroup tree holding procs, all
// in one scope, runs the keeper on it for the wrapper's pid as a process of
// euid self, and returns each process's oom_score_adj once the keeper has
// raised want and the scope is gone. With stdin the keeper is read from its
// standard input, the way sudo starts it for an agent user.
func runKeeperOnFakeTree(t *testing.T, sh string, self, pid int, procs []keeperProc, want []int, stdin bool) map[int]string {
	t.Helper()
	root := t.TempDir()
	proc, cgroot := filepath.Join(root, "proc"), filepath.Join(root, "cgroup")
	const unit = "delta-agent-task-tsk_k-run_k.scope"
	cg := "user.slice/user-1000.slice/user@1000.service/platform.slice/deltaagent-tasks.slice/" + unit
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	status := func(name string, ruid, euid int) string {
		return fmt.Sprintf("Name:\t%s\nUmask:\t0022\nState:\tS (sleeping)\nUid:\t%d\t%d\t%d\t%d\nGid:\t%d\t%d\t%d\t%d\n",
			name, ruid, euid, euid, euid, ruid, euid, euid, euid)
	}
	write(filepath.Join(proc, "self", "status"), status("sh", self, self))
	var list strings.Builder
	for _, p := range procs {
		dir := filepath.Join(proc, strconv.Itoa(p.pid))
		write(filepath.Join(dir, "status"), status(p.comm, p.ruid, p.euid))
		write(filepath.Join(dir, "stat"), fmt.Sprintf(
			"%d (%s) S %d %d %d 0 -1 4194560 100 0 0 0 1 1 0 0 20 0 1 0 %d 1000 100\n",
			p.pid, p.comm, p.ppid, p.pid, p.pid, 7000+p.pid))
		write(filepath.Join(dir, "cgroup"), "0::/"+cg+"\n")
		write(filepath.Join(dir, "oom_score_adj"), "0")
		if p.exe != "" {
			bin := filepath.Join(root, "bin", p.exe)
			if _, err := os.Stat(bin); err != nil {
				write(bin, "#!/bin/sh\n")
			}
			if err := os.Symlink(bin, filepath.Join(dir, "exe")); err != nil {
				t.Fatal(err)
			}
		}
		fmt.Fprintf(&list, "%d\n", p.pid)
	}
	procsFile := filepath.Join(cgroot, filepath.FromSlash(cg), "cgroup.procs")
	write(procsFile, list.String())
	keeper := filepath.Join(root, "keeper")
	write(keeper, taskScopeKeeperScriptAt(proc, cgroot))

	args := []string{keeper, strconv.Itoa(pid), unit, "500"}
	if stdin {
		args = []string{"-s", strconv.Itoa(pid), unit, "500"}
	}
	cmd := exec.Command(sh, args...)
	if stdin {
		f, err := os.Open(keeper)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		cmd.Stdin = f
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	read := func(pid int) string {
		b, _ := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "oom_score_adj"))
		return string(b)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		raised := true
		for _, p := range want {
			raised = raised && read(p) == "500"
		}
		if raised {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			<-done
			t.Fatalf("keeper did not raise %v in time", want)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The pass that raised the last of want is finished before the keeper
	// sees the scope gone, so every process has had its turn.
	if err := os.Remove(procsFile); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("keeper exited with %v", err)
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatal("keeper did not exit after the scope was gone")
	}
	got := map[int]string{}
	for _, p := range procs {
		got[p.pid] = read(p.pid)
	}
	if adj, _ := os.ReadFile(filepath.Join(proc, "self", "oom_score_adj")); string(adj) != "0" {
		t.Errorf("keeper's own rank = %q, want 0", adj)
	}
	return got
}

// The keeper keeps the agent at its own rank and raises every other process
// in the scope. As the server's user the agent is the wrapper's pid. As an
// agent user it is the first process below the wrapper's pid (sudo, or
// sudo's use_pty monitor) that runs as the keeper's user, whatever the order
// of cgroup.procs and whatever a command name holds; a real or saved uid of
// the keeper's user does not count, only the effective one.
func TestTaskScopeKeeperFindsAgent(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell on this host")
	}
	const me, agentUser = 1000, 4242
	cases := []struct {
		name  string
		self  int
		procs []keeperProc
		agent int   // must stay at 0
		parts []int // the agent's own processes: must stay at 0 too
		want  []int // must be raised to 500
		stdin bool
	}{
		{
			name: "server user", self: me,
			procs: []keeperProc{
				{pid: 100, ppid: 50, ruid: me, euid: me, comm: "claude"},
				{pid: 101, ppid: 100, ruid: me, euid: me, comm: "node"},
				{pid: 102, ppid: 101, ruid: me, euid: me, comm: "a) b (c"},
			},
			agent: 100, want: []int{101, 102},
		},
		{
			name: "agent user under sudo", self: agentUser, stdin: true,
			procs: []keeperProc{
				{pid: 102, ppid: 101, ruid: agentUser, euid: agentUser, comm: "node"},
				{pid: 100, ppid: 50, ruid: me, euid: 0, comm: "sudo"},
				{pid: 103, ppid: 102, ruid: agentUser, euid: agentUser, comm: "x) S 100 (y"},
				{pid: 101, ppid: 100, ruid: agentUser, euid: agentUser, comm: "claude"},
			},
			agent: 101, want: []int{102, 103},
		},
		{
			name: "agent user under sudo use_pty", self: agentUser, stdin: true,
			procs: []keeperProc{
				{pid: 100, ppid: 50, ruid: me, euid: 0, comm: "sudo"},
				{pid: 101, ppid: 100, ruid: 0, euid: 0, comm: "sudo"},
				{pid: 102, ppid: 101, ruid: agentUser, euid: agentUser, comm: "claude"},
				{pid: 103, ppid: 102, ruid: agentUser, euid: agentUser, comm: "bash"},
			},
			agent: 102, want: []int{103},
		},
		{
			name: "agent user, sudo exec'd in place", self: agentUser, stdin: true,
			procs: []keeperProc{
				{pid: 100, ppid: 50, ruid: agentUser, euid: agentUser, comm: "claude"},
				{pid: 101, ppid: 100, ruid: agentUser, euid: agentUser, comm: "bash"},
			},
			agent: 100, want: []int{101},
		},
		{
			// OpenCode's TUI and the server it starts as its own child:
			// the server keeps the agent's rank; its PTY daemon,
			// a shell and the same binary run from that shell do not.
			name: "opencode server", self: me,
			procs: []keeperProc{
				{pid: 100, ppid: 50, ruid: me, euid: me, comm: "opencode", exe: "opencode"},
				{pid: 101, ppid: 100, ruid: me, euid: me, comm: "opencode", exe: "opencode"},
				{pid: 102, ppid: 101, ruid: me, euid: me, comm: "opencode-pty", exe: "opencode-pty"},
				{pid: 103, ppid: 102, ruid: me, euid: me, comm: "zsh", exe: "zsh"},
				{pid: 104, ppid: 103, ruid: me, euid: me, comm: "opencode", exe: "opencode"},
				{pid: 105, ppid: 100, ruid: me, euid: me, comm: "rg", exe: "rg"},
			},
			agent: 100, parts: []int{101}, want: []int{102, 103, 104, 105},
		},
		{
			name: "opencode server, agent user under sudo", self: agentUser, stdin: true,
			procs: []keeperProc{
				{pid: 100, ppid: 50, ruid: me, euid: 0, comm: "sudo", exe: "sudo"},
				{pid: 101, ppid: 100, ruid: agentUser, euid: agentUser, comm: "opencode", exe: "opencode"},
				{pid: 102, ppid: 101, ruid: agentUser, euid: agentUser, comm: "opencode", exe: "opencode"},
				{pid: 103, ppid: 102, ruid: agentUser, euid: agentUser, comm: "opencode-pty", exe: "opencode-pty"},
			},
			agent: 101, parts: []int{102}, want: []int{103},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runKeeperOnFakeTree(t, sh, tc.self, 100, tc.procs, tc.want, tc.stdin)
			if got[tc.agent] != "0" {
				t.Errorf("agent %d raised to %q; ranks %v", tc.agent, got[tc.agent], got)
			}
			if tc.agent != 100 && got[100] != "0" {
				t.Errorf("wrapper's pid 100 (sudo) written: %q", got[100])
			}
			for _, p := range tc.want {
				if got[p] != "500" {
					t.Errorf("process %d at %q, want 500; ranks %v", p, got[p], got)
				}
			}
			for _, p := range tc.parts {
				if got[p] != "0" {
					t.Errorf("agent's own process %d raised to %q; ranks %v", p, got[p], got)
				}
			}
		})
	}
}

// Both generated scripts are POSIX sh; a syntax error would turn every start
// into a bare shell error instead of an agent.
func TestTaskScopeScriptsParseWithSh(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell on this host")
	}
	dir := t.TempDir()
	scripts := map[string]string{
		"wrapper": taskScopeScript(config.Defaults().TaskScope, "/usr/bin/systemd-run",
			"/bin/claude", filepath.Join(dir, taskScopeKeeperName), "u.scope", "d", allSystemdRun),
		"keeper": taskScopeKeeperScript(),
	}
	for name, body := range scripts {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(sh, "-n", path).CombinedOutput(); err != nil {
			t.Errorf("%s does not parse: %v\n%s\n%s", name, err, out, body)
		}
	}
}

// One OOM-killed child must not stop the agent's scope: systemd's
// default OOMPolicy for a scope is stop, which ended the run with the child.
// The nested-call branch runs inside the existing scope and passes no
// properties at all.
func TestTaskScopeScriptKeepsAgentOnOOMKill(t *testing.T) {
	got := taskScopeScript(config.Defaults().TaskScope, "/usr/bin/systemd-run", "/bin/claude", "/tmp/.oomwatch", "u.scope", "d", allSystemdRun)
	if n := strings.Count(got, "OOMPolicy="); n != 1 {
		t.Fatalf("OOMPolicy appears %d times, want once:\n%s", n, got)
	}
	for _, bad := range []string{"OOMPolicy=stop", "OOMPolicy=kill"} {
		if strings.Contains(got, bad) {
			t.Errorf("script sets %s:\n%s", bad, got)
		}
	}
	scope := got[strings.Index(got, "exec '/usr/bin/systemd-run'"):]
	if !strings.Contains(scope, "-p 'OOMPolicy=continue'") || strings.Index(scope, "OOMPolicy") > strings.Index(scope, " -- ") {
		t.Errorf("OOMPolicy=continue is not a systemd-run property:\n%s", got)
	}
}

// An agent-user scope ranks its agent below its children too. This
// account cannot write the oom_score_adj of the agent user's processes, so the
// wrapper starts the keeper as the agent user, through sudo with the script on
// stdin, before systemd-run; the agent inherits rank 0 through sudo, the
// nested-call branch keeps the descendants' rank, and the scope still keeps
// the agent on an OOM kill.
func TestTaskWrapperScriptAgentUserScope(t *testing.T) {
	ts := config.Defaults().TaskScope
	id := &agentIdentity{Name: "platform-agent", Sudo: "/usr/bin/sudo"}
	keeper := taskScopeKeeperCommand("/data/task-scope/tsk_a/bin/.oomwatch", "u.scope", ts.OOMScoreAdjust, id, "")
	got := taskWrapperScript(ts, "/usr/bin/systemd-run", "u.scope", "d",
		agentKeepPrelude(), agentLaunchSnippet(id, "claude"), keeper, allSystemdRun)
	sudoAgent := `'/usr/bin/sudo' -n -u 'platform-agent' -H "--preserve-env=$platform_keep" -- /bin/sh -lc 'exec "$0" "$@"' 'claude' "$@"`
	keeperLine := "( '/usr/bin/sudo' -n -u 'platform-agent' -- /bin/sh -s \"$$\" 'u.scope' 500" +
		" <'/data/task-scope/tsk_a/bin/.oomwatch' >/dev/null 2>&1 & ) &\n"
	preludeIdx := strings.Index(got, "platform_keep=")
	caseIdx := strings.Index(got, taskCgroupReadSh)
	nestedIdx := strings.Index(got, "    printf '%s' 500 >/proc/self/oom_score_adj 2>/dev/null || true\n    exec "+sudoAgent+";;\n")
	agentIdx := strings.Index(got, "printf '%s' 0 >/proc/self/oom_score_adj")
	keeperIdx := strings.Index(got, keeperLine)
	waitIdx := strings.Index(got, "wait \"$!\" 2>/dev/null || true\n")
	scopeIdx := strings.Index(got, "exec '/usr/bin/systemd-run'")
	if preludeIdx < 0 || caseIdx < 0 || nestedIdx < 0 || agentIdx < 0 || keeperIdx < 0 || waitIdx < 0 || scopeIdx < 0 {
		t.Fatalf("wrapper lacks one of the rank steps:\n%s", got)
	}
	if !(preludeIdx < caseIdx && caseIdx < nestedIdx && nestedIdx < agentIdx &&
		agentIdx < keeperIdx && keeperIdx < waitIdx && waitIdx < scopeIdx) {
		t.Errorf("prelude, nested branch, agent rank, keeper and systemd-run are out of order:\n%s", got)
	}
	if n := strings.Count(got, "oom_score_adj"); n != 2 {
		t.Errorf("oom_score_adj written %d times, want twice (nested branch, agent):\n%s", n, got)
	}
	if !strings.Contains(got, "-p 'OOMPolicy=continue' -- "+sudoAgent+"\n") {
		t.Errorf("agent-user scope lacks OOMPolicy=continue before sudo:\n%s", got)
	}
	if sh, err := exec.LookPath("sh"); err == nil {
		path := filepath.Join(t.TempDir(), "claude")
		if err := os.WriteFile(path, []byte(got), 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(sh, "-n", path).CombinedOutput(); err != nil {
			t.Errorf("wrapper does not parse: %v\n%s", err, out)
		}
	}
}

// Run end to end with stand-ins for sudo and systemd-run, the agent-user
// wrapper hands the keeper the pid that becomes the scope's first process
// (sudo, the agent's parent) and the keeper's own source on stdin, starts it
// as the agent user without the run's environment, and then starts the agent
// through systemd-run and sudo with the pane's arguments.
func TestTaskWrapperScriptAgentUserStartsKeeper(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell on this host")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	writeExec := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// sudo logs its arguments and keeps what it was given on stdin.
	sudo := writeExec("sudo", `cat >"`+dir+`/stdin.$$"
printf 'sudo %s %s\n' "$$" "$*" >>"`+log+`"
`)
	// systemd-run logs its pid (the wrapper's, which it replaces) and runs
	// the command after "--" in place, as the real one does with --scope.
	systemdRun := writeExec("systemd-run", `printf 'systemd-run %s\n' "$$" >>"`+log+`"
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
shift
exec "$@"
`)
	keeperPath := filepath.Join(dir, taskScopeKeeperName)
	if err := writeTaskScopeFile(keeperPath, taskScopeKeeperScript()); err != nil {
		t.Fatal(err)
	}
	ts := config.Defaults().TaskScope
	// A slice of its own, so a test run inside a Delta Agent task's scope does
	// not take the nested-call branch.
	ts.Slice = "platform-wrapper-test.slice"
	id := &agentIdentity{Name: "platform-agent", Sudo: sudo}
	const unit = "delta-agent-task-tsk_w-run_w.scope"
	body := taskWrapperScript(ts, systemdRun, unit, "d", agentKeepPrelude(),
		agentLaunchSnippet(id, "claude"), taskScopeKeeperCommand(keeperPath, unit, ts.OOMScoreAdjust, id, ""), allSystemdRun)
	wrapper := filepath.Join(dir, "claude")
	if err := writeTaskScopeFile(wrapper, body); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sh, wrapper, "--resume", "two words")
	cmd.Env = append(os.Environ(), "DELTA_AGENT_TOKEN=secret-token", envPlatformAgentEnv+"=DELTA_AGENT_TOKEN")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wrapper: %v\n%s", err, out)
	}

	// The keeper's sudo runs in the background; wait for both calls.
	var lines []string
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(log)
		lines = strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(lines) >= 3 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	var scopePID, keeperCall, keeperSudoPID, agentCall string
	for _, line := range lines {
		f := strings.SplitN(line, " ", 3)
		switch {
		case f[0] == "systemd-run" && len(f) == 2:
			scopePID = f[1]
		case f[0] == "sudo" && len(f) == 3 && strings.Contains(f[2], "/bin/sh -s "):
			keeperSudoPID, keeperCall = f[1], f[2]
		case f[0] == "sudo" && len(f) == 3:
			agentCall = f[2]
		}
	}
	if scopePID == "" || keeperCall == "" || agentCall == "" {
		t.Fatalf("calls = %q", lines)
	}
	if want := "-n -u platform-agent -- /bin/sh -s " + scopePID + " " + unit + " 500"; keeperCall != want {
		t.Errorf("keeper started with %q, want %q (the pid systemd-run replaced)", keeperCall, want)
	}
	src, err := os.ReadFile(filepath.Join(dir, "stdin."+keeperSudoPID))
	if err != nil {
		t.Fatal(err)
	}
	if string(src) != taskScopeKeeperScript() {
		t.Errorf("keeper's stdin is not its script:\n%s", src)
	}
	if !strings.HasPrefix(agentCall, "-n -u platform-agent -H --preserve-env=TERM,") ||
		!strings.Contains(agentCall, ",DELTA_AGENT_TOKEN") ||
		!strings.HasSuffix(agentCall, " -- /bin/sh -lc exec \"$0\" \"$@\" claude --resume two words") {
		t.Errorf("agent started with %q", agentCall)
	}
	if strings.Contains(keeperCall, "preserve-env") {
		t.Errorf("keeper is handed the run's environment: %q", keeperCall)
	}
}

// With [agent_user] and a scope, prepareTaskScope installs the keeper beside
// the wrapper and the wrapper starts it as the agent user.
func TestPrepareTaskScopeAgentUserInstallsKeeper(t *testing.T) {
	stubAgentUser(t, true)
	stubTaskScopeRuntime(t)
	stubTaskScopeLookPath(t)
	dataDir := t.TempDir()
	o, _ := newTestOrchestrator(t)
	setConfig(o, func(c *config.Config) {
		agentUserConfig(dataDir)(c)
		enabled := true
		c.TaskScope.Enabled = &enabled
	})
	scope, err := o.prepareTaskScope(context.Background(), model.Task{ID: "tsk_au"}, model.Run{ID: "run_au", AgentKind: "claude"})
	if err != nil || scope == nil || scope.Agent == nil {
		t.Fatalf("prepareTaskScope = %+v, %v", scope, err)
	}
	keeper := filepath.Join(scope.Dir, taskScopeKeeperName)
	info, err := os.Stat(keeper)
	if err != nil {
		t.Fatalf("keeper not installed: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("keeper mode = %v, want 0700", info.Mode().Perm())
	}
	body, err := os.ReadFile(filepath.Join(scope.Dir, "claude"))
	if err != nil {
		t.Fatal(err)
	}
	want := "( '/usr/bin/sudo' -n -u 'platform-agent' -- /bin/sh -s \"$$\" '" + scope.Unit + "' 500 <'" + keeper + "' >/dev/null 2>&1 & ) &\n"
	if !strings.Contains(string(body), want) {
		t.Errorf("wrapper does not start the keeper as the agent user (%q):\n%s", want, body)
	}
}

func TestTaskScopePathLine(t *testing.T) {
	dir := "/home/me/.local/share/delta-agent/task-scope/tsk_a/bin"
	for _, shell := range []string{"bash", "zsh", "sh", "dash", "ksh", "mksh", "yash"} {
		want := " export PATH='" + dir + "':\"$PATH\"; hash -r 2>/dev/null"
		if got := taskScopePathLine(shell, dir); got != want {
			t.Errorf("%s = %q, want %q", shell, got, want)
		}
	}
	if got, want := taskScopePathLine("fish", dir), " set -gx PATH '"+dir+"' $PATH"; got != want {
		t.Errorf("fish = %q, want %q", got, want)
	}
	if got, want := taskScopePathLine("tcsh", dir), " setenv PATH '"+dir+"':$PATH; rehash"; got != want {
		t.Errorf("tcsh = %q, want %q", got, want)
	}
	if got := taskScopePathLine("nu", dir); got != "" {
		t.Errorf("unknown shell = %q, want empty", got)
	}
}

func TestTaskScopeUnitIsSafeAndUnique(t *testing.T) {
	got := taskScopeUnit("tsk_a/b", "run c")
	if got != "delta-agent-task-tsk_a-b-run-c.scope" {
		t.Errorf("unit = %q", got)
	}
	if a, b := taskScopeUnit("tsk_a", "run_1"), taskScopeUnit("tsk_a", "run_2"); a == b {
		t.Errorf("two runs share the unit %q", a)
	}
	// A systemd unit name may not contain a slash, and a scope name must end
	// in .scope.
	if strings.ContainsAny(got, "/ ") || !strings.HasSuffix(got, ".scope") {
		t.Errorf("unsafe unit name %q", got)
	}
}

// stubTaskScopeLookPath makes systemd-run resolvable on hosts that have no
// systemd user manager; the code only writes the wrapper in a test.
func stubTaskScopeLookPath(t *testing.T) {
	t.Helper()
	old := taskScopeLookPath
	taskScopeLookPath = func(name string) (string, error) {
		if name == "systemd-run" {
			return "/usr/bin/systemd-run", nil
		}
		return old(name)
	}
	t.Cleanup(func() { taskScopeLookPath = old })
}

// stubTaskScopeRuntime gives the test an XDG_RUNTIME_DIR with the user
// manager's private socket. The socket is never connected to; prepareTaskScope
// only checks that the manager exists.
func stubTaskScopeRuntime(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "systemd"), 0o755); err != nil {
		t.Fatal(err)
	}
	addr, err := net.ResolveUnixAddr("unix", filepath.Join(dir, "systemd", "private"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.ListenUnix("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", dir)
}

// A scoped run gets a wrapper directory first on the workspace PATH, a
// transient unit of its own, and the PATH is installed again in the pane after
// its rc files ran, before herdr types the agent name.
func TestStartInstallsTaskScope(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "") // default-account line includes the unset
	stubTaskScopeRuntime(t)
	stubTaskScopeLookPath(t)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Storage.DataDir = dataDir
		enabled := true
		c.TaskScope.Enabled = &enabled
	})
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	createSharedTask(t, st, "tsk_scope", repo)

	view, err := o.StartTask(context.Background(), "tsk_scope")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Run == nil {
		t.Fatal("start returned no run")
	}
	wantUnit := "delta-agent-task-tsk_scope-" + view.Run.ID + ".scope"
	wantDir := filepath.Join(dataDir, "task-scope", "tsk_scope", "bin")

	envs := fake.workspaceEnvs()
	if len(envs) != 1 {
		t.Fatalf("workspace envs = %d", len(envs))
	}
	if got := envs[0]["PATH"]; !strings.HasPrefix(got, wantDir+string(os.PathListSeparator)) {
		t.Errorf("PATH = %q, want %q first", got, wantDir)
	}
	if got := envs[0][envPlatformTaskScope]; got != wantUnit {
		t.Errorf("%s = %q, want %q", envPlatformTaskScope, got, wantUnit)
	}
	body, err := os.ReadFile(filepath.Join(wantDir, "claude"))
	if err != nil {
		t.Fatalf("read wrapper: %v", err)
	}
	if !strings.Contains(string(body), wantUnit) {
		t.Errorf("wrapper does not name %q:\n%s", wantUnit, body)
	}
	keeper := filepath.Join(wantDir, taskScopeKeeperName)
	kinfo, err := os.Stat(keeper)
	if err != nil {
		t.Fatalf("stat keeper: %v", err)
	}
	if kinfo.Mode()&0o111 == 0 {
		t.Errorf("keeper is not executable: %v", kinfo.Mode())
	}
	if !strings.Contains(string(body), keeper) {
		t.Errorf("wrapper does not name the keeper %q:\n%s", keeper, body)
	}

	want := []string{
		"pane.process_info",
		"pane.send_input  export PATH='" + wantDir + "':\"$PATH\"; hash -r 2>/dev/null enter",
		"pane.process_info",
		"pane.send_input  unalias claude 2>/dev/null; unset -f claude 2>/dev/null; unset CLAUDE_CONFIG_DIR enter",
		"agent.start",
	}
	if got := fake.paneCallLog(); !equalStrings(got, want) {
		t.Fatalf("pane calls = %q, want %q", got, want)
	}
}

// Disabling the scope leaves the pre-existing start path alone: no wrapper
// directory, no scope env, and only Claude's account override cleanup.
func TestStartWithoutTaskScopeKeepsOldPath(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Storage.DataDir = dataDir
		disabled := false
		c.TaskScope.Enabled = &disabled
	})
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	createSharedTask(t, st, "tsk_noscope", repo)

	if _, err := o.StartTask(context.Background(), "tsk_noscope"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	envs := fake.workspaceEnvs()
	if len(envs) != 1 {
		t.Fatalf("workspace envs = %d", len(envs))
	}
	if _, ok := envs[0][envPlatformTaskScope]; ok {
		t.Errorf("%s set with the scope disabled", envPlatformTaskScope)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "task-scope")); !os.IsNotExist(err) {
		t.Errorf("wrapper directory created with the scope disabled: %v", err)
	}
	want := []string{
		"pane.process_info",
		"pane.send_input  unalias claude 2>/dev/null; unset -f claude 2>/dev/null; unset CLAUDE_CONFIG_DIR enter",
		"agent.start",
	}
	if got := fake.paneCallLog(); !equalStrings(got, want) {
		t.Fatalf("pane calls = %q, want %q", got, want)
	}
}

// A scoped non-Claude run also clears an alias or function that would shadow
// the agent binary, because that would bypass the wrapper and the scope.
func TestScopedRunClearsAliasForNonClaude(t *testing.T) {
	stubTaskScopeRuntime(t)
	stubTaskScopeLookPath(t)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Storage.DataDir = dataDir
	})
	installFakeAgent(t, "opencode")
	fake.mu.Lock()
	fake.shell = "zsh"
	fake.mu.Unlock()
	if err := st.CreateTask(context.Background(), model.Task{
		ID: "tsk_scope_oc", Title: "scope", Prompt: "do", RepoPath: repo,
		AgentKind: "opencode", Status: model.TaskQueued,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	if _, err := o.StartTask(context.Background(), "tsk_scope_oc"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	var lines []string
	for _, call := range fake.paneCallLog() {
		if strings.Contains(call, "unalias opencode") {
			lines = append(lines, call)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("alias cleanup calls = %q", fake.paneCallLog())
	}
}

// OpenCode only runs its private server (and therefore its tool shells)
// inside the task scope, and only reads the workspace's
// OPENCODE_CONFIG_CONTENT (its compaction window), when --standalone is
// passed. With the scope off it is passed all the same.
func TestOpenCodeAlwaysStandalone(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	task := model.Task{AgentKind: "opencode", RepoPath: t.TempDir()}
	run := model.Run{AgentKind: "opencode", Resumed: true, AgentSessionID: "ses_x"}
	got, err := o.launchArgs(context.Background(), task, &run)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "--standalone --session ses_x" {
		t.Fatalf("scoped opencode args = %q", got)
	}
	setConfig(o, func(c *config.Config) {
		disabled := false
		c.TaskScope.Enabled = &disabled
	})
	run = model.Run{AgentKind: "opencode", Resumed: true, AgentSessionID: "ses_x"}
	if got, err = o.launchArgs(context.Background(), task, &run); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "--standalone --session ses_x" {
		t.Fatalf("unscoped opencode args = %q", got)
	}
}

// The server's PATH holds another run's wrapper directory when the server
// was restarted from a task's pane. On 1-2 Dec 2026 every OpenCode wrapper
// then started another task's wrapper instead of OpenCode, and that
// wrapper's "already inside a task scope" branch ran the agent at its
// children's rank. The new wrapper must start the real binary.
func TestPrepareTaskScopeSkipsAnotherRunsWrapper(t *testing.T) {
	stubTaskScopeRuntime(t)
	stubTaskScopeLookPath(t)
	o, _ := newTestOrchestrator(t)
	dataDir := t.TempDir()
	setConfig(o, func(c *config.Config) {
		c.Storage.DataDir = dataDir
		enabled := true
		c.TaskScope.Enabled = &enabled
	})
	real, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	first, err := o.prepareTaskScope(context.Background(), model.Task{ID: "tsk_first"}, model.Run{ID: "run_first", AgentKind: "claude"})
	if err != nil || first == nil {
		t.Fatalf("prepareTaskScope = %+v, %v", first, err)
	}
	// The other run's wrapper, under this data dir and copied somewhere
	// else, comes first on the server's PATH.
	moved := t.TempDir()
	body, err := os.ReadFile(filepath.Join(first.Dir, "claude"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moved, "claude"), body, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{first.Dir, moved, os.Getenv("PATH")}, string(os.PathListSeparator)))

	second, err := o.prepareTaskScope(context.Background(), model.Task{ID: "tsk_second"}, model.Run{ID: "run_second", AgentKind: "claude"})
	if err != nil || second == nil {
		t.Fatalf("prepareTaskScope = %+v, %v", second, err)
	}
	got, err := os.ReadFile(filepath.Join(second.Dir, "claude"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), first.Dir) || strings.Contains(string(got), moved) {
		t.Errorf("wrapper starts another wrapper:\n%s", got)
	}
	if !strings.Contains(string(got), "-- "+shellQuote(real)+` "$@"`) {
		t.Errorf("wrapper does not start the real binary %s:\n%s", real, got)
	}
	// The pane's PATH keeps neither the other run's directory nor a second
	// copy of its own.
	path := second.PathEnv(os.Getenv("PATH"))
	if strings.Contains(path, first.Dir) {
		t.Errorf("PATH keeps the other run's wrapper directory: %s", path)
	}
	if !strings.HasPrefix(path, second.Dir+string(os.PathListSeparator)) {
		t.Errorf("PATH does not start with the run's own wrapper directory: %s", path)
	}
}

func TestLookAgentBinary(t *testing.T) {
	root := t.TempDir()
	wrapperDir := filepath.Join(root, "data", "task-scope", "tsk_x", "bin")
	generated := filepath.Join(root, "copied")
	realDir := filepath.Join(root, "real")
	for _, d := range []string{wrapperDir, generated, realDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	wrapper := taskScopeScript(config.Defaults().TaskScope, "/usr/bin/systemd-run", "/bin/opencode", "", "u.scope", "d", systemdRunSupport{oomPolicy: true})
	for _, path := range []string{filepath.Join(wrapperDir, "opencode"), filepath.Join(generated, "opencode")} {
		if err := os.WriteFile(path, []byte(wrapper), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Not executable: skipped like exec.LookPath does.
	if err := os.WriteFile(filepath.Join(root, "opencode"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(realDir, "opencode")
	if err := os.WriteFile(real, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{wrapperDir, generated, "", "relative", root, realDir}, string(os.PathListSeparator)))
	if got, err := lookAgentBinary("opencode"); err != nil || got != real {
		t.Errorf("lookAgentBinary = %q, %v; want %q", got, err, real)
	}
	t.Setenv("PATH", wrapperDir)
	if got, err := lookAgentBinary("opencode"); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("only a wrapper on PATH: lookAgentBinary = %q, %v; want ErrNotFound", got, err)
	}
}

func TestWithoutTaskScopeDirs(t *testing.T) {
	sep := string(os.PathListSeparator)
	in := strings.Join([]string{
		"/home/u/.local/share/delta-agent/task-scope/tsk_a/bin",
		"/usr/bin",
		"/tmp/platform-smoke-1/data/task-scope/tsk_b/bin/",
		"/home/u/task-scope/bin",
		"/home/u/.opencode/bin",
	}, sep)
	want := strings.Join([]string{"/usr/bin", "/home/u/task-scope/bin", "/home/u/.opencode/bin"}, sep)
	if got := withoutTaskScopeDirs(in); got != want {
		t.Errorf("withoutTaskScopeDirs = %q, want %q", got, want)
	}
	if got := withoutTaskScopeDirs(""); got != "" {
		t.Errorf("empty PATH = %q", got)
	}
}

// A server restarted from a task's pane drops that run's wrapper directory
// from its own PATH, so `opencode api`, `claude --version` and the processes
// it starts find the real agents (a live check on 3 Dec 2026 failed
// every OpenCode start in `opencode api session.create` before this).
func TestScrubTaskScopePath(t *testing.T) {
	sep := string(os.PathListSeparator)
	stale := "/home/u/.local/share/delta-agent/task-scope/tsk_old/bin"
	t.Setenv("PATH", strings.Join([]string{stale, "/usr/bin", "/home/u/.opencode/bin"}, sep))
	dropped := ScrubTaskScopePath()
	if len(dropped) != 1 || dropped[0] != stale {
		t.Errorf("dropped = %q, want [%s]", dropped, stale)
	}
	if got, want := os.Getenv("PATH"), "/usr/bin"+sep+"/home/u/.opencode/bin"; got != want {
		t.Errorf("PATH = %q, want %q", got, want)
	}
	if dropped := ScrubTaskScopePath(); len(dropped) != 0 {
		t.Errorf("second scrub dropped %q", dropped)
	}
}
