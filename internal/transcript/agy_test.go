package transcript

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const agyFixtureBody = `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-19T10:35:43Z","content":"<USER_REQUEST>\nFix the flaky test.\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: 2026-12-19T11:35:43+01:00.\n</ADDITIONAL_METADATA>\n<USER_SETTINGS_CHANGE>\nThe user changed setting. No need to comment.\n</USER_SETTINGS_CHANGE>"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T10:35:43Z","model":"gemini-helium-xhigh","input_tokens":100,"cache_read_tokens":200,"output_tokens":20,"thinking":"Look at the retry.","content":"Looking now.","tool_calls":[{"name":"read_file","args":{"Path":"/repo/a.go"}},{"name":"search_web","args":{"query":"flaky"}}]}
{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-19T10:35:46Z","content":"package retry\n"}
{"step_index":3,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-19T10:35:48Z","content":"search results"}
{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T10:35:50Z","model":"gemini-helium-xhigh","input_tokens":50,"cache_read_tokens":300,"output_tokens":10,"content":"Done.","tool_calls":[{"name":"write_file","args":{}}]}
{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-12-19T10:35:51Z","model":"other","input_tokens":999,"output_tokens":999,"content":"ignored"}
`

func agyLogPath(home, session, name string) string {
	return filepath.Join(home, ".gemini", "antigravity-cli", "brain", session, ".system_generated", "logs", name)
}

