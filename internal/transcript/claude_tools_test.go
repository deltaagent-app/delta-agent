package transcript

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The session of the Claude logs these tests write.
const claudeTestSession = "c1a0de00-1111-4222-8333-444455556666"

// claudeHookInput is a PreToolUse hook's input as Claude Code 2.1.346 gives
// it for an MCP call (captured), with agent the subagent that makes the
// call, if any.
func claudeHookInput(id, name, server, agent string) string {
	in := map[string]any{
		"session_id":      claudeTestSession,
		"transcript_path": "/home/dev/.claude/projects/-home-dev-sandbox/" + claudeTestSession + ".jsonl",
		"cwd":             "/home/dev/sandbox",
		"prompt_id":       "31945413-1434-496b-9eb3-81ba36e6cb2e",
		"permission_mode": "default",
		"hook_event_name": "PreToolUse",
		"tool_name":       name,
		"tool_input":      map[string]any{"x": "hi"},
		"tool_use_id":     id,
	}
	if server != "" {
		in["mcp_server"] = map[string]any{"name": server, "source": "dynamic"}
	}
	if agent != "" {
		in["agent_id"], in["agent_type"] = agent, "general-purpose"
	}
	raw, err := json.Marshal(in)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// claudeResultLine is a user record of a Claude log holding the tool_result of
// call id.
func claudeResultLine(id string) string {
	return `{"type":"user","isSidechain":false,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + id + `","content":"ok"}]}}`
}

// writeRecords writes each record to dir as the hook does, oldest first.
func writeRecords(t *testing.T, dir string, records ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	for i, r := range records {
		path := filepath.Join(dir, "call."+string(rune('a'+i))+"XXXXXXX"+ClaudeRecordExt)
		if err := os.WriteFile(path, []byte(r), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at.Add(time.Duration(i)*time.Second), at.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
}

func writeLog(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaudePendingTools(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(root, "projects", claudeTestSession+".jsonl")
	dir := filepath.Join(root, "calls")
	sub := filepath.Join(strings.TrimSuffix(log, ".jsonl"), "subagents", "agent-a22ceb23ce6d552c2.jsonl")
	writeRecords(t, dir,
		claudeHookInput("toolu_ended", "mcp__probe__echo", "probe", ""),
		claudeHookInput("toolu_main", "mcp__demo_dot__write_thing", "demo.dot", ""),
		claudeHookInput("toolu_sub", "mcp__demo_probe__read_thing", "demo_probe", "a22ceb23ce6d552c2"),
		claudeHookInput("toolu_sub_ended", "mcp__demo_probe__read_thing", "demo_probe", "a22ceb23ce6d552c2"),
		// A record without the server keeps the name whole.
		claudeHookInput("toolu_bare", "mcp__a__b__c", "", ""),
		// Another session's call, and a tool of no MCP server.
		strings.Replace(claudeHookInput("toolu_old", "mcp__probe__echo", "probe", ""), claudeTestSession, "other-session", 1),
		claudeHookInput("toolu_bash", "Bash", "", ""),
	)
	// A record still being written, without its ".json".
	if err := os.WriteFile(filepath.Join(dir, "call.partial"), []byte(`{"tool_name":`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeLog(t, log, claudeResultLine("toolu_ended"), `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_main","name":"mcp__demo_dot__write_thing"}]}}`)
	writeLog(t, sub, `{"type":"user","isSidechain":true,"message":{"content":[{"type":"tool_result","tool_use_id":"toolu_sub_ended","content":"ok"}]}}`)

	got, err := ClaudePendingTools(context.Background(), log, claudeTestSession, dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []PendingTool{
		{ID: "toolu_main", Name: "mcp__demo_dot__write_thing", Server: "demo.dot", Tool: "write_thing"},
		{ID: "toolu_sub", Name: "mcp__demo_probe__read_thing", Server: "demo_probe", Tool: "read_thing"},
		{ID: "toolu_bare", Name: "mcp__a__b__c"},
	}
	if !reflect.DeepEqual(got.Open, want) {
		t.Errorf("open = %+v\nwant %+v", got.Open, want)
	}
	// The ended calls, the other session's and the shell call's records.
	if len(got.Done) != 4 {
		t.Errorf("done = %v, want 4 records", got.Done)
	}

	// Without the subagent's log its call is still open.
	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}
	got, err = ClaudePendingTools(context.Background(), log, claudeTestSession, dir)
	if err != nil || len(got.Open) != 4 {
		t.Errorf("without the subagent's log = %+v, %v; want its two calls open", got.Open, err)
	}
	// Nor does a log not written yet close anything.
	got, err = ClaudePendingTools(context.Background(), filepath.Join(root, "none.jsonl"), claudeTestSession, dir)
	if err != nil || len(got.Open) != 5 {
		t.Errorf("without a log = %+v, %v; want every MCP call open", got.Open, err)
	}
}

// A record that cannot be read, or a subagent whose log cannot be named,
// may be the call on screen.
func TestClaudePendingToolsUnknown(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(root, claudeTestSession+".jsonl")
	writeLog(t, log, claudeResultLine("toolu_x"))
	for name, record := range map[string]string{
		"not JSON":           `{"tool_name":"mcp__probe__echo",`,
		"without its id":     `{"tool_name":"mcp__probe__echo","mcp_server":{"name":"probe"}}`,
		"an agent id a path": claudeHookInput("toolu_y", "mcp__probe__echo", "probe", "../../escape"),
		"too large":          `{"tool_name":"mcp__probe__echo","pad":"` + strings.Repeat("x", maxClaudeRecord) + `"}`,
	} {
		dir := filepath.Join(root, strings.ReplaceAll(name, " ", "-"))
		writeRecords(t, dir, record, claudeHookInput("toolu_z", "mcp__probe__echo", "probe", ""))
		got, err := ClaudePendingTools(context.Background(), log, claudeTestSession, dir)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(got.Open) != 2 || !got.Open[0].Unknown {
			t.Errorf("%s: open = %+v; want the record unknown", name, got.Open)
		}
	}
}

func TestClaudePendingToolsWithoutRecords(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(root, claudeTestSession+".jsonl")
	empty := filepath.Join(root, "calls")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"no folder": "", "a missing folder": filepath.Join(root, "missing"), "an empty folder": empty} {
		if _, err := ClaudePendingTools(context.Background(), log, claudeTestSession, dir); !errors.Is(err, ErrNoToolRecords) {
			t.Errorf("%s: err = %v, want ErrNoToolRecords", name, err)
		}
	}
	// Records of ended calls alone say the hook runs.
	writeRecords(t, empty, claudeHookInput("toolu_x", "mcp__probe__echo", "probe", ""))
	writeLog(t, log, claudeResultLine("toolu_x"))
	got, err := ClaudePendingTools(context.Background(), log, claudeTestSession, empty)
	if err != nil || len(got.Open) != 0 || len(got.Done) != 1 {
		t.Errorf("ended calls only = %+v, %v", got, err)
	}
}

func TestClaudeToolName(t *testing.T) {
	for _, c := range []struct{ server, tool, want string }{
		{"probe", "echo", "mcp__probe__echo"},
		{"demo.dot", "write_thing", "mcp__demo_dot__write_thing"},
		{"context7", "query-docs", "mcp__context7__query-docs"},
		{"probe", "", "mcp__probe__"},
	} {
		if got := ClaudeToolName(c.server, c.tool); got != c.want {
			t.Errorf("ClaudeToolName(%q, %q) = %q, want %q", c.server, c.tool, got, c.want)
		}
	}
	if c := claudeToolCall("x", "mcp__demo_dot__write_thing", "demo.dot"); c.Server != "demo.dot" || c.Tool != "write_thing" {
		t.Errorf("split = %+v", c)
	}
	// A name that is not the server's tool is left whole.
	if c := claudeToolCall("x", "mcp__other__write_thing", "demo.dot"); c.Server != "" || c.Tool != "" {
		t.Errorf("another server's name split as %+v", c)
	}
}
