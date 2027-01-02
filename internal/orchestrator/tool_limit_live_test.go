//go:build linux

package orchestrator

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/checkrun"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/mcp/mcptest"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/sandbox"
)

const (
	liveToolMax  = "96M"
	liveToolCall = "answered"
	// liveToolEat in the home of a program makes its next call take memory
	// without end, in a child of the program.
	liveToolEat = "eat"
)

// TestLiveToolMemory lets a real program in bubblewrap take memory without end.
// It is stopped at its limit, the agent reads why, and another task, another
// program of the same task and that of the other task go on. Once in systemd
// scopes, where a server that is killed follows, and once in cgroups of
// Delta Agent's own, as in its container image. Each program takes up to 96M:
//
//	TOOL_MEMORY_LIVE=1 go test -v -run TestLiveToolMemory ./internal/orchestrator
func TestLiveToolMemory(t *testing.T) {
	if os.Getenv("TOOL_MEMORY_LIVE") != "1" {
		t.Skip("set TOOL_MEMORY_LIVE=1 to let programs run into their memory limit")
	}
	systemdRun, why := TaskScopeRunner()
	if systemdRun == "" {
		t.Skip(why.Text(nil))
	}
	if _, err := sandbox.Bubblewrap(context.Background(), "bwrap"); err != nil {
		t.Skipf("no usable bubblewrap here: %v", err)
	}
	t.Run("systemd scope", func(t *testing.T) { liveToolMemory(t, boundSystemd) })
	t.Run("own cgroup", func(t *testing.T) {
		// A delegated scope stands in for the container: the test goes on
		// inside it.
		cmd := exec.Command(systemdRun, "--user", "--scope", "--quiet", "--collect", "-p", "Delegate=yes",
			"--slice", "platform-test.slice", "--unit", fmt.Sprintf("platform-test-cgroup-%d.scope", os.Getpid()),
			"--", os.Args[0], "-test.v", "-test.timeout=150s", "-test.run=^TestLiveToolMemoryOwnCgroup$")
		cmd.Env = append(os.Environ(), "TOOL_MEMORY_LIVE=delegated")
		out, err := cmd.CombinedOutput()
		t.Logf("%s", out)
		if err != nil || !strings.Contains(string(out), "--- PASS: TestLiveToolMemoryOwnCgroup") {
			t.Fatalf("in the delegated scope: %v", err)
		}
	})
	t.Run("killed server", liveToolKilledServer)
}

// TestLiveToolMemoryOwnCgroup is the second half of TestLiveToolMemory, in the
// delegated scope that starts it.
func TestLiveToolMemoryOwnCgroup(t *testing.T) {
	if os.Getenv("TOOL_MEMORY_LIVE") != "delegated" {
		t.Skip("run by TestLiveToolMemory")
	}
	splitDelegatedScope(t)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	liveToolMemory(t, boundCgroup)
}

