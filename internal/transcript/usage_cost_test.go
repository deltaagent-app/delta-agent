package transcript

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/pricing"
)

// testPrices is a catalog holding nothing but doc's prices, so a test never
// depends on the embedded snapshot.
func testPrices(t *testing.T, doc string) *pricing.Catalog {
	t.Helper()
	table, err := pricing.Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse test prices: %v", err)
	}
	c := pricing.NewCatalog()
	c.Set(table)
	return c
}

func assertCost(t *testing.T, label string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s cost = %.10f, want %.10f", label, got, want)
	}
}

const codexTestPrices = `{"openai": {"models": {
  "gpt-test": {"cost": {"input": 1, "output": 2, "cache_read": 0.1, "cache_write": 1.25}},
  "model-a": {"cost": {"input": 2, "output": 10, "cache_read": 0.5}},
  "model-b": {"cost": {"input": 1, "output": 4, "cache_read": 0.1,
    "tiers": [{"input": 2, "output": 8, "cache_read": 0.2, "tier": {"type": "context", "size": 272000}}]}}
}}}`

// A token_count written before the first turn_context is priced once a turn
// names the model. Codex's input includes cached and cache-write input and
// its output includes reasoning; prices apply to the disjoint parts.
func TestCodexUsagePricesCallsBeforeTheFirstTurnContext(t *testing.T) {
	home := t.TempDir()
	installCodexFixture(t, home, codexFixtureSession)
	src, err := (&codexAdapter{home: home, prices: testPrices(t, codexTestPrices)}).Open(context.Background(), RunRef{AgentSessionID: codexFixtureSession})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	usage, err := src.(UsageReader).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	// 390 input, 800 cached, 10 cache write, 90 output, 30 reasoning.
	assertCost(t, "fixture", usage.CostUSD, (390*1+800*0.1+10*1.25+90*2+30*2)/1e6)
	if usage.Model != "gpt-test" {
		t.Fatalf("Model = %q, want gpt-test", usage.Model)
	}
}

const codexPricedRollout = `{"timestamp":"2026-11-01T10:00:00Z","type":"session_meta","payload":{"id":"s","model_provider":"openai"}}
{"timestamp":"2026-11-01T10:00:01Z","type":"turn_context","payload":{"model":"model-a"}}
{"timestamp":"2026-11-01T10:00:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":600,"output_tokens":100,"reasoning_output_tokens":20,"total_tokens":1100},"last_token_usage":{"input_tokens":1000,"cached_input_tokens":600,"output_tokens":100,"reasoning_output_tokens":20,"total_tokens":1100},"model_context_window":400000}}}
{"timestamp":"2026-11-01T10:00:03Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":600,"output_tokens":100,"reasoning_output_tokens":20,"total_tokens":1100},"last_token_usage":{"input_tokens":1000,"cached_input_tokens":600,"output_tokens":100,"reasoning_output_tokens":20,"total_tokens":1100},"model_context_window":400000}}}
{"timestamp":"2026-11-01T10:05:00Z","type":"turn_context","payload":{"model":"model-b"}}
{"timestamp":"2026-11-01T10:05:01Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":301000,"cached_input_tokens":200600,"output_tokens":150,"reasoning_output_tokens":20,"total_tokens":301150},"last_token_usage":{"input_tokens":300000,"cached_input_tokens":200000,"output_tokens":50,"reasoning_output_tokens":0,"total_tokens":300050},"model_context_window":400000}}}
`

// call 1: model-a, 400 input, 600 cached, 80 output, 20 reasoning.
const codexCallOneCost = (400*2 + 600*0.5 + 80*10 + 20*10) / 1e6

// call 2: model-b past its 272k tier, 100k input, 200k cached, 50 output.
const codexCallTwoCost = (100000*2 + 200000*0.2 + 50*8) / 1e6

func TestCodexUsagePricesEachCallAtItsTurnsModel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeFile(t, path, []byte(codexPricedRollout))
	src := &codexSource{path: path, prices: testPrices(t, codexTestPrices)}

	// A Read that starts past the first calls does not hide them from Usage.
	if _, _, err := src.Read(context.Background(), Cursor{Offset: int64(len(codexPricedRollout)) - 10}); err != nil {
		t.Fatalf("Read: %v", err)
	}
	usage, err := src.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	want := Usage{Input: 301000, Output: 150, Reasoning: 20, CacheRead: 200600, Model: "model-b", ContextWindow: 400000}
	got := totals(usage)
	got.CostUSD = 0
	if got != want {
		t.Fatalf("Usage = %+v, want %+v", usage, want)
	}
	// The repeated token_count adds nothing.
	assertCost(t, "two calls", usage.CostUSD, codexCallOneCost+codexCallTwoCost)

	// A later call is counted from where the scan left off.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"timestamp":"2026-11-01T10:06:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":302000,"cached_input_tokens":200600,"output_tokens":250,"reasoning_output_tokens":20,"total_tokens":302250},"last_token_usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}}}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	usage, err = src.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage after append: %v", err)
	}
	// call 3: model-b below its tier, 1000 input, 100 output.
	assertCost(t, "three calls", usage.CostUSD, codexCallOneCost+codexCallTwoCost+(1000*1+100*4)/1e6)
}

