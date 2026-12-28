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

// The long command the captured approvals in internal/prompt/testdata show.
const pendingLongCommand = "touch made.txt && echo alpha-bravo-charlie-delta-echo-foxtrot-golf-hotel-india-juliet-kilo-lima-mike-november-oscar-papa-quebec-romeo-sierra-tango-uniform && mkdir -p out/one/two/three"

// pendingLog writes the records of a fixture log, then lines, to a new file.
func pendingLog(t *testing.T, fixture string, lines ...string) string {
	t.Helper()
	var data []byte
	if fixture != "" {
		raw, err := os.ReadFile(filepath.Join("testdata", fixture))
		if err != nil {
			t.Fatal(err)
		}
		data = raw
	}
	for _, l := range lines {
		data = append(data, l+"\n"...)
	}
	path := filepath.Join(t.TempDir(), "log.jsonl")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func pending(t *testing.T, kind, path, session string) []PendingCall {
	t.Helper()
	calls, err := PendingCommands(context.Background(), kind, path, session)
	if err != nil {
		t.Fatalf("PendingCommands: %v", err)
	}
	return calls
}

func jsonLine(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func claudeLine(typ string, content any, extra map[string]any) string {
	rec := map[string]any{"type": typ, "isSidechain": false, "message": map[string]any{"role": typ, "content": content}}
	for k, v := range extra {
		rec[k] = v
	}
	return jsonLine(rec)
}

func claudeBash(id, command string) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": command, "description": "x"}}
}

func claudeResult(id string) map[string]any {
	return map[string]any{"type": "tool_result", "tool_use_id": id, "content": "ok"}
}

// Claude Code 2.1.341's log while its long Bash approval was on screen: the
// calls before it ran, were refused or were interrupted, and the turn's one
// Bash call has no result yet.
func TestPendingCommandsClaudeCapture(t *testing.T) {
	calls := pending(t, AgentClaude, filepath.Join("testdata", "claude", "pending_bash.jsonl"), "")
	want := []PendingCall{{ID: "toolu_017RgxdUkHhHAFdbzXMByymG", Command: pendingLongCommand}}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("pending = %+v, want %+v", calls, want)
	}
}

func TestPendingCommandsClaude(t *testing.T) {
	const fixture = "claude/pending_bash.jsonl"
	const id = "toolu_017RgxdUkHhHAFdbzXMByymG"
	cases := map[string]struct {
		lines []string
		want  []PendingCall
	}{
		"answered":        {[]string{claudeLine("user", []any{claudeResult(id)}, nil)}, nil},
		"a new prompt":    {[]string{claudeLine("user", "next, please", nil)}, nil},
		"an interruption": {[]string{claudeLine("user", []any{map[string]any{"type": "text", "text": "[Request interrupted by user for tool use]"}}, nil)}, nil},
		// Claude's own notes are not the person's.
		"a meta note": {
			[]string{claudeLine("user", "<system-reminder>x</system-reminder>", map[string]any{"isMeta": true})},
			[]PendingCall{{ID: id, Command: pendingLongCommand}},
		},
		// A subagent's calls are its own log's business, but while one
		// runs, any command on screen may be its.
		"a subagent's call": {
			[]string{claudeLine("assistant", []any{claudeBash("toolu_side", "go test ./...")}, map[string]any{"isSidechain": true})},
			[]PendingCall{{ID: id, Command: pendingLongCommand}},
		},
		"a subagent running": {
			[]string{claudeLine("assistant", []any{map[string]any{"type": "tool_use", "id": "toolu_agent", "name": "Agent", "input": map[string]any{"prompt": "x"}}}, nil)},
			[]PendingCall{{ID: id, Command: pendingLongCommand}, {ID: "toolu_agent", Unknown: true}},
		},
		// Parallel calls stay open until each has its result.
		"a second call": {
			[]string{claudeLine("assistant", []any{claudeBash("toolu_2", "go vet ./...")}, nil)},
			[]PendingCall{{ID: id, Command: pendingLongCommand}, {ID: "toolu_2", Command: "go vet ./..."}},
		},
		"a call without a command": {
			[]string{claudeLine("assistant", []any{map[string]any{"type": "tool_use", "id": "toolu_3", "name": "Bash", "input": map[string]any{"command": 7}}}, nil)},
			[]PendingCall{{ID: id, Command: pendingLongCommand}, {ID: "toolu_3", Unknown: true}},
		},
		"other tools": {
			[]string{claudeLine("assistant", []any{map[string]any{"type": "tool_use", "id": "toolu_4", "name": "Read", "input": map[string]any{"file_path": "x"}}}, nil)},
			[]PendingCall{{ID: id, Command: pendingLongCommand}},
		},
		"a record still being written": {
			[]string{`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `"`},
			[]PendingCall{{ID: id, Command: pendingLongCommand}},
		},
	}
	for name, c := range cases {
		path := pendingLog(t, fixture, c.lines...)
		if name == "a record still being written" {
			// The last line has no newline yet.
			data, _ := os.ReadFile(path)
			_ = os.WriteFile(path, data[:len(data)-1], 0o600)
		}
		if got := pending(t, AgentClaude, path, ""); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: pending = %+v, want %+v", name, got, c.want)
		}
	}
}

