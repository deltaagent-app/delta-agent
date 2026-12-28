package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
)

// fakeProcTree is a /proc and cgroup tree for the agent server watch. Every
// process is in the task scope's cgroup.
type fakeProcTree struct {
	t      *testing.T
	proc   string
	cgroot string
	cg     string
}

const fakeScopeCgroup = "user.slice/user-1000.slice/user@1000.service/deltaagent.slice/deltaagent-tasks.slice/delta-agent-task-tsk_s-run_s.scope"

func newFakeProcTree(t *testing.T) *fakeProcTree {
	t.Helper()
	root := t.TempDir()
	f := &fakeProcTree{t: t, proc: filepath.Join(root, "proc"), cgroot: filepath.Join(root, "cgroup"), cg: fakeScopeCgroup}
	setVar(t, &agentProcRoot, f.proc)
	setVar(t, &agentCgroupRoot, f.cgroot)
	f.write(filepath.Join(f.cgroot, filepath.FromSlash(f.cg), "memory.events"),
		"low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\noom_group_kill 0\n")
	return f
}

func (f *fakeProcTree) write(path, body string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// add starts pid under ppid with argv and start time start; a ppid that is
// in the tree lists it as a child.
func (f *fakeProcTree) add(pid, ppid int, start string, argv ...string) {
	f.t.Helper()
	dir := filepath.Join(f.proc, strconv.Itoa(pid))
	comm := filepath.Base(argv[0])
	f.write(filepath.Join(dir, "cmdline"), strings.Join(argv, "\x00")+"\x00")
	f.write(filepath.Join(dir, "stat"), fmt.Sprintf("%d (%s) S %d %d %d 0 -1 4194560 100 0 0 0 0 0 0 0 20 0 1 0 %s 0 0\n",
		pid, comm, ppid, pid, pid, start))
	f.write(filepath.Join(dir, "cgroup"), "0::/"+f.cg+"\n")
	f.write(filepath.Join(dir, "task", strconv.Itoa(pid), "children"), "")
	if _, err := os.Stat(filepath.Join(f.proc, strconv.Itoa(ppid))); err == nil {
		f.setChildren(ppid, append(f.children(ppid), pid)...)
	}
}

// thread gives pid a second thread whose children file lists kids.
func (f *fakeProcTree) thread(pid, tid int, kids ...int) {
	f.t.Helper()
	f.write(filepath.Join(f.proc, strconv.Itoa(pid), "task", strconv.Itoa(tid), "children"), joinPIDs(kids))
}

func (f *fakeProcTree) children(pid int) []int {
	b, _ := os.ReadFile(filepath.Join(f.proc, strconv.Itoa(pid), "task", strconv.Itoa(pid), "children"))
	var out []int
	for _, s := range strings.Fields(string(b)) {
		n, _ := strconv.Atoi(s)
		out = append(out, n)
	}
	return out
}

func (f *fakeProcTree) setChildren(pid int, kids ...int) {
	f.t.Helper()
	f.write(filepath.Join(f.proc, strconv.Itoa(pid), "task", strconv.Itoa(pid), "children"), joinPIDs(kids))
}

// kill removes pid and drops it from its parent's children, as the kernel
// does when the OOM killer takes it.
func (f *fakeProcTree) kill(pid, ppid int) {
	f.t.Helper()
	if err := os.RemoveAll(filepath.Join(f.proc, strconv.Itoa(pid))); err != nil {
		f.t.Fatal(err)
	}
	var kept []int
	for _, c := range f.children(ppid) {
		if c != pid {
			kept = append(kept, c)
		}
	}
	f.setChildren(ppid, kept...)
}

func (f *fakeProcTree) oomKills(n int) {
	f.write(filepath.Join(f.cgroot, filepath.FromSlash(f.cg), "memory.events"),
		fmt.Sprintf("low 0\nhigh 0\nmax 0\noom 0\noom_kill %d\noom_group_kill 0\n", n))
}

func joinPIDs(pids []int) string {
	parts := make([]string, len(pids))
	for i, p := range pids {
		parts[i] = strconv.Itoa(p)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " ") + " "
}

// stubProbe answers pane.process_info with fg (pgid leader first) and the
// screen with screen; it counts its calls.
type stubProbe struct {
	mu          sync.Mutex
	fg          []herdr.Process
	pgid        int
	infoErr     error
	screen      string
	screenErr   error
	infoCalls   int
	screenCalls int
}

func (s *stubProbe) probe() serverProbe {
	return serverProbe{
		processInfo: func(context.Context, string) (herdr.ProcessInfo, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.infoCalls++
			if s.infoErr != nil {
				return herdr.ProcessInfo{}, s.infoErr
			}
			pgid := s.pgid
			return herdr.ProcessInfo{PaneID: "pane_s", ForegroundPGID: &pgid, ForegroundProcesses: s.fg}, nil
		},
		screen: func(context.Context, string) (string, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.screenCalls++
			return s.screen, s.screenErr
		},
	}
}

const (
	ocTUI    = "/home/u/.opencode/bin/opencode"
	ocServer = "serve"
)

// The screens the watch reads: the toast OpenCode 2.4 shows once its server
// is gone, and an ordinary working screen.
const (
	screenLost    = "  ┃  reply text                  ⠸ Connection lost…\n  ┃\n  ┃  more text                   Reconnecting to the server automatically.\n" + ocLoading
	screenWorking = "  ┃  reply text\n  ┃\n  ┃  Build · Step 5 OpenCode Go\n" + ocEdge + "\n" + ocStatus
)

// openCodeTree is a healthy OpenCode run: the TUI (100), its server (101),
// the server's PTY daemon (102), a shell under it (103) and a build (104).
func openCodeTree(t *testing.T) (*fakeProcTree, *stubProbe) {
	f := newFakeProcTree(t)
	f.add(100, 50, "1000", ocTUI, "--standalone", "--session", "ses_1")
	f.add(101, 100, "1001", ocTUI, "serve", "--stdio", "--port", "0")
	f.add(102, 101, "1002", "/home/u/.cache/opencode/bin/opencode-pty", "daemon")
	f.add(103, 102, "1003", "/usr/bin/zsh")
	f.add(104, 103, "1004", "/usr/bin/node", "build.js")
	p := &stubProbe{
		pgid:   100,
		screen: screenWorking,
		fg: []herdr.Process{
			{PID: 101, Name: "opencode", Argv: []string{ocTUI, "serve", "--stdio", "--port", "0"}},
			{PID: 100, Name: "opencode", Argv: []string{ocTUI, "--standalone", "--session", "ses_1"}},
		},
	}
	return f, p
}

func checkAt(t *testing.T, p *stubProbe, w *serverWatch, now time.Time) (serverLoss, bool) {
	t.Helper()
	return checkAgentServer(context.Background(), p.probe(), "pane_s", "opencode", ocServer, w, now)
}

// The OOM killer takes the server: the run ends once the server has been
// missing for agentServerLostAfter, and the reason names both processes and
// the scope's kill count.
func TestAgentServerGoneEndsRun(t *testing.T) {
	f, p := openCodeTree(t)
	w := &serverWatch{runID: "run_s"}
	t0 := time.Date(2026, 12, 2, 9, 56, 0, 0, time.UTC)
	if _, lost := checkAt(t, p, w, t0); lost || w.agentPID != 100 || w.serverPID != 101 {
		t.Fatalf("healthy run: lost=%v watch=%+v", lost, w)
	}
	f.kill(101, 100)
	f.oomKills(1)
	if _, lost := checkAt(t, p, w, t0.Add(20*time.Second)); lost {
		t.Fatal("ended on the first pass without the server")
	}
	loss, lost := checkAt(t, p, w, t0.Add(20*time.Second+agentServerLostAfter))
	if !lost {
		t.Fatalf("server gone for %s: not ended; watch=%+v", agentServerLostAfter, w)
	}
	want := "opencode serve (pid 101) is gone and its TUI (pid 100) waits for it; the task scope recorded 1 OOM kill"
	if loss.evidence != "process" || loss.detail() != want {
		t.Errorf("loss = %+v, detail %q; want process evidence and %q", loss, loss.detail(), want)
	}
	if p.infoCalls != 1 {
		t.Errorf("pane.process_info asked %d times, want once: the TUI's pid is kept", p.infoCalls)
	}
	if p.screenCalls != 0 {
		t.Errorf("screen read %d times while the process evidence decided", p.screenCalls)
	}
}

// A real child the OOM killer takes (a build, the PTY daemon) leaves the run
// alone, however long the watch keeps looking.
func TestAgentServerChildKillKeepsRun(t *testing.T) {
	f, p := openCodeTree(t)
	w := &serverWatch{runID: "run_s"}
	t0 := time.Now()
	checkAt(t, p, w, t0)
	f.kill(104, 103)
	f.kill(103, 102)
	f.kill(102, 101)
	f.oomKills(3)
	for i := 1; i <= 30; i++ {
		if loss, lost := checkAt(t, p, w, t0.Add(time.Duration(i)*sweepInterval)); lost {
			t.Fatalf("pass %d ended the run after a child was killed: %+v", i, loss)
		}
	}
	if p.screenCalls != 0 {
		t.Errorf("screen read %d times while the server was alive", p.screenCalls)
	}
}

// The server can be started by any thread of the TUI: the children of every
// thread count.
func TestAgentServerOnAnotherThread(t *testing.T) {
	f, p := openCodeTree(t)
	f.setChildren(100)
	f.thread(100, 107, 101)
	w := &serverWatch{runID: "run_s"}
	if _, lost := checkAt(t, p, w, time.Now()); lost || w.serverPID != 101 {
		t.Fatalf("server on thread 107 not found: lost=%v watch=%+v", lost, w)
	}
}

// A live server wins over the screen: the TUI's notice while its server
// runs (a slow start, a toast still fading) never ends the run.
func TestAgentServerLiveServerBeatsScreen(t *testing.T) {
	_, p := openCodeTree(t)
	p.screen = screenLost
	w := &serverWatch{runID: "run_s"}
	t0 := time.Now()
	for i := 0; i < 20; i++ {
		if _, lost := checkAt(t, p, w, t0.Add(time.Duration(i)*time.Minute)); lost {
			t.Fatalf("ended at minute %d with the server alive", i)
		}
	}
}

// After a Delta Agent restart the watch never saw the server: a TUI without
// one decides from its own notice, after agentServerScreenLostAfter. That is
// how the runs left hanging on 2 Dec 2026 end once a fixed server watches
// them.
func TestAgentServerGoneBeforeWatching(t *testing.T) {
	f, p := openCodeTree(t)
	f.kill(101, 100)
	f.oomKills(1)
	p.screen = screenLost
	w := &serverWatch{runID: "run_s"}
	t0 := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	if _, lost := checkAt(t, p, w, t0); lost {
		t.Fatal("ended on the first sight of the notice")
	}
	if _, lost := checkAt(t, p, w, t0.Add(agentServerScreenLostAfter-time.Second)); lost {
		t.Fatal("ended before the notice had been up for agentServerScreenLostAfter")
	}
	loss, lost := checkAt(t, p, w, t0.Add(agentServerScreenLostAfter))
	if !lost {
		t.Fatal("notice up for agentServerScreenLostAfter with no server: not ended")
	}
	want := `OpenCode has shown "Connection lost" since 15:00:00 UTC and its TUI (pid 100) has no server; the task scope recorded 1 OOM kill`
	if loss.evidence != "screen" || loss.detail() != want {
		t.Errorf("loss = %+v, detail %q; want screen evidence and %q", loss, loss.detail(), want)
	}
}

// Without process information (an older herdr, OpenCode without
// --standalone) the notice decides alone, and a screen without it starts the
// count again.
func TestAgentServerScreenOnly(t *testing.T) {
	newFakeProcTree(t)
	p := &stubProbe{infoErr: errors.New("unknown method"), screen: screenLost}
	w := &serverWatch{runID: "run_s"}
	t0 := time.Now()
	checkAt(t, p, w, t0)
	p.screen = screenWorking
	checkAt(t, p, w, t0.Add(2*time.Minute))
	p.screen = screenLost
	if _, lost := checkAt(t, p, w, t0.Add(4*time.Minute)); lost {
		t.Fatal("a notice that went away and came back was counted from its first sighting")
	}
	loss, lost := checkAt(t, p, w, t0.Add(4*time.Minute+agentServerScreenLostAfter))
	if !lost || loss.agentPID != 0 || loss.oomKills != -1 {
		t.Fatalf("notice up for agentServerScreenLostAfter: lost=%v loss=%+v", lost, loss)
	}
	if strings.Contains(loss.detail(), "pid") || strings.Contains(loss.detail(), "OOM") {
		t.Errorf("detail names what was not read: %q", loss.detail())
	}
	// A screen that cannot be read neither ends the run nor resets the count.
	w2 := &serverWatch{runID: "run_s"}
	p.screen = screenLost
	checkAt(t, p, w2, t0)
	p.screenErr = errors.New("read timeout")
	if _, lost := checkAt(t, p, w2, t0.Add(agentServerScreenLostAfter)); lost {
		t.Fatal("ended on a failed read")
	}
	p.screenErr = nil
	if _, lost := checkAt(t, p, w2, t0.Add(agentServerScreenLostAfter+sweepInterval)); !lost {
		t.Fatal("a failed read reset the count")
	}
}

// The TUI is the process group leader running the agent binary, not its
// server; an agent user's TUI is a child of sudo; a reused pid is looked up
// again.
func TestFindAgentPID(t *testing.T) {
	f, p := openCodeTree(t)
	w := &serverWatch{}
	if got := findAgentPID(context.Background(), p.probe(), "pane_s", "opencode", ocServer, w); got != 100 {
		t.Fatalf("TUI = %d, want 100", got)
	}
	// The pid now belongs to another process: ask herdr again.
	f.add(100, 50, "9999", ocTUI, "--standalone", "--session", "ses_1")
	findAgentPID(context.Background(), p.probe(), "pane_s", "opencode", ocServer, w)
	if p.infoCalls != 2 || w.agentStart != "9999" {
		t.Errorf("reused pid: process_info calls %d, start %q; want 2 and 9999", p.infoCalls, w.agentStart)
	}

	g := newFakeProcTree(t)
	g.add(90, 50, "900", "/usr/bin/sudo", "-n", "-u", "platform-agent", "--", "/bin/sh", "-c", "exec opencode")
	g.add(91, 90, "901", "/usr/local/bin/opencode", "--standalone")
	sudo := &stubProbe{pgid: 90, fg: []herdr.Process{{PID: 90, Name: "sudo", Argv: []string{"/usr/bin/sudo", "-n"}}}}
	if got := findAgentPID(context.Background(), sudo.probe(), "pane_s", "opencode", ocServer, &serverWatch{}); got != 91 {
		t.Errorf("agent user's TUI = %d, want 91", got)
	}

	shell := &stubProbe{pgid: 42, fg: []herdr.Process{{PID: 42, Name: "zsh", Argv: []string{"/usr/bin/zsh"}}}}
	if got := findAgentPID(context.Background(), shell.probe(), "pane_s", "opencode", ocServer, &serverWatch{}); got != 0 {
		t.Errorf("pane with only a shell: TUI = %d, want 0", got)
	}
}

// End to end through the sweep's watch: an OpenCode run whose server is
// killed ends failed with agent_server_lost, its run ended with the same
// reason and the evidence on the timeline. A Claude run next to it is never
// probed.
func TestWatchAgentServersEndsTheRun(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	f, p := openCodeTree(t)
	o.serverProbe = p.probe()

	add := func(id, kind string) sweepRun {
		createTestTask(t, st, id, model.TaskRunning)
		task, err := st.GetTask(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		task.AgentKind = kind
		now := time.Now().UTC()
		run := model.Run{
			ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: kind,
			PaneID: "pane_" + id, WorkspaceID: "ws_" + id,
			Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
		}
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
		o.mu.Lock()
		o.active[id] = &activeRun{task: *task, run: run}
		o.mu.Unlock()
		return sweepRun{taskID: id, runID: run.ID, paneID: run.PaneID, workspaceID: run.WorkspaceID,
			taskStatus: model.TaskRunning, agentKind: kind}
	}
	runs := []sweepRun{add("tsk_oc", "opencode"), add("tsk_cc", "claude")}

	t0 := time.Now()
	o.watchAgentServers(ctx, runs, t0)
	f.kill(101, 100)
	f.oomKills(1)
	o.watchAgentServers(ctx, runs, t0.Add(sweepInterval))
	if view, err := o.GetTask(ctx, "tsk_oc"); err != nil || view.Status != model.TaskRunning {
		t.Fatalf("after one pass without the server: %v %v", view.Status, err)
	}
	o.watchAgentServers(ctx, runs, t0.Add(sweepInterval+agentServerLostAfter))

	view, err := o.GetTask(ctx, "tsk_oc")
	if err != nil {
		t.Fatal(err)
	}
	if view.Status != model.TaskFailed || !strings.HasPrefix(view.Error, "agent_server_lost: opencode serve (pid 101) is gone") {
		t.Fatalf("task = %s %q, want failed with agent_server_lost", view.Status, view.Error)
	}
	runsOf, err := st.ListRuns(ctx, "tsk_oc")
	if err != nil {
		t.Fatal(err)
	}
	if last := runsOf[len(runsOf)-1]; last.Status != model.RunEnded || !strings.HasPrefix(last.ExitReason, "agent_server_lost") {
		t.Fatalf("run = %s %q, want ended with agent_server_lost", last.Status, last.ExitReason)
	}
	evs, err := st.ListEvents(ctx, "tsk_oc", 0)
	if err != nil {
		t.Fatal(err)
	}
	var found *model.TimelineEvent
	for i := range evs {
		if evs[i].Type == "agent.server_lost" {
			found = &evs[i]
		}
	}
	if found == nil {
		t.Fatalf("no agent.server_lost event: %+v", evs)
	}
	if found.Payload["evidence"] != "process" || fmt.Sprint(found.Payload["server_pid"]) != "101" ||
		fmt.Sprint(found.Payload["agent_pid"]) != "100" || fmt.Sprint(found.Payload["oom_kills"]) != "1" {
		t.Errorf("agent.server_lost payload = %+v", found.Payload)
	}
	if view, _ := o.GetTask(ctx, "tsk_cc"); view.Status != model.TaskRunning {
		t.Errorf("claude task = %s, want running", view.Status)
	}
	if p.infoCalls != 1 {
		t.Errorf("pane.process_info calls = %d, want 1 (OpenCode only, pid kept)", p.infoCalls)
	}
	if len(o.serverWatches) != 0 {
		t.Errorf("watches left after the run ended: %v", o.serverWatches)
	}

	// The ended run is no longer in the sweep's snapshot; a later pass with a
	// stale snapshot changes nothing.
	o.watchAgentServers(ctx, runs, t0.Add(time.Hour))
	if view, _ := o.GetTask(ctx, "tsk_oc"); view.Status != model.TaskFailed {
		t.Errorf("stale pass moved the task to %s", view.Status)
	}
}

// A run replaced since the snapshot (stopped and retried) is not ended in
// its successor's place.
func TestFailServerLostSkipsAReplacedRun(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const id = "tsk_replaced"
	createTestTask(t, st, id, model.TaskRunning)
	task, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := model.Run{ID: "run_new", TaskID: id, Attempt: 2, HerdrSession: "s", AgentKind: "opencode",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.active[id] = &activeRun{task: *task, run: run}
	o.mu.Unlock()
	o.failServerLost(ctx, sweepRun{taskID: id, runID: "run_old", agentKind: "opencode"},
		serverLoss{evidence: "process", agentPID: 1, serverPID: 2, oomKills: -1})
	if view, _ := o.GetTask(ctx, id); view.Status != model.TaskRunning {
		t.Fatalf("replaced run's loss ended the new run: %s %q", view.Status, view.Error)
	}
}
