package orchestrator

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
	"deltaagent.app/delta-agent/internal/store"
)

// claudeCallLine is one assistant record of a Claude session log.
func claudeCallLine(at time.Time, msgID string, in, out, cacheRead, cacheWrite int64) string {
	return claudeCallLineModel(at, msgID, "claude-opus-5-5", in, out, cacheRead, cacheWrite)
}

// claudeCallLineModel is claudeCallLine naming the model that answered.
func claudeCallLineModel(at time.Time, msgID, model string, in, out, cacheRead, cacheWrite int64) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"uuid":"u-%s","requestId":"req_%s","message":{"id":%q,"role":"assistant","model":%q,"usage":{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":%d},"content":[{"type":"text","text":"x"}]}}`+"\n",
		at.UTC().Format(time.RFC3339Nano), msgID, msgID, msgID, model, in, cacheWrite, cacheRead, out)
}

// claudeCostStateLine is the cost-state record Claude Code appends to the
// session log as its process exits.
func claudeCostStateLine(cost float64, in, out, cacheRead, cacheWrite int64) string {
	return claudeCostStateModelLine(cost, "claude-opus-5-5", in, out, cacheRead, cacheWrite)
}

// claudeCostStateModelLine is claudeCostStateLine for a model's token usage.
func claudeCostStateModelLine(cost float64, model string, in, out, cacheRead, cacheWrite int64) string {
	return fmt.Sprintf(`{"type":"cost-state","sessionId":"sess","totalCostUSD":%g,"modelUsage":{%q:{"inputTokens":%d,"outputTokens":%d,"cacheReadInputTokens":%d,"cacheCreationInputTokens":%d,"costUSD":%g}}}`+"\n",
		cost, model, in, out, cacheRead, cacheWrite, cost)
}

// testCatalog is a price catalog holding nothing but doc's prices, so a test
// never depends on the snapshot built into the binary.
func testCatalog(t *testing.T, doc string) *pricing.Catalog {
	t.Helper()
	table, err := pricing.Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse test prices: %v", err)
	}
	c := pricing.NewCatalog()
	c.Set(table)
	return c
}

// unpricedCatalog prices no Claude model, so a recount's cost is only what
// its cost-state records carry.
func unpricedCatalog(t *testing.T) *pricing.Catalog {
	return testCatalog(t, `{"openai":{"models":{"gpt-test":{"cost":{"input":1,"output":2}}}}}`)
}

