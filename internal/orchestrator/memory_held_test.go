package orchestrator

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

const (
	testHigh = int64(4 << 30)
	testMax  = int64(6 << 30)
)

// scopeFiles are the memory files of a run's scope in the fake tree.
type scopeFiles struct {
	current, high, max int64
	throttled, kills   int64
	// stalled is the time processes have waited for memory.
	stalled time.Duration
}

func (f *fakeProcTree) memory(s scopeFiles) {
	f.t.Helper()
	dir := filepath.Join(f.cgroot, filepath.FromSlash(f.cg))
	limit := func(n int64) string {
		if n == agentproc.Unlimited {
			return "max\n"
		}
		return fmt.Sprintf("%d\n", n)
	}
	f.write(filepath.Join(dir, "memory.current"), limit(s.current))
	f.write(filepath.Join(dir, "memory.high"), limit(s.high))
	f.write(filepath.Join(dir, "memory.max"), limit(s.max))
	f.write(filepath.Join(dir, "memory.events"),
		fmt.Sprintf("low 0\nhigh %d\nmax 0\noom 0\noom_kill %d\noom_group_kill 0\n", s.throttled, s.kills))
	f.write(filepath.Join(dir, "memory.pressure"), fmt.Sprintf(
		"some avg10=0.00 avg60=0.00 avg300=0.00 total=%d\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n", s.stalled.Microseconds()))
}

func (f *fakeProcTree) memoryHigh() string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.cgroot, filepath.FromSlash(f.cg), "memory.high"))
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// addMemoryRun makes a running task s with run run_s, whose scope is the
// fake tree's, on runner ("" for this machine).
func addMemoryRun(t *testing.T, o *Orchestrator, runner string) sweepRun {
	t.Helper()
	const id = "tsk_s"
	ctx := context.Background()
	createTestTask(t, o.st, id, model.TaskRunning)
	task, err := o.st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := model.Run{
		ID: "run_s", TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: "claude", PaneID: "pane_s",
		WorkspaceID: "ws_s", RunnerID: runner, Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}
	if err := o.st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.active[id] = &activeRun{task: *task, run: run}
	o.mu.Unlock()
	return sweepRun{taskID: id, runID: run.ID, paneID: run.PaneID, workspaceID: run.WorkspaceID,
		taskStatus: model.TaskRunning, agentKind: "claude", runnerID: runner}
}

// claudeTree is a pane with Claude in the run's scope.
func claudeTree(t *testing.T) (*fakeProcTree, *stubProbe) {
	f := newFakeProcTree(t)
	f.add(100, 50, "1000", "/usr/bin/claude")
	return f, &stubProbe{pgid: 100, fg: []herdr.Process{{PID: 100, Name: "claude", Argv: []string{"/usr/bin/claude"}}}}
}

