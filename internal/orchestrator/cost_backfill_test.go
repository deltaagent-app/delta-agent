package orchestrator

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// codexRolloutGo is one Codex call in a rollout whose session_meta names
// provider and whose turn uses model.
func codexRollout(provider, model string) string {
	return fmt.Sprintf(`{"timestamp":"2026-11-01T10:00:00Z","type":"session_meta","payload":{"id":"s","model_provider":%q}}`+"\n"+
		`{"timestamp":"2026-11-01T10:00:01Z","type":"turn_context","payload":{"model":%q}}`+"\n"+
		`{"timestamp":"2026-11-01T10:00:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"output_tokens":100,"reasoning_output_tokens":20,"total_tokens":1100},"last_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"output_tokens":100,"reasoning_output_tokens":20,"total_tokens":1100}}}}`+"\n",
		provider, model)
}

// A Codex run on an OpenCode Go model is priced at Go's models.dev entries,
// whichever provider its rollout names, and never falls back to OpenAI's
// list; a plain Codex run keeps OpenAI's prices. A Go model OpenAI alone
// lists has no price at Go and is skipped rather than stored at zero.
func TestCostBackfillPricesCodexOpenCodeGoModelsAtTaskProvider(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	end := t0.Add(5 * time.Minute)
	prices := testCatalog(t, `{
		"openai": {"models": {
			"gpt-test": {"cost": {"input": 1, "output": 2, "cache_read": 0.1}},
			"model-a": {"cost": {"input": 2, "output": 10, "cache_read": 0.5}}
		}},
		"opencode-go": {"models": {
			"gpt-test": {"cost": {"input": 5, "output": 10, "cache_read": 0.5}}
		}}
	}`)
	goCost := (800*5 + 200*0.5 + 80*10 + 20*10) / 1e6
	openAICost := (800*1 + 200*0.1 + 80*2 + 20*2) / 1e6
	openAICostA := (800*2 + 200*0.5 + 80*10 + 20*10) / 1e6
	dir := t.TempDir()

	type runCase struct {
		id, taskModel, rolloutProvider, rolloutModel, storedModel string
	}
	cases := []runCase{
		{"run_go", "opencode-go/gpt-test", "platform-opencode-go", "gpt-test", "gpt-test"},
		{"run_go_override", "opencode-go/gpt-test", "openai", "gpt-test", "gpt-test"},
		{"run_plain", "gpt-test", "openai", "gpt-test", "gpt-test"},
		{"run_plain_a", "model-a", "openai", "model-a", "model-a"},
		{"run_go_unlisted", "opencode-go/gpt-test", "platform-opencode-go", "model-a", "model-a"},
	}
	for i, tc := range cases {
		taskID := "tsk_" + tc.id
		if err := st.CreateTask(ctx, model.Task{
			ID: taskID, Title: tc.id, Prompt: "do the thing", RepoPath: t.TempDir(),
			AgentKind: "codex", AgentModel: tc.taskModel, Status: model.TaskReview,
		}); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, tc.id+".jsonl")
		writeFile(t, path, codexRollout(tc.rolloutProvider, tc.rolloutModel))
		createEndedRun(t, st, model.Run{
			ID: tc.id, TaskID: taskID, Attempt: i + 1, AgentKind: "codex", TranscriptPath: path,
			StartedAt: t0, EndedAt: &end,
			Usage: &model.Usage{Input: 1000, Output: 100, Reasoning: 20, CacheRead: 200, Model: tc.storedModel},
		})
	}

	plan, err := PlanCostBackfill(ctx, st, prices)
	if err != nil {
		t.Fatalf("PlanCostBackfill: %v", err)
	}
	byID := map[string]UsageBackfillItem{}
	for _, item := range plan {
		byID[item.Run.ID] = item
	}
	want := map[string]float64{
		"run_go":          goCost,
		"run_go_override": goCost,
		"run_plain":       openAICost,
		"run_plain_a":     openAICostA,
	}
	for id, cost := range want {
		item := byID[id]
		if item.Action != UsageBackfillUpdate || math.Abs(item.Next.CostUSD-cost) > 1e-12 {
			t.Fatalf("%s = %s cost %v (%s), want update at cost %v", id, item.Action, item.Next.CostUSD, item.Reason, cost)
		}
	}
	if item := byID["run_go_unlisted"]; item.Action != UsageBackfillSkip || item.Reason != `no list price for model "model-a"` {
		t.Fatalf("run_go_unlisted = %s (%s), want skip with no list price", item.Action, item.Reason)
	}
}

