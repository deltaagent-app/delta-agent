package main

import (
	"bytes"
	"context"
	"database/sql"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
	"deltaagent.app/delta-agent/internal/store"
)

// testCatalog is a price catalog holding nothing but doc's prices.
func testCatalog(t *testing.T, doc string) *pricing.Catalog {
	t.Helper()
	table, err := pricing.Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse test prices: %v", err)
	}
	prices := pricing.NewCatalog()
	prices.Set(table)
	return prices
}

// TestFixClaudeUsageBacksUpBeforeWriting recounts a Claude run whose agent
// was killed: no exit record, so its cost is the list price of its calls.
func TestFixClaudeUsageBacksUpBeforeWriting(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "delta-agent.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ended := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	logPath := filepath.Join(dir, "session.jsonl")
	call := func(at, id string, out int64) string {
		return `{"type":"assistant","timestamp":"` + at + `","message":{"id":"` + id +
			`","model":"claude-opus-5-5","usage":{"input_tokens":1,"output_tokens":` +
			strconv.FormatInt(out, 10) + `}}}` + "\n"
	}
	if err := os.WriteFile(logPath, []byte(
		call("2026-11-20T09:00:00.000Z", "msg_1", 400)+
			call("2026-11-20T09:30:00.000Z", "msg_2", 25)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_fix", Title: "fix", Prompt: "p", RepoPath: dir, AgentKind: "claude", Status: model.TaskDone,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	stored := model.Usage{Input: 1, Output: 25, Model: "claude-opus-5-5"}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_fix", TaskID: "tsk_fix", Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		TranscriptPath: logPath, Status: model.RunEnded, StartedAt: ended.Add(-time.Hour),
		EndedAt: &ended, Usage: &stored,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	backups := filepath.Join(dir, "backups")
	prices := testCatalog(t, `{"anthropic":{"models":{"claude-opus-5-5":{"cost":{"input":4,"output":20}}}}}`)
	usageOf := func(s *store.Store) model.Usage {
		t.Helper()
		run, err := s.GetRun(ctx, "run_fix")
		if err != nil || run.Usage == nil {
			t.Fatalf("GetRun: %+v, %v", run, err)
		}
		return *run.Usage
	}

	// A dry run reports the change and touches nothing.
	var out bytes.Buffer
	if err := fixUsage(ctx, st, prices, backups, true, ended, &out); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !strings.Contains(out.String(), "FIX   run_fix") || !strings.Contains(out.String(), "output 25 -> 425, cost $0.0000 -> $0.0085") ||
		!strings.Contains(out.String(), "dry run") {
		t.Fatalf("dry run output:\n%s", out.String())
	}
	if _, err := os.Stat(backups); !os.IsNotExist(err) {
		t.Fatalf("dry run created the backup directory (stat err %v)", err)
	}
	if got := usageOf(st); got != stored {
		t.Fatalf("dry run wrote usage %+v", got)
	}

	// The real pass backs up the old figures, then rewrites them.
	out.Reset()
	if err := fixUsage(ctx, st, prices, backups, false, ended, &out); err != nil {
		t.Fatalf("fix: %v\n%s", err, out.String())
	}
	want := model.Usage{Input: 2, Output: 425, Model: "claude-opus-5-5", CostUSD: (2*4 + 425*20) / 1e6}
	got := usageOf(st)
	if math.Abs(got.CostUSD-want.CostUSD) > 1e-12 {
		t.Fatalf("usage after fix = %+v, want %+v", got, want)
	}
	if got.CostUSD = want.CostUSD; got != want {
		t.Fatalf("usage after fix = %+v, want %+v", got, want)
	}
	backupPath := filepath.Join(backups, "delta-agent-20261120-100000-before-fix-usage.db.zst")
	if !strings.Contains(out.String(), backupPath) {
		t.Fatalf("fix output does not name the backup %s:\n%s", backupPath, out.String())
	}
	old, err := store.OpenReadOnlyBackup(ctx, backupPath)
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer func() { _ = old.Close() }()
	if got := usageOf(old); got != stored {
		t.Fatalf("backup holds usage %+v, want the pre-fix %+v", got, stored)
	}

	// Run again: nothing to change, so no second backup.
	out.Reset()
	if err := fixUsage(ctx, st, prices, backups, false, ended.Add(time.Hour), &out); err != nil {
		t.Fatalf("second fix: %v", err)
	}
	if !strings.Contains(out.String(), "nothing to change") {
		t.Fatalf("second fix output:\n%s", out.String())
	}
	entries, err := os.ReadDir(backups)
	if err != nil {
		t.Fatal(err)
	}
	var dbs int
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".db") || strings.HasSuffix(e.Name(), ".db.gz") ||
			strings.HasSuffix(e.Name(), ".db.zst") {
			dbs++
		}
	}
	if dbs != 1 {
		t.Fatalf("backup directory holds %d databases, want 1", dbs)
	}
}

