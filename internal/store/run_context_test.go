package store

import (
	"context"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestSetRunContextRoundTrips(t *testing.T) {
	k := newInsightSeed(t)
	ctx := context.Background()
	_, at := insightClock(t)
	k.task(seedTask{id: "t1", status: "review", created: at(time.November, 24, 9, 0)})
	k.run(seedRun{id: "r1", task: "t1", started: at(time.November, 24, 9, 0), cost: 1, input: 10})

	run, err := k.s.GetRun(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if run.Context != nil {
		t.Fatalf("a run without figures has Context %+v", run.Context)
	}

	when := at(time.November, 24, 10, 0).UTC()
	want := model.RunContext{
		Calls: 40, StartTokens: 21000, StartCachedTokens: 18000, PeakTokens: 265000,
		Compactions: 2,
		Compacted: []model.RunCompaction{
			{At: &when, BeforeTokens: 265000, AfterTokens: 19000, Trigger: "auto"},
			{BeforeTokens: 250000},
		},
		CacheRewrites: 3, CacheRewriteTokens: 410000,
	}
	if err := k.s.SetRunContext(ctx, "r1", want); err != nil {
		t.Fatalf("SetRunContext: %v", err)
	}
	got, err := k.s.GetRun(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Context == nil || !got.Context.Equal(want) {
		t.Fatalf("Context = %+v, want %+v", got.Context, want)
	}
	// The usage stays as it was.
	if got.Usage == nil || got.Usage.CostUSD != 1 || got.Usage.Input != 10 {
		t.Fatalf("Usage = %+v", got.Usage)
	}

	// A list past the cap keeps its first entries; the count stands.
	many := model.RunContext{Calls: 1, PeakTokens: 1, Compactions: model.RunContextMaxCompactions + 3}
	for i := range model.RunContextMaxCompactions + 3 {
		many.Compacted = append(many.Compacted, model.RunCompaction{BeforeTokens: int64(i + 1)})
	}
	if err := k.s.SetRunContext(ctx, "r1", many); err != nil {
		t.Fatal(err)
	}
	if got, _ = k.s.GetRun(ctx, "r1"); len(got.Context.Compacted) != model.RunContextMaxCompactions ||
		got.Context.Compactions != model.RunContextMaxCompactions+3 {
		t.Fatalf("Context = %d listed of %d", len(got.Context.Compacted), got.Context.Compactions)
	}

	if err := k.s.SetRunContext(ctx, "nope", want); err == nil {
		t.Fatal("SetRunContext on a missing run succeeded")
	}
}

func TestProjectInsightsContext(t *testing.T) {
	k := newInsightSeed(t)
	ctx := context.Background()
	now, at := insightClock(t)
	nov := func(day, h int) time.Time { return at(time.November, day, h, 0) }
	set := func(runID string, c model.RunContext) {
		t.Helper()
		if err := k.s.SetRunContext(ctx, runID, c); err != nil {
			t.Fatal(err)
		}
	}

	// A long session: attempt 1 peaks above 200k and compacts; the resumed
	// attempt 2 costs what it added and rewrites its cache.
	k.task(seedTask{id: "t1", status: "review", title: "Long one", created: nov(17, 9), updated: nov(24, 12)})
	k.run(seedRun{id: "r1", task: "t1", started: nov(17, 10), cost: 6, model: "claude-opus-5-5"})
	k.run(seedRun{id: "r2", task: "t1", attempt: 2, resumed: true, started: nov(24, 10), cost: 8, model: "claude-opus-5-5"})
	set("r1", model.RunContext{Calls: 90, StartTokens: 30000, PeakTokens: 270000, Compactions: 1,
		Compacted: []model.RunCompaction{{BeforeTokens: 270000, AfterTokens: 20000, Trigger: "auto"}}})
	set("r2", model.RunContext{Calls: 10, StartTokens: 120000, PeakTokens: 150000, CacheRewrites: 1, CacheRewriteTokens: 118000})
	// A short, quiet run: measured, not listed.
	k.task(seedTask{id: "t2", kind: "codex", status: "done", created: nov(24, 8)})
	k.run(seedRun{id: "r3", task: "t2", kind: "codex", started: nov(24, 8), cost: 1, model: "gpt-5"})
	set("r3", model.RunContext{Calls: 5, StartTokens: 15000, PeakTokens: 40000})
	// A run without figures, one outside the window and one of another
	// project count nowhere.
	k.task(seedTask{id: "t3", kind: "opencode", status: "done", created: nov(24, 9)})
	k.run(seedRun{id: "r4", task: "t3", kind: "opencode", started: nov(24, 9), cost: 3})
	k.task(seedTask{id: "t4", status: "done", created: at(time.November, 2, 9, 0)})
	k.run(seedRun{id: "r5", task: "t4", started: at(time.November, 2, 9, 0), cost: 50})
	set("r5", model.RunContext{Calls: 1, PeakTokens: 900000})
	k.task(seedTask{id: "t5", project: "prj_b", status: "done", created: nov(24, 9)})
	k.run(seedRun{id: "r6", task: "t5", started: nov(24, 9), cost: 50})
	set("r6", model.RunContext{Calls: 1, PeakTokens: 900000})

	got := k.insights(now, 3).Context
	if got.LongTokens != model.InsightsLongContextTokens {
		t.Errorf("LongTokens = %d", got.LongTokens)
	}
	if got.MeasuredRuns != 3 || !closeTo(got.MeasuredCostUSD, 6+2+1) {
		t.Errorf("measured = %d runs, %v; want 3 runs, 9", got.MeasuredRuns, got.MeasuredCostUSD)
	}
	if got.LongRuns != 1 || !closeTo(got.LongCostUSD, 6) {
		t.Errorf("long = %d runs, %v; want 1 run, 6", got.LongRuns, got.LongCostUSD)
	}
	if got.CompactedRuns != 1 || got.Compactions != 1 || got.RewriteRuns != 1 ||
		got.CacheRewrites != 1 || got.CacheRewriteTokens != 118000 {
		t.Errorf("sums = %+v", got)
	}
	if len(got.Runs) != 2 {
		t.Fatalf("runs = %+v, want the two that stand out", got.Runs)
	}
	first, second := got.Runs[0], got.Runs[1]
	if first.RunID != "r1" || first.TaskTitle != "Long one" || first.Agent != "kind:claude" ||
		!closeTo(first.CostUSD, 6) || first.Context.PeakTokens != 270000 || len(first.Context.Compacted) != 1 {
		t.Errorf("first run = %+v", first)
	}
	if second.RunID != "r2" || second.Attempt != 2 || !closeTo(second.CostUSD, 2) || second.Context.CacheRewrites != 1 {
		t.Errorf("second run = %+v", second)
	}
}
