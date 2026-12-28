package orchestrator

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// A run's context figures are stored with its usage, on the run and on the
// live run, and a report that changes only them is written too.
func TestRecordUsageStoresTheRunsContext(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const taskID, runID = "tsk_ctx_tail", "run_ctx_tail"
	createTestTask(t, st, taskID, model.TaskRunning)
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "s",
		AgentKind: "claude", Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	o.mu.Lock()
	o.active[taskID] = &activeRun{
		task: model.Task{ID: taskID, Status: model.TaskRunning},
		run:  model.Run{ID: runID, TaskID: taskID, Status: model.RunRunning},
	}
	o.mu.Unlock()

	figures := model.RunContext{Calls: 3, StartTokens: 20000, PeakTokens: 60000, CacheRewrites: 1, CacheRewriteTokens: 50000}
	src := &fakeUsageSource{usage: transcript.Usage{Input: 10, Output: 5, CacheWrite: 80000, Context: &figures}}
	var last usageReport
	var have bool
	var at time.Time
	o.recordUsage(ctx, taskID, runID, src, &last, &have, &at)

	got, err := st.GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Context == nil || !got.Context.Equal(figures) {
		t.Fatalf("stored context = %+v, want %+v", got.Context, figures)
	}
	o.mu.Lock()
	mem := o.active[taskID].run.Context
	o.mu.Unlock()
	if mem == nil || !mem.Equal(figures) {
		t.Fatalf("live run context = %+v, want %+v", mem, figures)
	}

	// The same totals with a compaction since: written once the throttle
	// allows.
	compacted := figures
	compacted.Compactions = 1
	compacted.Compacted = []model.RunCompaction{{BeforeTokens: 60000}}
	src.usage.Context = &compacted
	at = time.Now().Add(-usagePersistInterval)
	o.recordUsage(ctx, taskID, runID, src, &last, &have, &at)
	if got, _ = st.GetRun(ctx, runID); got.Context == nil || got.Context.Compactions != 1 {
		t.Fatalf("context after a compaction = %+v", got.Context)
	}
}

func TestContenderUsageSumsContext(t *testing.T) {
	runs := []model.Run{
		{Usage: &model.Usage{CostUSD: 1}},
		{Usage: &model.Usage{CostUSD: 2}, Context: &model.RunContext{Calls: 10, StartTokens: 30000, StartCachedTokens: 12000, PeakTokens: 210000, Compactions: 1, CacheRewrites: 2, CacheRewriteTokens: 9000}},
		{Usage: &model.Usage{CostUSD: 3}, Resumed: true, Context: &model.RunContext{Calls: 4, StartTokens: 90000, PeakTokens: 120000, Compactions: 2, CacheRewrites: 1, CacheRewriteTokens: 1000}},
	}
	u := contenderUsage(runs)
	want := model.RunContext{Calls: 14, StartTokens: 30000, StartCachedTokens: 12000, PeakTokens: 210000, Compactions: 3, CacheRewrites: 3, CacheRewriteTokens: 10000}
	if u.Context == nil || !u.Context.Equal(want) {
		t.Fatalf("contender context = %+v, want %+v", u.Context, want)
	}
	if u = contenderUsage(runs[:1]); u.Context != nil {
		t.Fatalf("a contender without figures has context %+v", u.Context)
	}
}