func TestUsageChangeListsOnlyChangedCounters(t *testing.T) {
	got := usageChange(
		model.Usage{Input: 1, Output: 2, CacheRead: 3, Model: "a"},
		model.Usage{Input: 1, Output: 20, CacheRead: 30, CostUSD: 0.125, Model: "b"})
	want := `output 2 -> 20, cache read 3 -> 30, cost $0.0000 -> $0.1250, model "a" -> "b"`
	if got != want {
		t.Fatalf("usageChange = %q, want %q", got, want)
	}
}

func TestFixClaudeUsageNamesALoweredAttempt(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "delta-agent.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// Attempt 2 resumed attempt 1's log; attempt 1 holds the whole log.
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	logPath := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(logPath, []byte(
		`{"type":"assistant","timestamp":"2026-11-20T09:01:00.000Z","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":1,"output_tokens":400}}}`+"\n"+
			`{"type":"assistant","timestamp":"2026-11-20T10:30:00.000Z","message":{"id":"msg_2","model":"claude-opus-5-5","usage":{"input_tokens":1,"output_tokens":25}}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_lower", Title: "lower", Prompt: "p", RepoPath: dir, AgentKind: "claude", Status: model.TaskReview,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	session := model.Usage{Input: 2, Output: 425, Model: "claude-opus-5-5"}
	for _, r := range []struct {
		id      string
		attempt int
		start   time.Duration
		end     time.Duration
	}{{"run_a1", 1, 0, 10 * time.Minute}, {"run_a2", 2, time.Hour, 2 * time.Hour}} {
		ended := t0.Add(r.end)
		if err := st.CreateRun(ctx, model.Run{
			ID: r.id, TaskID: "tsk_lower", Attempt: r.attempt, HerdrSession: "s", AgentKind: "claude",
			TranscriptPath: logPath, Status: model.RunEnded, Resumed: r.attempt > 1,
			StartedAt: t0.Add(r.start), EndedAt: &ended, Usage: &session,
		}); err != nil {
			t.Fatalf("CreateRun %s: %v", r.id, err)
		}
	}

	// No Claude price: the costs stay as they are and the lowering shows.
	unpriced := testCatalog(t, `{"openai":{"models":{"gpt-x":{"cost":{"input":1,"output":2}}}}}`)
	var out bytes.Buffer
	if err := fixUsage(ctx, st, unpriced, filepath.Join(dir, "backups"), true, t0, &out); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	want := "FIX   run_a1 (task tsk_lower, attempt 1)  input 2 -> 1, output 425 -> 400  (held later attempts' usage: the shared log in full)"
	if !strings.Contains(out.String(), want) || !strings.Contains(out.String(), "1 to update, 1 already correct") {
		t.Fatalf("dry run output lacks %q:\n%s", want, out.String())
	}
}

func TestFixUsagePricesCodexAndOpenCodeRuns(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "delta-agent.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	table, err := pricing.Parse([]byte(`{
		"openai": {"models": {"gpt-x": {"cost": {"input": 2, "output": 10, "cache_read": 0.5}}}},
		"google": {"models": {"gemini-helium": {"cost": {"input": 1.5, "output": 7.5, "cache_read": 0.075}}}},
		"opencode-go": {"models": {"sub": {"cost": {"input": 1, "output": 2}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	prices := pricing.NewCatalog()
	prices.Set(table)

	ended := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	rollout := filepath.Join(dir, "rollout.jsonl")
	if err := os.WriteFile(rollout, []byte(
		`{"timestamp":"2026-11-20T09:00:00Z","type":"turn_context","payload":{"model":"gpt-x"}}`+"\n"+
			`{"timestamp":"2026-11-20T09:01:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":600,"output_tokens":100,"total_tokens":1100}}}}`+"\n"+
			// A later attempt's call, after this run ended.
			`{"timestamp":"2026-11-20T11:00:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":9000,"cached_input_tokens":600,"output_tokens":900,"total_tokens":9900}}}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ocPath := filepath.Join(dir, "opencode.db")
	oc, err := sql.Open("sqlite", ocPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE session_v2 (id text PRIMARY KEY, cost real, tokens_input integer, tokens_output integer,
			tokens_reasoning integer, tokens_cache_read integer, tokens_cache_write integer, model text)`,
		`CREATE TABLE session_message (id text PRIMARY KEY, session_id text, type text, seq integer,
			time_created integer, time_updated integer, data text)`,
		`INSERT INTO session_v2 VALUES ('ses_oc', 0, 2000, 200, 0, 0, 0, '{"id":"sub","providerID":"opencode-go"}')`,
	} {
		if _, err := oc.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := oc.Exec(`INSERT INTO session_message VALUES ('a1', 'ses_oc', 'assistant', 1, ?, ?, ?)`,
		ended.Add(-time.Hour).UnixMilli(), ended.Add(-time.Hour).UnixMilli(),
		`{"time":{"completed":1},"model":{"id":"sub","providerID":"opencode-go"},"cost":0,"tokens":{"input":2000,"output":200,"reasoning":0,"cache":{"read":0,"write":0}}}`); err != nil {
		t.Fatal(err)
	}
	_ = oc.Close()

	agyPath := filepath.Join(dir, "agy.jsonl")
	if err := os.WriteFile(agyPath, []byte(
		`{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T09:01:00Z","model":"gemini-helium-high","input_tokens":1000,"cache_read_tokens":2000,"output_tokens":100}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T11:00:00Z","model":"gemini-helium-high","input_tokens":9000,"cache_read_tokens":0,"output_tokens":900}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	runs := []struct {
		id, kind, path, session string
		usage                   model.Usage
	}{
		{"run_codex", "codex", rollout, "c", model.Usage{Input: 1000, Output: 100, CacheRead: 600}},
		{"run_oc", "opencode", ocPath, "ses_oc", model.Usage{Input: 2000, Output: 200, Model: "opencode-go/sub"}},
		{"run_agy", "agy", agyPath, "a", model.Usage{Input: 1000, CacheRead: 2000, Output: 100}},
		{"run_paid", "opencode", ocPath, "ses_oc", model.Usage{Input: 5, Output: 5, CostUSD: 1.5, Model: "opencode-go/sub"}},
		{"run_unpriced", "opencode", ocPath, "ses_missing", model.Usage{Input: 5, Output: 5, Model: "acme/none"}},
	}
	for i, r := range runs {
		taskID := "tsk_" + strconv.Itoa(i)
		if err := st.CreateTask(ctx, model.Task{ID: taskID, Title: "t", Prompt: "p", RepoPath: dir, AgentKind: r.kind, Status: model.TaskReview}); err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		u := r.usage
		if err := st.CreateRun(ctx, model.Run{
			ID: r.id, TaskID: taskID, Attempt: 1, HerdrSession: "s", AgentKind: r.kind, AgentSessionID: r.session,
			TranscriptPath: r.path, Status: model.RunEnded, StartedAt: ended.Add(-2 * time.Hour), EndedAt: &ended, Usage: &u,
		}); err != nil {
			t.Fatalf("CreateRun %s: %v", r.id, err)
		}
	}

	var out bytes.Buffer
	if err := fixUsage(ctx, st, prices, filepath.Join(dir, "backups"), false, ended, &out); err != nil {
		t.Fatalf("fix: %v\n%s", err, out.String())
	}
	for _, want := range []string{
		`FIX   run_codex (task tsk_0, attempt 1)  cost $0.0000 -> $0.0021, model "" -> "gpt-x"`,
		`FIX   run_oc (task tsk_1, attempt 1)  cost $0.0000 -> $0.0024`,
		`FIX   run_agy (task tsk_2, attempt 1)  cost $0.0000 -> $0.0024, model "" -> "gemini-helium-high"`,
		`SKIP  run_unpriced (task tsk_4, attempt 1)  no list price for model "acme/none"`,
		"5 ended Codex, OpenCode and Antigravity CLI run(s): 3 to update, 1 already correct, 1 skipped",
		"rewrote the usage of 3 run(s)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output lacks %q:\n%s", want, out.String())
		}
	}
	got := func(id string) model.Usage {
		run, err := st.GetRun(ctx, id)
		if err != nil || run.Usage == nil {
			t.Fatalf("GetRun %s: %+v, %v", id, run, err)
		}
		return *run.Usage
	}
	// gpt-x as of the run's end: 400 input, 600 cached, 100 output.
	if u := got("run_codex"); u.Model != "gpt-x" || u.Input != 1000 || math.Abs(u.CostUSD-(400*2+600*0.5+100*10)/1e6) > 1e-12 {
		t.Fatalf("codex run = %+v", u)
	}
	if u := got("run_oc"); math.Abs(u.CostUSD-(2000*1+200*2)/1e6) > 1e-12 {
		t.Fatalf("opencode run = %+v", u)
	}
	if u := got("run_agy"); u.Model != "gemini-helium-high" || math.Abs(u.CostUSD-(1000*1.5+2000*0.075+100*7.5)/1e6) > 1e-12 {
		t.Fatalf("agy run = %+v", u)
	}
	if u := got("run_paid"); u.CostUSD != 1.5 {
		t.Fatalf("a reported cost changed: %+v", u)
	}
}