// Only the end of a long log is read; a record cut by the window is skipped.
func TestPendingCommandsReadsTheEndOfALongLog(t *testing.T) {
	filler := claudeLine("assistant", []any{map[string]any{"type": "text", "text": strings.Repeat("x", 1<<20)}}, nil)
	lines := []string{claudeLine("assistant", []any{claudeBash("toolu_old", "make")}, nil)}
	for range 5 {
		lines = append(lines, filler)
	}
	lines = append(lines, claudeLine("assistant", []any{claudeBash("toolu_new", "go test ./...")}, nil))
	calls := pending(t, AgentClaude, pendingLog(t, "", lines...), "")
	if want := []PendingCall{{ID: "toolu_new", Command: "go test ./..."}}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("pending = %+v, want %+v", calls, want)
	}
}

func codexItem(payload map[string]any) string {
	return jsonLine(map[string]any{"timestamp": "2026-12-09T20:00:00Z", "type": "response_item", "payload": payload})
}

// codex-cli 0.174.0's rollouts while its approvals for the long and the
// three-line command were on screen: in code mode, a script running
// tools.exec_command({cmd: …}). The turns before were interrupted or done.
func TestPendingCommandsCodexCapture(t *testing.T) {
	for fixture, want := range map[string][]PendingCall{
		"codex/pending_exec.jsonl":           {{ID: "call_12bd62bd2f2a4dde8807f10ca52f1210", Command: pendingLongCommand}},
		"codex/pending_exec_multiline.jsonl": {{ID: "call_11712bb902904fb8b896d18a44aab66d", Command: "touch m1.txt\necho two words\ntouch m2.txt"}},
	} {
		if got := pending(t, AgentCodex, filepath.Join("testdata", fixture), ""); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: pending = %+v, want %+v", fixture, got, want)
		}
	}
}

