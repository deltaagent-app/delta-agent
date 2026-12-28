package orchestrator

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// fakeSlice is the task slice above the fake tree's scope, and a systemctl
// that sets its memory.high the way systemd would.
type fakeSlice struct {
	f     *fakeProcTree
	dir   string
	mu    sync.Mutex
	calls [][]string
	fail  error
}

func newFakeSlice(t *testing.T, f *fakeProcTree) *fakeSlice {
	t.Helper()
	s := &fakeSlice{f: f, dir: filepath.Join(f.cgroot, filepath.FromSlash(path.Dir(f.cg)))}
	s.files(sliceFiles{high: agentproc.Unlimited})
	setVar(t, &sliceSystemctl, func(_ context.Context, _ *host, args ...string) ([]byte, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.calls = append(s.calls, args)
		if s.fail != nil {
			return nil, s.fail
		}
		if len(args) == 5 && args[0] == "set-property" {
			v := strings.TrimPrefix(args[4], "MemoryHigh=")
			if v == "infinity" {
				v = "max"
			}
			s.f.write(filepath.Join(s.dir, "memory.high"), v+"\n")
		}
		return nil, nil
	})
	return s
}

// sliceFiles are the slice's own memory files.
type sliceFiles struct {
	current, high int64
	throttled     int64
	stalled       time.Duration
}

func (s *fakeSlice) files(v sliceFiles) {
	limit := func(n int64) string {
		if n == agentproc.Unlimited {
			return "max\n"
		}
		return fmt.Sprintf("%d\n", n)
	}
	s.f.write(filepath.Join(s.dir, "memory.current"), limit(v.current))
	s.f.write(filepath.Join(s.dir, "memory.high"), limit(v.high))
	// memory.events counts its scopes' throttles too; only .local is the
	// slice's own limit.
	s.f.write(filepath.Join(s.dir, "memory.events"), fmt.Sprintf("low 0\nhigh %d\n", v.throttled+999999))
	s.f.write(filepath.Join(s.dir, "memory.events.local"), fmt.Sprintf("low 0\nhigh %d\nmax 0\noom 0\noom_kill 0\n", v.throttled))
	s.f.write(filepath.Join(s.dir, "memory.pressure"), fmt.Sprintf(
		"some avg10=0.00 avg60=0.00 avg300=0.00 total=%d\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n", v.stalled.Microseconds()))
}

func (s *fakeSlice) high() string {
	s.f.t.Helper()
	return strings.TrimSpace(readFileT(s.f.t, filepath.Join(s.dir, "memory.high")))
}