func TestCostBackfillPricesAgyRuns(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	end := t0.Add(5 * time.Minute)
	prices := testCatalog(t, `{
		"google": {"models": {
			"gemini-helium": {"cost": {"input": 1.5, "output": 7.5, "cache_read": 0.075}}
		}}
	}`)
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript_full.jsonl")
	writeFile(t, path,
		`{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T10:01:00Z","model":"gemini-helium-high","input_tokens":1000,"cache_read_tokens":2000,"output_tokens":100}`+"\n"+
			// Written after ended_at: ignored for this run.
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T10:10:00Z","model":"gemini-helium-high","input_tokens":9000,"cache_read_tokens":0,"output_tokens":900}`+"\n")
	unlistedPath := filepath.Join(dir, "unlisted.jsonl")
	writeFile(t, unlistedPath,
		`{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T10:01:00Z","model":"gemini-mystery-high","input_tokens":1000,"cache_read_tokens":0,"output_tokens":100}`+"\n")

	for i, tc := range []struct {
		id, path string
		usage    model.Usage
	}{
		{"run_agy_price", path, model.Usage{Input: 1000, CacheRead: 2000, Output: 100}},
		{"run_agy_keep", path, model.Usage{Input: 1000, CacheRead: 2000, Output: 100, CostUSD: 1.25, Model: "gemini-helium-high"}},
		{"run_agy_unlisted", unlistedPath, model.Usage{Input: 1000, Output: 100, Model: "gemini-mystery-high"}},
	} {
		taskID := "tsk_" + tc.id
		if err := st.CreateTask(ctx, model.Task{
			ID: taskID, Title: tc.id, Prompt: "do the thing", RepoPath: t.TempDir(),
			AgentKind: "agy", Status: model.TaskReview,
		}); err != nil {
			t.Fatal(err)
		}
		u := tc.usage
		createEndedRun(t, st, model.Run{
			ID: tc.id, TaskID: taskID, Attempt: i + 1, AgentKind: "agy", TranscriptPath: tc.path,
			StartedAt: t0, EndedAt: &end, Usage: &u,
		})
	}

	plan, err := PlanCostBackfill(ctx, st, prices)
	if err != nil {
		t.Fatalf("PlanCostBackfill: %v", err)
	}
	byID := map[string]UsageBackfillItem{}
	for _, item := range plan {
		byID[item.Run.ID] = item
	}
	wantCost := (1000*1.5 + 2000*0.075 + 100*7.5) / 1e6
	if item := byID["run_agy_price"]; item.Action != UsageBackfillUpdate || item.Next.Model != "gemini-helium-high" || math.Abs(item.Next.CostUSD-wantCost) > 1e-12 {
		t.Fatalf("run_agy_price = %s model=%q cost=%v (%s), want update gemini-helium-high at %v",
			item.Action, item.Next.Model, item.Next.CostUSD, item.Reason, wantCost)
	}
	if item := byID["run_agy_keep"]; item.Action != UsageBackfillUnchanged || item.Next.CostUSD != 1.25 {
		t.Fatalf("run_agy_keep = %s cost=%v, want unchanged 1.25", item.Action, item.Next.CostUSD)
	}
	if item := byID["run_agy_unlisted"]; item.Action != UsageBackfillSkip || item.Reason != `no list price for model "gemini-mystery-high"` {
		t.Fatalf("run_agy_unlisted = %s (%s), want skip with no list price", item.Action, item.Reason)
	}
}