func runStatusRows(t *testing.T, o *Orchestrator, runID string) []model.Message {
	t.Helper()
	msgs, _, err := o.st.ListMessages(context.Background(), runID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []model.Message
	for _, m := range msgs {
		if m.Kind == model.KindStatus {
			out = append(out, m)
		}
	}
	return out
}

// A run held over memory_high for a minute has the limit lifted, once, with
// the reason on the task; what the kernel then ends at memory_max is
// reported too.
func TestWatchMemoryLiftsAHeldRun(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	f, p := claudeTree(t)
	o.serverProbe = p.probe()
	runs := []sweepRun{addMemoryRun(t, o, "")}

	s := scopeFiles{current: testHigh + 200<<20, high: testHigh, max: testMax, throttled: 371}
	t0 := time.Now()
	for i := range 3 {
		f.memory(s)
		o.watchMemory(ctx, runs, t0.Add(time.Duration(i)*sweepInterval))
		s.throttled += 900
		s.stalled += 12 * time.Second
	}
	if got := f.memoryHigh(); got != fmt.Sprint(testHigh) || lastEvent(t, o, "tsk_s", "memory.held") != nil {
		t.Fatalf("after 40 s: memory.high %s, want it left alone", got)
	}
	f.memory(s)
	o.watchMemory(ctx, runs, t0.Add(3*sweepInterval))
	if got := f.memoryHigh(); !strings.HasPrefix(got, "max") {
		t.Fatalf("after 60 s: memory.high %s, want max", got)
	}
	ev := lastEvent(t, o, "tsk_s", "memory.held")
	if ev == nil || ev.RunID != "run_s" || ev.Payload["lifted"] != true || fmt.Sprint(ev.Payload["seconds"]) != "60" {
		t.Fatalf("memory.held = %+v", ev)
	}
	lines := runStatusRows(t, o, "run_s")
	if len(lines) != 1 || lines[0].ContentMsg == nil || lines[0].ContentMsg.Code != "server.status.memoryLifted" ||
		!strings.HasPrefix(lines[0].Content, "This task was stuck at memory_high (4G) for 60 seconds:") ||
		!strings.HasSuffix(lines[0].Content, "at memory_max (6G).") {
		t.Fatalf("status lines = %+v", lines)
	}

	// Without the throttle it reaches memory_max and the kernel ends two.
	s.high, s.current, s.kills = agentproc.Unlimited, testMax, 2
	f.memory(s)
	o.watchMemory(ctx, runs, t0.Add(4*sweepInterval))
	ev = lastEvent(t, o, "tsk_s", "memory.killed")
	if ev == nil || fmt.Sprint(ev.Payload["oom_kills"]) != "2" {
		t.Fatalf("memory.killed = %+v", ev)
	}
	for i := range 10 {
		s.throttled += 10
		f.memory(s)
		o.watchMemory(ctx, runs, t0.Add(time.Duration(5+i)*sweepInterval))
	}
	lines = runStatusRows(t, o, "run_s")
	if len(lines) != 2 || lines[1].Content != "The kernel ended 2 processes of this task for using too much memory (memory_max is 6G)." {
		t.Fatalf("status lines = %+v", lines)
	}
	if view, err := o.GetTask(ctx, "tsk_s"); err != nil || view.Status != model.TaskRunning {
		t.Errorf("task = %v %v, want it running", view.Status, err)
	}
	// The scope was found through the pane once.
	if p.infoCalls != 1 {
		t.Errorf("pane.process_info calls = %d, want 1", p.infoCalls)
	}

	// systemd wrote the limit again: the run is watched as before.
	s.high, s.current = testHigh, testHigh+1<<30
	for i := range 4 {
		s.throttled += 900
		s.stalled += 12 * time.Second
		f.memory(s)
		o.watchMemory(ctx, runs, t0.Add(time.Duration(20+i)*sweepInterval))
	}
	if got := f.memoryHigh(); !strings.HasPrefix(got, "max") {
		t.Errorf("limit written again: memory.high %s, want max", got)
	}

	o.watchMemory(ctx, nil, t0.Add(time.Hour))
	if len(o.memoryWatches) != 0 {
		t.Errorf("watches left after the run: %v", o.memoryWatches)
	}
}

// What is not a run held at memory_high: one that is under it at some
// reading, over it without being throttled, throttled but getting on, or
// bounded by memory_max alone.
func TestJudgeMemory(t *testing.T) {
	held := func(i int) scopeFiles {
		return scopeFiles{current: testHigh + 100<<20, high: testHigh, max: testMax,
			throttled: int64(100 + i*50), stalled: time.Duration(i) * 12 * time.Second}
	}
	for _, c := range []struct {
		name string
		at   func(i int) scopeFiles
		// want is the pass that finds the run stuck, -1 for none.
		want int
	}{
		{"held", held, 3},
		{"beside busy CPUs", func(i int) scopeFiles {
			s := held(i)
			s.stalled = time.Duration(i) * 4 * time.Second
			return s
		}, 3},
		{"no pressure information", func(i int) scopeFiles {
			s := held(i)
			s.stalled = -time.Microsecond
			return s
		}, 3},
		{"under it once", func(i int) scopeFiles {
			s := held(i)
			if i == 2 {
				s.current = testHigh - 1
			}
			return s
		}, 6},
		{"cache churn at the limit", func(i int) scopeFiles {
			s := held(i)
			s.current, s.throttled = testHigh, int64(i*20000)
			return s
		}, -1},
		{"over it and idle", func(i int) scopeFiles {
			s := held(i)
			s.throttled = 100
			return s
		}, -1},
		{"slowed down, getting on", func(i int) scopeFiles {
			s := held(i)
			s.stalled = time.Duration(i) * time.Second
			return s
		}, -1},
		{"high is max", func(i int) scopeFiles {
			s := held(i)
			s.high, s.max, s.current = testMax, testMax, testMax
			return s
		}, -1},
		{"lifted", func(i int) scopeFiles {
			s := held(i)
			s.high = agentproc.Unlimited
			return s
		}, -1},
		{"nothing below to catch it", func(i int) scopeFiles {
			s := held(i)
			s.max = agentproc.Unlimited
			return s
		}, -1},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := &memoryWatch{}
			got := -1
			t0 := time.Now()
			for i := range 8 {
				s := c.at(i)
				_, stuck := w.judge(agentproc.ScopeMemory{
					Current: s.current, High: s.high, Max: s.max, HighEvents: s.throttled, StalledMicros: s.stalled.Microseconds(),
				}, t0.Add(time.Duration(i)*sweepInterval))
				if stuck {
					got = i
					break
				}
			}
			if got != c.want {
				t.Errorf("stuck at pass %d, want %d", got, c.want)
			}
		})
	}
}