func TestCodexLogUsageStopsAtUntil(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeFile(t, path, []byte(codexPricedRollout))
	prices := testPrices(t, codexTestPrices)

	usage, err := CodexLogUsage(context.Background(), path, time.Time{}, time.Date(2026, 11, 1, 10, 1, 0, 0, time.UTC), prices)
	if err != nil {
		t.Fatalf("CodexLogUsage: %v", err)
	}
	if usage.Input != 1000 || usage.Model != "model-a" {
		t.Fatalf("Usage as of the first turn = %+v", usage)
	}
	assertCost(t, "first turn", usage.CostUSD, codexCallOneCost)

	all, err := CodexLogUsage(context.Background(), path, time.Time{}, time.Time{}, prices)
	if err != nil {
		t.Fatalf("CodexLogUsage: %v", err)
	}
	assertCost(t, "whole rollout", all.CostUSD, codexCallOneCost+codexCallTwoCost)

	if _, err := CodexLogUsage(context.Background(), filepath.Join(t.TempDir(), "gone.jsonl"), time.Time{}, time.Time{}, prices); err == nil {
		t.Fatal("a missing rollout was counted")
	}
}

// A provider codex does not know prices from openai's list.
func TestCodexUsageFallsBackToOpenAIPrices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	rollout := `{"timestamp":"2026-11-01T10:00:00Z","type":"session_meta","payload":{"model_provider":"my-proxy"}}
{"timestamp":"2026-11-01T10:00:01Z","type":"turn_context","payload":{"model":"model-a"}}
{"timestamp":"2026-11-01T10:00:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}}}}
`
	writeFile(t, path, []byte(rollout))
	usage, err := CodexLogUsage(context.Background(), path, time.Time{}, time.Time{}, testPrices(t, codexTestPrices))
	if err != nil {
		t.Fatalf("CodexLogUsage: %v", err)
	}
	assertCost(t, "proxy", usage.CostUSD, (1000*2+100*10)/1e6)
}

const opencodeTestPrices = `{"opencode-go": {"models": {
  "sub-model": {"cost": {"input": 1, "output": 2, "cache_read": 0.1}},
  "paid-model": {"cost": {"input": 3, "output": 15, "cache_read": 0.3}}
}}}`

// installOpenCodeV2UsageFixture writes a 2.3 database whose session has the
// given totals and assistant rows (seq, created millis, data).
func installOpenCodeV2UsageFixture(t *testing.T, cost float64, totals [5]int64, model string, rows []struct {
	at   int64
	data string
}) (string, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open fixture db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mustExec(t, db, `CREATE TABLE session_v2 (
		id text PRIMARY KEY, parent_id text, directory text NOT NULL,
		cost real DEFAULT 0 NOT NULL, tokens_input integer DEFAULT 0 NOT NULL,
		tokens_output integer DEFAULT 0 NOT NULL, tokens_reasoning integer DEFAULT 0 NOT NULL,
		tokens_cache_read integer DEFAULT 0 NOT NULL, tokens_cache_write integer DEFAULT 0 NOT NULL,
		model text, time_created integer NOT NULL)`)
	mustExec(t, db, `CREATE TABLE session_message (
		id text PRIMARY KEY, session_id text NOT NULL, type text NOT NULL, seq integer NOT NULL,
		time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL)`)
	mustExec(t, db, `INSERT INTO session_v2 VALUES ('ses_cost', NULL, '/tmp', ?, ?, ?, ?, ?, ?, ?, 1)`,
		cost, totals[0], totals[1], totals[2], totals[3], totals[4], model)
	mustExec(t, db, `INSERT INTO session_message VALUES ('u1', 'ses_cost', 'user', 1, 1, 1, '{"text":"go"}')`)
	for i, r := range rows {
		mustExec(t, db, `INSERT INTO session_message VALUES (?, 'ses_cost', 'assistant', ?, ?, ?, ?)`,
			"a"+string(rune('0'+i)), i+2, r.at, r.at, r.data)
	}
	return path, db
}

func openCodeV2CostSource(t *testing.T, path string, prices *pricing.Catalog) *opencodeV2Source {
	t.Helper()
	db, err := openOpenCodeDB(context.Background(), path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	src := &opencodeV2Source{path: path, sessionID: "ses_cost", db: db}
	src.tally.prices = prices
	return src
}

// On a subscription OpenCode records zero cost: each message is priced at
// its own model, and the session's tokens no message records (compaction)
// at the session's model. A message still streaming waits.
func TestOpenCodeV2UsagePricesZeroCostMessages(t *testing.T) {
	model := `{"id":"sub-model","providerID":"opencode-go","variant":"max"}`
	path, db := installOpenCodeV2UsageFixture(t, 0, [5]int64{1500, 300, 50, 10000, 0}, model, []struct {
		at   int64
		data string
	}{
		{10, `{"time":{"completed":11},"model":{"id":"sub-model","providerID":"opencode-go"},"cost":0,
			"tokens":{"input":1000,"output":200,"reasoning":50,"cache":{"read":8000,"write":0}},"content":[{"type":"text","text":"hi"}]}`},
		{20, `{"time":{},"model":{"id":"sub-model","providerID":"opencode-go"},"cost":0,
			"tokens":{"input":0,"output":0,"reasoning":0,"cache":{"read":0,"write":0}},"content":[]}`},
	})
	src := openCodeV2CostSource(t, path, testPrices(t, opencodeTestPrices))

	usage, err := src.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if usage.Input != 1500 || usage.Model != "opencode-go/sub-model" {
		t.Fatalf("Usage = %+v", usage)
	}
	msg1 := (1000*1 + 200*2 + 50*2 + 8000*0.1) / 1e6
	rest := (500*1 + 100*2 + 2000*0.1) / 1e6
	assertCost(t, "first message and the rest", usage.CostUSD, msg1+rest)

	// The streaming message completes and the session totals grow by it.
	mustExec(t, db, `UPDATE session_message SET data = ? WHERE id = 'a1'`,
		`{"time":{"completed":21},"model":{"id":"sub-model","providerID":"opencode-go"},"cost":0,
		"tokens":{"input":400,"output":80,"reasoning":0,"cache":{"read":2000,"write":0}},"content":[]}`)
	mustExec(t, db, `UPDATE session_v2 SET tokens_input = 1900, tokens_output = 380, tokens_cache_read = 12000`)
	usage, err = src.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage after completion: %v", err)
	}
	msg2 := (400*1 + 80*2 + 2000*0.1) / 1e6
	assertCost(t, "both messages and the rest", usage.CostUSD, msg1+msg2+rest)
}