func writeClaudeLog(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func createEndedRun(t *testing.T, st *store.Store, run model.Run) {
	t.Helper()
	if run.HerdrSession == "" {
		run.HerdrSession = "s"
	}
	if run.AgentKind == "" {
		run.AgentKind = "claude"
	}
	if run.Status == "" {
		run.Status = model.RunEnded
	}
	if err := st.CreateRun(context.Background(), run); err != nil {
		t.Fatalf("CreateRun %s: %v", run.ID, err)
	}
}

func TestClaudeUsageBackfillRecountsEndedRuns(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	dir := t.TempDir()
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }

	// A single attempt: three calls, of which only the last was stored.
	single := filepath.Join(dir, "single.jsonl")
	writeClaudeLog(t, single,
		claudeCallLine(t0.Add(time.Minute), "s1", 3, 100, 1000, 500),
		claudeCallLine(t0.Add(2*time.Minute), "s2", 2, 50, 1500, 20),
		claudeCallLine(t0.Add(3*time.Minute), "s3", 2, 30, 1600, 10))
	createTestTask(t, st, "tsk_single", model.TaskReview)
	createEndedRun(t, st, model.Run{
		ID: "run_single", TaskID: "tsk_single", Attempt: 1, TranscriptPath: single,
		StartedAt: t0, EndedAt: at(10 * time.Minute),
		Usage: &model.Usage{Input: 2, Output: 30, CacheRead: 1600, CacheWrite: 10, Model: "claude-opus-5-5", ContextWindow: 200000, CostUSD: 0.25},
	})

	// Two attempts of one session: attempt 2 resumed the log attempt 1 wrote.
	shared := filepath.Join(dir, "shared.jsonl")
	writeClaudeLog(t, shared,
		claudeCallLine(t0.Add(time.Minute), "r1", 5, 40, 0, 300),
		claudeCallLine(t0.Add(2*time.Minute), "r2", 1, 60, 300, 0),
		claudeCallLine(t0.Add(time.Hour), "r3", 4, 70, 300, 100))
	createTestTask(t, st, "tsk_resumed", model.TaskReview)
	createEndedRun(t, st, model.Run{
		ID: "run_r1", TaskID: "tsk_resumed", Attempt: 1, TranscriptPath: shared,
		StartedAt: t0, EndedAt: at(5 * time.Minute),
		Usage: &model.Usage{Input: 1, Output: 60, CacheRead: 300, Model: "claude-opus-5-5"},
	})
	createEndedRun(t, st, model.Run{
		ID: "run_r2", TaskID: "tsk_resumed", Attempt: 2, TranscriptPath: shared, Resumed: true,
		StartedAt: t0.Add(50 * time.Minute), EndedAt: at(2 * time.Hour),
		Usage: &model.Usage{Input: 4, Output: 70, CacheRead: 300, CacheWrite: 100, Model: "claude-opus-5-5"},
	})

	// A log that is gone, and one rewritten below what was stored.
	createTestTask(t, st, "tsk_gone", model.TaskDone)
	createEndedRun(t, st, model.Run{
		ID: "run_gone", TaskID: "tsk_gone", Attempt: 1, TranscriptPath: filepath.Join(dir, "gone.jsonl"),
		StartedAt: t0, EndedAt: at(time.Minute), Usage: &model.Usage{Output: 9},
	})
	rewritten := filepath.Join(dir, "rewritten.jsonl")
	writeClaudeLog(t, rewritten, claudeCallLine(t0.Add(time.Minute), "w1", 1, 5, 0, 0))
	createTestTask(t, st, "tsk_rewritten", model.TaskFailed)
	createEndedRun(t, st, model.Run{
		ID: "run_rewritten", TaskID: "tsk_rewritten", Attempt: 1, TranscriptPath: rewritten,
		StartedAt: t0, EndedAt: at(time.Hour), Usage: &model.Usage{Input: 1, Output: 500},
	})

	// Neither a live Claude run nor an ended Codex run is touched.
	createTestTask(t, st, "tsk_other", model.TaskRunning)
	createEndedRun(t, st, model.Run{
		ID: "run_live", TaskID: "tsk_other", Attempt: 2, TranscriptPath: single,
		Status: model.RunRunning, StartedAt: t0, Usage: &model.Usage{Output: 1},
	})
	createEndedRun(t, st, model.Run{
		ID: "run_codex", TaskID: "tsk_other", Attempt: 1, AgentKind: "codex", TranscriptPath: single,
		StartedAt: t0, EndedAt: at(time.Minute), Usage: &model.Usage{Output: 1},
	})

	plan, err := PlanClaudeUsageBackfill(ctx, st, unpricedCatalog(t))
	if err != nil {
		t.Fatalf("PlanClaudeUsageBackfill: %v", err)
	}
	byID := map[string]UsageBackfillItem{}
	for _, item := range plan {
		byID[item.Run.ID] = item
	}
	if len(plan) != 5 || byID["run_live"].Run.ID != "" || byID["run_codex"].Run.ID != "" {
		t.Fatalf("plan covers %d runs (%v), want the five ended claude runs", len(plan), byID)
	}

	want := map[string]model.Usage{
		// Without a cost-state record the cost is kept, as is the context
		// window; the tokens are the session sum.
		"run_single": {Input: 7, Output: 180, CacheRead: 4100, CacheWrite: 530, Model: "claude-opus-5-5", ContextWindow: 200000, CostUSD: 0.25},
		// Attempt 1 is counted as of its end, attempt 2 to the end of the log.
		"run_r1": {Input: 6, Output: 100, CacheRead: 300, CacheWrite: 300, Model: "claude-opus-5-5"},
		"run_r2": {Input: 10, Output: 170, CacheRead: 600, CacheWrite: 400, Model: "claude-opus-5-5"},
	}
	for id, next := range want {
		item := byID[id]
		if item.Action != UsageBackfillUpdate || item.Next != next {
			t.Fatalf("%s = %s %+v (%s), want update %+v", id, item.Action, item.Next, item.Reason, next)
		}
	}
	if item := byID["run_gone"]; item.Action != UsageBackfillSkip || !strings.Contains(item.Reason, "log is gone") {
		t.Fatalf("run_gone = %s (%s), want skip because the log is gone", item.Action, item.Reason)
	}
	if item := byID["run_rewritten"]; item.Action != UsageBackfillSkip || !strings.Contains(item.Reason, "below the stored") {
		t.Fatalf("run_rewritten = %s (%s), want skip because the recount is lower", item.Action, item.Reason)
	}

	written, err := ApplyUsageBackfill(ctx, st, plan)
	if err != nil || written != 3 {
		t.Fatalf("ApplyUsageBackfill = %d, %v; want 3 runs written", written, err)
	}
	for id, next := range want {
		run, err := st.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun %s: %v", id, err)
		}
		if run.Usage == nil || *run.Usage != next {
			t.Fatalf("stored usage of %s = %+v, want %+v", id, run.Usage, next)
		}
		if run.Status != model.RunEnded || run.EndedAt == nil {
			t.Fatalf("backfill changed more than usage on %s: %+v", id, run)
		}
	}
	for id, output := range map[string]int64{"run_gone": 9, "run_rewritten": 500, "run_live": 1, "run_codex": 1} {
		run, err := st.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun %s: %v", id, err)
		}
		if run.Usage == nil || run.Usage.Output != output {
			t.Fatalf("%s usage = %+v, want it left at output %d", id, run.Usage, output)
		}
	}

	// A second pass finds nothing left to change.
	again, err := PlanClaudeUsageBackfill(ctx, st, unpricedCatalog(t))
	if err != nil {
		t.Fatalf("second PlanClaudeUsageBackfill: %v", err)
	}
	for _, item := range again {
		if item.Action == UsageBackfillUpdate {
			t.Fatalf("second pass would rewrite %s again: %+v -> %+v", item.Run.ID, item.Stored, item.Next)
		}
	}
}

