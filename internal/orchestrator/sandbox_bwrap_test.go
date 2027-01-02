//go:build linux

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/checkrun"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/taskhome"
	"deltaagent.app/delta-agent/internal/transcript"
)

func containersOff(c *config.Config) { c.Container.Enabled = false }

// stubBwrap puts a program in bubblewrap's place; body "" is none at all.
func stubBwrap(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bwrap")
	if body != "" {
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := sandboxBwrap
	sandboxBwrap = path
	t.Cleanup(func() { sandboxBwrap = old })
}

// needBubblewrap skips a test that starts real sandboxes where that cannot be.
func needBubblewrap(t *testing.T) {
	t.Helper()
	if _, err := sandbox.Bubblewrap(context.Background(), "bwrap"); err != nil {
		t.Skipf("no usable bubblewrap here: %v", err)
	}
	useSandboxLauncher(t)
}

// Without an engine the start fails with the reason and what to do; the agent
// never runs on the host instead.
func TestSandboxWithoutAnEngineFailsTheStart(t *testing.T) {
	const current = `[ "$1" = --version ] && { echo bubblewrap 0.11.0; exit 0; }` + "\n"
	for _, tc := range []struct {
		name, bwrap string
		mutate      func(*config.Config)
		want        []string
	}{
		{"missing", "", nil, []string{"is not installed", "install the package bubblewrap"}},
		{"old", "echo bubblewrap 0.6.1", nil, []string{"0.6.1 is too old", "newer bubblewrap"}},
		{"blocked", current + "echo 'bwrap: setting up uid map: Permission denied' >&2; exit 1", nil, []string{"setting up uid map: Permission denied"}},
		{"agent user", current, func(c *config.Config) { c.AgentUser.Name = "someone" }, []string{"[agent_user]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubBwrap(t, tc.bwrap)
			l := launchInProject(t, true, "claude", model.PermissionAsk, func(c *config.Config) {
				containersOff(c)
				if tc.mutate != nil {
					tc.mutate(c)
				}
			})
			if l.task.Status != model.TaskFailed {
				t.Fatalf("task is %s", l.task.Status)
			}
			for _, want := range append(tc.want, "[container]", "switch the project's sandbox off") {
				if !strings.Contains(l.task.Error, want) {
					t.Errorf("error lacks %q: %s", want, l.task.Error)
				}
			}
			if n := len(l.fake.startArgs()); n != 0 {
				t.Errorf("%d agents started", n)
			}
			run := model.Run{ID: "run_x", Sandbox: &model.SandboxRecipe{}}
			if _, err := l.o.prepareRunScope(context.Background(), l.o.localHost(), l.task, run); !errors.Is(err, errSandboxNoEngine) {
				t.Errorf("prepareRunScope = %v", err)
			}
		})
	}
}

// bubblewrap that works alone but not for this run also fails the start.
func TestSandboxThatDoesNotStartFailsTheStart(t *testing.T) {
	needBubblewrap(t)
	stubBwrap(t, `for a; do [ "$a" = --seccomp ] && { echo 'bwrap: no such luck' >&2; exit 1; }; done
exec bwrap "$@"`)
	l := launchInProject(t, true, "claude", model.PermissionAsk, containersOff)
	if l.task.Status != model.TaskFailed || !strings.HasPrefix(l.task.Error, "sandbox: ") || !strings.Contains(l.task.Error, "no such luck") {
		t.Fatalf("task = %s %q", l.task.Status, l.task.Error)
	}
	if n := len(l.fake.startArgs()); n != 0 {
		t.Fatalf("%d agents started", n)
	}
}

// A runner has no bubblewrap engine: without containers the start is refused
// before anything reaches it.
func TestSandboxOnRunnerWithoutContainers(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_box", nil)
	run := model.Run{ID: "run_box", RunnerID: fm.id, Sandbox: &model.SandboxRecipe{}}
	var refused *RunnerUnsupportedError
	if _, err := o.prepareRunScope(context.Background(), fm.host, model.Task{ID: "tsk_box", RunnerID: fm.id}, run); !errors.As(err, &refused) {
		t.Fatalf("prepareRunScope = %v", err)
	}
}

// mustSpec is the box that l's run started in.
func mustSpec(t *testing.T, l sandboxLaunch) sandbox.Spec {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(l.dataDir, taskScopeRootName, l.task.ID, "bin", ".sandbox", l.run.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec sandbox.Spec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	return spec
}

// With the switch on and containers off every mode starts in bubblewrap: the
// recipe is the run's, the agent's home the sandbox's, and nothing of the
// container engine is used.
func TestLaunchInBubblewrap(t *testing.T) {
	needBubblewrap(t)
	for _, mode := range model.PermissionModes {
		t.Run(mode, func(t *testing.T) {
			l := launchInProject(t, true, "claude", mode, containersOff)
			if l.task.Status == model.TaskFailed {
				t.Fatalf("start failed: %s", l.task.Error)
			}
			if l.run.Sandbox == nil || l.event["sandbox"] == nil || l.event["sandbox_engine"] != "bubblewrap" || l.event["container"] != nil {
				t.Fatalf("recipe %+v, run.starting %v", l.run.Sandbox, l.event)
			}
			if !strings.Contains(l.wrapper, sandbox.CommandExec) {
				t.Errorf("wrapper:\n%s", l.wrapper)
			}
			if starts := l.fake.startArgs(); len(starts) != 1 || !hasArgs(starts[0], permissionLaunchFor("claude", mode).Args) {
				t.Errorf("arguments %q", starts)
			}
			home := taskhome.AgentDir(l.dataDir, "claude")
			if got := l.o.runHome(l.run); got != home {
				t.Errorf("home = %s", got)
			}
			if got := l.o.transcriptsOf(l.run).Home(); got != home {
				t.Errorf("transcripts under %s", got)
			}
			if dir, err := l.o.toolCallsDirOn(l.o.localHost().forRun(l.run), l.run.ID); err != nil || !within(dir, home) {
				t.Errorf("records in %s, %v", dir, err)
			}
			// The recipe no longer needs the switch, as in a container.
			if env := l.o.runAgentEnv(l.task, l.run, "tok"); env[claudeConfigDirEnvName] != "" {
				t.Errorf("the operator's account folder reaches the sandbox: %v", env)
			}
		})
	}
}

// Without containers a task has the same homes as in one: its own where its
// agent can sign in there, with no more than that agent's sign-in, else its
// agent's.
func TestHomesInBubblewrap(t *testing.T) {
	needBubblewrap(t)
	signIns := func(l *sandboxLaunch) {
		signInFile(t, l.dataDir, "codex", "auth.json")
		signInFile(t, l.dataDir, "agy", "antigravity-oauth-token")
	}
	for _, tc := range []struct {
		name, kind string
		before     func(*sandboxLaunch)
		own        bool
		flag       string
	}{
		{"codex", "codex", signIns, true, "--bind"},
		{"agy", "agy", signIns, true, "--ro-bind"},
		{"claude with a held sign-in", "claude", holdClaude(t), true, ""},
		{"claude with its own", "claude", signIns, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := launchInProject(t, true, tc.kind, model.PermissionAsk, containersOff, tc.before)
			if l.task.Status == model.TaskFailed {
				t.Fatalf("start failed: %s", l.task.Error)
			}
			home := taskhome.AgentDir(l.dataDir, tc.kind)
			if tc.own {
				home = taskhome.Dir(l.dataDir, l.task.ID)
			}
			etc := filepath.Join(filepath.Dir(home), "etc")
			if shared := l.o.conf().Container.Home; slices.Contains(mustSpec(t, l).Args, shared) {
				t.Errorf("the box has the container home %s", shared)
			}
			if got := l.o.runHome(l.run); got != home || l.run.Sandbox.OwnHome() != tc.own {
				t.Errorf("the server reads %s, want %s; recipe %+v", got, home, l.run.Sandbox.Mounts)
			}
			spec := mustSpec(t, l)
			if !hasArgs(spec.Args, []string{"--bind", home, home}) || !slices.Contains(spec.Set, "HOME="+home) {
				t.Errorf("home %s is not the box's: %q %q", home, spec.Args, spec.Set)
			}
			if passwd, err := os.ReadFile(filepath.Join(etc, "passwd")); err != nil || !strings.Contains(string(passwd), ":"+home+":") {
				t.Errorf("passwd names another home: %s %v", passwd, err)
			}
			for _, agent := range []string{"codex", "agy"} {
				dir := taskhome.SignInDir(l.dataDir, agent)
				if want := agent == tc.kind; slices.Contains(spec.Args, dir) != want || want && !hasArgs(spec.Args, []string{tc.flag, dir, dir}) {
					t.Errorf("sign-in of %s, want %v %s: %q", agent, want, tc.flag, spec.Args)
				}
			}
			// A command beside the task, such as its checks, has its home and no
			// sign-in.
			row := model.CheckRun{TaskID: l.task.ID, RunID: l.run.ID, Dir: l.repo}
			if got, err := l.o.checkHome(context.Background(), l.o.localHost(), row); err != nil || got != home {
				t.Errorf("checks have %s, %v", got, err)
			}
		})
	}
	l := launchInProject(t, true, "codex", model.PermissionAsk, containersOff)
	if l.task.Status != model.TaskFailed || !strings.Contains(l.task.Error, "container login codex --sandbox") || len(l.fake.startArgs()) != 0 {
		t.Errorf("without a sign-in: %s %q", l.task.Status, l.task.Error)
	}
}

// Switching the sandbox on moves a task to the home sandboxed tasks share, so
// its conversation is not there to resume.
func TestBubblewrapHomeIsNotTheOperators(t *testing.T) {
	needBubblewrap(t)
	l := launchInProject(t, false, "claude", model.PermissionAsk, containersOff)
	ctx := context.Background()
	if l.o.runHomeChanges(ctx, l.task, l.run) {
		t.Error("the same home counts as another")
	}
	if _, err := l.o.SetProjectSandbox(ctx, l.task.ProjectID, true); err != nil {
		t.Fatal(err)
	}
	if !l.o.runHomeChanges(ctx, l.task, l.run) {
		t.Error("the sandbox's home counts as the operator's")
	}
}

// A direct network is the container engine's. In bubblewrap it would be this
// machine's, so the start is refused; Read only never has one.
func TestDirectNetworkIsRefusedInBubblewrap(t *testing.T) {
	needBubblewrap(t)
	direct := model.SandboxDirect
	own := SandboxProjectInput{Network: &direct}
	l := launchWithSandbox(t, true, own, "claude", model.PermissionFull, containersOff)
	if l.task.Status != model.TaskFailed || !strings.Contains(l.task.Error, errSandboxDirectBox.Error()) || len(l.fake.startArgs()) != 0 {
		t.Errorf("task %s %q, starts %v", l.task.Status, l.task.Error, l.fake.startArgs())
	}
	if l = launchWithSandbox(t, true, own, "claude", model.PermissionReadOnly, containersOff); l.task.Status == model.TaskFailed || l.run.Sandbox.Network != "" {
		t.Errorf("Read only: task %s %q, recipe %+v", l.task.Status, l.task.Error, l.run.Sandbox)
	}
	// A run that got its recipe while containers were on.
	recipe, err := sandboxRecipe(model.PermissionAsk, sandboxValues{Network: direct}, sandboxTask{AgentKind: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.o.newBox(context.Background(), "", l.repo, recipe, gitguard.TaskSpec{}); !errors.Is(err, errSandboxDirectBox) {
		t.Errorf("newBox = %v", err)
	}
}

func TestTaskGitFolderGoesWithTheSwitchWithoutContainers(t *testing.T) {
	needBubblewrap(t)
	switchOffAndRetry(t, containersOff)
}

// Tool folders and the workspace never open Delta Agent's own files to an
// agent.
func TestBubblewrapRefusesOwnState(t *testing.T) {
	needBubblewrap(t)
	ctx, repo, tools := context.Background(), newGitRepo(t), t.TempDir()
	boxOf := func(mutate func(*config.Config)) (sandbox.Box, error) {
		dataDir := t.TempDir()
		base := containerConfig(t, dataDir)
		o, _, _ := newPhase3Test(t, func(c *config.Config) {
			base(c)
			containersOff(c)
			mutate(c)
		})
		return o.newBox(ctx, "", repo, nil, gitguard.TaskSpec{})
	}
	box, err := boxOf(func(c *config.Config) { c.Sandbox.ToolFolders = []string{tools} })
	if err != nil || !slices.ContainsFunc(box.Tools, func(m container.Mount) bool { return m.Source == tools && m.ReadOnly }) {
		t.Fatalf("tools %+v, %v", box.Tools, err)
	}
	if _, err := boxOf(func(c *config.Config) { c.Sandbox.ToolFolders = []string{c.Storage.DataDir} }); err == nil || !strings.Contains(err.Error(), "own state") {
		t.Errorf("the data directory as a tool folder: %v", err)
	}
	if _, err := boxOf(func(c *config.Config) { c.Sandbox.ToolFolders = []string{filepath.Dir(c.Storage.DataDir)} }); err == nil {
		t.Error("a folder above the data directory as a tool folder")
	}
	link := filepath.Join(t.TempDir(), "tools")
	if _, err := boxOf(func(c *config.Config) {
		if err := os.Symlink(c.Storage.DataDir, link); err != nil {
			t.Fatal(err)
		}
		c.Sandbox.ToolFolders = []string{link}
	}); err == nil {
		t.Error("a link to the data directory as a tool folder")
	}
	sandboxSelf = func() (string, error) { return filepath.Join(repo, "bin", "delta-agent"), nil }
	if _, err := boxOf(func(*config.Config) {}); err == nil || !strings.Contains(err.Error(), "the program this server runs from") {
		t.Errorf("the server's program in the workspace: %v", err)
	}
}

// A check of a sandboxed run runs in the sandbox, and nowhere when that does
// not work.
func TestCheckOfABubblewrapRun(t *testing.T) {
	needBubblewrap(t)
	l := launchInProject(t, true, "claude", model.PermissionAsk, containersOff)
	marker := filepath.Join(t.TempDir(), "outside")
	row := model.CheckRun{ID: "chk_1", TaskID: l.task.ID, RunID: l.run.ID, Dir: l.repo,
		Command: "echo in > checked; echo out > " + marker + "; [ -e " + filepath.Join(l.dataDir, taskScopeRootName) + " ] && echo state; pwd"}
	res := l.o.runCheckHere(context.Background(), row, 30*time.Second)
	if res.status != model.CheckPassed || strings.Contains(res.output, "state") || !strings.Contains(res.output, l.repo) {
		t.Fatalf("check = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(l.repo, "checked")); err != nil {
		t.Errorf("the check cannot write its checkout: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the check wrote outside its checkout")
	}
	// The repository is the task's no more: the check reads it and no more.
	git := row
	git.Command = "git log -1 --format=tformat:read && ! git commit -q --allow-empty -m check && ! git config core.fsmonitor /bin/false"
	if res := l.o.runCheckHere(context.Background(), git, 30*time.Second); res.status != model.CheckPassed || !strings.Contains(res.output, "read") {
		t.Errorf("git in a check = %+v", res)
	}
	stubBwrap(t, "")
	row.Command = "echo ran > " + filepath.Join(l.repo, "unboxed")
	if res := l.o.runCheckHere(context.Background(), row, 30*time.Second); res.status != model.CheckError || !strings.Contains(res.reason, "bubblewrap") {
		t.Errorf("without bubblewrap the check is %+v", res)
	}
	if _, err := os.Stat(filepath.Join(l.repo, "unboxed")); err == nil {
		t.Error("the check ran on the host")
	}
}

// The commands a start gives an agent's CLI run in the run's sandbox.
func TestRunInBubblewrap(t *testing.T) {
	needBubblewrap(t)
	l := launchInProject(t, true, "claude", model.PermissionReadOnly, containersOff)
	cli := filepath.Join(t.TempDir(), "cli")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\necho \"$1 $HOME $SHOWN\"; echo x > written || echo kept\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := l.o.runInBox(context.Background(), l.run, l.repo, cli, []string{"SHOWN=yes"}, func(bin string) []string { return []string{bin, "models"} })
	if want := "models " + taskhome.AgentDir(l.dataDir, "claude") + " yes\nkept\n"; err != nil || string(out) != want {
		t.Fatalf("runInBox = %q, %v; want %q", out, err, want)
	}
}

// The recipe's limits hold for the run's scope, the relay keeps the agent's
// rank, and ending the pane's process ends everything in the sandbox.
func TestLiveSandboxLimitsAndStop(t *testing.T) {
	needBubblewrap(t)
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if err := exec.Command("systemctl", "--user", "show-environment").Run(); err != nil || runtimeDir == "" {
		t.Skip("no systemd user manager here")
	}
	const probe = `sh -c 'sleep 300.488; :' & echo started; exec sleep 300.487`
	live := liveSandbox(t, liveBubblewrap, model.PermissionAsk, probe, false, nil, func(c *config.Config) {
		t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
		on := true
		c.TaskScope.Enabled = &on
		c.TaskScope.MemoryHigh, c.TaskScope.MemoryMax, c.Container.CPUs = "300M", "400M", "1.5"
		c.TaskScope.OOMScoreAdjust = 900
		// A slice of its own: in a task of Delta Agent the wrapper would
		// take the call for a nested one and make no scope.
		c.TaskScope.Slice = "deltaagenttest.slice"
	})
	scope, cmd := live.scope, live.cmd
	if scope.Bound != boundSystemd || scope.Unit == "" {
		t.Fatalf("bound by %q, unit %q", scope.Bound, scope.Unit)
	}
	checkrun.SetSession(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		for _, unit := range []string{scope.Unit, "deltaagenttest.slice"} {
			_ = exec.Command("systemctl", "--user", "stop", unit).Run()
		}
	})
	if _, err := out.Read(make([]byte, 16)); err != nil {
		t.Fatal(err)
	}
	show, err := exec.Command("systemctl", "--user", "show", scope.Unit, "-p", "MemoryMax,MemoryHigh,CPUQuotaPerSecUSec,ControlGroup").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"MemoryMax=" + strconv.Itoa(400<<20), "MemoryHigh=" + strconv.Itoa(300<<20), "CPUQuotaPerSecUSec=1.5"} {
		if !strings.Contains(string(show), want) {
			t.Errorf("the scope lacks %s:\n%s", want, show)
		}
	}
	_, rest, _ := strings.Cut(string(show), "ControlGroup=")
	group, _, _ := strings.Cut(rest, "\n")
	if !strings.HasSuffix(group, scope.Unit) {
		t.Fatalf("no scope %s:\n%s", scope.Unit, show)
	}
	procs := filepath.Join("/sys/fs/cgroup", group, "cgroup.procs")
	pids := func() (list []string) {
		raw, _ := os.ReadFile(procs)
		return strings.Fields(string(raw))
	}
	inside := pids()
	if len(inside) < 3 {
		t.Fatalf("processes in the scope: %v", inside)
	}
	// Only what the agent starts gets the raised rank. bubblewrap around it
	// and the relay to its gateway do not.
	ranks := func() map[string][]string {
		out := map[string][]string{}
		for _, pid := range pids() {
			cmdline, _ := os.ReadFile(filepath.Join("/proc", pid, "cmdline"))
			rank, _ := os.ReadFile(filepath.Join("/proc", pid, "oom_score_adj"))
			what := "other"
			for name, part := range map[string]string{"agent": "300.487", "child": "300.488", "relay": "sandbox-relay", "bwrap": "claude\x00--"} {
				if strings.Contains(string(cmdline), part) {
					what = name
				}
			}
			out[what] = append(out[what], strings.TrimSpace(string(rank)))
		}
		return out
	}
	deadline := time.Now().Add(10 * time.Second)
	got := ranks()
	for !slices.Contains(got["child"], "900") && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		got = ranks()
	}
	if len(got["child"]) == 0 || slices.ContainsFunc(got["child"], func(r string) bool { return r != "900" }) {
		t.Errorf("what the agent started is not ranked: %v", got)
	}
	for _, name := range []string{"agent", "relay", "bwrap"} {
		if len(got[name]) == 0 || slices.Contains(got[name], "900") {
			t.Errorf("%s has the rank of what the agent starts, or is not there: %v", name, got)
		}
	}
	if err := syscall.Kill(cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	deadline = time.Now().Add(10 * time.Second)
	for len(pids()) > 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if left := pids(); len(left) > 0 {
		t.Errorf("left in the scope after the end: %v", left)
	}
}

// TestLiveSandboxInSandbox starts an agent whose CLI has a sandbox of its own.
// Where AppArmor lets none start inside another, the start fails and says what
// to choose instead.
func TestLiveSandboxInSandbox(t *testing.T) {
	needBubblewrap(t)
	if _, err := exec.LookPath("socat"); err != nil {
		t.Skip("Claude Code's own sandbox needs socat")
	}
	o, _ := liveServer(t, liveBubblewrap, nil)
	recipe, err := sandboxRecipe(model.PermissionSandbox, combineSandbox(o.conf(), model.SandboxSettings{}, nil), sandboxTask{AgentKind: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: "tsk_live_nested", RepoPath: newGitRepo(t), AgentKind: "claude"}
	run := model.Run{ID: "run_live_nested", TaskID: task.ID, AgentKind: "claude", PermissionMode: model.PermissionSandbox, Sandbox: recipe}
	_, _, err = liveCommand(o, liveBubblewrap, task, run, "true")
	if !sandbox.AppArmorRestricts() {
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), "AppArmor") || !strings.Contains(err.Error(), "modes that work here: Read only, Ask first, Auto-edit, Full auto") || strings.Contains(err.Error(), "kernel") {
		t.Fatalf("the start said: %v", err)
	}
}

// What a machine cannot hold is not in the recipe a run says it got.
func TestSandboxLimitsAreWhatIsHeld(t *testing.T) {
	asked := model.SandboxLimits{CPUs: "2", MemoryMax: "4G", MemoryHigh: "3G", SwapMax: "1G"}
	o, _, _ := newPhase3Test(t, func(c *config.Config) { on := true; c.TaskScope.Enabled = &on })
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir()) // no user manager
	stubTaskBoundTree(t, "/plain", false)
	if got := o.heldLimits(context.Background(), "tsk_a", asked); got != (model.SandboxLimits{}) {
		t.Errorf("ranks alone hold %+v", got)
	}
	root := stubTaskBoundTree(t, "/plt/server", true)
	if got := o.heldLimits(context.Background(), "tsk_a", asked); got.MemoryMax != "4G" || got.CPUs != "" {
		t.Errorf("a cgroup without the cpu controller holds %+v", got)
	}
	writeTestFile(t, filepath.Join(root, "plt", "tasks", "cgroup.subtree_control"), "cpu memory pids\n")
	if got := o.heldLimits(context.Background(), "tsk_a", asked); got != asked {
		t.Errorf("a cgroup with both holds %+v", got)
	}
	// Nor does the recipe name a source for a limit that is not there.
	recipe := &model.SandboxRecipe{Limits: asked, From: &model.SandboxFrom{CPUs: "project", Memory: "task"}}
	from := recipe.From
	writeTestFile(t, filepath.Join(root, "plt", "tasks", "cgroup.subtree_control"), "memory pids\n")
	o.holdRecipe(context.Background(), "tsk_a", recipe)
	if recipe.Limits.CPUs != "" || recipe.From.CPUs != "" || recipe.From.Memory != "task" || from.CPUs != "project" {
		t.Errorf("held %+v from %+v", recipe.Limits, recipe.From)
	}
	for in, want := range map[string]string{"1.5": "150%", "0.005": "1%", "": "", "x": ""} {
		if got := cpuQuota(in); got != want {
			t.Errorf("cpuQuota(%q) = %q, want %q", in, got, want)
		}
	}
	if got, want := (taskBound{kind: boundSystemd}).keeperMode("/usr/bin/bwrap", "/opt/me"), ` scope '' '/usr/bin/bwrap' '/opt/me'`; got != want {
		t.Errorf("keeperMode = %q, want %q", got, want)
	}
}

// The installed CLIs start in the sandbox. It reads only their versions, and
// runs only with SANDBOX_LIVE_CLIS=1.
func TestLiveSandboxCLIs(t *testing.T) {
	if os.Getenv("SANDBOX_LIVE_CLIS") == "" {
		t.Skip("set SANDBOX_LIVE_CLIS=1 to start the installed CLIs")
	}
	home := os.Getenv("HOME")
	needBubblewrap(t)
	l := launchInProject(t, true, "claude", model.PermissionAsk, containersOff)
	for kind, binary := range map[string]string{
		transcript.AgentClaude: filepath.Join(home, ".local", "bin", "claude"), transcript.AgentCodex: "codex",
		transcript.AgentOpenCode: filepath.Join(home, ".opencode", "bin", "opencode"), transcript.AgentAgy: filepath.Join(home, ".local", "bin", "agy"),
	} {
		out, err := l.o.runInBox(context.Background(), l.run, l.repo, binary, nil, func(bin string) []string { return []string{bin, "--version"} })
		if err != nil {
			t.Errorf("%s: %v", kind, err)
			continue
		}
		t.Logf("%s: %s", kind, strings.TrimSpace(string(out)))
	}
}
