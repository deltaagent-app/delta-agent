package transcript

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// openCallIDs lists the open calls of a log, a question marked with "?".
func openCallIDs(t *testing.T, kind, path, session string) string {
	t.Helper()
	calls, err := OpenCalls(t.Context(), kind, path, session)
	if err != nil {
		t.Fatalf("OpenCalls(%s): %v", kind, err)
	}
	ids := make([]string, 0, len(calls))
	for _, c := range calls {
		id := c.ID
		if c.Question {
			id += "?"
		}
		ids = append(ids, id)
	}
	return strings.Join(ids, " ")
}

func TestOpenCallsClaude(t *testing.T) {
	at := func(id string) map[string]any { return map[string]any{"timestamp": "2026-12-01T10:00:00Z", "uuid": id} }
	use := func(message, id, name string) string {
		return jsonLine(map[string]any{"type": "assistant", "timestamp": "2026-12-01T10:00:00Z", "message": map[string]any{
			"id": message, "role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{}}},
		}})
	}
	result := func(id string) string { return claudeLine("user", []any{claudeResult(id)}, at("r"+id)) }
	ask := use("msg_1", "q1", "AskUserQuestion")
	for name, c := range map[string]struct {
		lines []string
		want  string
	}{
		"a question":           {[]string{ask}, "q1?"},
		"a plan":               {[]string{use("msg_1", "p1", "ExitPlanMode")}, "p1?"},
		"answered":             {[]string{ask, result("q1")}, ""},
		"another call":         {[]string{use("msg_1", "b1", "Bash")}, "b1"},
		"calls of one reply":   {[]string{use("msg_1", "b1", "Bash"), ask, result("b1")}, "q1?"},
		"a later reply":        {[]string{ask, use("msg_2", "b1", "Bash")}, "b1"},
		"the person wrote":     {[]string{ask, claudeLine("user", "never mind", at("u"))}, ""},
		"the person was cited": {[]string{ask, claudeLine("user", "a notice", map[string]any{"isMeta": true})}, "q1?"},
		"interrupted":          {[]string{ask, claudeLine("user", []any{map[string]any{"type": "text", "text": "[Request interrupted by user]"}}, at("i"))}, ""},
		"a subagent's":         {[]string{claudeLine("assistant", []any{claudeBash("s1", "ls")}, map[string]any{"isSidechain": true})}, ""},
		"a broken line":        {[]string{ask, `{"type":"user","mess`}, "q1?"},
	} {
		if got := openCallIDs(t, AgentClaude, pendingLog(t, "", c.lines...), ""); got != c.want {
			t.Errorf("%s: open = %q, want %q", name, got, c.want)
		}
	}
	calls, _ := OpenCalls(t.Context(), AgentClaude, pendingLog(t, "", ask), "")
	if want := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC); len(calls) != 1 || !calls[0].At.Equal(want) {
		t.Errorf("calls = %+v, want one at %s", calls, want)
	}
}