// The context backfill counts an ended run's figures from its log, from its
// own start when it resumed the session, and skips what it cannot count.
func TestPlanContextBackfill(t *testing.T) {
	_, st := newTestOrchestrator(t)
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	rec := func(at time.Time, id string, cacheRead, cacheWrite int64) string {
		return `{"timestamp":"` + at.Format(time.RFC3339) + `","type":"assistant","message":{"id":"` + id +
			`","model":"claude-opus-4-5","usage":{"input_tokens":1,"cache_read_input_tokens":` +
			strconv.FormatInt(cacheRead, 10) + `,"cache_creation_input_tokens":` + strconv.FormatInt(cacheWrite, 10) + `,"output_tokens":5}}}` + "\n"
	}
	if err := os.WriteFile(path, []byte(
		rec(t0, "m1", 0, 10000)+rec(t0.Add(time.Minute), "m2", 10000, 500)+
			rec(t0.Add(2*time.Hour), "m3", 0, 12000)+rec(t0.Add(2*time.Hour+time.Minute), "m4", 12000, 300),
	), 0o600); err != nil {
		t.Fatal(err)
	}

	createTestTask(t, st, "tsk_ctx_fill", model.TaskReview)
	end1 := t0.Add(time.Hour)
	end2 := t0.Add(3 * time.Hour)
	for _, r := range []model.Run{
		{ID: "run_fill_1", Attempt: 1, StartedAt: t0, EndedAt: &end1, TranscriptPath: path},
		{ID: "run_fill_2", Attempt: 2, StartedAt: t0.Add(2 * time.Hour), EndedAt: &end2, TranscriptPath: path, Resumed: true},
		{ID: "run_fill_3", Attempt: 3, StartedAt: end2, EndedAt: &end2, TranscriptPath: filepath.Join(dir, "gone.jsonl")},
	} {
		r.TaskID, r.HerdrSession, r.AgentKind, r.Status = "tsk_ctx_fill", "s", "claude", model.RunEnded
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	plan, err := PlanContextBackfill(ctx, st, nil)
	if err != nil {
		t.Fatalf("PlanContextBackfill: %v", err)
	}
	byRun := map[string]ContextBackfillItem{}
	for _, item := range plan {
		byRun[item.Run.ID] = item
	}
	first, second, gone := byRun["run_fill_1"], byRun["run_fill_2"], byRun["run_fill_3"]
	if first.Action != UsageBackfillUpdate || first.Next.Calls != 2 || first.Next.StartTokens != 10001 {
		t.Fatalf("attempt 1 = %+v %+v", first, first.Next)
	}
	// The resumed attempt starts at its own first call, cold after two
	// hours: its start, not a rewrite.
	if second.Action != UsageBackfillUpdate || second.Next.Calls != 2 || second.Next.StartTokens != 12001 ||
		second.Next.CacheRewrites != 0 || second.Next.PeakTokens != 12301 {
		t.Fatalf("attempt 2 = %+v %+v", second, second.Next)
	}
	if gone.Action != UsageBackfillSkip {
		t.Fatalf("a run whose log is gone = %+v", gone)
	}

	written, err := ApplyContextBackfill(ctx, st, plan)
	if err != nil || written != 2 {
		t.Fatalf("ApplyContextBackfill = %d, %v; want 2", written, err)
	}
	run, err := st.GetRun(ctx, "run_fill_2")
	if err != nil || run.Context == nil || run.Context.StartTokens != 12001 {
		t.Fatalf("stored = %+v, %v", run, err)
	}
	// Counted runs are not planned again.
	if plan, err = PlanContextBackfill(ctx, st, nil); err != nil || len(plan) != 1 {
		t.Fatalf("second plan = %+v, %v; want only the run whose log is gone", plan, err)
	}
}

func TestPlanAgyContextBackfill(t *testing.T) {
	_, st := newTestOrchestrator(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	call := func(at time.Time, input, cached, output int64) string {
		return `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` +
			at.Format(time.RFC3339) + `","model":"gemini-helium-xhigh","input_tokens":` +
			strconv.FormatInt(input, 10) + `,"cache_read_tokens":` + strconv.FormatInt(cached, 10) +
			`,"output_tokens":` + strconv.FormatInt(output, 10) + `}` + "\n"
	}
	writeFile(t, path, call(t0, 100, 200, 5)+call(t0.Add(time.Hour), 50, 400, 10))

	const taskID = "tsk_agy_fill"
	createTestTask(t, st, taskID, model.TaskReview)
	end1 := t0.Add(30 * time.Minute)
	end2 := t0.Add(90 * time.Minute)
	for _, r := range []model.Run{
		{ID: "run_agy_fill_1", Attempt: 1, StartedAt: t0, EndedAt: &end1},
		{ID: "run_agy_fill_2", Attempt: 2, StartedAt: t0.Add(45 * time.Minute), EndedAt: &end2, Resumed: true},
	} {
		r.TaskID, r.HerdrSession, r.AgentKind, r.Status = taskID, "s", transcript.AgentAgy, model.RunEnded
		r.TranscriptPath = path
		if err := st.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	plan, err := PlanContextBackfill(ctx, st, nil)
	if err != nil || len(plan) != 2 {
		t.Fatalf("plan = %+v, %v; want 2 items", plan, err)
	}
	byRun := map[string]ContextBackfillItem{}
	for _, item := range plan {
		byRun[item.Run.ID] = item
	}
	first, second := byRun["run_agy_fill_1"], byRun["run_agy_fill_2"]
	wantFirst := model.RunContext{Calls: 1, StartTokens: 300, StartCachedTokens: 200, PeakTokens: 300}
	wantSecond := model.RunContext{Calls: 1, StartTokens: 450, StartCachedTokens: 400, PeakTokens: 450}
	if first.Action != UsageBackfillUpdate || first.Next == nil || !first.Next.Equal(wantFirst) {
		t.Fatalf("attempt 1 = %+v %+v, want %+v", first, first.Next, wantFirst)
	}
	if second.Action != UsageBackfillUpdate || second.Next == nil || !second.Next.Equal(wantSecond) {
		t.Fatalf("attempt 2 = %+v %+v, want %+v", second, second.Next, wantSecond)
	}
	if n, err := ApplyContextBackfill(ctx, st, plan); err != nil || n != 2 {
		t.Fatalf("apply = %d, %v; want 2", n, err)
	}
	for id, want := range map[string]model.RunContext{"run_agy_fill_1": wantFirst, "run_agy_fill_2": wantSecond} {
		got, err := st.GetRun(ctx, id)
		if err != nil || got.Context == nil || !got.Context.Equal(want) || got.Usage != nil {
			t.Fatalf("stored %s = %+v, %v; want context %+v only", id, got, err, want)
		}
	}
	if plan, err := PlanContextBackfill(ctx, st, nil); err != nil || len(plan) != 0 {
		t.Fatalf("second plan = %+v, %v; want none", plan, err)
	}
}

func TestPlanOpenCodeContextBackfill(t *testing.T) {
	_, st := newTestOrchestrator(t)
	ctx := context.Background()
	path := opencodeLog(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE session_message SET data='{"time":{"completed":3},"tokens":{"input":5000}}' WHERE id='msg_a';
		INSERT INTO session_message VALUES
		('b', 'ses_run', 'assistant', 3, 10, 11, '{"time":{"completed":11},"tokens":{"input":600,"cache":{"read":400}}}'),
		('c', 'ses_run', 'compaction', 4, 12, 13, '{"status":"failed","reason":"auto"}'),
		('d', 'ses_run', 'compaction', 5, 14, 15, '{"status":"completed","reason":"manual","summary":"short"}'),
		('e', 'ses_run', 'assistant', 6, 20, 21, '{"time":{"completed":21},"tokens":{"input":9000}}')`); err != nil {
		t.Fatal(err)
	}
	const taskID = "tsk_oc_fill"
	createTestTask(t, st, taskID, model.TaskReview)
	end := time.UnixMilli(19).UTC()
	run := model.Run{ID: "run_oc_fill", TaskID: taskID, Attempt: 2, Status: model.RunEnded, HerdrSession: "s",
		AgentKind: transcript.AgentOpenCode, AgentSessionID: opencodeTestSession, TranscriptPath: path,
		StartedAt: time.UnixMilli(10).UTC(), EndedAt: &end, Resumed: true}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanContextBackfill(ctx, st, nil)
	if err != nil || len(plan) != 1 || plan[0].Action != UsageBackfillUpdate {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	at := time.UnixMilli(14).UTC()
	want := model.RunContext{Calls: 1, StartTokens: 1000, StartCachedTokens: 400, PeakTokens: 1000, Compactions: 1,
		Compacted: []model.RunCompaction{{At: &at, BeforeTokens: 1000, Trigger: "manual"}}}
	if n, err := ApplyContextBackfill(ctx, st, plan); err != nil || n != 1 {
		t.Fatalf("apply = %d, %v", n, err)
	}
	got, err := st.GetRun(ctx, run.ID)
	if err != nil || got.Context == nil || !got.Context.Equal(want) || got.Usage != nil {
		t.Fatalf("stored = %+v, %v; want context %+v only", got, err, want)
	}
	if plan, err := PlanContextBackfill(ctx, st, nil); err != nil || len(plan) != 0 {
		t.Fatalf("second plan = %+v, %v", plan, err)
	}
}