// TestLiveToolMemoryContainer is the same in containers: once the program
// itself takes the memory, and once a child of it, after which the program
// would not answer for a minute.
//
//	CONTAINER_LIVE=docker CONTAINER_LIVE_IMAGE=debian:bookworm-slim go test -v -run TestLiveToolMemoryContainer ./internal/orchestrator
func TestLiveToolMemoryContainer(t *testing.T) {
	engine := os.Getenv("CONTAINER_LIVE")
	if engine == "" {
		t.Skip("set CONTAINER_LIVE=docker or podman to let programs in containers run into their memory limit")
	}
	l := newLiveTools(t, engine)
	if engine == container.Podman {
		// Its images are in this test's home, owned by ids that only it may remove.
		storage := filepath.Join(os.Getenv("HOME"), ".local", "share", "containers")
		// The mount point itself is busy until the command ends; TempDir takes it.
		t.Cleanup(func() { _ = exec.Command(engine, "unshare", "rm", "-rf", storage).Run() })
	}
	o, calm := l.o, l.conns[1]
	ctx := context.Background()
	rt, err := o.containerRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	containers := func() []string {
		names, err := container.Names(ctx, rt, containerLabelInstance+"="+containerInstance(l.dataDir))
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	add := func(name, before, probe string) *model.Connection {
		command, args := mcptest.Program(probe)
		const at = `*'"tools/call"'*) `
		if args[1] = strings.Replace(args[1], at, at+before, 1); !strings.Contains(args[1], at+before) {
			t.Fatal("the test program has no place for a call")
		}
		c := mustCreateConnection(t, o, ConnectionInput{Name: &name, Kind: ptr("mcp"), Transport: ptr("stdio"), Command: &command, Args: &args})
		decideTools(t, o, l.project, c.ID, ToolSettingInput{Tool: "peek", Setting: model.ToolAllow})
		return c
	}
	eats := `[ -e "$HOME/` + liveToolEat + `" ] && `
	itself := add("itself", eats+"exec tail /dev/zero; ", "echo "+liveToolCall)
	child := add("child", "", eats+"{ tail /dev/zero; sleep 60; }; echo "+liveToolCall)
	if got := l.task.call(t, calm.ID, "peek"); !strings.Contains(got, liveToolCall) {
		t.Fatal(got)
	}
	calmContainer := containers()
	if len(calmContainer) != 1 {
		t.Fatalf("containers: %v", calmContainer)
	}
	for _, c := range []*model.Connection{itself, child} {
		t.Run(c.Name, func(t *testing.T) {
			if got := l.task.call(t, c.ID, "peek"); !strings.Contains(got, liveToolCall) {
				t.Fatal(got)
			}
			l.eat(t, c, true)
			for i, again := range []string{"the next call starts it again", "it can start again in 10s"} {
				began := time.Now()
				got := l.task.call(t, c.ID, "peek")
				took := time.Since(began).Round(time.Millisecond)
				t.Logf("failure %d, after %s: %s", i+1, took, got)
				for _, want := range []string{"used more memory than its limit of " + liveToolMax, again, `"isError":true`} {
					if !strings.Contains(got, want) {
						t.Errorf("failure %d: the agent does not read %q", i+1, want)
					}
				}
				if took > 30*time.Second {
					t.Errorf("failure %d took %s", i+1, took)
				}
				if left := containers(); !slices.Equal(left, calmContainer) {
					t.Errorf("failure %d: containers %v, want only %v", i+1, left, calmContainer)
				}
			}
			held := time.Now()
			got := l.task.call(t, c.ID, "peek")
			t.Logf("held: %s", got)
			if !strings.Contains(got, "failed 2 times in a row") || time.Since(held) > 2*time.Second {
				t.Errorf("third time, after %s: %s", time.Since(held), got)
			}
			said := 0
			for _, m := range runStatusRows(t, o, "run_"+l.task.task.ID) {
				if strings.Contains(m.Content, c.Name+" stopped working") {
					t.Log(m.Content)
					said++
				}
			}
			if said != 1 {
				t.Errorf("the conversation says it %d times", said)
			}
			l.eat(t, c, false)
			time.Sleep(10 * time.Second)
			if got = l.task.call(t, c.ID, "peek"); !strings.Contains(got, liveToolCall) {
				t.Errorf("after the wait: %s", got)
			}
			l.closeLink(c)
		})
	}
	if got := l.task.call(t, calm.ID, "peek"); !strings.Contains(got, liveToolCall) {
		t.Errorf("the other program of the task: %s", got)
	}
	if now := containers(); !slices.Equal(now, calmContainer) {
		t.Errorf("the other program started again: %v, was %v", now, calmContainer)
	}
	o.closeTools()
	if left := containers(); len(left) > 0 {
		t.Errorf("containers are left: %v", left)
	}
}

// closeLink ends the program that the task has for c.
func (l *liveTools) closeLink(c *model.Connection) {
	g, key := &l.o.tools, linkKey{"run_" + l.task.task.ID, c.ID}
	g.mu.Lock()
	link := g.links[key]
	delete(g.links, key)
	g.mu.Unlock()
	if link != nil {
		link.close()
	}
}

// liveTools are two tasks of a project with two programs.
type liveTools struct {
	o       *Orchestrator
	dataDir string
	project string
	conns   []*model.Connection
	task    sandboxLaunch
	other   sandboxLaunch
	token   string
}

func newLiveTools(t *testing.T, engine string) *liveTools {
	t.Helper()
	ctx := context.Background()
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	o, dataDir := liveServer(t, engine, func(c *config.Config) {
		// A slice of its own: this test may itself run in a task's scope.
		c.TaskScope.Enabled, c.TaskScope.Slice = boolp(true), "platform-test.slice"
		c.TaskScope.MemoryHigh, c.TaskScope.MemoryMax, c.TaskScope.MemorySwapMax = "64M", liveToolMax, "1M"
	})
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir) // liveServer hides the user manager
	repo := newGitRepo(t)
	p, err := o.st.CreateProject(ctx, model.Project{Name: "Live", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	l := &liveTools{o: o, dataDir: dataDir, project: p.ID, token: "live-tool-value-" + newID("x")}
	for _, name := range []string{"greedy", "calm"} {
		command, args := mcptest.Program(`[ -e "$HOME/` + liveToolEat + `" ] && head -c 2G /dev/zero | tail >/dev/null; echo ` + liveToolCall)
		c := mustCreateConnection(t, o, ConnectionInput{Name: &name, Kind: ptr("mcp"), Transport: ptr("stdio"),
			Command: &command, Args: &args, Env: map[string]*string{"LIVE_TOOL_KEY": &l.token}})
		decideTools(t, o, p.ID, c.ID, ToolSettingInput{Tool: "peek", Setting: model.ToolAllow})
		l.conns = append(l.conns, c)
	}
	for i, at := range []*sandboxLaunch{&l.task, &l.other} {
		recipe, err := sandboxRecipe(model.PermissionSandbox, combineSandbox(o.conf(), model.SandboxSettings{}, nil), sandboxTask{AgentKind: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		task := model.Task{ID: fmt.Sprintf("tsk_livetool%d", i), ProjectID: p.ID, Title: "x", Prompt: "x", RepoPath: repo, AgentKind: "claude",
			Status: model.TaskRunning, PermissionMode: model.PermissionSandbox}
		if err := o.st.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		if err := o.st.CreateRun(ctx, model.Run{ID: "run_" + task.ID, TaskID: task.ID, Attempt: 1, AgentKind: "claude", Status: model.RunRunning,
			PermissionMode: model.PermissionSandbox, Sandbox: recipe, StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		*at = sandboxLaunch{o: o, dataDir: dataDir, task: task}
	}
	return l
}

// unit is the scope of a run's program, with its cgroup's folder.
func (l *liveTools) unit(t *testing.T, of sandboxLaunch, c *model.Connection) (unit, dir string) {
	t.Helper()
	l.o.tools.mu.Lock()
	link := l.o.tools.links[linkKey{"run_" + of.task.ID, c.ID}]
	l.o.tools.mu.Unlock()
	if link == nil || link.program == nil || link.program.limit == nil {
		t.Fatalf("%s has no program with a limit for %s", of.task.ID, c.Name)
	}
	limit := link.program.limit
	limit.mu.Lock()
	defer limit.mu.Unlock()
	return limit.unit, filepath.Join(agentproc.CgroupRoot, limit.at)
}

func (l *liveTools) eat(t *testing.T, c *model.Connection, on bool) {
	t.Helper()
	home, err := l.o.toolProgramHome(l.project, *c)
	if err != nil {
		t.Fatal(err)
	}
	if on {
		writeTestFile(t, filepath.Join(home, liveToolEat), "")
	} else if err := os.Remove(filepath.Join(home, liveToolEat)); err != nil {
		t.Fatal(err)
	}
}

func liveToolMemory(t *testing.T, kind taskBoundKind) {
	l := newLiveTools(t, liveBubblewrap)
	o, greedy, calm := l.o, l.conns[0], l.conns[1]
	if b, limited, err := o.toolBound(context.Background()); err != nil || !limited || b.kind != kind {
		t.Fatalf("toolBound = %+v, %v, %v; want %s", b, limited, err, kind)
	}
	// The agent of the other task, in its own scope.
	scope, err := o.prepareTaskScope(context.Background(), l.other.task, model.Run{ID: "run_agent", TaskID: l.other.task.ID, AgentKind: "claude"})
	if err != nil || scope == nil || scope.Bound != kind {
		t.Fatalf("the other task's scope = %+v, %v", scope, err)
	}
	agent := exec.Command(filepath.Join(scope.Dir, "claude"))
	agent.Env = append(os.Environ(), "LIVE_PROBE=exec sleep 120", taskWrappedEnv+"=")
	checkrun.SetSession(agent)
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	agentEnded := make(chan error, 1)
	go func() { agentEnded <- agent.Wait() }()
	t.Cleanup(func() { _ = syscall.Kill(-agent.Process.Pid, syscall.SIGKILL) })

	for _, c := range []struct {
		of   sandboxLaunch
		conn *model.Connection
	}{{l.task, greedy}, {l.task, calm}, {l.other, greedy}} {
		if got := c.of.call(t, c.conn.ID, "peek"); !strings.Contains(got, liveToolCall) {
			t.Fatalf("%s of %s: %s", c.conn.Name, c.of.task.ID, got)
		}
	}
	unit, dir := l.unit(t, l.task, greedy)
	calmUnit, calmDir := l.unit(t, l.task, calm)
	otherUnit, otherDir := l.unit(t, l.other, greedy)
	for file, want := range map[string]string{"memory.max": fmt.Sprint(96 << 20), "memory.swap.max": fmt.Sprint(1 << 20), "memory.high": "max", "memory.oom.group": "1"} {
		if got, err := os.ReadFile(filepath.Join(dir, file)); err != nil || strings.TrimSpace(string(got)) != want {
			t.Errorf("%s = %q, %v; want %s", file, got, err, want)
		}
	}
	procs, _ := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	pids := strings.Fields(string(procs))
	if len(pids) < 3 {
		t.Errorf("processes in %s: %v", unit, pids)
	}
	for _, pid := range pids {
		if adj, _ := os.ReadFile("/proc/" + pid + "/oom_score_adj"); strings.TrimSpace(string(adj)) != fmt.Sprint(o.conf().TaskScope.OOMScoreAdjust) {
			t.Errorf("oom_score_adj of %s = %s", pid, adj)
		}
	}
	liveToolSecret(t, l, kind, unit, pids)

	l.eat(t, greedy, true)
	began := time.Now()
	got := l.task.call(t, greedy.ID, "peek")
	t.Logf("after %s: %s", time.Since(began).Round(time.Millisecond), got)
	for _, want := range []string{"used more memory than its limit of " + liveToolMax, "the next call starts it again", `"isError":true`} {
		if !strings.Contains(got, want) {
			t.Errorf("the agent does not read %q", want)
		}
	}
	// systemd removes an empty scope a moment later.
	if !goneWithin(dir, 3*time.Second) {
		t.Errorf("%s is still there", unit)
	}
	if _, err := os.Stat(o.toolScopeMark(unit)); err == nil {
		t.Errorf("the mark of %s is still there", unit)
	}
	said := ""
	for _, m := range runStatusRows(t, o, "run_"+l.task.task.ID) {
		said += m.Content + "\n"
	}
	t.Log(said)
	if !strings.Contains(said, "greedy stopped working") {
		t.Errorf("the conversation does not say it")
	}

	// The others run on, in the scopes they had.
	select {
	case err := <-agentEnded:
		t.Errorf("the other task's agent ended: %v", err)
	default:
	}
	if got := l.task.call(t, calm.ID, "peek"); !strings.Contains(got, liveToolCall) {
		t.Errorf("the other program of the task: %s", got)
	}
	if now, _ := l.unit(t, l.task, calm); now != calmUnit {
		t.Errorf("the other program started again: %s, was %s", now, calmUnit)
	}
	if now, _ := l.unit(t, l.other, greedy); now != otherUnit {
		t.Errorf("the other task's program started again: %s, was %s", now, otherUnit)
	}

	// It starts again once, and then has to wait.
	got = l.task.call(t, greedy.ID, "peek")
	if !strings.Contains(got, "it can start again in 10s") {
		t.Errorf("second time: %s", got)
	}
	began = time.Now()
	got = l.task.call(t, greedy.ID, "peek")
	if !strings.Contains(got, "failed 2 times in a row") || time.Since(began) > 2*time.Second {
		t.Errorf("third time, after %s: %s", time.Since(began), got)
	}
	l.eat(t, greedy, false)
	time.Sleep(10 * time.Second)
	if got = l.task.call(t, greedy.ID, "peek"); !strings.Contains(got, liveToolCall) {
		t.Errorf("after the wait: %s", got)
	}

	// Nothing stays when the server stops.
	_, dir = l.unit(t, l.task, greedy)
	o.closeTools()
	for _, d := range []string{dir, calmDir, otherDir} {
		if !goneWithin(d, 3*time.Second) {
			t.Errorf("%s is still there", d)
		}
	}
	if marks, _ := os.ReadDir(o.toolScopeMarks()); len(marks) > 0 {
		t.Errorf("marks are left: %v", marks)
	}
}

// liveToolSecret looks for the program's value in all that the machine keeps of
// it.
func liveToolSecret(t *testing.T, l *liveTools, kind taskBoundKind, unit string, pids []string) {
	t.Helper()
	seen := map[string]string{}
	for _, pid := range pids {
		cmdline, _ := os.ReadFile("/proc/" + pid + "/cmdline")
		seen["command line of "+pid] = string(cmdline)
	}
	if kind == boundSystemd {
		for name, args := range map[string][]string{
			"unit":    {"systemctl", "--user", "show", "--all", unit},
			"file":    {"systemctl", "--user", "cat", unit},
			"journal": {"journalctl", "--quiet", "--no-pager", "-o", "export", "--since", "-5min", "USER_UNIT=" + unit},
		} {
			for range 20 { // the journal is written a moment later
				out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
				if seen[name] = string(out); err == nil && len(out) > 0 {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			if !strings.Contains(seen[name], unit) {
				t.Errorf("%s says nothing of %s: %q", name, unit, seen[name])
			}
		}
		if !strings.Contains(seen["unit"], "Description=Delta Agent MCP program of connection ") {
			t.Errorf("the unit's description: %s", regexp.MustCompile(`(?m)^Description=.*`).FindString(seen["unit"]))
		}
	}
	err := filepath.WalkDir(l.dataDir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			raw, _ := os.ReadFile(path)
			seen[path] = string(raw)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for where, text := range seen {
		if strings.Contains(text, l.token) {
			t.Errorf("the value is in %s", where)
		}
	}
	t.Logf("looked for the value in %d places", len(seen))
}

func goneWithin(path string, wait time.Duration) bool {
	for end := time.Now().Add(wait); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// liveToolKilledServer kills a server with SIGKILL while its program runs: the
// program ends with it, and the next server on the data directory takes away
// what is left, in its own scopes alone.
func liveToolKilledServer(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.v", "-test.timeout=150s", "-test.run=^TestLiveToolServer$")
	// Its folders go with this test's.
	cmd.Env = append(os.Environ(), "TOOL_MEMORY_LIVE=server", "TMPDIR="+t.TempDir())
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	var unit, dir, dataDir string
	log := ""
	for lines := bufio.NewScanner(out); lines.Scan(); {
		log += lines.Text() + "\n"
		if _, err := fmt.Sscanf(lines.Text(), "serving %s %s %s", &unit, &dir, &dataDir); err == nil {
			break
		}
	}
	if unit == "" {
		_ = cmd.Wait()
		t.Fatalf("the server did not start its program:\n%s", log)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Process.Kill()
	go func() { _, _ = io.Copy(io.Discard, out) }()
	_ = cmd.Wait()
	if !goneWithin(dir, 5*time.Second) {
		t.Errorf("the program outlived its server in %s", dir)
	}

	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		c.Storage.DataDir = dataDir
		c.TaskScope.Enabled, c.TaskScope.Slice = boolp(true), "platform-test.slice"
	})
	if _, err := os.Stat(o.toolScopeMark(unit)); err != nil {
		t.Fatalf("the killed server left no mark: %v", err)
	}
	wctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := o.local().WaitReady(wctx); err != nil {
		t.Fatal(err)
	}
	// Two scopes with a process left in them, one with this directory's mark.
	systemdRun, _ := TaskScopeRunner()
	leave := func(unit string) *exec.Cmd {
		left := exec.Command(systemdRun, "--user", "--scope", "--quiet", "--collect", "--slice", "platform-test.slice", "--unit", unit, "--", "sleep", "120")
		if err := left.Start(); err != nil {
			t.Fatal(err)
		}
		ended := make(chan struct{})
		go func() { _ = left.Wait(); close(ended) }()
		t.Cleanup(func() { _ = left.Process.Kill(); <-ended })
		for range 100 {
			if agentproc.InScope(agentproc.Root, left.Process.Pid, unit) {
				return left
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("%s did not start", unit)
		return nil
	}
	id := fmt.Sprintf("%08x", os.Getpid())
	ours, others := toolScopePrefix+id+"00000001.scope", toolScopePrefix+id+"00000002.scope"
	mine, foreign := leave(ours), leave(others)
	writeTestFile(t, o.toolScopeMark(ours), o.toolScopeMark(ours)+"\n")
	// A copied data directory owns nothing.
	writeTestFile(t, o.toolScopeMark(others), "/another/place/"+others+"\n")
	o.sweepToolScopes(context.Background(), time.Now())
	time.Sleep(200 * time.Millisecond)
	if agentproc.InScope(agentproc.Root, mine.Process.Pid, ours) {
		t.Errorf("%s was left running", ours)
	}
	if !agentproc.InScope(agentproc.Root, foreign.Process.Pid, others) {
		t.Errorf("%s was ended, and is not this directory's", others)
	}
	for _, gone := range []string{unit, ours} {
		if _, err := os.Stat(o.toolScopeMark(gone)); err == nil {
			t.Errorf("the mark of %s is still there", gone)
		}
	}
}

// TestLiveToolServer is the server that liveToolKilledServer kills.
func TestLiveToolServer(t *testing.T) {
	if os.Getenv("TOOL_MEMORY_LIVE") != "server" {
		t.Skip("run by TestLiveToolMemory")
	}
	l := newLiveTools(t, liveBubblewrap)
	if got := l.task.call(t, l.conns[0].ID, "peek"); !strings.Contains(got, liveToolCall) {
		t.Fatal(got)
	}
	unit, dir := l.unit(t, l.task, l.conns[0])
	fmt.Printf("\nserving %s %s %s\n", unit, dir, l.dataDir)
	time.Sleep(time.Minute)
}