func TestOpenCallsCodex(t *testing.T) {
	call := func(id, name, args string) string {
		return codexItem(map[string]any{"type": "function_call", "name": name, "call_id": id, "arguments": args})
	}
	script := codexItem(map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": "x1", "input": "1"})
	output := func(typ, id, text string) string {
		return codexItem(map[string]any{"type": typ, "call_id": id, "output": text})
	}
	event := func(typ string) string {
		return jsonLine(map[string]any{"type": "event_msg", "payload": map[string]any{"type": typ}})
	}
	const running = "Script running with cell ID 4\nWall time 1.0 seconds\nOutput:\n"
	ask := call("q1", "request_user_input", `{"questions":[]}`)
	for name, c := range map[string]struct {
		lines []string
		want  string
	}{
		"a question":     {[]string{ask}, "q1?"},
		"answered":       {[]string{ask, output("function_call_output", "q1", `{"answers":{}}`)}, ""},
		"interrupted":    {[]string{ask, event("turn_aborted")}, ""},
		"the turn ended": {[]string{ask, event("task_complete")}, ""},
		"the next turn":  {[]string{ask, event("task_started"), call("c1", "exec_command", "{}")}, "c1"},
		"asked without a wait": {[]string{
			call("a1", "request_user_input_async", `{"questions":[{"title":"Which?"}]}`),
			output("function_call_output", "a1", `{"accepted":true}`),
		}, ""},
		"a script that yielded": {[]string{script, output("custom_tool_call_output", "x1", running)}, "x1"},
		"a script still polled": {[]string{
			script, output("custom_tool_call_output", "x1", running),
			call("w1", "wait", `{"cell_id":"4"}`), output("function_call_output", "w1", running),
		}, "x1"},
		"a script that ended": {[]string{
			script, output("custom_tool_call_output", "x1", running),
			call("w1", "wait", `{"cell_id":"4"}`), output("function_call_output", "w1", "Script completed\nOutput:\n"),
		}, ""},
	} {
		if got := openCallIDs(t, AgentCodex, pendingLog(t, "", c.lines...), ""); got != c.want {
			t.Errorf("%s: open = %q, want %q", name, got, c.want)
		}
	}
}

func TestOpenCallsAntigravity(t *testing.T) {
	record := func(step int, typ string, calls ...string) string {
		rec := map[string]any{"step_index": step, "type": typ, "created_at": "2026-12-01T10:00:00Z"}
		var list []any
		for _, name := range calls {
			list = append(list, map[string]any{"name": name, "args": map[string]any{}})
		}
		if list != nil {
			rec["tool_calls"] = list
		}
		return jsonLine(rec)
	}
	ask := record(2, "PLANNER_RESPONSE", "ask_question")
	for name, c := range map[string]struct {
		lines []string
		want  string
	}{
		"a question":       {[]string{record(1, "USER_INPUT"), ask}, "step 2.0?"},
		"answered":         {[]string{ask, record(3, "GENERIC")}, ""},
		"the second call":  {[]string{record(2, "PLANNER_RESPONSE", "run_command", "ask_question"), record(3, "GENERIC"), record(3, "GENERIC")}, "step 2.1?"},
		"the next reply":   {[]string{ask, record(4, "PLANNER_RESPONSE")}, ""},
		"the person wrote": {[]string{ask, record(4, "USER_INPUT")}, ""},
	} {
		if got := openCallIDs(t, AgentAgy, pendingLog(t, "", c.lines...), ""); got != c.want {
			t.Errorf("%s: open = %q, want %q", name, got, c.want)
		}
	}
}

func TestOpenCallsOpenCode(t *testing.T) {
	home := t.TempDir()
	db := installOpenCodeV2Fixture(t, home, "/repo", time.UnixMilli(1_000_000))
	path := openCodeDBPath(home)
	if got := openCallIDs(t, AgentOpenCode, path, openCodeV2Session); got != "" {
		t.Errorf("open before the turn = %q", got)
	}
	set := func(status string) {
		mustExec(t, db, `INSERT OR REPLACE INTO session_message VALUES ('msg_q', ?, 'assistant', 20, 1, 1, ?)`, openCodeV2Session,
			`{"time":{"created":1},"content":[{"type":"text","text":"One thing first."},
			{"type":"tool","id":"call_q","name":"question","state":{"status":"`+status+`","input":{"questions":[]}}}]}`)
	}
	set("running")
	if got := openCallIDs(t, AgentOpenCode, path, openCodeV2Session); got != "call_q?" {
		t.Errorf("open while it asks = %q", got)
	}
	set("completed")
	if got := openCallIDs(t, AgentOpenCode, path, openCodeV2Session); got != "" {
		t.Errorf("open once answered = %q", got)
	}
}

func TestOpenCallsWithoutALog(t *testing.T) {
	for _, path := range []string{"", filepath.Join(t.TempDir(), "none.jsonl")} {
		if _, err := OpenCalls(t.Context(), AgentClaude, path, ""); !errors.Is(err, ErrNoTranscript) {
			t.Errorf("path %q: err = %v, want ErrNoTranscript", path, err)
		}
	}
	if _, err := OpenCalls(t.Context(), "other", "x", ""); !errors.Is(err, ErrUnsupportedAgent) {
		t.Errorf("err = %v, want ErrUnsupportedAgent", err)
	}
}

// Codex's message in the middle of a turn is part of its reply; its question
// without a wait stays a call the web shows as a question, and what Codex
// answers itself with ("accepted") is noise.
func TestCodexMidTurnMessages(t *testing.T) {
	item := func(payload map[string]any) []byte { return []byte(codexItem(payload)) }
	read := func(line []byte) string {
		var out []string
		for _, m := range parseCodexLine(line, time.Now(), 0) {
			out = append(out, string(m.Role)+" "+string(m.Kind)+" "+m.ToolName+" "+m.Content)
		}
		return strings.Join(out, "\n")
	}
	if got := read(item(map[string]any{"type": "function_call", "name": "send_message_to_user_async", "call_id": "m1", "arguments": `{"message":" Halfway there. "}`})); got != "assistant text  Halfway there." {
		t.Errorf("message = %q", got)
	}
	if got := read(item(map[string]any{"type": "function_call", "name": "send_message_to_user_async", "call_id": "m2", "arguments": `{}`})); !strings.HasPrefix(got, "tool tool_use send_message_to_user_async ") {
		t.Errorf("a message without text = %q", got)
	}
	if got := read(item(map[string]any{"type": "function_call", "name": "request_user_input_async", "call_id": "q1", "arguments": `{"questions":[{"title":"Which?"}]}`})); !strings.HasPrefix(got, "tool tool_use request_user_input_async ") || !strings.Contains(got, `"title": "Which?"`) {
		t.Errorf("question = %q", got)
	}
	if got := read(item(map[string]any{"type": "function_call_output", "call_id": "q1", "output": `{"accepted":true}`})); got != "" {
		t.Errorf("accepted = %q, want nothing", got)
	}
}