func TestClaudeUsageBackfillTakesTheExitCost(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }

	// Each attempt exited after its calls, so its cost-state record follows
	// them. The records count the session title call the log lacks.
	path := filepath.Join(t.TempDir(), "sess.jsonl")
	writeClaudeLog(t, path,
		claudeCallLine(t0.Add(time.Minute), "c1", 5, 40, 0, 300),
		claudeCostStateLine(0.4, 105, 50, 0, 300),
		claudeCallLine(t0.Add(time.Hour), "c2", 4, 70, 300, 100),
		claudeCostStateLine(0.75, 109, 120, 300, 400))
	createTestTask(t, st, "tsk_cost", model.TaskReview)
	createEndedRun(t, st, model.Run{
		ID: "run_c1", TaskID: "tsk_cost", Attempt: 1, TranscriptPath: path,
		StartedAt: t0, EndedAt: at(5 * time.Minute),
		Usage: &model.Usage{Input: 5, Output: 40, CacheWrite: 300, Model: "claude-opus-5-5", ContextWindow: 200000},
	})
	createEndedRun(t, st, model.Run{
		ID: "run_c2", TaskID: "tsk_cost", Attempt: 2, TranscriptPath: path, Resumed: true,
		StartedAt: t0.Add(50 * time.Minute), EndedAt: at(2 * time.Hour),
		Usage: &model.Usage{Input: 9, Output: 110, CacheRead: 300, CacheWrite: 400, Model: "claude-opus-5-5"},
	})

	plan, err := PlanClaudeUsageBackfill(ctx, st, unpricedCatalog(t))
	if err != nil {
		t.Fatalf("PlanClaudeUsageBackfill: %v", err)
	}
	want := map[string]model.Usage{
		"run_c1": {Input: 105, Output: 50, CacheWrite: 300, Model: "claude-opus-5-5", ContextWindow: 200000, CostUSD: 0.4},
		"run_c2": {Input: 109, Output: 120, CacheRead: 300, CacheWrite: 400, Model: "claude-opus-5-5", CostUSD: 0.75},
	}
	if len(plan) != len(want) {
		t.Fatalf("plan covers %d runs, want %d", len(plan), len(want))
	}
	for _, item := range plan {
		if next := want[item.Run.ID]; item.Action != UsageBackfillUpdate || item.Next != next {
			t.Fatalf("%s = %s %+v (%s), want update %+v", item.Run.ID, item.Action, item.Next, item.Reason, next)
		}
	}
}