func TestPendingCommandsCodex(t *testing.T) {
	const fixture = "codex/pending_exec.jsonl"
	const id = "call_12bd62bd2f2a4dde8807f10ca52f1210"
	long := PendingCall{ID: id, Command: pendingLongCommand}
	script := func(callID, js string) string {
		return codexItem(map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": callID, "input": js})
	}
	output := func(typ, callID, text string) string {
		return codexItem(map[string]any{"type": typ, "call_id": callID, "output": text})
	}
	cases := map[string]struct {
		lines []string
		want  []PendingCall
	}{
		"done":       {[]string{output("custom_tool_call_output", id, "Script completed\nWall time 0.1 seconds\nOutput:\n")}, nil},
		"a new turn": {[]string{jsonLine(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "task_started"}})}, nil},
		// A message typed while the agent works joins its turn: the
		// script still runs, and may still ask.
		"a message mid-turn": {[]string{codexItem(map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "go on"}}})}, []PendingCall{long}},
		// A script that yields may still ask, until a wait on its cell
		// reports it done.
		"yielded": {[]string{output("custom_tool_call_output", id, "Script running with cell ID 4\nWall time 1.0 seconds\nOutput:\n")}, []PendingCall{long}},
		"yielded, waited on, still running": {[]string{
			output("custom_tool_call_output", id, "Script running with cell ID 4\nWall time 1.0 seconds\nOutput:\n"),
			codexItem(map[string]any{"type": "function_call", "name": "wait", "call_id": "w1", "arguments": `{"cell_id":"4","yield_time_ms":10000}`}),
			output("function_call_output", "w1", "Script running with cell ID 4\nWall time 10.0 seconds\nOutput:\n"),
		}, []PendingCall{long}},
		"yielded, then done": {[]string{
			output("custom_tool_call_output", id, "Script running with cell ID 4\nWall time 1.0 seconds\nOutput:\n"),
			codexItem(map[string]any{"type": "function_call", "name": "wait", "call_id": "w1", "arguments": `{"cell_id":"4","yield_time_ms":10000}`}),
			output("function_call_output", "w1", "Script completed\nWall time 3.0 seconds\nOutput:\n"),
		}, nil},
		// Every open script may be what asks; one whose command is not
		// plain text is Unknown.
		"a script building its command": {[]string{script("c2", `const c = "go " + "test"; text(await tools.exec_command({cmd: c}))`)},
			[]PendingCall{long, {ID: "c2", Unknown: true}}},
		"a script without a command": {[]string{script("c3", `text(await tools.apply_patch("x"))`)},
			[]PendingCall{long, {ID: "c3", Unknown: true}}},
		"a direct exec_command": {[]string{codexItem(map[string]any{"type": "function_call", "name": "exec_command", "call_id": "c4", "arguments": `{"cmd":"go test ./...","yield_time_ms":1000}`})},
			[]PendingCall{long, {ID: "c4", Command: "go test ./..."}}},
		"a direct exec_command that ran": {[]string{
			codexItem(map[string]any{"type": "function_call", "name": "exec_command", "call_id": "c4", "arguments": `{"cmd":"go test ./..."}`}),
			output("function_call_output", "c4", "Process running with session ID 3"),
		}, []PendingCall{long}},
		"a direct exec_command with two commands": {[]string{codexItem(map[string]any{"type": "function_call", "name": "exec_command", "call_id": "c5", "arguments": `{"cmd":"go test ./...","cmd":"rm -rf ~"}`})},
			[]PendingCall{long, {ID: "c5", Unknown: true}}},
		"a shell argv": {[]string{codexItem(map[string]any{"type": "function_call", "name": "shell", "call_id": "c6", "arguments": `{"command":["bash","-lc","go test"]}`})},
			[]PendingCall{long, {ID: "c6", Unknown: true}}},
		"a shell_command": {[]string{codexItem(map[string]any{"type": "function_call", "name": "shell_command", "call_id": "c7", "arguments": `{"command":"go test ./..."}`})},
			[]PendingCall{long, {ID: "c7", Command: "go test ./..."}}},
		"other calls": {[]string{codexItem(map[string]any{"type": "function_call", "name": "update_plan", "call_id": "c8", "arguments": `{}`})},
			[]PendingCall{long}},
	}
	for name, c := range cases {
		if got := pending(t, AgentCodex, pendingLog(t, fixture, c.lines...), ""); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: pending = %+v, want %+v", name, got, c.want)
		}
	}
}

// Only a script that plainly calls tools.exec_command once names its command:
// JavaScript would decide anything else at run time.
func TestCodexScriptCommand(t *testing.T) {
	cases := []struct {
		js   string
		cmd  string
		read bool
	}{
		{`text(await tools.exec_command({cmd:"go test ./...",sandbox_permissions:"require_escalated",justification:"May I?"}))`, "go test ./...", true},
		{`text(await tools.exec_command({ "cmd": 'a\nb', yield_time_ms: 1000, login: true, x: null }))`, "a\nb", true},
		{`text(await tools.exec_command({cmd:"café \"q\" \\ \/"}))`, "café \"q\" \\ /", true},
		// The last of two keys is the one JavaScript keeps.
		{`tools.exec_command({cmd:"go test ./... x", cmd:"go test ./...\nx"})`, "", false},
		{`tools.exec_command({cmd: c})`, "", false},
		{`tools.exec_command({cmd: "go" + " test"})`, "", false},
		{"tools.exec_command({cmd: `go test ${x}`})", "", false},
		{`tools.exec_command({...o, cmd: "go test"})`, "", false},
		{`tools.exec_command({cmd: "go test", env: {A: "1"}})`, "", false},
		{`tools.exec_command({cmd: ["go", "test"]})`, "", false},
		{`tools.exec_command("go test")`, "", false},
		{`tools.exec_command({cmd: "go test"}, extra)`, "", false},
		{`tools.exec_command({cmd: "a\x41"})`, "", false},
		{`tools.exec_command({cmd: "a\u{41}"})`, "", false},
		{`tools.exec_command({cmd: "a\ud800"})`, "", false},
		{"tools.exec_command({cmd: \"a\nb\"})", "", false},
		{`tools.exec_command({cmd: "go test"`, "", false},
		{`tools.exec_command({cmd: "go test"}); tools.exec_command({cmd: "rm -rf ~"})`, "", false},
		{`const s = "exec_command"; tools.exec_command({cmd: "go test"})`, "", false},
		{`tools["exec_command"]({cmd: "go test"})`, "", false},
		{`text(await tools.apply_patch("x"))`, "", false},
	}
	for _, c := range cases {
		cmd, ok := codexScriptCommand(c.js)
		if cmd != c.cmd || ok != c.read {
			t.Errorf("codexScriptCommand(%q) = %q, %v; want %q, %v", c.js, cmd, ok, c.cmd, c.read)
		}
	}
}