// When OpenCode reported a cost it is kept, and only the zero-cost messages
// (a switch to a subscription model) are added.
func TestOpenCodeV2UsageKeepsReportedCost(t *testing.T) {
	model := `{"id":"paid-model","providerID":"opencode-go"}`
	path, _ := installOpenCodeV2UsageFixture(t, 0.25, [5]int64{9999, 999, 0, 99999, 0}, model, []struct {
		at   int64
		data string
	}{
		{10, `{"time":{"completed":11},"model":{"id":"paid-model","providerID":"opencode-go"},"cost":0.25,
			"tokens":{"input":100,"output":10,"reasoning":0,"cache":{"read":1000,"write":0}}}`},
		{20, `{"time":{"completed":21},"model":{"id":"sub-model","providerID":"opencode-go"},"cost":0,
			"tokens":{"input":1000,"output":100,"reasoning":0,"cache":{"read":0,"write":0}}}`},
		{30, `{"time":{"completed":31},"model":{"id":"unknown-model","providerID":"elsewhere"},"cost":0,
			"tokens":{"input":5000,"output":500,"reasoning":0,"cache":{"read":0,"write":0}}}`},
	})
	src := openCodeV2CostSource(t, path, testPrices(t, opencodeTestPrices))
	usage, err := src.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	// The unknown model adds nothing, and neither do the tokens beyond the
	// messages: OpenCode's reported cost stands for them.
	assertCost(t, "reported plus switch", usage.CostUSD, 0.25+(1000*1+100*2)/1e6)
}

func TestOpenCodeLogCostAsOfARunsEnd(t *testing.T) {
	model := `{"id":"sub-model","providerID":"opencode-go"}`
	path, _ := installOpenCodeV2UsageFixture(t, 0, [5]int64{3000, 300, 0, 0, 0}, model, []struct {
		at   int64
		data string
	}{
		{1000, `{"time":{"completed":1001},"model":{"id":"sub-model","providerID":"opencode-go"},"cost":0,
			"tokens":{"input":1000,"output":100,"reasoning":0,"cache":{"read":0,"write":0}}}`},
		{5000, `{"time":{"completed":5001},"model":{"id":"sub-model","providerID":"opencode-go"},"cost":0,
			"tokens":{"input":2000,"output":200,"reasoning":0,"cache":{"read":0,"write":0}}}`},
	})
	prices := testPrices(t, opencodeTestPrices)

	// As of the first attempt's end, with the totals that attempt stored.
	stored := Usage{Input: 1200, Output: 100, Model: "opencode-go/sub-model"}
	cost, err := OpenCodeLogCost(context.Background(), path, "ses_cost", time.UnixMilli(2000), stored, prices)
	if err != nil {
		t.Fatalf("OpenCodeLogCost: %v", err)
	}
	assertCost(t, "first attempt", cost, (1000*1+100*2)/1e6+(200*1)/1e6)

	whole, err := OpenCodeLogCost(context.Background(), path, "ses_cost", time.Time{}, Usage{Input: 3000, Output: 300, Model: "opencode-go/sub-model"}, prices)
	if err != nil {
		t.Fatalf("OpenCodeLogCost: %v", err)
	}
	assertCost(t, "whole session", whole, (3000*1+300*2)/1e6)

	if _, err := OpenCodeLogCost(context.Background(), filepath.Join(t.TempDir(), "none.db"), "ses_cost", time.Time{}, stored, prices); err == nil {
		t.Fatal("a missing database was priced")
	}
}