func writeAgyTranscript(t *testing.T, home, session, name, body string) string {
	t.Helper()
	path := agyLogPath(home, session, name)
	writeFile(t, path, []byte(body))
	now := time.Now()
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDetectAgyLog(t *testing.T) {
	home := t.TempDir()
	const session = "6dc042e1-50d9-4136-98a1-659e8bdd8f67"
	full := writeAgyTranscript(t, home, session, "transcript_full.jsonl", agyFixtureBody)
	writeAgyTranscript(t, home, session, "transcript.jsonl", agyFixtureBody)

	got, err := DetectAgyLog(home, "/repo", session)
	if err != nil || got != full {
		t.Fatalf("DetectAgyLog = %q, %v; want %q", got, err, full)
	}

	// Without the full transcript the truncated one is used.
	other := "11111111-1111-4111-8111-111111111111"
	short := writeAgyTranscript(t, home, other, "transcript.jsonl", agyFixtureBody)
	if got, err := DetectAgyLog(home, "/repo", other); err != nil || got != short {
		t.Fatalf("DetectAgyLog fallback = %q, %v; want %q", got, err, short)
	}

	for _, id := range []string{"", "missing", "../escape", "a/b"} {
		if _, err := DetectAgyLog(home, "/repo", id); !errors.Is(err, ErrNoTranscript) {
			t.Errorf("DetectAgyLog(%q) error = %v, want ErrNoTranscript", id, err)
		}
	}
}

func TestAgyReadMapsMessagesAndPairsTools(t *testing.T) {
	home := t.TempDir()
	const session = "6dc042e1-50d9-4136-98a1-659e8bdd8f67"
	path := writeAgyTranscript(t, home, session, "transcript_full.jsonl", agyFixtureBody)

	src, err := (&agyAdapter{home: home}).Open(context.Background(), RunRef{
		AgentKind: AgentAgy, AgentSessionID: session, RepoPath: "/repo",
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	msgs, cur, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	want := []struct {
		role, kind, content, tool, key string
	}{
		{string(model.RoleUser), string(model.KindText), "Fix the flaky test.", "", "agy:0:user"},
		{string(model.RoleAssistant), string(model.KindThinking), "Look at the retry.", "", "agy:1:thinking"},
		{string(model.RoleAssistant), string(model.KindText), "Looking now.", "", "agy:1:text"},
		{string(model.RoleAssistant), string(model.KindToolUse), `{"Path":"/repo/a.go"}`, "read_file", "agy:1:tool_use:0"},
		{string(model.RoleAssistant), string(model.KindToolUse), `{"query":"flaky"}`, "search_web", "agy:1:tool_use:1"},
		{string(model.RoleTool), string(model.KindToolResult), "package retry\n", "read_file", "agy:2:tool_result"},
		{string(model.RoleTool), string(model.KindToolResult), "search results", "search_web", "agy:3:tool_result"},
		{string(model.RoleAssistant), string(model.KindText), "Done.", "", "agy:4:text"},
		{string(model.RoleAssistant), string(model.KindToolUse), "{}", "write_file", "agy:4:tool_use:0"},
	}
	if len(msgs) != len(want) {
		for i, m := range msgs {
			t.Logf("msg[%d] = %s/%s key=%s content=%q", i, m.Role, m.Kind, m.SourceKey, m.Content)
		}
		t.Fatalf("Read returned %d messages, want %d", len(msgs), len(want))
	}
	for i, w := range want {
		m := msgs[i]
		if string(m.Role) != w.role || string(m.Kind) != w.kind || m.Content != w.content ||
			m.ToolName != w.tool || m.SourceKey != w.key {
			t.Errorf("message %d = {%s %s tool=%q key=%q content=%q}, want %+v",
				i, m.Role, m.Kind, m.ToolName, m.SourceKey, m.Content, w)
		}
		if m.CreatedAt.IsZero() {
			t.Errorf("message %d has zero time", i)
		}
	}
	wantTime := time.Date(2026, 12, 19, 10, 35, 43, 0, time.UTC)
	if !msgs[0].CreatedAt.Equal(wantTime) {
		t.Errorf("user CreatedAt = %s, want %s", msgs[0].CreatedAt, wantTime)
	}
	if cur.Path != path || cur.Offset != int64(len(agyFixtureBody)) {
		t.Errorf("cursor = %+v, want path %q offset %d", cur, path, len(agyFixtureBody))
	}

	// Reading again from the returned cursor yields nothing new.
	if again, _, err := src.Read(context.Background(), cur); err != nil || len(again) != 0 {
		t.Fatalf("second Read = %d messages, %v; want none", len(again), err)
	}

	// A partial trailing record waits for its newline.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"step_index":6,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T10:36:00Z","model":"gemini-helium-xhigh","input_tokens":1,"output_tokens":2,"content":"partial`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	msgs, cur, err = src.Read(context.Background(), cur)
	if err != nil || len(msgs) != 0 || cur.Offset != int64(len(agyFixtureBody)) {
		t.Fatalf("partial Read = %d messages, cursor %+v, %v", len(msgs), cur, err)
	}
	f, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\"}\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	msgs, _, err = src.Read(context.Background(), cur)
	if err != nil || len(msgs) != 1 || msgs[0].SourceKey != "agy:6:text" || msgs[0].Content != "partial" {
		t.Fatalf("completed Read = %+v, %v", msgs, err)
	}
}

func TestAgyReadRotationResetsState(t *testing.T) {
	home := t.TempDir()
	const session = "6dc042e1-50d9-4136-98a1-659e8bdd8f67"
	path := writeAgyTranscript(t, home, session, "transcript_full.jsonl", agyFixtureBody)
	src := &agySource{path: path}
	_, cur, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatal(err)
	}

	// Shrink the transcript and start with a bare result: the old pending
	// tool call must not label it.
	smaller := `{"step_index":0,"type":"GENERIC","status":"DONE","created_at":"2026-12-19T11:00:00Z","content":"fresh"}` + "\n"
	writeFile(t, path, []byte(smaller))
	msgs, next, err := src.Read(context.Background(), cur)
	if err != nil {
		t.Fatalf("rotation Read: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Kind != model.KindStatus || msgs[0].Role != model.RoleSystem ||
		!strings.Contains(msgs[0].Content, "transcript rotated") || next.Offset != 0 {
		t.Fatalf("rotation Read = %+v, cursor %+v; want a rotation notice and offset 0", msgs, next)
	}
	msgs, _, err = src.Read(context.Background(), next)
	if err != nil || len(msgs) != 1 || msgs[0].ToolName != "" || msgs[0].Content != "fresh" {
		t.Fatalf("Read after rotation = %+v, %v; want unpaired fresh result", msgs, err)
	}
}

func TestAgyUsageAndContext(t *testing.T) {
	home := t.TempDir()
	const session = "6dc042e1-50d9-4136-98a1-659e8bdd8f67"
	writeAgyTranscript(t, home, session, "transcript_full.jsonl", agyFixtureBody)

	src, err := (&agyAdapter{home: home, prices: testPrices(t, `{
		"google": {"models": {"gemini-helium": {"cost": {"input": 1.5, "output": 7.5, "cache_read": 0.075}}}}
	}`)}).Open(context.Background(), RunRef{AgentKind: AgentAgy, AgentSessionID: session})
	if err != nil {
		t.Fatal(err)
	}
	usage, err := src.(UsageReader).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	wantCost := (150*1.5 + 500*0.075 + 30*7.5) / 1e6
	if usage.Input != 150 || usage.CacheRead != 500 || usage.Output != 30 ||
		usage.Model != "gemini-helium-xhigh" || usage.Reasoning != 0 || usage.CacheWrite != 0 {
		t.Fatalf("Usage = %+v", usage)
	}
	assertCost(t, "agy usage", usage.CostUSD, wantCost)
	if usage.Last.Prompt != 350 || !usage.Last.At.Equal(time.Date(2026, 12, 19, 10, 35, 50, 0, time.UTC)) {
		t.Errorf("Last = %+v, want prompt 350 at 10:35:50Z", usage.Last)
	}
	wantContext := model.RunContext{Calls: 2, StartTokens: 300, StartCachedTokens: 200, PeakTokens: 350}
	if usage.Context == nil || !usage.Context.Equal(wantContext) {
		t.Fatalf("Context = %+v, want %+v", usage.Context, wantContext)
	}
}

func TestAgyLogUsageBounds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	line := func(step int, at string, input, cached, output int64) string {
		return `{"step_index":` + itoa(step) + `,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + at +
			`","model":"gemini-helium-xhigh","input_tokens":` + itoa64(input) + `,"cache_read_tokens":` + itoa64(cached) +
			`,"output_tokens":` + itoa64(output) + `}` + "\n"
	}
	writeFile(t, path, []byte(
		line(0, "2026-12-19T10:00:00Z", 100, 0, 10)+
			line(1, "2026-12-19T11:00:00Z", 50, 200, 20)+
			line(2, "2026-12-19T12:00:00Z", 25, 300, 30),
	))
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	since := t0.Add(30 * time.Minute)
	until := t0.Add(90 * time.Minute)

	prices := testPrices(t, `{
		"google": {"models": {"gemini-helium": {"cost": {"input": 1.5, "output": 7.5, "cache_read": 0.075}}}}
	}`)
	u, err := AgyLogUsage(context.Background(), path, since, until, prices)
	if err != nil {
		t.Fatal(err)
	}
	wantBoundCost := (150*1.5 + 200*0.075 + 30*7.5) / 1e6
	if u.Input != 150 || u.CacheRead != 200 || u.Output != 30 || u.Context == nil ||
		u.Context.Calls != 1 || u.Context.StartTokens != 250 || u.Context.StartCachedTokens != 200 {
		t.Fatalf("AgyLogUsage = %+v context=%+v", u, u.Context)
	}
	assertCost(t, "bounded agy usage", u.CostUSD, wantBoundCost)
	if u.Last.Prompt != 250 || !u.Last.At.Equal(t0.Add(time.Hour)) {
		t.Fatalf("AgyLogUsage Last = %+v", u.Last)
	}

	// A recovered live source reports session totals but limits context to
	// the ended run.
	home := t.TempDir()
	const session = "6dc042e1-50d9-4136-98a1-659e8bdd8f67"
	homePath := agyLogPath(home, session, "transcript_full.jsonl")
	writeFile(t, homePath, []byte(
		line(0, "2026-12-19T10:00:00Z", 100, 0, 10)+
			line(1, "2026-12-19T11:00:00Z", 50, 200, 20)+
			line(2, "2026-12-19T12:00:00Z", 25, 300, 30),
	))
	cutoff := t0.Add(90 * time.Minute)
	src, err := (&agyAdapter{home: home, prices: prices}).Open(context.Background(), RunRef{
		AgentKind: AgentAgy, AgentSessionID: session, Since: since, ContextUntil: &cutoff,
	})
	if err != nil {
		t.Fatal(err)
	}
	u, err = src.(UsageReader).Usage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if u.Input != 175 || u.CacheRead != 500 || u.Output != 60 {
		t.Fatalf("source Usage totals = %+v", u)
	}
	assertCost(t, "recovered agy session cost", u.CostUSD, (175*1.5+500*0.075+60*7.5)/1e6)
	if u.Context == nil || u.Context.Calls != 1 || u.Context.StartTokens != 250 {
		t.Fatalf("source Usage context = %+v, want only the 11:00 call", u.Context)
	}
	if u.Last.Prompt != 325 || !u.Last.At.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("source Usage Last = %+v", u.Last)
	}
}

func TestAgyPriceAndCostFeatures(t *testing.T) {
	prices := testPrices(t, `{
		"google": {"models": {
			"gemini-helium": {"cost": {"input": 1.5, "output": 7.5, "cache_read": 0.075}},
			"gemini-3.1-pro-preview": {"cost": {"input": 2, "output": 12, "cache_read": 0.2, "tiers": [{"input": 4, "output": 18, "cache_read": 0.4, "tier": {"type": "context", "size": 200000}}]}}
		}},
		"anthropic": {"models": {
			"claude-opus-5-5": {"cost": {"input": 4, "output": 20, "cache_read": 0.2}}
		}},
		"openai": {"models": {
			"gpt-oss-120b": {"cost": {"input": 0.5, "output": 2, "cache_read": 0.1}}
		}}
	}`)

	for _, tc := range []struct {
		model string
		want  bool
		in    float64
	}{
		{"gemini-helium", true, 1.5},
		{"gemini-helium-high", true, 1.5},
		{"Gemini-Helium-XHigh", true, 1.5},
		{"gemini-helium-none", true, 1.5},
		{"gemini-helium-max", true, 1.5},
		{"google/gemini-helium", true, 1.5},
		{"claude-opus-5-5-high", true, 4},
		{"claude-opus-5-5", true, 4},
		{"gpt-oss-120b-medium", true, 0.5},
		{"unknown-model-high", false, 0},
		{"", false, 0},
	} {
		p, ok := AgyPrice(prices, tc.model)
		if ok != tc.want || (ok && p.Input != tc.in) {
			t.Errorf("AgyPrice(%q) = %+v, %v; want ok=%v input=%v", tc.model, p, ok, tc.want, tc.in)
		}
	}

	// Verify per-call pricing across a model switch, long-context tier,
	// missing model inheriting prior model, unknown model, and rotation reset.
	path := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	body := `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T10:00:00Z","model":"gemini-helium-high","input_tokens":1000,"cache_read_tokens":2000,"output_tokens":100}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T10:01:00Z","input_tokens":500,"cache_read_tokens":0,"output_tokens":50}` + "\n" +
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T10:02:00Z","model":"claude-opus-5-5-max","input_tokens":1000,"cache_read_tokens":1000,"output_tokens":200}` + "\n" +
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T10:03:00Z","model":"gemini-3.1-pro-preview","input_tokens":210000,"cache_read_tokens":10000,"output_tokens":100}` + "\n" +
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T10:04:00Z","model":"unknown-model-high","input_tokens":500,"cache_read_tokens":0,"output_tokens":50}` + "\n"
	writeFile(t, path, []byte(body))

	src := &agySource{path: path, tally: agyUsageTally{prices: prices}}
	u, err := src.Usage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := (1500*1.5 + 2000*0.075 + 150*7.5 +
		1000*4 + 1000*0.2 + 200*20 +
		210000*4 + 10000*0.4 + 100*18) / 1e6
	if math.Abs(u.CostUSD-want) > 1e-12 {
		t.Fatalf("cost = %.12f, want %.12f", u.CostUSD, want)
	}

	// Rotation keeps the price catalog and recounts from the start.
	smaller := `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-19T11:00:00Z","model":"gemini-helium-low","input_tokens":1000,"cache_read_tokens":0,"output_tokens":100}` + "\n"
	writeFile(t, path, []byte(smaller))
	u, err = src.Usage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	assertCost(t, "after rotation", u.CostUSD, (1000*1.5+100*7.5)/1e6)
}

func itoa(n int) string     { return strings.TrimSpace(jsonNumber(n)) }
func itoa64(n int64) string { return strings.TrimSpace(jsonNumber(n)) }

func jsonNumber(n any) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestAgyUserTextUnwrapsEnvelope(t *testing.T) {
	cases := map[string]string{
		"<USER_REQUEST>\nhello\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\ntime</ADDITIONAL_METADATA>": "hello",
		"plain question\n<USER_SETTINGS_CHANGE>\nchanged\n</USER_SETTINGS_CHANGE>":                  "plain question",
		"  <USER_REQUEST>\nkept\n</USER_REQUEST>  ":                                                 "kept",
		"no tags": "no tags",
	}
	for input, want := range cases {
		if got := agyUserText(input); got != want {
			t.Errorf("agyUserText(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestFindAgySessionByPromptUsesWorkspaceSources(t *testing.T) {
	home := t.TempDir()
	base, err := AgyDir(home)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	const (
		repo   = "/home/user/dev/demo"
		other  = "/home/user/dev/other"
		sessHi = "11111111-1111-4111-8111-111111111111"
	)
	writeConv := func(session, prompt string, at time.Time) string {
		body := `{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"` + at.Format(time.RFC3339) +
			`","content":"<USER_REQUEST>\n` + prompt + `\n</USER_REQUEST>"}` + "\n"
		path := agyLogPath(home, session, "transcript_full.jsonl")
		writeFile(t, path, []byte(body))
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		return path
	}

	// Workspace comes from history.
	hiPrompt := "fix the flaky test in history"
	hiPath := writeConv(sessHi, hiPrompt, t0.Add(20*time.Second)) // within 30s skew
	history := `{"display":"` + hiPrompt + `","timestamp":1797675526375,"workspace":"` + repo + `","conversationId":"` + sessHi + `"}` + "\n"
	writeFile(t, filepath.Join(base, "history.jsonl"), []byte(history))
	gotSession, gotPath, err := FindAgySessionByPrompt(home, repo, "fix the flaky test in history", t0, t0.Add(time.Hour))
	if err != nil || gotSession != sessHi || gotPath != hiPath {
		t.Fatalf("history discovery = %q %q %v; want %q %q", gotSession, gotPath, err, sessHi, hiPath)
	}

	// History names another workspace: the same prompt is not this checkout's.
	otherSession := "22222222-2222-4222-8222-222222222222"
	otherPrompt := "other workspace task"
	writeConv(otherSession, otherPrompt, t0.Add(time.Minute))
	writeFile(t, filepath.Join(base, "history.jsonl"), []byte(
		history+`{"display":"`+otherPrompt+`","workspace":"`+other+`","conversationId":"`+otherSession+`"}`+"\n",
	))
	if _, _, err := FindAgySessionByPrompt(home, repo, otherPrompt, t0, t0.Add(time.Hour)); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("other workspace error = %v, want ErrNoTranscript", err)
	}

	// Workspace comes from cached metadata.
	metaSession := "33333333-3333-4333-8333-333333333333"
	metaPrompt := "metadata workspace task"
	writeConv(metaSession, metaPrompt, t0.Add(2*time.Minute))
	meta := map[string]any{"conversations": map[string]any{
		metaSession: map[string]any{"summary": map[string]any{"WorkspaceURIs": []string{"file://" + repo}}},
	}}
	metaRaw, _ := json.Marshal(meta)
	writeFile(t, filepath.Join(base, "cache", "conversation_metadata.json"), metaRaw)
	if got, _, err := FindAgySessionByPrompt(home, repo, metaPrompt, t0, t0.Add(time.Hour)); err != nil || got != metaSession {
		t.Fatalf("metadata discovery = %q %v; want %q", got, err, metaSession)
	}

	// Workspace comes from conversation_summaries.db.
	dbSession := "44444444-4444-4444-8444-444444444444"
	dbPrompt := "database workspace task"
	writeConv(dbSession, dbPrompt, t0.Add(3*time.Minute))
	db, err := sql.Open("sqlite", filepath.Join(base, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE conversation_summaries (conversation_id text, workspace_uris text)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?)`, dbSession, `["file://`+repo+`"]`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if got, _, err := FindAgySessionByPrompt(home, repo, dbPrompt, t0, t0.Add(time.Hour)); err != nil || got != dbSession {
		t.Fatalf("database discovery = %q %v; want %q", got, err, dbSession)
	}

	// Workspace comes from last_conversations.json.
	lastSession := "55555555-5555-4555-8555-555555555555"
	lastPrompt := "last conversations task"
	writeConv(lastSession, lastPrompt, t0.Add(4*time.Minute))
	lastRaw, _ := json.Marshal(map[string]string{repo: lastSession})
	writeFile(t, filepath.Join(base, "cache", "last_conversations.json"), lastRaw)
	if got, _, err := FindAgySessionByPrompt(home, repo, lastPrompt, t0, t0.Add(time.Hour)); err != nil || got != lastSession {
		t.Fatalf("last_conversations discovery = %q %v; want %q", got, err, lastSession)
	}

	// A conversation with no workspace metadata is accepted.
	unknownSession := "66666666-6666-4666-8666-666666666666"
	unknownPrompt := "unknown workspace task"
	writeConv(unknownSession, unknownPrompt, t0.Add(5*time.Minute))
	if got, _, err := FindAgySessionByPrompt(home, repo, unknownPrompt, t0, t0.Add(time.Hour)); err != nil || got != unknownSession {
		t.Fatalf("unknown workspace discovery = %q %v; want %q", got, err, unknownSession)
	}

	// Earliest matching conversation after from wins over later retries.
	retryPrompt := "retry same brief"
	firstSession := "77777777-7777-4777-8777-777777777777"
	secondSession := "88888888-8888-4888-8888-888888888888"
	firstPath := writeConv(firstSession, retryPrompt, t0.Add(6*time.Minute))
	writeConv(secondSession, retryPrompt, t0.Add(7*time.Minute))
	if got, gotPath, err := FindAgySessionByPrompt(home, repo, retryPrompt, t0, t0.Add(time.Hour)); err != nil || got != firstSession || gotPath != firstPath {
		t.Fatalf("retry discovery = %q %q %v; want earliest %q", got, gotPath, err, firstSession)
	}

	// A conversation older than from (past the skew) is ignored.
	oldSession := "99999999-9999-4999-8999-999999999999"
	oldPrompt := "old attempt"
	writeConv(oldSession, oldPrompt, t0.Add(-time.Hour))
	if _, _, err := FindAgySessionByPrompt(home, repo, oldPrompt, t0, t0.Add(time.Hour)); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("old attempt error = %v, want ErrNoTranscript", err)
	}
}
