package orchestrator

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// fakeUsageSource is a transcript.Source that only reports usage.
type fakeUsageSource struct {
	usage transcript.Usage
	err   error
}

func (f *fakeUsageSource) Read(context.Context, transcript.Cursor) ([]model.Message, transcript.Cursor, error) {
	return nil, transcript.Cursor{}, nil
}

func (f *fakeUsageSource) Close() error { return nil }

func (f *fakeUsageSource) Usage(context.Context) (transcript.Usage, error) {
	return f.usage, f.err
}

func TestRecordUsagePersistsThrottlesAndKeepsZero(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const taskID, runID = "tsk_usage_tail", "run_usage_tail"
	createTestTask(t, st, taskID, model.TaskRunning)
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "s",
		AgentKind: "claude", Status: model.RunRunning,
		StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	o.mu.Lock()
	o.active[taskID] = &activeRun{
		task: model.Task{ID: taskID, Status: model.TaskRunning},
		run:  model.Run{ID: runID, TaskID: taskID, Status: model.RunRunning},
	}
	o.mu.Unlock()

	ch, unsubscribe := o.Bus().Subscribe()
	defer unsubscribe()

	src := &fakeUsageSource{usage: transcript.Usage{
		Input: 100, Output: 20, Reasoning: 4, CacheRead: 30, CacheWrite: 2,
		CostUSD: 0.01, Model: "claude-sonnet", ContextWindow: 200000,
	}}
	var last usageReport
	var have bool
	var at time.Time

	o.recordUsage(ctx, taskID, runID, src, &last, &have, &at)
	got, err := st.GetRun(ctx, runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	want := model.Usage{
		Input: 100, Output: 20, Reasoning: 4, CacheRead: 30, CacheWrite: 2,
		CostUSD: 0.01, Model: "claude-sonnet", ContextWindow: 200000,
	}
	if got.Usage == nil || *got.Usage != want {
		t.Fatalf("usage = %+v, want %+v", got.Usage, want)
	}
	select {
	case ev := <-ch:
		if ev.Type != events.RunUpdated || ev.RunID != runID {
			t.Fatalf("event = %+v, want run.updated", ev)
		}
	default:
		t.Fatal("usage did not publish run.updated")
	}
	o.mu.Lock()
	mem := o.active[taskID].run.Usage
	o.mu.Unlock()
	if mem == nil || *mem != want {
		t.Fatalf("in-memory usage = %+v, want %+v", mem, want)
	}

	// A second report inside the throttle window is skipped.
	src.usage.Output = 999
	o.recordUsage(ctx, taskID, runID, src, &last, &have, &at)
	got, err = st.GetRun(ctx, runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.Usage.Output != want.Output {
		t.Fatalf("usage was written inside the throttle window: %+v", got.Usage)
	}

	// A zero report must never erase the last known totals.
	src.usage = transcript.Usage{}
	o.recordUsage(ctx, taskID, runID, src, &last, &have, &at)
	got, err = st.GetRun(ctx, runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.Usage == nil || got.Usage.Output != want.Output {
		t.Fatalf("zero report erased usage: %+v", got.Usage)
	}

	// After the window a newer report is written.
	src.usage = transcript.Usage{Input: 200, Output: 80, Model: "claude-opus"}
	at = time.Now().Add(-usagePersistInterval)
	o.recordUsage(ctx, taskID, runID, src, &last, &have, &at)
	got, err = st.GetRun(ctx, runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.Usage == nil || got.Usage.Output != 80 || got.Usage.Model != "claude-opus" {
		t.Fatalf("usage after throttle = %+v", got.Usage)
	}

	// A usage read error is swallowed by the tail loop.
	src.err = errors.New("usage unavailable")
	o.recordUsage(ctx, taskID, runID, src, &last, &have, &at)
	got, err = st.GetRun(ctx, runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.Usage.Output != 80 {
		t.Fatalf("usage error changed the stored value: %+v", got.Usage)
	}
}

func TestRecordUsageIgnoresSourcesWithoutUsage(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const taskID, runID = "tsk_no_usage_src", "run_no_usage_src"
	createTestTask(t, st, taskID, model.TaskRunning)
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "s",
		AgentKind: "claude", Status: model.RunRunning,
		StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	var last usageReport
	var have bool
	var at time.Time
	o.recordUsage(ctx, taskID, runID, terminalOnlySource{}, &last, &have, &at)
	if have {
		t.Fatal("recordUsage accepted a source without a UsageReader")
	}
}

// terminalOnlySource implements transcript.Source but not UsageReader.
type terminalOnlySource struct{}

func (terminalOnlySource) Read(context.Context, transcript.Cursor) ([]model.Message, transcript.Cursor, error) {
	return nil, transcript.Cursor{}, nil
}
func (terminalOnlySource) Close() error { return nil }

// closingUsageSource reports usage like Claude: its closing record lands only
// after a few reads.
type closingUsageSource struct {
	fakeUsageSource
	mu       sync.Mutex
	reads    int
	closesAt int // the read that sees the closing record; 0 never
	closing  transcript.Usage
	// later, when set, is what reads after the first one see without the
	// closing record: another process writing to the same session.
	later *transcript.Usage
}

func (f *closingUsageSource) ExitUsage(ctx context.Context) (transcript.Usage, bool, error) {
	if err := ctx.Err(); err != nil {
		return transcript.Usage{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.closesAt > 0 && f.reads >= f.closesAt {
		return f.closing, true, nil
	}
	if f.later != nil && f.reads > 1 {
		return *f.later, false, nil
	}
	return f.usage, false, nil
}

func (f *closingUsageSource) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// newEndedUsageRun stores a run and returns an activeRun for it as the
// tailer holds it once a transition has ended it.
func newEndedUsageRun(t *testing.T, o *Orchestrator, taskID, runID string) *activeRun {
	t.Helper()
	ctx := context.Background()
	createTestTask(t, o.st, taskID, model.TaskStopped)
	now := time.Now().UTC()
	if err := o.st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "s",
		AgentKind: "claude", Status: model.RunEnded,
		StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	return &activeRun{
		task:  model.Task{ID: taskID, Status: model.TaskStopped},
		run:   model.Run{ID: runID, TaskID: taskID, Status: model.RunEnded},
		ended: true,
	}
}

func TestRecordExitUsageWaitsForTheClosingRecord(t *testing.T) {
	o, st := newTestOrchestrator(t)
	const taskID, runID = "tsk_exit_usage", "run_exit_usage"
	ar := newEndedUsageRun(t, o, taskID, runID)
	live := transcript.Usage{Input: 10, Output: 40, CacheRead: 500, Model: "claude-opus"}
	src := &closingUsageSource{
		fakeUsageSource: fakeUsageSource{usage: live},
		closesAt:        3,
		closing:         transcript.Usage{Input: 3000, Output: 45, CacheRead: 520, CostUSD: 0.42, Model: "claude-opus"},
	}

	o.recordExitUsage(ar, taskID, runID, src, reportOf(live), true)
	if n := src.readCount(); n != 3 {
		t.Fatalf("reads = %d, want 3 (until the closing record landed)", n)
	}
	got, err := st.GetRun(context.Background(), runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if want := runUsage(src.closing); got.Usage == nil || *got.Usage != want {
		t.Fatalf("usage = %+v, want %+v", got.Usage, want)
	}
}

func TestRecordExitUsageKeepsTheReadingAtTheEndWhenNoRecordComes(t *testing.T) {
	prev := exitUsageWait
	exitUsageWait = 600 * time.Millisecond
	t.Cleanup(func() { exitUsageWait = prev })

	o, st := newTestOrchestrator(t)
	const taskID, runID = "tsk_exit_killed", "run_exit_killed"
	ar := newEndedUsageRun(t, o, taskID, runID)
	// The tailer stored an older report; the agent was killed and writes no
	// closing record, but its last calls still count. A retry resuming the
	// session meanwhile adds calls that are not this run's.
	src := &closingUsageSource{
		fakeUsageSource: fakeUsageSource{usage: transcript.Usage{Input: 12, Output: 90, Model: "claude-opus"}},
		later:           &transcript.Usage{Input: 20, Output: 400, Model: "claude-opus"},
	}
	o.recordExitUsage(ar, taskID, runID, src, usageReport{usage: model.Usage{Input: 10, Output: 40, Model: "claude-opus"}}, true)
	if n := src.readCount(); n < 2 {
		t.Fatalf("reads = %d, want the source polled until the wait ran out", n)
	}
	got, err := st.GetRun(context.Background(), runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if want := runUsage(src.usage); got.Usage == nil || *got.Usage != want {
		t.Fatalf("usage = %+v, want %+v", got.Usage, want)
	}
}

func TestRecordExitUsageReadsOtherSourcesOnce(t *testing.T) {
	o, st := newTestOrchestrator(t)
	const taskID, runID = "tsk_exit_codex", "run_exit_codex"
	ar := newEndedUsageRun(t, o, taskID, runID)
	// A report the throttle held back is stored when the run ends.
	src := &fakeUsageSource{usage: transcript.Usage{Input: 7, Output: 70, Model: "gpt-5"}}
	o.recordExitUsage(ar, taskID, runID, src, usageReport{usage: model.Usage{Input: 7, Output: 60, Model: "gpt-5"}}, true)
	got, err := st.GetRun(context.Background(), runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if want := runUsage(src.usage); got.Usage == nil || *got.Usage != want {
		t.Fatalf("usage = %+v, want %+v", got.Usage, want)
	}
}

func TestRecordExitUsageOnlyAfterTheRunEnded(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	src := &closingUsageSource{closesAt: 1, closing: transcript.Usage{Output: 5, CostUSD: 0.1}}

	// The tailer of a run attached anew, or of a platform shutting down,
	// leaves the agent running and its usage alone.
	const taskID, runID = "tsk_exit_live", "run_exit_live"
	ar := newEndedUsageRun(t, o, taskID, runID)
	ar.ended = false
	o.recordExitUsage(ar, taskID, runID, src, usageReport{usage: model.Usage{}}, false)

	const closedTask, closedRun = "tsk_exit_closed", "run_exit_closed"
	closedAR := newEndedUsageRun(t, o, closedTask, closedRun)
	o.Close()
	o.recordExitUsage(closedAR, closedTask, closedRun, src, usageReport{usage: model.Usage{}}, false)

	if n := src.readCount(); n != 0 {
		t.Fatalf("reads = %d, want none", n)
	}
	for _, id := range []string{runID, closedRun} {
		got, err := st.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun(%s): %v", id, err)
		}
		if got.Usage != nil {
			t.Fatalf("run %s usage = %+v, want none", id, got.Usage)
		}
	}
}

// tailerTestPrices prices the tailer tests' Claude model.
const tailerTestPrices = `{"anthropic":{"models":{"claude-opus-4-5":{"cost":{"input":5,"output":25,"cache_read":0.5,"cache_write":6.25}}}}}`

// The list price of each call the tailer tests write: call 1 writes to the
// five-minute cache, call 2 to the one-hour cache at twice the input rate.
const (
	tailerCallOneCost = (4*5 + 30*25 + 200*0.5 + 50*6.25) / 1e6
	tailerCallTwoCost = (2*5 + 100*25 + 250*0.5 + 10*2*5) / 1e6
)

// claudeTailerRun is a running Claude task whose real tailer follows a
// session log in a fake home.
type claudeTailerRun struct {
	o       *Orchestrator
	st      *store.Store
	taskID  string
	runID   string
	logPath string
}

// startClaudeTailer creates a running Claude task, writes one API call to its
// session log and attaches the tailer, which prices calls from prices.
func startClaudeTailer(t *testing.T, prices *pricing.Catalog) *claudeTailerRun {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home, Prices: prices})
	ctx := context.Background()

	const taskID, runID, session = "tsk_exit_tail", "run_exit_tail", "sess-exit-tail"
	repo := filepath.Join(t.TempDir(), "repo")
	logPath := filepath.Join(home, ".claude", "projects", strings.ReplaceAll(repo, "/", "-"), session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	call := `{"type":"assistant","uuid":"a-1","timestamp":"2026-11-26T10:00:00Z","message":{"id":"msg_1","role":"assistant","model":"claude-opus-4-5","usage":{"input_tokens":4,"output_tokens":30,"cache_read_input_tokens":200,"cache_creation_input_tokens":50},"content":[{"type":"text","text":"done"}]}}` + "\n"
	if err := os.WriteFile(logPath, []byte(call), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	task := model.Task{
		ID: taskID, Title: "exit usage", Prompt: "do the thing", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskRunning, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		AgentSessionID: session, Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
		PromptDeliveryID: "delivered",
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.attach(ctx, task, run, "pane_exit_tail")
	return &claudeTailerRun{o: o, st: st, taskID: taskID, runID: runID, logPath: logPath}
}

// waitUsage polls the run's stored usage until ok accepts it.
func (r *claudeTailerRun) waitUsage(t *testing.T, what string, ok func(*model.Usage) bool) *model.Usage {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		got, err := r.st.GetRun(context.Background(), r.runID)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if ok(got.Usage) {
			return got.Usage
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: usage = %+v", what, got.Usage)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// costNear accepts a stored usage whose cost is want, give or take rounding.
func costNear(want float64) func(*model.Usage) bool {
	return func(u *model.Usage) bool { return u != nil && math.Abs(u.CostUSD-want) < 1e-12 }
}

// appendSecondCall appends call 2 of the session, which writes to the
// one-hour cache.
func (r *claudeTailerRun) appendSecondCall(t *testing.T) {
	t.Helper()
	r.append(t, `{"type":"assistant","uuid":"a-2","timestamp":"2026-11-26T10:01:00Z","message":{"id":"msg_2","role":"assistant","model":"claude-opus-4-5","usage":{"input_tokens":2,"output_tokens":100,"cache_read_input_tokens":250,"cache_creation_input_tokens":10,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":10}},"content":[{"type":"text","text":"more"}]}}`+"\n")
}

func (r *claudeTailerRun) append(t *testing.T, line string) {
	t.Helper()
	f, err := os.OpenFile(r.logPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(line)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
}

func (r *claudeTailerRun) stop(t *testing.T) {
	t.Helper()
	if err := r.o.transition(r.taskID, model.TaskStopped, model.RunEnded, "stopped"); err != nil {
		t.Fatalf("transition: %v", err)
	}
}

// TestTailerStoresClaudeExitUsageAfterStop drives the real tailer: while the
// agent runs, its cost is the list price of its calls and rises with each
// one. The run is stopped, and Claude Code appends its cost-state record only
// afterwards, as it exits. That record must still reach the run, and its cost
// replaces the estimate.
func TestTailerStoresClaudeExitUsageAfterStop(t *testing.T) {
	r := startClaudeTailer(t, testCatalog(t, tailerTestPrices))
	live := r.waitUsage(t, "live usage", func(u *model.Usage) bool { return u != nil && u.Output == 30 })
	if math.Abs(live.CostUSD-tailerCallOneCost) > 1e-12 {
		t.Fatalf("live cost after call 1 = %.10f, want %.10f", live.CostUSD, tailerCallOneCost)
	}
	r.appendSecondCall(t)
	r.waitUsage(t, "live usage after call 2", costNear(tailerCallOneCost+tailerCallTwoCost))

	r.stop(t)
	session := "sess-exit-tail"
	r.append(t, `{"type":"cost-state","sessionId":"`+session+`","totalCostUSD":0.37,"modelUsage":{"claude-opus-4-5":{"inputTokens":3006,"outputTokens":142,"thinkingTokens":0,"cacheReadInputTokens":460,"cacheCreationInputTokens":60,"costUSD":0.37}}}`+"\n")

	got := r.waitUsage(t, "exit usage", func(u *model.Usage) bool { return u != nil && u.CostUSD == 0.37 })
	want := model.Usage{Input: 3006, Output: 142, CacheRead: 460, CacheWrite: 60, CostUSD: 0.37, Model: "claude-opus-4-5"}
	if *got != want {
		t.Fatalf("exit usage = %+v, want %+v", *got, want)
	}
}

// TestTailerKeepsTheClaudeEstimateOfAKilledAgent drives the real tailer to a
// stop after which no cost-state record comes, as when the agent is killed.
// The run keeps the list price of its calls, including the call the write
// throttle was still holding back when the run ended.
func TestTailerKeepsTheClaudeEstimateOfAKilledAgent(t *testing.T) {
	prev := exitUsageWait
	exitUsageWait = 500 * time.Millisecond
	t.Cleanup(func() { exitUsageWait = prev })

	r := startClaudeTailer(t, testCatalog(t, tailerTestPrices))
	r.waitUsage(t, "live usage", costNear(tailerCallOneCost))
	r.appendSecondCall(t)
	r.stop(t)

	want := model.Usage{Input: 6, Output: 130, CacheRead: 450, CacheWrite: 60, Model: "claude-opus-4-5"}
	r.waitUsage(t, "usage at the stop", func(u *model.Usage) bool { return u != nil && u.Output == want.Output })
	// Close waits for the exit reading, which gives up on the record.
	r.o.Close()
	got, err := r.st.GetRun(context.Background(), r.runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if !costNear(tailerCallOneCost + tailerCallTwoCost)(got.Usage) {
		t.Fatalf("killed agent's cost = %+v, want %.10f", got.Usage, tailerCallOneCost+tailerCallTwoCost)
	}
	got.Usage.CostUSD = 0
	if *got.Usage != want {
		t.Fatalf("killed agent's usage = %+v, want %+v", *got.Usage, want)
	}
}