func TestClaudeUsageBackfillHonoursCancellation(t *testing.T) {
	st := newTestStore(t)
	path := filepath.Join(t.TempDir(), "log.jsonl")
	writeClaudeLog(t, path, claudeCallLine(time.Now(), "c1", 1, 1, 0, 0))
	createTestTask(t, st, "tsk_cancel", model.TaskReview)
	createEndedRun(t, st, model.Run{ID: "run_cancel", TaskID: "tsk_cancel", Attempt: 1, TranscriptPath: path, StartedAt: time.Now()})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := PlanClaudeUsageBackfill(ctx, st, unpricedCatalog(t)); err == nil {
		t.Fatal("PlanClaudeUsageBackfill with a cancelled context returned no error")
	}
}

func TestClaudeUsageBackfillLowersAnAttemptHoldingLaterUsage(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	dir := t.TempDir()
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }
	const opus = "claude-opus-5-5"

	// Attempt 2 resumed attempt 1's log, and both exited cleanly. Boot
	// recovery stored the whole log on attempt 1.
	whole := filepath.Join(dir, "whole.jsonl")
	writeClaudeLog(t, whole,
		claudeCallLine(t0.Add(time.Minute), "a1", 5, 40, 0, 300),
		claudeCostStateLine(0.4, 105, 50, 0, 300),
		claudeCallLine(t0.Add(time.Hour), "a2", 4, 70, 300, 100),
		claudeCostStateLine(0.75, 109, 120, 300, 400))
	session := model.Usage{Input: 109, Output: 120, CacheRead: 300, CacheWrite: 400, Model: opus, CostUSD: 0.75}
	createTestTask(t, st, "tsk_whole", model.TaskReview)
	createEndedRun(t, st, model.Run{
		ID: "run_w1", TaskID: "tsk_whole", Attempt: 1, TranscriptPath: whole,
		StartedAt: t0, EndedAt: at(5 * time.Minute), Usage: &session,
	})
	createEndedRun(t, st, model.Run{
		ID: "run_w2", TaskID: "tsk_whole", Attempt: 2, TranscriptPath: whole, Resumed: true,
		StartedAt: t0.Add(50 * time.Minute), EndedAt: at(2 * time.Hour), Usage: &session,
	})

	// The same log and figures, one output token off: not the shared log's
	// count, so the row stays skipped.
	off := session
	off.Output++
	createTestTask(t, st, "tsk_off", model.TaskReview)
	createEndedRun(t, st, model.Run{
		ID: "run_o1", TaskID: "tsk_off", Attempt: 1, TranscriptPath: whole,
		StartedAt: t0, EndedAt: at(5 * time.Minute), Usage: &off,
	})
	createEndedRun(t, st, model.Run{
		ID: "run_o2", TaskID: "tsk_off", Attempt: 2, TranscriptPath: whole, Resumed: true,
		StartedAt: t0.Add(50 * time.Minute), EndedAt: at(2 * time.Hour), Usage: &session,
	})

	// Three attempts. Attempt 1 was killed and wrote no exit record; boot
	// recovery ran between attempts 2 and 3 and stored the log as it stood.
	three := filepath.Join(dir, "three.jsonl")
	writeClaudeLog(t, three,
		claudeCallLine(t0.Add(time.Minute), "b1", 3, 30, 0, 200),
		claudeCallLine(t0.Add(time.Hour), "b2", 2, 20, 200, 50),
		claudeCostStateLine(0.5, 105, 50, 200, 250),
		claudeCallLine(t0.Add(3*time.Hour), "b3", 1, 10, 250, 5),
		claudeCostStateLine(0.6, 106, 60, 450, 255))
	asOf3 := model.Usage{Input: 105, Output: 50, CacheRead: 200, CacheWrite: 250, Model: opus, CostUSD: 0.5}
	createTestTask(t, st, "tsk_three", model.TaskReview)
	createEndedRun(t, st, model.Run{
		ID: "run_t1", TaskID: "tsk_three", Attempt: 1, TranscriptPath: three,
		StartedAt: t0, EndedAt: at(5 * time.Minute), Usage: &asOf3,
	})
	createEndedRun(t, st, model.Run{
		ID: "run_t2", TaskID: "tsk_three", Attempt: 2, TranscriptPath: three, Resumed: true,
		StartedAt: t0.Add(50 * time.Minute), EndedAt: at(2 * time.Hour), Usage: &asOf3,
	})
	createEndedRun(t, st, model.Run{
		ID: "run_t3", TaskID: "tsk_three", Attempt: 3, TranscriptPath: three, Resumed: true,
		StartedAt: t0.Add(150 * time.Minute), EndedAt: at(4 * time.Hour),
		Usage: &model.Usage{Input: 106, Output: 60, CacheRead: 450, CacheWrite: 255, Model: opus, CostUSD: 0.6},
	})

	// Attempt 1's last call grew after its recorded end, which its live count
	// saw and the recount leaves out. Attempt 2 made no call, so the whole log
	// holds nothing of a later attempt and attempt 1 is not lowered.
	idle := filepath.Join(dir, "idle.jsonl")
	writeClaudeLog(t, idle,
		claudeCallLine(t0.Add(time.Minute), "c1", 2, 20, 0, 100),
		claudeCallLine(t0.Add(6*time.Minute), "c1", 2, 25, 0, 100))
	live := model.Usage{Input: 2, Output: 25, CacheWrite: 100, Model: opus}
	createTestTask(t, st, "tsk_idle", model.TaskReview)
	createEndedRun(t, st, model.Run{
		ID: "run_i1", TaskID: "tsk_idle", Attempt: 1, TranscriptPath: idle,
		StartedAt: t0, EndedAt: at(5 * time.Minute), Usage: &live,
	})
	createEndedRun(t, st, model.Run{
		ID: "run_i2", TaskID: "tsk_idle", Attempt: 2, TranscriptPath: idle, Resumed: true,
		StartedAt: t0.Add(50 * time.Minute), EndedAt: at(55 * time.Minute), Usage: &live,
	})

	plan, err := PlanClaudeUsageBackfill(ctx, st, unpricedCatalog(t))
	if err != nil {
		t.Fatalf("PlanClaudeUsageBackfill: %v", err)
	}
	byID := map[string]UsageBackfillItem{}
	for _, item := range plan {
		byID[item.Run.ID] = item
	}
	lowered := map[string]struct {
		next   model.Usage
		reason string
	}{
		// Its own exit record gives attempt 1 its tokens and cost.
		"run_w1": {model.Usage{Input: 105, Output: 50, CacheWrite: 300, Model: opus, CostUSD: 0.4}, "the shared log in full"},
		// No exit record by its end: the stored cost was attempt 2's, so
		// attempt 1 is left without one.
		"run_t1": {model.Usage{Input: 3, Output: 30, CacheWrite: 200, Model: opus}, "the shared log as of attempt 3's start"},
	}
	for id, want := range lowered {
		item := byID[id]
		if item.Action != UsageBackfillUpdate || item.Next != want.next ||
			!strings.Contains(item.Reason, "held later attempts' usage") || !strings.Contains(item.Reason, want.reason) {
			t.Fatalf("%s = %s %+v (%s), want update %+v (%s)", id, item.Action, item.Next, item.Reason, want.next, want.reason)
		}
	}
	for _, id := range []string{"run_o1", "run_i1"} {
		if item := byID[id]; item.Action != UsageBackfillSkip || !strings.Contains(item.Reason, "below the stored") {
			t.Fatalf("%s = %s %+v (%s), want skip because the recount is lower", id, item.Action, item.Next, item.Reason)
		}
	}
	for _, id := range []string{"run_w2", "run_o2", "run_t2", "run_t3", "run_i2"} {
		if item := byID[id]; item.Action != UsageBackfillUnchanged {
			t.Fatalf("%s = %s %+v -> %+v (%s), want unchanged", id, item.Action, item.Stored, item.Next, item.Reason)
		}
	}

	written, err := ApplyUsageBackfill(ctx, st, plan)
	if err != nil || written != len(lowered) {
		t.Fatalf("ApplyUsageBackfill = %d, %v; want %d runs written", written, err, len(lowered))
	}
	for id, want := range lowered {
		run, err := st.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun %s: %v", id, err)
		}
		if run.Usage == nil || *run.Usage != want.next {
			t.Fatalf("stored usage of %s = %+v, want %+v", id, run.Usage, want.next)
		}
	}

	// The lowered rows now match their own recount: a second pass and a
	// boot-time recount leave them alone.
	again, err := PlanClaudeUsageBackfill(ctx, st, unpricedCatalog(t))
	if err != nil {
		t.Fatalf("second PlanClaudeUsageBackfill: %v", err)
	}
	for _, item := range again {
		if item.Action == UsageBackfillUpdate {
			t.Fatalf("second pass would rewrite %s again: %+v -> %+v (%s)", item.Run.ID, item.Stored, item.Next, item.Reason)
		}
		if _, ok := lowered[item.Run.ID]; ok && item.Action != UsageBackfillUnchanged {
			t.Fatalf("second pass: %s = %s (%s), want unchanged", item.Run.ID, item.Action, item.Reason)
		}
	}
}

