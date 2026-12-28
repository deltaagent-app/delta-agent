package runnerapi

import (
	"encoding/json"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/transcript"
)

// A usage report crosses the wire whole, last call included, and one from a
// runner that predates the last call reads as none.
func TestUsageRoundTripsOverTheWire(t *testing.T) {
	u := transcript.Usage{
		Input: 1, Output: 2, Reasoning: 3, CacheRead: 4, CacheWrite: 5, CostUSD: 0.5,
		Model: "claude-opus-4-5", ContextWindow: 200000,
		Last: transcript.LastCall{
			Prompt: 150000, At: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC), CacheTTL: time.Hour,
		},
	}
	raw, err := json.Marshal(UsageFrom(u))
	if err != nil {
		t.Fatal(err)
	}
	var back Usage
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.Transcript(); got != u {
		t.Fatalf("round trip = %+v, want %+v", got, u)
	}

	old := `{"input":1,"output":2,"reasoning":3,"cache_read":4,"cache_write":5,"cost_usd":0.5,"model":"m","context_window":9}`
	var older Usage
	if err := json.Unmarshal([]byte(old), &older); err != nil {
		t.Fatal(err)
	}
	if got := older.Transcript(); got.Last != (transcript.LastCall{}) || got.Input != 1 || got.ContextWindow != 9 {
		t.Fatalf("an older runner's report = %+v", got)
	}

	// A usage without a last call sends none of its fields.
	raw, err = json.Marshal(UsageFrom(transcript.Usage{Input: 1}))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"last_prompt", "last_at", "cache_ttl_seconds"} {
		if _, ok := fields[key]; ok {
			t.Errorf("%s sent without a last call: %s", key, raw)
		}
	}
}