// A run without a scope (task scopes off, a container, macOS) is asked about
// a few times, then left alone; an unanswered question does not count.
func TestWatchMemoryWithoutAScope(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	f, p := claudeTree(t)
	f.write(filepath.Join(f.proc, "100", "cgroup"), "0::/user.slice/session-2.scope\n")
	o.serverProbe = p.probe()
	runs := []sweepRun{addMemoryRun(t, o, "")}
	t0 := time.Now()
	p.infoErr = fmt.Errorf("herdr is away")
	for i := range 5 {
		o.watchMemory(ctx, runs, t0.Add(time.Duration(i)*sweepInterval))
	}
	p.infoErr, p.infoCalls = nil, 0
	for i := range 10 {
		o.watchMemory(ctx, runs, t0.Add(time.Duration(5+i)*sweepInterval))
	}
	if p.infoCalls != memoryScopeMisses {
		t.Errorf("pane.process_info calls = %d, want %d", p.infoCalls, memoryScopeMisses)
	}
}

// scopeRunner is a runner that reads and lifts in a fake tree of its own,
// as the runner does with agentproc.
type scopeRunner struct {
	mu     sync.Mutex
	proc   string
	cgroot string
	refuse bool
	lifts  int
}

func (f *scopeRunner) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case runnerapi.PathScopeMemory:
		var in runnerapi.ScopeMemoryRequest
		if !runnerapi.Decode(w, r, &in) {
			return
		}
		m, ok := agentproc.LookScope(f.proc, f.cgroot, in.Unit, in.Path, in.PIDs)
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ScopeMemoryResponse{
			Found: ok, Path: m.Path, Current: m.Current, High: m.High, Max: m.Max,
			HighEvents: m.HighEvents, OOMKills: m.OOMKills, StalledMicros: m.StalledMicros,
		})
	case runnerapi.PathScopeMemoryLift:
		var in runnerapi.ScopeMemoryLiftRequest
		if !runnerapi.Decode(w, r, &in) {
			return
		}
		f.lifts++
		err := fmt.Errorf("permission denied")
		if !f.refuse {
			err = agentproc.LiftMemoryHigh(f.cgroot, in.Unit, in.Path)
		}
		if err != nil {
			runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
			return
		}
		runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
	default:
		runnerapi.WriteError(w, http.StatusNotFound, "", "no such operation")
	}
}

// A run on a runner is read and lifted there. One whose limit cannot be
// lifted says so on the task, once. A runner of an older build is not asked.
func TestWatchMemoryOnARunner(t *testing.T) {
	for _, c := range []struct {
		name     string
		features []string
		refuse   bool
		line     string
		lifts    int
	}{
		{"lifts", []string{runnerapi.FeatureScopeMemory}, false, "server.status.memoryLifted", 1},
		{"refuses", []string{runnerapi.FeatureScopeMemory}, true, "server.status.memoryHeld", 1},
		{"older build", []string{runnerapi.FeatureUpkeep}, false, "", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			o, _ := newTestOrchestrator(t)
			ctx := context.Background()
			f, p := claudeTree(t)
			api := &scopeRunner{proc: f.proc, cgroot: f.cgroot, refuse: c.refuse}
			// This machine has no such processes: only the runner's count.
			setVar(t, &agentProcRoot, t.TempDir())
			setVar(t, &agentCgroupRoot, t.TempDir())
			o.serverProbe = p.probe()
			const runner = "rnr_mem"
			connectLookRunner(t, o, runner, api, c.features...)
			runs := []sweepRun{addMemoryRun(t, o, runner)}

			s := scopeFiles{current: testHigh + 200<<20, high: testHigh, max: testMax}
			t0 := time.Now()
			for i := range 9 {
				s.throttled += 900
				s.stalled += 12 * time.Second
				f.memory(s)
				o.watchMemory(ctx, runs, t0.Add(time.Duration(i)*sweepInterval))
				if api.lifts > 0 && !c.refuse {
					s.high = agentproc.Unlimited
				}
			}
			if api.lifts != c.lifts {
				t.Errorf("lifts = %d, want %d", api.lifts, c.lifts)
			}
			lines := runStatusRows(t, o, "run_s")
			ev := lastEvent(t, o, "tsk_s", "memory.held")
			if c.line == "" {
				if len(lines) != 0 || ev != nil || p.infoCalls != 0 {
					t.Fatalf("lines %+v, event %+v, %d pane reads; want none", lines, ev, p.infoCalls)
				}
				return
			}
			if len(lines) != 1 || lines[0].ContentMsg == nil || lines[0].ContentMsg.Code != c.line {
				t.Fatalf("status lines = %+v, want one %s", lines, c.line)
			}
			if ev == nil || ev.Payload["lifted"] != !c.refuse || (ev.Payload["error"] != nil) != c.refuse {
				t.Fatalf("memory.held = %+v", ev)
			}
		})
	}
}

func TestMemorySize(t *testing.T) {
	for n, want := range map[int64]string{
		4 << 30: "4G", 1536 << 20: "1536M", 320 << 20: "320M", 1 << 40: "1T", 4096: "4K", 1000: "1000", 0: "0",
	} {
		if got := memorySize(n); got != want {
			t.Errorf("memorySize(%d) = %q, want %q", n, got, want)
		}
	}
}