// The legacy schema prices the same way: zero-cost assistant messages at
// their own model.
func TestOpenCodeLegacyUsagePricesZeroCostMessages(t *testing.T) {
	home := t.TempDir()
	path := openCodeDBPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	createOpenCodeSchema(t, db)
	mustExec(t, db, `INSERT INTO session (id, model, cost, tokens_input, tokens_output) VALUES ('ses_old', ?, 0, 1000, 100)`,
		`{"id":"sub-model","providerID":"opencode-go"}`)
	mustExec(t, db, `INSERT INTO message (id, session_id, time_created, data) VALUES ('m1', 'ses_old', 1, '{"role":"user"}')`)
	mustExec(t, db, `INSERT INTO message (id, session_id, time_created, data) VALUES ('m2', 'ses_old', 2, ?)`,
		`{"role":"assistant","providerID":"opencode-go","modelID":"sub-model","cost":0,"time":{"completed":3},
		"tokens":{"input":1000,"output":100,"reasoning":0,"cache":{"read":0,"write":0}}}`)
	mustExec(t, db, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES ('p1', 'm2', 'ses_old', 2, '{"type":"text","text":"ok"}')`)

	src, err := (&opencodeAdapter{home: home, prices: testPrices(t, opencodeTestPrices)}).Open(context.Background(), RunRef{AgentSessionID: "ses_old"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })
	usage, err := src.(UsageReader).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	assertCost(t, "legacy", usage.CostUSD, (1000*1+100*2)/1e6)
}

const claudeTestPrices = `{"anthropic": {"models": {
  "claude-opus-4-5": {"cost": {"input": 5, "output": 25, "cache_read": 0.5, "cache_write": 6.25}},
  "claude-haiku-4-5": {"cost": {"input": 1, "output": 5, "cache_read": 0.1, "cache_write": 1.25}},
  "claude-sonnet-4-6": {"cost": {"input": 3, "output": 15, "cache_read": 0.3, "cache_write": 3.75,
    "tiers": [{"input": 6, "output": 22.5, "cache_read": 0.6, "cache_write": 7.5, "tier": {"type": "context", "size": 200000}}]}}
}}}`

// claudeUsageRecord1h is claudeUsageRecordAt for a call whose cache write went
// to the one-hour cache.
func claudeUsageRecord1h(at time.Time, uuid, msgID, modelID string, in, out, cacheRead, cacheWrite int64) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"assistant","uuid":%q,"message":{"id":%q,"role":"assistant","model":%q,"usage":{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":%d,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":%d}},"content":[{"type":"text","text":"x"}]}}`+"\n",
		at.UTC().Format(time.RFC3339Nano), uuid, msgID, modelID, in, cacheWrite, cacheRead, out, cacheWrite)
}

// Before Claude Code writes its cost-state record, a session's cost is the
// list price of its calls, each at its own model, and it rises as calls are
// made and as a call's output grows over the records of its response.
func TestClaudeUsagePricesCallsBeforeTheCostStateRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sess-1.jsonl")
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	// Call 1 streams: its first record has one output token, its last 30.
	writeFile(t, path, []byte(claudeUsageRecordAt(t0, "a-1", "msg_1", "claude-opus-4-5", 2, 1, 0, 100, 50)))
	src := &claudeSource{path: path, usage: claudeUsageTally{prices: testPrices(t, claudeTestPrices)}}
	assertCost(t, "first record", usageOf(t, src).CostUSD, (2*5+1*25+100*0.5+50*6.25)/1e6)

	appendFile(t, path, claudeUsageRecordAt(t0, "a-2", "msg_1", "claude-opus-4-5", 2, 30, 10, 100, 50))
	callOne := (2*5 + 30*25 + 100*0.5 + 50*6.25) / 1e6
	assertCost(t, "call 1", usageOf(t, src).CostUSD, callOne)

	// Call 2 writes to the one-hour cache, at twice the input rate; a
	// subagent's call is priced at the subagent's model.
	appendFile(t, path, claudeUsageRecord1h(t0.Add(time.Minute), "a-3", "msg_2", "claude-opus-4-5", 1, 40, 150, 1000))
	writeFile(t, filepath.Join(dir, "sess-1", "subagents", "agent-a1.jsonl"), []byte(
		claudeUsageRecordAt(t0.Add(30*time.Second), "s-1", "msg_s1", "claude-haiku-4-5", 3, 20, 0, 0, 200)))
	callTwo := (1*5 + 40*25 + 150*0.5 + 1000*2*5) / 1e6
	subCall := (3*1 + 20*5 + 200*1.25) / 1e6
	u, closed, err := src.ExitUsage(context.Background())
	if err != nil {
		t.Fatalf("ExitUsage: %v", err)
	}
	assertCost(t, "calls 1, 2 and the subagent's", u.CostUSD, callOne+callTwo+subCall)
	if closed || u.Model != "claude-opus-4-5" {
		t.Fatalf("ExitUsage = %+v, closed %v; want the main model and not closed", u, closed)
	}
	// A fresh source reading the whole log agrees.
	fresh := &claudeSource{path: path, usage: claudeUsageTally{prices: testPrices(t, claudeTestPrices)}}
	assertCost(t, "full scan", usageOf(t, fresh).CostUSD, callOne+callTwo+subCall)
}

// A call whose prompt passes a tier is priced at the tier's rates, and a dated
// model id is priced by the alias models.dev lists. A model without a list
// price costs nothing.
func TestClaudeUsagePricesTiersAliasesAndUnknownModels(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	writeFile(t, path, []byte(
		claudeUsageRecordAt(t0, "a-1", "msg_1", "claude-sonnet-4-6-20260101", 10, 100, 0, 150000, 60000)+
			claudeUsageRecordAt(t0, "a-2", "msg_2", "claude-sonnet-4-6", 10, 100, 0, 100000, 0)+
			claudeUsageRecordAt(t0, "a-3", "msg_3", "claude-unlisted-9", 10, 100, 0, 100000, 0)))
	src := &claudeSource{path: path, usage: claudeUsageTally{prices: testPrices(t, claudeTestPrices)}}
	long := (10*6 + 100*22.5 + 150000*0.6 + 60000*7.5) / 1e6
	short := (10*3 + 100*15 + 100000*0.3) / 1e6
	assertCost(t, "tiered, aliased and unlisted calls", usageOf(t, src).CostUSD, long+short)
}