// TestClaudeUsageBackfillPricesTheCallsNoRecordCovers recounts with list
// prices: a run whose agent was killed, which stored no cost, gets the list
// price of its calls, and a killed resumed attempt gets the record it resumed
// from plus the list price of its own calls. A row that holds a later
// attempt's usage is still recognised by the record's cost alone, which is
// all rows stored before Claude calls were priced carry.
func TestClaudeUsageBackfillPricesTheCallsNoRecordCovers(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	dir := t.TempDir()
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }
	const opus = "claude-opus-5-5"
	prices := testCatalog(t, `{"anthropic":{"models":{"claude-opus-5-5":{"cost":{"input":4,"output":20,"cache_read":0.2,"cache_write":5}}}}}`)
	price := func(in, out, cacheRead, cacheWrite float64) float64 {
		return (in*4 + out*20 + cacheRead*0.2 + cacheWrite*5) / 1e6
	}

	// One attempt, killed before Claude Code wrote a record.
	killed := filepath.Join(dir, "killed.jsonl")
	writeClaudeLog(t, killed,
		claudeCallLine(t0.Add(time.Minute), "k1", 3, 100, 1000, 500),
		claudeCallLine(t0.Add(2*time.Minute), "k2", 2, 50, 1500, 20))
	createTestTask(t, st, "tsk_killed", model.TaskStopped)
	killedUsage := model.Usage{Input: 5, Output: 150, CacheRead: 2500, CacheWrite: 520, Model: opus}
	createEndedRun(t, st, model.Run{
		ID: "run_k", TaskID: "tsk_killed", Attempt: 1, TranscriptPath: killed,
		StartedAt: t0, EndedAt: at(5 * time.Minute), Usage: &killedUsage,
	})

	// Attempt 1 exited; attempt 2 resumed and was killed, so it stored
	// attempt 1's record as its cost.
	resumed := filepath.Join(dir, "resumed.jsonl")
	writeClaudeLog(t, resumed,
		claudeCallLine(t0.Add(time.Minute), "r1", 5, 40, 0, 300),
		claudeCostStateLine(0.4, 105, 50, 0, 300),
		claudeCallLine(t0.Add(time.Hour), "r2", 4, 70, 300, 100))
	createTestTask(t, st, "tsk_resumed", model.TaskStopped)
	first := model.Usage{Input: 105, Output: 50, CacheWrite: 300, Model: opus, CostUSD: 0.4}
	second := model.Usage{Input: 109, Output: 120, CacheRead: 300, CacheWrite: 400, Model: opus, CostUSD: 0.4}
	createEndedRun(t, st, model.Run{
		ID: "run_r1", TaskID: "tsk_resumed", Attempt: 1, TranscriptPath: resumed,
		StartedAt: t0, EndedAt: at(5 * time.Minute), Usage: &first,
	})
	createEndedRun(t, st, model.Run{
		ID: "run_r2", TaskID: "tsk_resumed", Attempt: 2, TranscriptPath: resumed, Resumed: true,
		StartedAt: t0.Add(50 * time.Minute), EndedAt: at(2 * time.Hour), Usage: &second,
	})

	// Attempt 1 was killed; boot recovery stored the log as it stood when
	// attempt 3 started, record cost and all, on attempts 1 and 2.
	three := filepath.Join(dir, "three.jsonl")
	writeClaudeLog(t, three,
		claudeCallLine(t0.Add(time.Minute), "b1", 3, 30, 0, 200),
		claudeCallLine(t0.Add(time.Hour), "b2", 2, 20, 200, 50),
		claudeCostStateLine(0.5, 105, 50, 200, 250),
		claudeCallLine(t0.Add(3*time.Hour), "b3", 1, 10, 250, 5),
		claudeCostStateLine(0.6, 106, 60, 450, 255))
	asOf3 := model.Usage{Input: 105, Output: 50, CacheRead: 200, CacheWrite: 250, Model: opus, CostUSD: 0.5}
	createTestTask(t, st, "tsk_three", model.TaskReview)
	createEndedRun(t, st, model.Run{
		ID: "run_t1", TaskID: "tsk_three", Attempt: 1, TranscriptPath: three,
		StartedAt: t0, EndedAt: at(5 * time.Minute), Usage: &asOf3,
	})
	createEndedRun(t, st, model.Run{
		ID: "run_t2", TaskID: "tsk_three", Attempt: 2, TranscriptPath: three, Resumed: true,
		StartedAt: t0.Add(50 * time.Minute), EndedAt: at(2 * time.Hour), Usage: &asOf3,
	})
	createEndedRun(t, st, model.Run{
		ID: "run_t3", TaskID: "tsk_three", Attempt: 3, TranscriptPath: three, Resumed: true,
		StartedAt: t0.Add(150 * time.Minute), EndedAt: at(4 * time.Hour),
		Usage: &model.Usage{Input: 106, Output: 60, CacheRead: 450, CacheWrite: 255, Model: opus, CostUSD: 0.6},
	})

	plan, err := PlanClaudeUsageBackfill(ctx, st, prices)
	if err != nil {
		t.Fatalf("PlanClaudeUsageBackfill: %v", err)
	}
	byID := map[string]UsageBackfillItem{}
	for _, item := range plan {
		byID[item.Run.ID] = item
	}
	updated := map[string]float64{
		"run_k":  price(3, 100, 1000, 500) + price(2, 50, 1500, 20),
		"run_r2": 0.4 + price(4, 70, 300, 100),
		// Lowered to its own call, priced: attempt 2's record was not its.
		"run_t1": price(3, 30, 0, 200),
	}
	for id, cost := range updated {
		item := byID[id]
		if item.Action != UsageBackfillUpdate || math.Abs(item.Next.CostUSD-cost) > 1e-12 {
			t.Fatalf("%s = %s %+v (%s), want update at cost %.10f", id, item.Action, item.Next, item.Reason, cost)
		}
	}
	if !strings.Contains(byID["run_t1"].Reason, "held later attempts' usage") {
		t.Fatalf("run_t1 reason = %q, want the repair of a row holding later usage", byID["run_t1"].Reason)
	}
	for _, id := range []string{"run_r1", "run_t2", "run_t3"} {
		if item := byID[id]; item.Action != UsageBackfillUnchanged {
			t.Fatalf("%s = %s %+v -> %+v (%s), want unchanged", id, item.Action, item.Stored, item.Next, item.Reason)
		}
	}

	if _, err := ApplyUsageBackfill(ctx, st, plan); err != nil {
		t.Fatalf("ApplyUsageBackfill: %v", err)
	}
	again, err := PlanClaudeUsageBackfill(ctx, st, prices)
	if err != nil {
		t.Fatalf("second PlanClaudeUsageBackfill: %v", err)
	}
	for _, item := range again {
		if item.Action == UsageBackfillUpdate {
			t.Fatalf("second pass would rewrite %s again: %+v -> %+v (%s)", item.Run.ID, item.Stored, item.Next, item.Reason)
		}
	}
}

