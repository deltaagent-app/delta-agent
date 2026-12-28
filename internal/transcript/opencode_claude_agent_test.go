package transcript

import (
	"context"
	"database/sql"
	"testing"
)

const claudeAgentTestPrices = `{"anthropic": {"models": {
  "claude-test-haiku": {"cost": {"input": 1, "output": 5, "cache_read": 0.1, "cache_write": 1.25}}
}}}`

// storeClaudeAgentCatalog writes the model catalog OpenCode 2.3 keeps for
// Claude Agent once it has listed Claude Code's models.
func storeClaudeAgentCatalog(t *testing.T, db *sql.DB, catalog string) {
	t.Helper()
	mustExec(t, db, `CREATE TABLE IF NOT EXISTS kv (key text PRIMARY KEY, value text NOT NULL)`)
	mustExec(t, db, `INSERT INTO kv VALUES (?, ?)`, opencodeClaudeAgentCatalogKey(), catalog)
}

// The key is the one OpenCode 2.3.0 wrote for the plugin.
func TestOpenCodeClaudeAgentCatalogKey(t *testing.T) {
	want := "plugin:006f00700065006e0063006f00640065002e00700072006f00760069006400650072002e0063006c0061007500640065002d006100670065006e0074:models"
	if got := opencodeClaudeAgentCatalogKey(); got != want {
		t.Fatalf("key = %s", got)
	}
}

// Claude Agent records no cost on a Claude plan, and its model ids are Claude
// Code's aliases: each message and the rest of the session are priced as the
// Anthropic model the alias resolved to.
func TestOpenCodeV2UsagePricesClaudeAgentAtResolvedModel(t *testing.T) {
	model := `{"id":"haiku","providerID":"claude-agent","variant":"default"}`
	path, db := installOpenCodeV2UsageFixture(t, 0, [5]int64{1200, 300, 0, 9000, 4000}, model, []struct {
		at   int64
		data string
	}{
		{10, `{"time":{"completed":11},"model":{"id":"haiku","providerID":"claude-agent","variant":"default"},"cost":0,
			"tokens":{"input":1000,"output":200,"reasoning":0,"cache":{"read":8000,"write":4000}}}`},
	})
	storeClaudeAgentCatalog(t, db, `{"models":[
		{"id":"opus","name":"Opus","resolvedModel":"claude-test-opus[1m]"},
		{"id":"haiku","name":"Haiku","resolvedModel":"claude-test-haiku"}]}`)
	src := openCodeV2CostSource(t, path, testPrices(t, claudeAgentTestPrices))

	usage, err := src.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if usage.Model != "claude-agent/haiku" {
		t.Fatalf("model = %q", usage.Model)
	}
	msg := (1000*1 + 200*5 + 8000*0.1 + 4000*1.25) / 1e6
	rest := (200*1 + 100*5 + 1000*0.1) / 1e6
	assertCost(t, "message and the rest", usage.CostUSD, msg+rest)

	got := OpenCodeClaudeAgentModels(context.Background(), db)
	if got["opus"] != "claude-test-opus" || got["haiku"] != "claude-test-haiku" {
		t.Fatalf("catalog = %v", got)
	}
}

// Without the catalog (another OpenCode, or Claude Agent never connected)
// nothing is estimated, and a catalog that does not parse reads as none.
func TestOpenCodeV2UsageClaudeAgentWithoutCatalog(t *testing.T) {
	model := `{"id":"haiku","providerID":"claude-agent"}`
	rows := []struct {
		at   int64
		data string
	}{
		{10, `{"time":{"completed":11},"model":{"id":"haiku","providerID":"claude-agent"},"cost":0,
			"tokens":{"input":1000,"output":200,"reasoning":0,"cache":{"read":0,"write":0}}}`},
	}
	path, _ := installOpenCodeV2UsageFixture(t, 0, [5]int64{1000, 200, 0, 0, 0}, model, rows)
	usage, err := openCodeV2CostSource(t, path, testPrices(t, claudeAgentTestPrices)).Usage(context.Background())
	if err != nil || usage.CostUSD != 0 {
		t.Fatalf("Usage = %+v, %v", usage, err)
	}

	path, db := installOpenCodeV2UsageFixture(t, 0, [5]int64{1000, 200, 0, 0, 0}, model, rows)
	storeClaudeAgentCatalog(t, db, `not json`)
	usage, err = openCodeV2CostSource(t, path, testPrices(t, claudeAgentTestPrices)).Usage(context.Background())
	if err != nil || usage.CostUSD != 0 {
		t.Fatalf("Usage with a broken catalog = %+v, %v", usage, err)
	}
	if got := OpenCodeClaudeAgentModels(context.Background(), db); len(got) != 0 {
		t.Fatalf("catalog = %v", got)
	}
}