// Once Claude Code has written a cost-state record, the cost is the record's
// plus the list price of the calls made after it: a resumed session's cost
// keeps rising from the record, and settles on the next record exactly. A
// killed process writes none, so its calls stay estimated.
func TestClaudeUsageAddsTheListPriceOfCallsAfterTheCostStateRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sess-1.jsonl")
	sub := filepath.Join(dir, "sess-1", "subagents")
	t0 := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	writeFile(t, path, []byte(
		claudeUsageRecordAt(t0, "a-1", "msg_1", "claude-opus-4-5", 2, 30, 0, 100, 50)+
			claudeCostStateRecord(1.5, 110, 60, 0, 250, 60)))
	// The first process's subagent ran before its exit.
	writeFile(t, filepath.Join(sub, "agent-old.jsonl"), []byte(
		claudeUsageRecordAt(t0.Add(time.Minute), "s-1", "msg_s1", "claude-opus-4-5", 1, 5, 0, 0, 10)))
	prices := testPrices(t, claudeTestPrices)
	src := &claudeSource{path: path, usage: claudeUsageTally{prices: prices}}
	if u, closed := exitUsageOf(t, src); u.CostUSD != 1.5 || !closed {
		t.Fatalf("after the first exit: ExitUsage = %+v, %v; want Claude Code's 1.5, closed", u, closed)
	}

	// The session is resumed: a main call, and a subagent the resumed
	// process started.
	appendFile(t, path, claudeUsageRecordAt(t0.Add(24*time.Hour), "a-2", "msg_2", "claude-opus-4-5", 1, 20, 4, 300, 5))
	writeFile(t, filepath.Join(sub, "agent-new.jsonl"), []byte(
		claudeUsageRecordAt(t0.Add(24*time.Hour+time.Minute), "s-2", "msg_s2", "claude-haiku-4-5", 1, 7, 0, 40, 0)))
	resumed := 1.5 + (1*5+20*25+300*0.5+5*6.25)/1e6 + (1*1+7*5+40*0.1)/1e6
	u, closed := exitUsageOf(t, src)
	assertCost(t, "resumed", u.CostUSD, resumed)
	if closed {
		t.Fatalf("resumed: ExitUsage closed, want open")
	}
	fresh := &claudeSource{path: path, usage: claudeUsageTally{prices: prices}}
	assertCost(t, "resumed, full scan", usageOf(t, fresh).CostUSD, resumed)
	got, recorded, err := ClaudeLogUsage(context.Background(), path, time.Time{}, time.Time{}, prices)
	if err != nil {
		t.Fatalf("ClaudeLogUsage: %v", err)
	}
	assertCost(t, "resumed, ClaudeLogUsage", got.CostUSD, resumed)
	if recorded != 1.5 {
		t.Fatalf("ClaudeLogUsage recorded = %v, want the record's 1.5", recorded)
	}

	// The resumed process exits: its record is the cost, to the cent.
	appendFile(t, path, claudeCostStateRecord(2.25, 130, 100, 4, 600, 70))
	if u, closed := exitUsageOf(t, src); u.CostUSD != 2.25 || !closed {
		t.Fatalf("after the second exit: ExitUsage = %+v, %v; want Claude Code's 2.25, closed", u, closed)
	}
}

// A one-hour cache write and a call's thinking are priced from a real Claude
// Code record: the API-equivalent cost Claude Code itself recorded for the
// same tokens.
func TestClaudeCallCostMatchesClaudeCode(t *testing.T) {
	// Opus 5.5's list price, and the totals of a session whose cost-state
	// record says $3.812314 for them: every cache write went to the one-hour
	// cache.
	p, ok := testPrices(t, `{"anthropic":{"models":{"claude-opus-5-5":{"cost":{"input":4,"output":20,"cache_read":0.2,"cache_write":5}}}}}`).Lookup("anthropic", "claude-opus-5-5")
	if !ok {
		t.Fatal("test price missing")
	}
	tok := claudeTokens{input: 636, output: 50978, reasoning: 27687, cacheRead: 7875210, cacheWrite: 151896}
	assertCost(t, "session totals", claudeCallCost(p, tok, 151896), 3.812314)
}

const goClaudeTestPrices = `{
  "anthropic": {"models": {
    "claude-opus-4-5": {"cost": {"input": 5, "output": 25, "cache_read": 0.5, "cache_write": 6.25}}
  }},
  "opencode-go": {"models": {
    "glm-5.3": {"cost": {"input": 1, "output": 2, "cache_read": 0.1, "cache_write": 1}},
    "kimi-k3": {"cost": {"input": 3, "output": 15, "cache_read": 0.3, "cache_write": 3}}
  }}
}`