// A Claude Code task on an OpenCode Go model logs the bare model id and a
// cost-state record Claude Code priced at Anthropic's list. The backfill
// reads the provider from the task and prices the model at Go's entries,
// replacing the record's Anthropic cost with Go's.
func TestClaudeUsageBackfillPricesOpenCodeGoModelsAtTaskProvider(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	end := t0.Add(5 * time.Minute)
	prices := testCatalog(t, `{
		"anthropic": {"models": {"claude-opus-4-5": {"cost": {"input": 5, "output": 25, "cache_read": 0.5, "cache_write": 6.25}}}},
		"opencode-go": {"models": {"glm-5.3": {"cost": {"input": 1, "output": 2, "cache_read": 0.1, "cache_write": 1}}}}
	}`)
	path := filepath.Join(t.TempDir(), "go.jsonl")
	writeClaudeLog(t, path,
		claudeCallLineModel(t0.Add(time.Minute), "g1", "glm-5.3", 1000, 100, 500, 50),
		claudeCostStateModelLine(9.99, "glm-5.3", 1000, 100, 500, 50))
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_go_backfill", Title: "go model", Prompt: "do the thing", RepoPath: t.TempDir(),
		AgentKind: "claude", AgentModel: "opencode-go/glm-5.3", Status: model.TaskReview,
	}); err != nil {
		t.Fatal(err)
	}
	createEndedRun(t, st, model.Run{
		ID: "run_go", TaskID: "tsk_go_backfill", Attempt: 1, TranscriptPath: path,
		StartedAt: t0, EndedAt: &end,
		Usage: &model.Usage{Input: 1000, Output: 100, CacheRead: 500, CacheWrite: 50, Model: "glm-5.3", CostUSD: 9.99},
	})

	plan, err := PlanClaudeUsageBackfill(ctx, st, prices)
	if err != nil {
		t.Fatalf("PlanClaudeUsageBackfill: %v", err)
	}
	if len(plan) != 1 {
		t.Fatalf("plan covers %d runs, want 1", len(plan))
	}
	wantCost := (1000*1 + 100*2 + 500*0.1 + 50*1) / 1e6
	item := plan[0]
	if item.Action != UsageBackfillUpdate || math.Abs(item.Next.CostUSD-wantCost) > 1e-12 {
		t.Fatalf("run_go = %s cost %v (%s), want update at Go cost %v", item.Action, item.Next.CostUSD, item.Reason, wantCost)
	}
	if item.Next.Model != "glm-5.3" {
		t.Fatalf("run_go model = %q, want glm-5.3", item.Next.Model)
	}
}