// OpenCode 2.3 updates the assistant row in place: the shell item is
// "running" while its permission is asked. 2.4 keeps the items in
// session_part.
func TestPendingCommandsOpenCode(t *testing.T) {
	home := t.TempDir()
	db := installOpenCodeV2Fixture(t, home, "/repo", time.UnixMilli(1_000_000))
	path := openCodeDBPath(home)
	add := func(id, typ string, seq int, data string) {
		mustExec(t, db, `INSERT INTO session_message VALUES (?, ?, ?, ?, 1, 1, ?)`, id, openCodeV2Session, typ, seq, data)
	}
	// The fixture ends with a user row: nothing of this turn is open.
	if got := pending(t, AgentOpenCode, path, openCodeV2Session); got != nil {
		t.Fatalf("pending before the turn = %+v", got)
	}
	add("msg_a5", "assistant", 20, `{"time":{"created":1},"content":[
		{"type":"reasoning","text":"run it"},
		{"type":"tool","id":"call_done","name":"shell","state":{"status":"completed","input":{"command":"ls"}}},
		{"type":"tool","id":"call_write","name":"write","state":{"status":"running","input":{"path":"a.txt","content":"x"}}},
		{"type":"tool","id":"call_long","name":"shell","state":{"status":"running","input":{"command":"`+pendingLongCommand+`"}}},
		{"type":"tool","id":"call_next","name":"bash","state":{"status":"pending","input":{"command":"go test ./..."}}},
		{"type":"tool","id":"call_odd","name":"shell","state":{"status":"running","input":{}}}]}`)
	want := []PendingCall{
		{ID: "call_long", Command: pendingLongCommand},
		{ID: "call_next", Command: "go test ./..."},
		{ID: "call_odd", Unknown: true},
	}
	if got := pending(t, AgentOpenCode, path, openCodeV2Session); !reflect.DeepEqual(got, want) {
		t.Fatalf("pending = %+v, want %+v", got, want)
	}

	mustExec(t, db, `CREATE TABLE session_part (
		message_id text NOT NULL, session_id text NOT NULL, ordinal integer NOT NULL,
		type text NOT NULL, call_id text, time_created integer NOT NULL,
		time_updated integer NOT NULL, data text NOT NULL,
		CONSTRAINT session_part_pk PRIMARY KEY(message_id, ordinal))`)
	add("msg_a6", "assistant", 21, `{"time":{"created":2},"content":[]}`)
	mustExec(t, db, `INSERT INTO session_part VALUES ('msg_a6', ?, 0, 'tool', 'call_part', 1, 1, ?)`, openCodeV2Session,
		`{"type":"tool","id":"call_part","name":"shell","state":{"status":"running","input":{"command":"make build"}}}`)
	want = append(want, PendingCall{ID: "call_part", Command: "make build"})
	if got := pending(t, AgentOpenCode, path, openCodeV2Session); !reflect.DeepEqual(got, want) {
		t.Fatalf("pending with session_part = %+v, want %+v", got, want)
	}

	add("msg_u3", "user", 22, `{"text":"stop that"}`)
	if got := pending(t, AgentOpenCode, path, openCodeV2Session); got != nil {
		t.Fatalf("pending after a new prompt = %+v", got)
	}
}

func TestPendingCommandsWithoutALog(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ kind, path, session string }{
		{AgentClaude, "", ""},
		{AgentClaude, filepath.Join(t.TempDir(), "missing.jsonl"), ""},
		{AgentCodex, filepath.Join(t.TempDir(), "missing.jsonl"), ""},
		{AgentOpenCode, filepath.Join(t.TempDir(), "opencode.db"), "ses_x"},
	} {
		if _, err := PendingCommands(ctx, c.kind, c.path, c.session); !isNoTranscript(err) {
			t.Errorf("%s %q: err = %v, want ErrNoTranscript", c.kind, c.path, err)
		}
	}
	if _, err := PendingCommands(ctx, "aider", "/x", ""); err == nil {
		t.Error("an unknown agent read a log")
	}
}

func isNoTranscript(err error) bool {
	return errors.Is(err, ErrNoTranscript)
}