// Claude Code on an OpenCode Go model logs the provider's own model id; its
// calls are priced from models.dev's opencode-go entries, dated ids through
// their alias, and the adapter takes the provider from the run.
func TestClaudeUsagePricesOpenCodeGoModelsAtTheTaskProvider(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sess.jsonl")
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	writeFile(t, path, []byte(
		claudeUsageRecordAt(t0, "a-1", "msg_1", "glm-5.3", 1000, 100, 0, 500, 0)+
			claudeUsageRecordAt(t0.Add(time.Minute), "a-2", "msg_2", "glm-5.3-20261201", 200, 20, 0, 100, 50)))
	prices := testPrices(t, goClaudeTestPrices)
	want := (1000*1 + 100*2 + 500*0.1 + 200*1 + 20*2 + 100*0.1 + 50*1) / 1e6

	src := &claudeSource{path: path, usage: newClaudeUsageTally(prices, "opencode-go", time.Time{}, time.Time{})}
	assertCost(t, "live Go provider", usageOf(t, src).CostUSD, want)

	u, recorded, err := ClaudeLogUsageWithProvider(context.Background(), path, "opencode-go", time.Time{}, time.Time{}, prices)
	if err != nil {
		t.Fatalf("ClaudeLogUsageWithProvider: %v", err)
	}
	assertCost(t, "log Go provider", u.CostUSD, want)
	if recorded != 0 {
		t.Fatalf("recorded = %v, want 0 without a cost-state record", recorded)
	}

	// ClaudeLogUsage keeps Anthropic's prices, so it knows none of Go's ids.
	defaultUsage, _, err := ClaudeLogUsage(context.Background(), path, time.Time{}, time.Time{}, prices)
	if err != nil {
		t.Fatalf("ClaudeLogUsage: %v", err)
	}
	assertCost(t, "default anthropic", defaultUsage.CostUSD, 0)

	// The adapter carries RunRef.PricingProvider.
	cfg := t.TempDir()
	cfgLog := filepath.Join(cfg, "projects", "-repo", "sess.jsonl")
	writeFile(t, cfgLog, []byte(claudeUsageRecordAt(t0, "b-1", "msg_1", "glm-5.3", 1000, 100, 0, 500, 0)))
	adapterSrc, err := (&claudeAdapter{prices: prices}).Open(context.Background(), RunRef{
		AgentKind: AgentClaude, AgentSessionID: "sess", RepoPath: "/repo", ConfigDir: cfg, PricingProvider: "opencode-go",
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	adapterUsage, err := adapterSrc.(UsageReader).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	assertCost(t, "adapter Go provider", adapterUsage.CostUSD, (1000*1+100*2+500*0.1)/1e6)
}

// A cost-state record holds Claude Code's own Anthropic cost and per-model
// token totals. For a provider's model Delta Agent prices those tokens at the
// provider that pays, keeping the raw record only as recorded, and adds the
// calls made after the record. Anthropic's own records stay as written.
func TestClaudeUsageRepricesCostStateForAnotherProvider(t *testing.T) {
	prices := testPrices(t, goClaudeTestPrices)
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	costState := `{"type":"cost-state","sessionId":"sess-1","totalCostUSD":9.99,"modelUsage":{` +
		`"glm-5.3":{"inputTokens":2000,"outputTokens":300,"thinkingTokens":0,"cacheReadInputTokens":1000,"cacheCreationInputTokens":0,"costUSD":0.5},` +
		`"kimi-k3":{"inputTokens":1000,"outputTokens":100,"thinkingTokens":0,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":0.5}}}` + "\n"
	path := filepath.Join(t.TempDir(), "sess.jsonl")
	writeFile(t, path, []byte(
		claudeUsageRecordAt(t0, "a-1", "msg_1", "glm-5.3", 1000, 100, 0, 500, 0)+costState))

	goSrc := &claudeSource{path: path, usage: newClaudeUsageTally(prices, "opencode-go", time.Time{}, time.Time{})}
	exitCost := (2000*1 + 300*2 + 1000*0.1 + 1000*3 + 100*15) / 1e6
	u, closed := exitUsageOf(t, goSrc)
	assertCost(t, "Go cost-state", u.CostUSD, exitCost)
	if !closed {
		t.Fatal("Go cost-state: ExitUsage not closed")
	}
	u, recorded, err := ClaudeLogUsageWithProvider(context.Background(), path, "opencode-go", time.Time{}, time.Time{}, prices)
	if err != nil {
		t.Fatalf("ClaudeLogUsageWithProvider: %v", err)
	}
	assertCost(t, "Go cost-state log", u.CostUSD, exitCost)
	if recorded != 9.99 {
		t.Fatalf("recorded = %v, want the record's raw 9.99", recorded)
	}

	// Claude Code's Anthropic cost stands for its own provider.
	anthSrc := &claudeSource{path: path, usage: newClaudeUsageTally(prices, "", time.Time{}, time.Time{})}
	if u, closed := exitUsageOf(t, anthSrc); u.CostUSD != 9.99 || !closed {
		t.Fatalf("anthropic cost-state = %+v, closed %v; want 9.99, true", u, closed)
	}

	// A resumed call after the record adds its list price at the provider.
	after := (2000*1 + 300*2 + 1000*0.1 + 1000*3 + 100*15 + 200*1 + 20*2 + 100*0.1) / 1e6
	appendFile(t, path, claudeUsageRecordAt(t0.Add(time.Hour), "a-2", "msg_2", "glm-5.3", 200, 20, 0, 100, 0))
	u, closed = exitUsageOf(t, goSrc)
	assertCost(t, "Go resumed", u.CostUSD, after)
	if closed {
		t.Fatalf("Go resumed: ExitUsage closed, want open")
	}

	// When the calls' own list price is higher than the record's repriced
	// tokens (a stale record), the call sum is the floor.
	path2 := filepath.Join(t.TempDir(), "stale.jsonl")
	smallState := `{"type":"cost-state","sessionId":"sess-1","totalCostUSD":0.01,"modelUsage":{` +
		`"glm-5.3":{"inputTokens":1,"outputTokens":1,"thinkingTokens":0,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":0.01}}}` + "\n"
	writeFile(t, path2, []byte(
		claudeUsageRecordAt(t0, "c-1", "msg_1", "glm-5.3", 10000, 1000, 0, 0, 0)+smallState))
	staleSrc := &claudeSource{path: path2, usage: newClaudeUsageTally(prices, "opencode-go", time.Time{}, time.Time{})}
	listed := (10000*1 + 1000*2) / 1e6
	if u, closed := exitUsageOf(t, staleSrc); u.CostUSD != listed || !closed {
		t.Fatalf("stale cost-state = %+v, closed %v; want listed %v, true", u, closed, listed)
	}
}

const codexGoTestPrices = `{
  "openai": {"models": {
    "gpt-test": {"cost": {"input": 1, "output": 2, "cache_read": 0.1, "cache_write": 1.25}},
    "model-a": {"cost": {"input": 2, "output": 10, "cache_read": 0.5}}
  }},
  "opencode-go": {"models": {
    "gpt-test": {"cost": {"input": 5, "output": 10, "cache_read": 0.5}}
  }}
}`

func codexGoRollout(provider string) string {
	return `{"timestamp":"2026-11-01T10:00:00Z","type":"session_meta","payload":{"id":"s","model_provider":"` + provider + `"}}
{"timestamp":"2026-11-01T10:00:01Z","type":"turn_context","payload":{"model":"gpt-test"}}
{"timestamp":"2026-11-01T10:00:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"output_tokens":100,"reasoning_output_tokens":20,"total_tokens":1100},"last_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"output_tokens":100,"reasoning_output_tokens":20,"total_tokens":1100}}}}
`
}

// Codex rollout session_meta names Delta Agent's provider for Go models, and a
// task on a Go model overrides even a rollout that names another provider.
// Go's ids price from models.dev's opencode-go entries, never OpenAI's list.
func TestCodexUsagePricesOpenCodeGoModelsAtTheTaskProvider(t *testing.T) {
	prices := testPrices(t, codexGoTestPrices)
	goCost := (800*5 + 200*0.5 + 80*10 + 20*10) / 1e6
	openAICost := (800*1 + 200*0.1 + 80*2 + 20*2) / 1e6

	path := filepath.Join(t.TempDir(), "go.jsonl")
	writeFile(t, path, []byte(codexGoRollout("platform-opencode-go")))
	u, err := CodexLogUsage(context.Background(), path, time.Time{}, time.Time{}, prices)
	if err != nil {
		t.Fatalf("CodexLogUsage: %v", err)
	}
	assertCost(t, "platform-opencode-go rollout", u.CostUSD, goCost)

	// Go's own provider id maps the same way.
	writeFile(t, path, []byte(codexGoRollout("opencode-go")))
	if u, err = CodexLogUsage(context.Background(), path, time.Time{}, time.Time{}, prices); err != nil {
		t.Fatalf("CodexLogUsage: %v", err)
	}
	assertCost(t, "opencode-go rollout", u.CostUSD, goCost)

	// A rollout that names OpenAI keeps OpenAI's prices unless the task's
	// model provider overrides them.
	writeFile(t, path, []byte(codexGoRollout("openai")))
	if u, err = CodexLogUsage(context.Background(), path, time.Time{}, time.Time{}, prices); err != nil {
		t.Fatalf("CodexLogUsage: %v", err)
	}
	assertCost(t, "openai rollout", u.CostUSD, openAICost)
	if u, err = CodexLogUsageWithProvider(context.Background(), path, "opencode-go", time.Time{}, time.Time{}, prices); err != nil {
		t.Fatalf("CodexLogUsageWithProvider: %v", err)
	}
	assertCost(t, "overridden to Go", u.CostUSD, goCost)

	// A Go model that only OpenAI lists has no price under Go.
	writeFile(t, path, []byte(`{"timestamp":"2026-11-01T10:00:00Z","type":"session_meta","payload":{"id":"s","model_provider":"platform-opencode-go"}}
{"timestamp":"2026-11-01T10:00:01Z","type":"turn_context","payload":{"model":"model-a"}}
{"timestamp":"2026-11-01T10:00:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}}}}`))
	if u, err = CodexLogUsage(context.Background(), path, time.Time{}, time.Time{}, prices); err != nil {
		t.Fatalf("CodexLogUsage: %v", err)
	}
	assertCost(t, "Go has no OpenAI fallback", u.CostUSD, 0)

	for _, tc := range []struct {
		provider, model string
		ok              bool
		cost            float64
	}{
		{"platform-opencode-go", "gpt-test", true, (1000000*5 + 1000000*10) / 1e6},
		{" opencode-go ", "gpt-test", true, (1000000*5 + 1000000*10) / 1e6},
		{"", "gpt-test", true, (1000000*1 + 1000000*2) / 1e6},
		{"openai", "gpt-test", true, (1000000*1 + 1000000*2) / 1e6},
		{"my-proxy", "model-a", true, (1000000*2 + 1000000*10) / 1e6},
		{"platform-opencode-go", "model-a", false, 0},
		{"my-proxy", "only-in-go", false, 0},
	} {
		p, ok := CodexPrice(prices, tc.provider, tc.model)
		if ok != tc.ok {
			t.Errorf("CodexPrice(%q, %q) ok = %v, want %v", tc.provider, tc.model, ok, tc.ok)
			continue
		}
		if ok {
			assertCost(t, "CodexPrice "+tc.provider+"/"+tc.model, p.Cost(pricing.Tokens{Input: 1000000, Output: 1000000}, 0), tc.cost)
		}
	}

	// The adapter carries RunRef.PricingProvider, and a shrunk rollout still
	// prices at it.
	home := t.TempDir()
	adapterPath := filepath.Join(home, ".codex", "sessions", "sess-go.jsonl")
	writeFile(t, adapterPath, []byte(codexGoRollout("openai")))
	src, err := (&codexAdapter{home: home, prices: prices}).Open(context.Background(), RunRef{
		AgentKind: AgentCodex, AgentSessionID: "sess-go", PricingProvider: "opencode-go",
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	usage, err := src.(UsageReader).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	assertCost(t, "codex adapter Go provider", usage.CostUSD, goCost)

	writeFile(t, adapterPath, []byte(`{"timestamp":"2026-11-01T10:00:00Z","type":"session_meta","payload":{"id":"s","model_provider":"openai"}}
{"timestamp":"2026-11-01T10:00:01Z","type":"turn_context","payload":{"model":"gpt-test"}}
{"timestamp":"2026-11-01T10:00:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"output_tokens":100,"total_tokens":1100}}}}
`))
	usage, err = src.(UsageReader).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage after shrink: %v", err)
	}
	assertCost(t, "codex adapter after shrink", usage.CostUSD, (1000*5+100*10)/1e6)
}

// claudeUsageRecord5m is claudeUsageRecordAt for a call whose cache write went
// to the five-minute cache.
func claudeUsageRecord5m(at time.Time, uuid, msgID, modelID string, in, out, cacheRead, cacheWrite int64) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"assistant","uuid":%q,"message":{"id":%q,"role":"assistant","model":%q,"usage":{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":%d,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":0}},"content":[{"type":"text","text":"x"}]}}`+"\n",
		at.UTC().Format(time.RFC3339Nano), uuid, msgID, modelID, in, cacheWrite, cacheRead, out, cacheWrite)
}

// The last call is the newest main-log call: its whole prompt, its time, and
// the cache lifetime the session's writes show. Subagent calls, a late record
// of an older call and Claude Code's own error records do not displace it.
func TestClaudeUsageReportsTheLastMainCall(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sess-1.jsonl")
	t0 := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	writeFile(t, path, []byte(claudeUsageRecord5m(t0, "a-1", "msg_1", "claude-opus-4-5", 10, 5, 0, 1000)))
	src := tokenSource(path)
	last := func() LastCall {
		t.Helper()
		u, err := src.Usage(context.Background())
		if err != nil {
			t.Fatalf("Usage: %v", err)
		}
		return u.Last
	}
	if got, want := last(), (LastCall{Prompt: 1010, At: t0, CacheTTL: 5 * time.Minute}); got != want {
		t.Fatalf("Last after a 5m write = %+v, want %+v", got, want)
	}

	t1 := t0.Add(10 * time.Minute)
	appendFile(t, path, claudeUsageRecord1h(t1, "a-2", "msg_2", "claude-opus-4-5", 3, 9, 1000, 200))
	sub := filepath.Join(dir, "sess-1", "subagents")
	writeFile(t, filepath.Join(sub, "agent-a1.jsonl"), []byte(
		claudeUsageRecord5m(t1.Add(time.Minute), "s-1", "msg_sub", "claude-haiku-4-5", 1, 1, 0, 50000)))
	// A late record of call 1, then an error record of Claude Code's own.
	appendFile(t, path,
		claudeUsageRecord5m(t0, "a-3", "msg_1", "claude-opus-4-5", 10, 6, 0, 1000)+
			`{"type":"assistant","uuid":"a-4","message":{"id":"syn-1","role":"assistant","model":"<synthetic>","usage":{"input_tokens":0,"output_tokens":0},"content":[{"type":"text","text":"API Error"}]}}`+"\n")
	if got, want := last(), (LastCall{Prompt: 1203, At: t1, CacheTTL: time.Hour}); got != want {
		t.Fatalf("Last after a 1h write = %+v, want %+v", got, want)
	}

	// A call that only reads the cache keeps the lifetime the writes showed.
	t2 := t1.Add(20 * time.Minute)
	appendFile(t, path, claudeUsageRecordAt(t2, "a-5", "msg_3", "claude-opus-4-5", 4, 2, 0, 1400, 0))
	if got, want := last(), (LastCall{Prompt: 1404, At: t2, CacheTTL: time.Hour}); got != want {
		t.Fatalf("Last after a cache read = %+v, want %+v", got, want)
	}

	// A one-pass count of the same log agrees.
	u, _, err := ClaudeLogUsage(context.Background(), path, time.Time{}, time.Time{}, unpricedClaude)
	if err != nil {
		t.Fatalf("ClaudeLogUsage: %v", err)
	}
	if u.Last != (LastCall{Prompt: 1404, At: t2, CacheTTL: time.Hour}) {
		t.Fatalf("ClaudeLogUsage Last = %+v", u.Last)
	}
}
