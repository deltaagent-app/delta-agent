package model

import (
	"encoding/json"
	"testing"
)

// TestRunJSONContract pins the wire names the API and UI depend on. A nil
// usage and a false resumed flag are omitted, so old clients see no change.
func TestTaskViewContextJSONContract(t *testing.T) {
	view := TaskView{
		Task: Task{
			ID: "tsk_1", Title: "Profiled", Prompt: "brief",
			Status: TaskQueued, Context: "## Agent role\nYou are Ops.",
		},
		Profile: &ProfileSummary{ID: "prf_1", Name: "Ops", Role: "Engineer"},
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal task view: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal task view: %v", err)
	}
	if _, ok := doc["context"]; !ok {
		t.Fatal("task view JSON is missing context")
	}
	if _, ok := doc["profile"]; !ok {
		t.Fatal("task view JSON is missing profile")
	}

	var decoded TaskView
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode task view: %v", err)
	}
	const want = "## Agent role\nYou are Ops."
	if decoded.Context != want || decoded.Task.Context != want {
		t.Fatalf("decoded context = %q / %q, want %q", decoded.Context, decoded.Task.Context, want)
	}
}

func TestRunJSONContract(t *testing.T) {
	run := Run{
		ID: "run_1", TaskID: "tsk_1", Attempt: 2, HerdrSession: "s",
		AgentKind: "claude", Status: RunRunning,
		Usage: &Usage{
			Input: 1, Output: 2, Reasoning: 3, CacheRead: 4, CacheWrite: 5,
			CostUSD: 0.5, Model: "claude-sonnet", ContextWindow: 200000,
		},
		Resumed: true,
	}
	raw, err := json.Marshal(run)
	if err != nil {
		t.Fatalf("marshal run: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal run: %v", err)
	}
	if _, ok := doc["resumed"]; !ok {
		t.Fatal("run JSON is missing resumed")
	}
	var usage map[string]json.RawMessage
	if err := json.Unmarshal(doc["usage"], &usage); err != nil {
		t.Fatalf("usage is not an object: %v", err)
	}
	wantKeys := []string{
		"input_tokens", "output_tokens", "reasoning_tokens", "cache_read_tokens",
		"cache_write_tokens", "cost_usd", "model", "context_window",
	}
	for _, key := range wantKeys {
		if _, ok := usage[key]; !ok {
			t.Errorf("usage JSON is missing %q: %s", key, doc["usage"])
		}
	}
	var input int64
	if err := json.Unmarshal(usage["input_tokens"], &input); err != nil || input != 1 {
		t.Errorf("input_tokens = %d (%v), want 1", input, err)
	}

	plain, err := json.Marshal(Run{ID: "run_2"})
	if err != nil {
		t.Fatalf("marshal plain run: %v", err)
	}
	var plainDoc map[string]json.RawMessage
	if err := json.Unmarshal(plain, &plainDoc); err != nil {
		t.Fatalf("unmarshal plain run: %v", err)
	}
	if _, ok := plainDoc["usage"]; ok {
		t.Error("plain run JSON must omit usage")
	}
	if _, ok := plainDoc["resumed"]; ok {
		t.Error("plain run JSON must omit resumed")
	}
}