func (s *fakeSlice) callsMatching(prefix string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, c := range s.calls {
		if line := strings.Join(c, " "); strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return out
}

func readFileT(t *testing.T, p string) string {
	t.Helper()
	b, err := readFileBytes(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func readFileBytes(p string) ([]byte, error) {
	return (&host{}).readFile(context.Background(), p, 1<<20)
}

// sweepSlice runs the two memory looks of one sweep at now.
func sweepSlice(o *Orchestrator, runs []sweepRun, now time.Time) {
	o.watchMemory(context.Background(), runs, now)
	o.watchSlices(context.Background(), runs, now)
}

// With slice_memory_high set, the first sweep gives the slice its limit, a
// share worked out from the machine's memory, in bytes. A slice held at it
// for a minute is lifted, once, and the running task says so; the run's own
// memory.high is left alone.
func TestWatchSlicesSetsAndLiftsTheSliceLimit(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	f, p := claudeTree(t)
	o.serverProbe = p.probe()
	s := newFakeSlice(t, f)
	f.write(filepath.Join(f.proc, "meminfo"), "MemTotal:       32505856 kB\nMemFree:         1000 kB\n")
	setConfig(o, func(c *config.Config) { c.TaskScope.SliceMemoryHigh = "50%" })
	runs := []sweepRun{addMemoryRun(t, o, "")}
	f.memory(scopeFiles{current: 1 << 30, high: testHigh, max: testMax})

	t0 := time.Now()
	sweepSlice(o, runs, t0)
	want := fmt.Sprint(uint64(32505856) << 10 / 2)
	if got := s.callsMatching("set-property"); len(got) != 1 || got[0] != "set-property --runtime -- deltaagent-tasks.slice MemoryHigh="+want {
		t.Fatalf("systemctl calls = %q, want the slice set to %s", got, want)
	}
	if got := s.high(); got != want {
		t.Fatalf("slice memory.high = %s, want %s", got, want)
	}

	// Held: over its limit at every look, throttled by it, waiting for
	// memory more than a tenth of the time.
	high := int64(16 << 30)
	v := sliceFiles{current: high + 300<<20, high: high, throttled: 50}
	for i := 1; i <= 3; i++ {
		s.files(v)
		sweepSlice(o, runs, t0.Add(time.Duration(i)*sweepInterval))
		v.throttled += 4000
		v.stalled += 9 * time.Second
	}
	if got := s.high(); got != fmt.Sprint(high) || lastEvent(t, o, "tsk_s", "memory.slice_held") != nil {
		t.Fatalf("after 40 s held: slice memory.high %s, want it left alone", got)
	}
	s.files(v)
	sweepSlice(o, runs, t0.Add(4*sweepInterval))
	if got := s.high(); got != "max" {
		t.Fatalf("slice memory.high = %s after a minute held, want max", got)
	}
	ev := lastEvent(t, o, "tsk_s", "memory.slice_held")
	if ev == nil || ev.Payload["lifted"] != true || ev.Payload["slice"] != "deltaagent-tasks.slice" {
		t.Fatalf("memory.slice_held = %+v", ev)
	}
	rows := runStatusRows(t, o, "run_s")
	if len(rows) != 1 || !strings.Contains(rows[0].Content, "slice_memory_high (16G)") {
		t.Fatalf("status lines = %+v", rows)
	}
	if got := f.memoryHigh(); got != fmt.Sprint(testHigh) {
		t.Fatalf("the run's own memory.high = %s, want it left alone", got)
	}

	// Lifted, it stays lifted: the sweep sets the limit only once per
	// server start, and a start sets it again.
	for i := 5; i < 10; i++ {
		v.high = agentproc.Unlimited
		s.files(v)
		sweepSlice(o, runs, t0.Add(time.Duration(i)*sweepInterval))
	}
	if got := s.callsMatching("set-property"); len(got) != 2 {
		t.Fatalf("systemctl calls = %q, want the set and the lift only", got)
	}
	if n := len(runStatusRows(t, o, "run_s")); n != 1 {
		t.Fatalf("%d status lines, want 1", n)
	}
}

// A slice over its limit that gets on (waits for memory less than a tenth
// of the time), or whose throttles are its scopes' and not its own, is not
// lifted; neither is one when slice_memory_high is empty, which Delta Agent
// then never sets.
func TestWatchSlicesLeavesASliceThatGetsOn(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	f, p := claudeTree(t)
	o.serverProbe = p.probe()
	s := newFakeSlice(t, f)
	runs := []sweepRun{addMemoryRun(t, o, "")}
	f.memory(scopeFiles{current: 1 << 30, high: testHigh, max: testMax})

	high := int64(8 << 30)
	t0 := time.Now()
	// Over the limit, throttled, but hardly waiting.
	v := sliceFiles{current: high + 1<<20, high: high}
	for i := range 8 {
		s.files(v)
		sweepSlice(o, runs, t0.Add(time.Duration(i)*sweepInterval))
		v.throttled += 100
		v.stalled += 200 * time.Millisecond
	}
	// Over the limit and waiting, but not throttled by it.
	for i := 8; i < 16; i++ {
		s.files(v)
		sweepSlice(o, runs, t0.Add(time.Duration(i)*sweepInterval))
		v.stalled += 15 * time.Second
	}
	if got := s.high(); got != fmt.Sprint(high) {
		t.Fatalf("slice memory.high = %s, want it left alone", got)
	}
	if calls := s.callsMatching(""); len(calls) != 0 {
		t.Fatalf("systemctl calls = %q, want none with slice_memory_high empty", calls)
	}
}

// A lift systemctl refuses is said once, and not tried again while the
// slice keeps that limit.
func TestWatchSlicesReportsARefusedLiftOnce(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	f, p := claudeTree(t)
	o.serverProbe = p.probe()
	s := newFakeSlice(t, f)
	s.fail = fmt.Errorf("Failed to connect to bus")
	runs := []sweepRun{addMemoryRun(t, o, "")}
	f.memory(scopeFiles{current: 1 << 30, high: testHigh, max: testMax})

	high := int64(8 << 30)
	v := sliceFiles{current: high + 1<<20, high: high}
	t0 := time.Now()
	for i := range 12 {
		s.files(v)
		sweepSlice(o, runs, t0.Add(time.Duration(i)*sweepInterval))
		v.throttled += 1000
		v.stalled += 10 * time.Second
	}
	if got := s.callsMatching("set-property"); len(got) != 1 {
		t.Fatalf("lift attempts = %q, want 1", got)
	}
	ev := lastEvent(t, o, "tsk_s", "memory.slice_held")
	if ev == nil || ev.Payload["lifted"] != false || ev.Payload["error"] == nil {
		t.Fatalf("memory.slice_held = %+v", ev)
	}
	rows := runStatusRows(t, o, "run_s")
	if len(rows) != 1 || !strings.Contains(rows[0].Content, "could not lift") {
		t.Fatalf("status lines = %+v", rows)
	}
}

// Only a running task gets the status line: one idle in review asked for
// no memory.
func TestWatchSlicesTellsOnlyRunningTasks(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	f, p := claudeTree(t)
	o.serverProbe = p.probe()
	s := newFakeSlice(t, f)
	r := addMemoryRun(t, o, "")
	r.taskStatus = model.TaskReview
	runs := []sweepRun{r}
	f.memory(scopeFiles{current: 1 << 30, high: testHigh, max: testMax})

	high := int64(8 << 30)
	v := sliceFiles{current: high + 1<<20, high: high}
	t0 := time.Now()
	for i := range 4 {
		s.files(v)
		sweepSlice(o, runs, t0.Add(time.Duration(i)*sweepInterval))
		v.throttled += 1000
		v.stalled += 10 * time.Second
	}
	if got := s.high(); got != "max" {
		t.Fatalf("slice memory.high = %s, want max", got)
	}
	if ev := lastEvent(t, o, "tsk_s", "memory.slice_held"); ev != nil {
		t.Fatalf("a task in review got %+v", ev)
	}
	if rows := runStatusRows(t, o, "run_s"); len(rows) != 0 {
		t.Fatalf("a task in review got status lines %+v", rows)
	}
}

func TestMemTotal(t *testing.T) {
	cases := map[string]uint64{
		"MemTotal:       32505856 kB\nMemFree: 1 kB\n": 32505856 << 10,
		"MemFree: 1 kB\nMemTotal: 1024\n":              1024,
		"MemFree: 1 kB\n":                              0,
		"MemTotal: lots kB\n":                          0,
	}
	for in, want := range cases {
		if got := memTotal([]byte(in)); got != want {
			t.Errorf("memTotal(%q) = %d, want %d", in, got, want)
		}
	}
}

// A run that starts in a systemd scope sets slice_memory_high on the task
// slice first, so a lifted limit is back for the next start; with the
// option empty the start asks systemctl nothing.
func TestStartSetsTheSliceLimit(t *testing.T) {
	for _, value := range []string{"12G", ""} {
		t.Run("value="+value, func(t *testing.T) {
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			stubTaskScopeRuntime(t)
			stubTaskScopeLookPath(t)
			var mu sync.Mutex
			var calls []string
			setVar(t, &sliceSystemctl, func(_ context.Context, h *host, args ...string) ([]byte, error) {
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, fmt.Sprintf("remote=%t %s", h.remote(), strings.Join(args, " ")))
				return nil, nil
			})
			dataDir := t.TempDir()
			repo := newGitRepo(t)
			o, st, fake := newPhase3Test(t, func(c *config.Config) {
				c.Storage.DataDir = dataDir
				enabled := true
				c.TaskScope.Enabled = &enabled
				c.TaskScope.SliceMemoryHigh = value
			})
			fake.mu.Lock()
			fake.shell = "bash"
			fake.mu.Unlock()
			createSharedTask(t, st, "tsk_slice", repo)
			if _, err := o.StartTask(context.Background(), "tsk_slice"); err != nil {
				t.Fatalf("StartTask: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			var want []string
			if value != "" {
				want = []string{"remote=false set-property --runtime -- deltaagent-tasks.slice MemoryHigh=12884901888"}
			}
			if !equalStrings(calls, want) {
				t.Fatalf("systemctl calls = %q, want %q", calls, want)
			}
		})
	}
}
