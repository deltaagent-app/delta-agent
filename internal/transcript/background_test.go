package transcript

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// jobIDs renders a job list as "id:kind:command" for compact assertions.
func jobIDs(jobs []model.BackgroundJob) string {
	parts := make([]string, 0, len(jobs))
	for _, j := range jobs {
		parts = append(parts, j.ID+":"+j.Kind+":"+j.Command)
	}
	return strings.Join(parts, ",")
}

func claudeLines(t *testing.T, records ...map[string]any) [][]byte {
	t.Helper()
	out := make([][]byte, 0, len(records))
	for _, r := range records {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

func claudeToolUse(ts, id, name string, input map[string]any) map[string]any {
	return map[string]any{
		"type": "assistant", "timestamp": ts, "uuid": "a-" + id,
		"message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": id, "name": name, "input": input},
		}},
	}
}

func claudeToolResult(ts, id, text string, result map[string]any) map[string]any {
	return map[string]any{
		"type": "user", "timestamp": ts, "uuid": "u-" + id,
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": id, "content": text},
		}},
		"toolUseResult": result,
	}
}

func claudeUserText(ts, text string) map[string]any {
	return map[string]any{
		"type": "user", "timestamp": ts, "uuid": "n-" + ts,
		"message": map[string]any{"role": "user", "content": text},
	}
}

func notification(id, status string) string {
	s := "<task-notification>\n<task-id>" + id + "</task-id>\n"
	if status != "" {
		s += "<status>" + status + "</status>\n"
	}
	return s + "<summary>x</summary>\n</task-notification>"
}

func TestClaudeBackgroundFollowsShellsMonitorsAndAgents(t *testing.T) {
	var b claudeBackground
	lines := claudeLines(t,
		claudeToolUse("2026-11-22T10:00:00Z", "tu_bash", "Bash", map[string]any{
			"command": "npm run dev", "description": "Dev server", "run_in_background": true,
		}),
		claudeToolResult("2026-11-22T10:00:01Z", "tu_bash", "Command running in background with ID: b1.",
			map[string]any{"stdout": "", "backgroundTaskId": "b1"}),
		// A foreground Bash call starts nothing.
		claudeToolUse("2026-11-22T10:00:02Z", "tu_ls", "Bash", map[string]any{"command": "ls"}),
		claudeToolResult("2026-11-22T10:00:03Z", "tu_ls", "a b", map[string]any{"stdout": "a b"}),
		claudeToolUse("2026-11-22T10:00:04Z", "tu_mon", "Monitor", map[string]any{
			"command": "tail -F build.log | grep --line-buffered DONE", "description": "Build done", "timeout_ms": 3600000,
		}),
		claudeToolResult("2026-11-22T10:00:05Z", "tu_mon", "Monitor started (task m1).",
			map[string]any{"taskId": "m1", "timeoutMs": 3600000, "persistent": false}),
		claudeToolUse("2026-11-22T10:00:06Z", "tu_agent", "Agent", map[string]any{
			"description": "Review the diff", "prompt": "review",
		}),
		claudeToolResult("2026-11-22T10:00:07Z", "tu_agent", "Async agent launched",
			map[string]any{"isAsync": true, "status": "async_launched", "agentId": "a1", "description": "Review the diff"}),
		// A foreground agent finishes inside its call.
		claudeToolUse("2026-11-22T10:00:08Z", "tu_fg", "Agent", map[string]any{"description": "Look"}),
		claudeToolResult("2026-11-22T10:00:09Z", "tu_fg", "done", map[string]any{"status": "completed", "agentId": "a2"}),
	)
	for _, l := range lines {
		b.observe(l, time.Time{})
	}
	now := time.Date(2026, 11, 22, 10, 1, 0, 0, time.UTC)
	jobs := b.jobs(now)
	if got := jobIDs(jobs); got != "b1:shell:npm run dev,m1:monitor:tail -F build.log | grep --line-buffered DONE,a1:agent:" {
		t.Fatalf("jobs = %s", got)
	}
	if jobs[0].Description != "Dev server" || !jobs[0].StartedAt.Equal(time.Date(2026, 11, 22, 10, 0, 1, 0, time.UTC)) {
		t.Fatalf("shell job = %+v", jobs[0])
	}
	if jobs[2].Description != "Review the diff" {
		t.Fatalf("agent job = %+v", jobs[2])
	}

	// A monitor event has no status: the monitor runs on. The shell's
	// completion arrives queued while the agent works (an attachment).
	ends := claudeLines(t,
		claudeUserText("2026-11-22T10:02:00Z", notification("m1", "")),
		map[string]any{"type": "attachment", "timestamp": "2026-11-22T10:02:01Z",
			"attachment": map[string]any{"type": "queued_command", "prompt": notification("b1", "completed")}},
	)
	for _, l := range ends {
		b.observe(l, time.Time{})
	}
	if got := jobIDs(b.jobs(now)); got != "m1:monitor:tail -F build.log | grep --line-buffered DONE,a1:agent:" {
		t.Fatalf("after notifications = %s", got)
	}

	// TaskStop ends the monitor; the agent's notification ends the agent.
	for _, l := range claudeLines(t,
		claudeToolUse("2026-11-22T10:03:00Z", "tu_stop", "TaskStop", map[string]any{"task_id": "m1"}),
		claudeUserText("2026-11-22T10:03:01Z", notification("a1", "completed")),
	) {
		b.observe(l, time.Time{})
	}
	if got := b.jobs(now); len(got) != 0 {
		t.Fatalf("after stop = %s", jobIDs(got))
	}
}

func TestClaudeBackgroundMonitorExpiresAtItsTimeout(t *testing.T) {
	var b claudeBackground
	for _, l := range claudeLines(t,
		claudeToolUse("2026-11-22T10:00:00Z", "tu_mon", "Monitor", map[string]any{"command": "watch", "timeout_ms": 60000}),
		claudeToolResult("2026-11-22T10:00:00Z", "tu_mon", "Monitor started", map[string]any{"taskId": "m1", "timeoutMs": 60000}),
		claudeToolUse("2026-11-22T10:00:00Z", "tu_keep", "Monitor", map[string]any{"command": "forever", "persistent": true}),
		claudeToolResult("2026-11-22T10:00:00Z", "tu_keep", "Monitor started", map[string]any{"taskId": "m2", "timeoutMs": 60000, "persistent": true}),
	) {
		b.observe(l, time.Time{})
	}
	start := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	if got := jobIDs(b.jobs(start.Add(59 * time.Second))); got != "m1:monitor:watch,m2:monitor:forever" {
		t.Fatalf("before timeout = %s", got)
	}
	if got := jobIDs(b.jobs(start.Add(time.Minute))); got != "m2:monitor:forever" {
		t.Fatalf("after timeout = %s", got)
	}
}

func TestClaudeBackgroundIgnoresSidechainsAndQuotedNotifications(t *testing.T) {
	var b claudeBackground
	side := claudeToolUse("2026-11-22T10:00:00Z", "tu_side", "Bash", map[string]any{"command": "sleep 9", "run_in_background": true})
	side["isSidechain"] = true
	sideResult := claudeToolResult("2026-11-22T10:00:01Z", "tu_side", "bg", map[string]any{"backgroundTaskId": "b9"})
	sideResult["isSidechain"] = true
	for _, l := range claudeLines(t,
		side, sideResult,
		claudeToolUse("2026-11-22T10:00:02Z", "tu_bash", "Bash", map[string]any{"command": "sleep 60", "run_in_background": true}),
		claudeToolResult("2026-11-22T10:00:03Z", "tu_bash", "bg", map[string]any{"backgroundTaskId": "b1"}),
		// A human quoting a notification mid-message does not end anything.
		claudeUserText("2026-11-22T10:00:04Z", "look at this: "+notification("b1", "completed")),
	) {
		b.observe(l, time.Time{})
	}
	if got := jobIDs(b.jobs(time.Now())); got != "b1:shell:sleep 60" {
		t.Fatalf("jobs = %s", got)
	}
}

func TestClaudeSourceReportsBackgroundAfterRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	var data []byte
	for _, l := range claudeLines(t,
		claudeToolUse("2026-11-22T10:00:00Z", "tu_bash", "Bash", map[string]any{"command": "make watch", "run_in_background": true}),
		claudeToolResult("2026-11-22T10:00:01Z", "tu_bash", "bg", map[string]any{"backgroundTaskId": "b1"}),
	) {
		data = append(append(data, l...), '\n')
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	src := &claudeSource{path: path}
	if _, _, err := src.Read(context.Background(), Cursor{}); err != nil {
		t.Fatalf("Read: %v", err)
	}
	var br BackgroundReader = src
	if got := jobIDs(br.Background()); got != "b1:shell:make watch" {
		t.Fatalf("Background = %s", got)
	}
}

// paddedLog writes head, then more than limit bytes of records no parser
// reads, then tail, so a capped Read reaches head's records but not tail's.
func paddedLog(t *testing.T, path string, limit int, head, tail [][]byte) {
	t.Helper()
	var data []byte
	for _, l := range head {
		data = append(append(data, l...), '\n')
	}
	pad := []byte(`{"type":"padding","text":"` + strings.Repeat("x", 64<<10) + `"}` + "\n")
	for n := 0; n <= limit; n += len(pad) {
		data = append(data, pad...)
	}
	for _, l := range tail {
		data = append(append(data, l...), '\n')
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// A log longer than one Read reports a job whose end is still unread as
// running, and says so with Behind until the reads have caught up.
func TestClaudeSourceBehindUntilCaughtUp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	paddedLog(t, path, maxClaudeReadBytes,
		claudeLines(t,
			claudeToolUse("2026-11-22T10:00:00Z", "tu_agent", "Agent", map[string]any{"description": "Build the viewer"}),
			claudeToolResult("2026-11-22T10:00:01Z", "tu_agent", "Async agent launched",
				map[string]any{"isAsync": true, "status": "async_launched", "agentId": "a1"}),
		),
		claudeLines(t, map[string]any{"type": "queue-operation", "operation": "enqueue",
			"timestamp": "2026-11-22T10:30:00Z", "content": notification("a1", "completed")}),
	)
	src := &claudeSource{path: path}
	var bl BacklogReader = src
	ctx := context.Background()

	_, cur, err := src.Read(ctx, Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if !bl.Behind() || jobIDs(src.Background()) != "a1:agent:" {
		t.Fatalf("first chunk: behind=%v jobs=%s, want behind with a1 running", bl.Behind(), jobIDs(src.Background()))
	}
	if _, cur, err = src.Read(ctx, cur); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if bl.Behind() || len(src.Background()) != 0 {
		t.Fatalf("caught up: behind=%v jobs=%s, want neither", bl.Behind(), jobIDs(src.Background()))
	}
	if _, cur, err = src.Read(ctx, cur); err != nil || bl.Behind() {
		t.Fatalf("idle Read: behind=%v err=%v", bl.Behind(), err)
	}

	// A replaced log starts the tracker over: it is behind until read again.
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, cur, err = src.Read(ctx, cur); err != nil || !bl.Behind() || cur.Offset != 0 {
		t.Fatalf("rotation: behind=%v offset=%d err=%v", bl.Behind(), cur.Offset, err)
	}
	if _, _, err = src.Read(ctx, cur); err != nil || bl.Behind() {
		t.Fatalf("after rotation: behind=%v err=%v", bl.Behind(), err)
	}
}

func TestCodexSourceBehindUntilCaughtUp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	paddedLog(t, path, maxCodexReadBytes,
		[][]byte{
			codexLine(t, "2026-11-22T10:00:00Z", "response_item", map[string]any{
				"type": "function_call", "name": "exec_command", "call_id": "c1",
				"arguments": `{"cmd":"npm run dev","yield_time_ms":1000}`,
			}),
			codexLine(t, "2026-11-22T10:00:01Z", "response_item", map[string]any{
				"type": "function_call_output", "call_id": "c1",
				"output": "Chunk ID: 1\nWall time: 1.0 seconds\nProcess running with session ID 4242\nOutput:\nready",
			}),
		},
		[][]byte{codexCompleted(t, "2026-11-22T10:30:00Z", "4242")},
	)
	src := &codexSource{path: path}
	var bl BacklogReader = src
	ctx := context.Background()

	_, cur, err := src.Read(ctx, Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if !bl.Behind() || jobIDs(src.Background()) != "4242:shell:npm run dev" {
		t.Fatalf("first chunk: behind=%v jobs=%s, want behind with 4242 running", bl.Behind(), jobIDs(src.Background()))
	}
	if _, _, err = src.Read(ctx, cur); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if bl.Behind() || len(src.Background()) != 0 {
		t.Fatalf("caught up: behind=%v jobs=%s, want neither", bl.Behind(), jobIDs(src.Background()))
	}
}

func codexLine(t *testing.T, ts, typ string, payload map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"timestamp": ts, "type": typ, "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func codexText(texts ...string) []any {
	out := make([]any, 0, len(texts))
	for _, s := range texts {
		out = append(out, map[string]any{"type": "input_text", "text": s})
	}
	return out
}

func codexCompleted(t *testing.T, ts, processID string) []byte {
	return codexLine(t, ts, "event_msg", map[string]any{
		"type": "item_completed",
		"item": map[string]any{"type": "CommandExecution", "process_id": processID, "status": "completed"},
	})
}

func TestCodexBackgroundDirectExecCommand(t *testing.T) {
	var b codexBackground
	for _, l := range [][]byte{
		codexLine(t, "2026-11-22T10:00:00Z", "response_item", map[string]any{
			"type": "function_call", "name": "exec_command", "call_id": "c1",
			"arguments": `{"cmd":"npm run dev","yield_time_ms":1000}`,
		}),
		codexLine(t, "2026-11-22T10:00:01Z", "response_item", map[string]any{
			"type": "function_call_output", "call_id": "c1",
			"output": "Chunk ID: 1\nWall time: 1.0 seconds\nProcess running with session ID 4242\nOutput:\nready",
		}),
		// A short command exits inside its call.
		codexLine(t, "2026-11-22T10:00:02Z", "response_item", map[string]any{
			"type": "function_call", "name": "exec_command", "call_id": "c2", "arguments": `{"cmd":"ls"}`,
		}),
		codexLine(t, "2026-11-22T10:00:03Z", "response_item", map[string]any{
			"type": "function_call_output", "call_id": "c2", "output": "Process exited with code 0\nOutput:\na",
		}),
	} {
		b.observe(l, time.Time{})
	}
	if got := jobIDs(b.jobs(time.Now())); got != "4242:shell:npm run dev" {
		t.Fatalf("jobs = %s", got)
	}
	// Polling it after exit ends it.
	for _, l := range [][]byte{
		codexLine(t, "2026-11-22T10:01:00Z", "response_item", map[string]any{
			"type": "function_call", "name": "write_stdin", "call_id": "c3", "arguments": `{"session_id":4242,"chars":""}`,
		}),
		codexLine(t, "2026-11-22T10:01:01Z", "response_item", map[string]any{
			"type": "function_call_output", "call_id": "c3", "output": "Process exited with code 130",
		}),
	} {
		b.observe(l, time.Time{})
	}
	if got := b.jobs(time.Now()); len(got) != 0 {
		t.Fatalf("after exit = %s", jobIDs(got))
	}
}

func TestCodexBackgroundCodeModeScripts(t *testing.T) {
	var b codexBackground
	// One exec_command call that maps over targets names every process.
	script1 := "const r=await Promise.allSettled(urls.map(u=>tools.exec_command({cmd:`node snap.ts '${u}'`,yield_time_ms:1000})));for(const x of r)text(x);"
	// Several calls, results printed in call order: matched one to one.
	script2 := `const a=await tools.exec_command({cmd:"npm run build",yield_time_ms:1000});
const b=await tools.write_stdin({session_id:11,chars:""});
const c=await tools.exec_command({"cmd":'sleep 300 && echo \'done\'',yield_time_ms:500});
text(a);text(b);text(c);`
	for _, l := range [][]byte{
		codexLine(t, "2026-11-22T10:00:00Z", "response_item", map[string]any{
			"type": "custom_tool_call", "name": "exec", "call_id": "x1", "input": script1,
		}),
		codexLine(t, "2026-11-22T10:00:01Z", "response_item", map[string]any{
			"type": "custom_tool_call_output", "call_id": "x1", "output": codexText(
				"Script completed\nWall time 1.0 seconds\nOutput:\n",
				`{"status":"fulfilled","value":{"chunk_id":"a","wall_time_seconds":1.0,"session_id":11,"output":""}}`,
				`{"status":"fulfilled","value":{"chunk_id":"b","wall_time_seconds":1.0,"session_id":12,"output":""}}`,
				`{"status":"fulfilled","value":{"chunk_id":"c","wall_time_seconds":0.1,"exit_code":0,"output":"x"}}`,
			),
		}),
		codexLine(t, "2026-11-22T10:00:02Z", "response_item", map[string]any{
			"type": "custom_tool_call", "name": "exec", "call_id": "x2", "input": script2,
		}),
		codexLine(t, "2026-11-22T10:00:03Z", "response_item", map[string]any{
			"type": "custom_tool_call_output", "call_id": "x2", "output": codexText(
				"Script completed\nWall time 1.0 seconds\nOutput:\n",
				`{"chunk_id":"d","wall_time_seconds":1.0,"session_id":21,"output":""}`,
				`{"chunk_id":"e","wall_time_seconds":1.0,"session_id":11,"output":""}`,
				`["sleeper",{"chunk_id":"f","wall_time_seconds":0.5,"session_id":22,"output":""}]`,
			),
		}),
	} {
		b.observe(l, time.Time{})
	}
	want := "11:shell:node snap.ts '${u}',12:shell:node snap.ts '${u}',21:shell:npm run build,22:shell:sleep 300 && echo 'done'"
	if got := jobIDs(b.jobs(time.Now())); got != want {
		t.Fatalf("jobs = %s\nwant %s", got, want)
	}

	// Each process ends with an item_completed event; one completed before
	// its running result was logged and must not come back.
	for _, l := range [][]byte{
		codexCompleted(t, "2026-11-22T10:01:00Z", "11"),
		codexCompleted(t, "2026-11-22T10:01:00Z", "12"),
		codexCompleted(t, "2026-11-22T10:01:00Z", "21"),
		codexCompleted(t, "2026-11-22T10:01:00Z", "31"),
		codexLine(t, "2026-11-22T10:01:01Z", "response_item", map[string]any{
			"type": "custom_tool_call", "name": "exec", "call_id": "x3", "input": `text(await tools.exec_command({cmd:"true"}))`,
		}),
		codexLine(t, "2026-11-22T10:01:02Z", "response_item", map[string]any{
			"type": "custom_tool_call_output", "call_id": "x3", "output": codexText(
				`{"chunk_id":"g","wall_time_seconds":1.0,"session_id":31,"output":""}`,
			),
		}),
	} {
		b.observe(l, time.Time{})
	}
	if got := jobIDs(b.jobs(time.Now())); got != "22:shell:sleep 300 && echo 'done'" {
		t.Fatalf("after completions = %s", got)
	}
}

func TestCodexBackgroundUnmatchedScriptKeepsCommandEmpty(t *testing.T) {
	var b codexBackground
	script := `const a=tools.exec_command({cmd:"one"});const c=tools.exec_command({cmd:"two"});text(await a);`
	for _, l := range [][]byte{
		codexLine(t, "2026-11-22T10:00:00Z", "response_item", map[string]any{
			"type": "custom_tool_call", "name": "exec", "call_id": "x1", "input": script,
		}),
		codexLine(t, "2026-11-22T10:00:01Z", "response_item", map[string]any{
			"type": "custom_tool_call_output", "call_id": "x1", "output": codexText(
				`{"chunk_id":"a","wall_time_seconds":1.0,"session_id":7,"output":""}`,
			),
		}),
	} {
		b.observe(l, time.Time{})
	}
	if got := jobIDs(b.jobs(time.Now())); got != "7:shell:" {
		t.Fatalf("jobs = %s", got)
	}
}

func TestCodexJSSteps(t *testing.T) {
	steps := codexJSSteps("tools.exec_command(\"echo hi\");tools.exec_command('{\"cmd\":\"make\"}');tools.exec_command({cmd: c});tools.write_stdin({session_id:1})")
	if len(steps) != 4 || steps[0].cmd != "echo hi" || steps[1].cmd != "make" || steps[2].cmd != "" || !steps[3].stdin {
		t.Fatalf("steps = %+v", steps)
	}
}

func TestOpenCodeBackgroundShells(t *testing.T) {
	var b opencodeBackground
	at := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	b.observe("assistant", `{"time":{"completed":1},"content":[
		{"type":"tool","name":"shell","state":{"status":"completed","input":{"command":"npx vite --port 5199","background":true},
		 "metadata":{"status":"running","shellID":"sh_1"}}},
		{"type":"tool","name":"shell","state":{"status":"completed","input":{"command":"ls"},
		 "metadata":{"status":"completed","exit":0}}},
		{"type":"tool","name":"shell","state":{"status":"completed","input":{"command":"sleep 1","description":"Nap","background":true},
		 "metadata":{"status":"running","shellID":"sh_2"}}}]}`, at)
	if got := jobIDs(b.jobs(time.Now())); got != "sh_1:shell:npx vite --port 5199,sh_2:shell:sleep 1" {
		t.Fatalf("jobs = %s", got)
	}
	b.observe("synthetic", `{"metadata":{"source":"shell","shellID":"sh_2","state":"completed","exit":0},"text":"<shell id=\"sh_2\">"}`, at)
	// A subagent notice is not a shell.
	b.observe("synthetic", `{"metadata":{"source":"subagent","shellID":"sh_1"}}`, at)
	jobs := b.jobs(time.Now())
	if got := jobIDs(jobs); got != "sh_1:shell:npx vite --port 5199" {
		t.Fatalf("after end = %s", got)
	}
	if !jobs[0].StartedAt.Equal(at) {
		t.Fatalf("started at = %v", jobs[0].StartedAt)
	}
}

func TestOpenCodeV2SourceReportsBackgroundShells(t *testing.T) {
	home := t.TempDir()
	created := time.UnixMilli(1_000_000)
	db := installOpenCodeV2Fixture(t, home, "/repo", created)
	// Complete the streaming row so the reader reaches the rows below.
	mustExec(t, db, `UPDATE session_message SET data = ? WHERE id = 'msg_a4'`,
		`{"time":{"completed":9},"content":[{"type":"text","text":"done"}]}`)
	ms := created.UnixMilli()
	mustExec(t, db, `INSERT INTO session_message VALUES ('msg_bg', ?, 'assistant', 20, ?, ?, ?)`,
		openCodeV2Session, ms+20, ms+20, `{"time":{"completed":21},"content":[
			{"type":"tool","name":"shell","state":{"status":"completed","input":{"command":"npm run dev","description":"Dev server","background":true},
			 "metadata":{"status":"running","shellID":"sh_dev"}}}]}`)
	src, err := (&opencodeAdapter{home: home}).Open(context.Background(), RunRef{
		AgentKind: AgentOpenCode, AgentSessionID: openCodeV2Session,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })
	_, cur, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	br, ok := src.(BackgroundReader)
	if !ok {
		t.Fatalf("source %T is not a BackgroundReader", src)
	}
	jobs := br.Background()
	if got := jobIDs(jobs); got != "sh_dev:shell:npm run dev" || jobs[0].Description != "Dev server" {
		t.Fatalf("Background = %s (%+v)", got, jobs)
	}

	mustExec(t, db, `INSERT INTO session_message VALUES ('msg_end', ?, 'synthetic', 21, ?, ?, ?)`,
		openCodeV2Session, ms+30, ms+30, `{"metadata":{"source":"shell","shellID":"sh_dev","state":"completed"},"text":"exited"}`)
	if _, _, err := src.Read(context.Background(), cur); err != nil {
		t.Fatalf("Read after end: %v", err)
	}
	if got := br.Background(); len(got) != 0 {
		t.Fatalf("after end = %s", jobIDs(got))
	}
}

func agyRec(t *testing.T, step int, source, typ, status, ts string, extra map[string]any) []byte {
	t.Helper()
	rec := map[string]any{
		"step_index": step,
		"source":     source,
		"type":       typ,
		"status":     status,
		"created_at": ts,
	}
	for k, v := range extra {
		rec[k] = v
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func agySysMsg(ts, sender, priority, content string) string {
	return "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=" + ts + " sender=" + sender + " priority=" + priority + " content=" + content + "\n</SYSTEM_MESSAGE>"
}

func observeAgyLine(t *testing.T, b *agyBackground, line []byte) {
	t.Helper()
	var rec agyRecord
	if err := json.Unmarshal(line, &rec); err != nil {
		t.Fatal(err)
	}
	b.observe(rec, parseAgyTime(rec.CreatedAt))
}

func TestAgyBackgroundShellsSchedulesAndSubagents(t *testing.T) {
	var b agyBackground
	lines := [][]byte{
		agyRec(t, 1, "MODEL", "PLANNER_RESPONSE", "DONE", "2026-12-19T13:38:28Z", map[string]any{
			"tool_calls": []any{
				map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "sleep 60", "WaitMsBeforeAsync": 500, "toolSummary": "Wait a minute"}},
				map[string]any{"name": "schedule", "args": map[string]any{"DurationSeconds": 60, "Prompt": "check-build"}},
				map[string]any{"name": "schedule", "args": map[string]any{"CronExpression": "*/5 * * * *", "Prompt": "poll-ci", "MaxIterations": 2}},
				map[string]any{"name": "invoke_subagent", "args": map[string]any{"Role": "Code reviewer", "TypeName": "research", "Prompt": "review"}},
				map[string]any{"name": "run_workflow", "args": map[string]any{"Description": "Nightly fanout", "ScriptPath": "/repo/wf.py"}},
			},
		}),
		agyRec(t, 2, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:38:28Z", map[string]any{
			"content": "Created At: 2026-12-19T14:38:28+01:00\nTool is running as a background task with task id: conv/task-1\nTask Description: sleep 60\nTask logs are available at: file:///tmp/task-1.log",
		}),
		agyRec(t, 3, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:38:29Z", map[string]any{
			"content": "Created At: 2026-12-19T14:38:29+01:00\nTool is running as a background task with task id: conv/task-2\nTask Description: Timer: 1m, Prompt: check-build\nTask logs are available at: file:///tmp/task-2.log",
		}),
		agyRec(t, 4, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:38:30Z", map[string]any{
			"content": "Created At: 2026-12-19T14:38:30+01:00\nTool is running as a background task with task id: conv/task-3\nTask Description: Cron: */5 * * * *, Prompt: poll-ci\nTask logs are available at: file:///tmp/task-3.log",
		}),
		agyRec(t, 5, "MODEL", "GENERIC", "DONE", "2026-12-19T13:38:31Z", map[string]any{
			"content": "Created At: 2026-12-19T14:38:31+01:00\nCompleted At: 2026-12-19T14:38:32+01:00\nCreated the following subagent:\n{\n  \"conversationId\": \"sub-1\",\n  \"logAbsoluteUri\": \"file:///tmp/sub-1.jsonl\"\n}\nThe subagent will send you a message.",
		}),
		agyRec(t, 6, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:38:32Z", map[string]any{
			"content": "Created At: 2026-12-19T14:38:32+01:00\nTool is running as a background task with task id: conv/task-4\nTask Description: Nightly fanout\nTask logs are available at: file:///tmp/task-4.log",
		}),
	}
	for _, l := range lines {
		observeAgyLine(t, &b, l)
	}
	now := time.Date(2026, 12, 19, 13, 38, 40, 0, time.UTC)
	jobs := b.jobs(now)
	want := "conv/task-1:shell:sleep 60,conv/task-2:monitor:,conv/task-3:monitor:,sub-1:agent:,conv/task-4:agent:"
	if got := jobIDs(jobs); got != want {
		t.Fatalf("jobs = %s\nwant %s", got, want)
	}
	if jobs[0].Description != "Wait a minute" || jobs[1].Description != "Timer: 1m, Prompt: check-build" ||
		jobs[2].Description != "Cron: */5 * * * *, Prompt: poll-ci" || jobs[3].Description != "Code reviewer" ||
		jobs[4].Description != "Nightly fanout" {
		t.Fatalf("descriptions = %+v", jobs)
	}

	// NotificationTimeoutSeconds alert keeps the shell running.
	observeAgyLine(t, &b, agyRec(t, 7, "SYSTEM", "SYSTEM_MESSAGE", "DONE", "2026-12-19T13:38:41Z", map[string]any{
		"content": agySysMsg("2026-12-19T13:38:41Z", "conv/task-1", "MESSAGE_PRIORITY_HIGH", "Background command is still running after 10s: sleep 60"),
	}))
	// First cron trigger keeps the cron running.
	observeAgyLine(t, &b, agyRec(t, 8, "SYSTEM", "SYSTEM_MESSAGE", "DONE", "2026-12-19T13:38:42Z", map[string]any{
		"content": agySysMsg("2026-12-19T13:38:42Z", "conv/task-3", "MESSAGE_PRIORITY_HIGH", "poll-ci"),
	}))
	if got := jobIDs(b.jobs(now)); got != want {
		t.Fatalf("after timeout alert and first cron tick = %s", got)
	}

	// Timer expires at its DurationSeconds (60s after 13:38:29Z).
	if got := jobIDs(b.jobs(time.Date(2026, 12, 19, 13, 39, 29, 0, time.UTC))); got != "conv/task-1:shell:sleep 60,conv/task-3:monitor:,sub-1:agent:,conv/task-4:agent:" {
		t.Fatalf("after timer expiry = %s", got)
	}

	// Shell finishes, second cron tick hits MaxIterations=2, subagent replies,
	// timer fires. Workflow stays running until killed.
	observeAgyLine(t, &b, agyRec(t, 9, "SYSTEM", "SYSTEM_MESSAGE", "DONE", "2026-12-19T13:38:43Z", map[string]any{
		"content": agySysMsg("2026-12-19T13:38:43Z", "conv/task-1", "MESSAGE_PRIORITY_HIGH", "Task id \"conv/task-1\" finished with result:\nDuration: 15s\nCommand exited with code 0."),
	}))
	observeAgyLine(t, &b, agyRec(t, 10, "SYSTEM", "SYSTEM_MESSAGE", "DONE", "2026-12-19T13:38:44Z", map[string]any{
		"content": agySysMsg("2026-12-19T13:38:44Z", "conv/task-2", "MESSAGE_PRIORITY_HIGH", "check-build"),
	}))
	observeAgyLine(t, &b, agyRec(t, 11, "SYSTEM", "SYSTEM_MESSAGE", "DONE", "2026-12-19T13:38:45Z", map[string]any{
		"content": agySysMsg("2026-12-19T13:38:45Z", "conv/task-3", "MESSAGE_PRIORITY_HIGH", "poll-ci"),
	}))
	observeAgyLine(t, &b, agyRec(t, 12, "SYSTEM", "SYSTEM_MESSAGE", "DONE", "2026-12-19T13:38:46Z", map[string]any{
		"content": agySysMsg("2026-12-19T13:38:46Z", "sub-1", "MESSAGE_PRIORITY_HIGH", "ok"),
	}))
	if got := jobIDs(b.jobs(now)); got != "conv/task-4:agent:" {
		t.Fatalf("after ends = %s", got)
	}

	// manage_task kill ends the workflow.
	observeAgyLine(t, &b, agyRec(t, 13, "MODEL", "PLANNER_RESPONSE", "DONE", "2026-12-19T13:38:47Z", map[string]any{
		"tool_calls": []any{map[string]any{"name": "manage_task", "args": map[string]any{"Action": "kill", "TaskId": "conv/task-4"}}},
	}))
	observeAgyLine(t, &b, agyRec(t, 14, "MODEL", "GENERIC", "DONE", "2026-12-19T13:38:48Z", map[string]any{
		"content": "Created At: 2026-12-19T14:38:48+01:00\nCompleted At: 2026-12-19T14:38:48+01:00\nTask \"conv/task-4\" cancelled.",
	}))
	if got := b.jobs(now); len(got) != 0 {
		t.Fatalf("after kill = %s", jobIDs(got))
	}
}

func TestAgyBackgroundTimerConditionAndManageSubagents(t *testing.T) {
	var b agyBackground
	for _, l := range [][]byte{
		agyRec(t, 1, "MODEL", "PLANNER_RESPONSE", "DONE", "2026-12-19T13:40:00Z", map[string]any{
			"tool_calls": []any{
				map[string]any{"name": "schedule", "args": map[string]any{"DurationSeconds": 120, "Prompt": "any-wake", "TimerCondition": "any"}},
				map[string]any{"name": "schedule", "args": map[string]any{"DurationSeconds": 120, "Prompt": "specific-wake", "TimerCondition": "conv/wait-for"}},
				map[string]any{"name": "schedule", "args": map[string]any{"DurationSeconds": 120, "Prompt": "never-wake", "TimerCondition": "never"}},
				map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "sleep 1", "WaitMsBeforeAsync": 500}},
				map[string]any{"name": "invoke_subagent", "args": map[string]any{"TypeName": "research"}},
				map[string]any{"name": "invoke_subagent", "args": map[string]any{"Role": "Second"}},
				map[string]any{"name": "run_workflow", "args": map[string]any{"ScriptPath": "/repo/wf.py"}},
			},
		}),
		agyRec(t, 2, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:40:00Z", map[string]any{
			"content": "Created At: 2026-12-19T14:40:00+01:00\nTool is running as a background task with task id: conv/t-any\nTask Description: Timer: 2m, Prompt: any-wake",
		}),
		agyRec(t, 3, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:40:00Z", map[string]any{
			"content": "Created At: 2026-12-19T14:40:00+01:00\nTool is running as a background task with task id: conv/t-spec\nTask Description: Timer: 2m, Prompt: specific-wake",
		}),
		agyRec(t, 4, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:40:00Z", map[string]any{
			"content": "Created At: 2026-12-19T14:40:00+01:00\nTool is running as a background task with task id: conv/t-never\nTask Description: Timer: 2m, Prompt: never-wake",
		}),
		agyRec(t, 5, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:40:00Z", map[string]any{
			"content": "Created At: 2026-12-19T14:40:00+01:00\nTool is running as a background task with task id: conv/wait-for\nTask Description: sleep 1",
		}),
		agyRec(t, 6, "MODEL", "GENERIC", "DONE", "2026-12-19T13:40:00Z", map[string]any{
			"content": "Created the following subagent:\n{\"conversationId\":\"sub-a\"}",
		}),
		agyRec(t, 7, "MODEL", "GENERIC", "DONE", "2026-12-19T13:40:00Z", map[string]any{
			"content": "Created the following subagent:\n{\"conversationId\":\"sub-b\"}",
		}),
		agyRec(t, 8, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:40:00Z", map[string]any{
			"content": "Tool is running as a background task with task id: conv/wf-1\nTask Description: wf",
		}),
	} {
		observeAgyLine(t, &b, l)
	}
	now := time.Date(2026, 12, 19, 13, 40, 10, 0, time.UTC)

	// Unrelated sender cancels only t-any.
	observeAgyLine(t, &b, agyRec(t, 9, "SYSTEM", "SYSTEM_MESSAGE", "DONE", "2026-12-19T13:40:01Z", map[string]any{
		"content": agySysMsg("2026-12-19T13:40:01Z", "conv/other", "MESSAGE_PRIORITY_HIGH", "Task id \"conv/other\" failed with error: boom"),
	}))
	if got := jobIDs(b.jobs(now)); got != "conv/t-never:monitor:,conv/t-spec:monitor:,conv/wait-for:shell:sleep 1,conv/wf-1:agent:,sub-a:agent:,sub-b:agent:" {
		t.Fatalf("after unrelated message = %s", got)
	}

	// Matching sender ends both itself and t-spec, leaving t-never.
	observeAgyLine(t, &b, agyRec(t, 10, "SYSTEM", "SYSTEM_MESSAGE", "DONE", "2026-12-19T13:40:02Z", map[string]any{
		"content": agySysMsg("2026-12-19T13:40:02Z", "conv/wait-for", "MESSAGE_PRIORITY_HIGH", "Task id \"conv/wait-for\" was canceled with result:\nTool execution was canceled"),
	}))
	// manage_subagents kill removes sub-a; kill_all removes sub-b but leaves wf-1.
	observeAgyLine(t, &b, agyRec(t, 11, "MODEL", "PLANNER_RESPONSE", "DONE", "2026-12-19T13:40:03Z", map[string]any{
		"tool_calls": []any{
			map[string]any{"name": "manage_subagents", "args": map[string]any{"Action": "kill", "ConversationIds": []string{"sub-a"}}},
			map[string]any{"name": "manage_subagents", "args": map[string]any{"Action": "kill_all"}},
		},
	}))
	observeAgyLine(t, &b, agyRec(t, 12, "MODEL", "GENERIC", "DONE", "2026-12-19T13:40:03Z", map[string]any{
		"content": "Successfully killed 1 subagent(s).",
	}))
	observeAgyLine(t, &b, agyRec(t, 13, "MODEL", "GENERIC", "DONE", "2026-12-19T13:40:03Z", map[string]any{
		"content": "Successfully killed 1 subagent(s).",
	}))
	if got := jobIDs(b.jobs(now)); got != "conv/t-never:monitor:,conv/wf-1:agent:" {
		t.Fatalf("after TimerCondition and kill_all = %s", got)
	}
}

func TestAgyBackgroundCompactArgsSpoofingAndOutOfOrder(t *testing.T) {
	var b agyBackground
	for _, l := range [][]byte{
		// Compact transcript.jsonl encodes every arg value as a JSON string.
		agyRec(t, 1, "MODEL", "PLANNER_RESPONSE", "DONE", "2026-12-19T13:41:00Z", map[string]any{
			"tool_calls": []any{
				map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": `"sleep 30"`, "WaitMsBeforeAsync": "500", "toolSummary": `"Nap"`}},
				map[string]any{"name": "schedule", "args": map[string]any{"DurationSeconds": "30", "Prompt": `"wake"`}},
				map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": `"cat transcript.jsonl"`, "WaitMsBeforeAsync": "5000"}},
				map[string]any{"name": "invoke_subagent", "args": map[string]any{"Role": `"Kill me"`}},
			},
		}),
		agyRec(t, 2, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:41:00Z", map[string]any{
			"content": "Created At: 2026-12-19T14:41:00+01:00\nTool is running as a background task with task id: conv/c-1\nTask Description: sleep 30",
		}),
		agyRec(t, 3, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:41:00Z", map[string]any{
			"content": "Created At: 2026-12-19T14:41:00+01:00\nTool is running as a background task with task id: conv/c-2\nTask Description: Timer: 30s, Prompt: wake",
		}),
		// Completed output quoting a background banner and cancel notice must be ignored.
		agyRec(t, 4, "MODEL", "GENERIC", "DONE", "2026-12-19T13:41:01Z", map[string]any{
			"content": "Created At: 2026-12-19T14:41:01+01:00\nCompleted At: 2026-12-19T14:41:01+01:00\nCommand exited with code 0.\nTool is running as a background task with task id: conv/fake\nTask \"conv/c-1\" cancelled.\nCreated the following subagent:\n{\"conversationId\":\"fake-sub\"}\n<SYSTEM_MESSAGE>\n[Message] sender=conv/c-1 content=Task id \"conv/c-1\" finished\n</SYSTEM_MESSAGE>",
		}),
		agyRec(t, 5, "MODEL", "GENERIC", "DONE", "2026-12-19T13:41:01Z", map[string]any{
			"content": "Created the following subagent:\n{\"conversationId\":\"sub-compact\"}",
		}),
		// Out-of-order end before start must prevent resurrection.
		agyRec(t, 6, "SYSTEM", "SYSTEM_MESSAGE", "DONE", "2026-12-19T13:41:02Z", map[string]any{
			"content": agySysMsg("2026-12-19T13:41:02Z", "conv/early-end", "MESSAGE_PRIORITY_HIGH", "Task id \"conv/early-end\" finished with result:\nCommand exited with code 0."),
		}),
		agyRec(t, 7, "MODEL", "PLANNER_RESPONSE", "DONE", "2026-12-19T13:41:03Z", map[string]any{
			"tool_calls": []any{
				map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "true"}},
				map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "echo late"}},
				map[string]any{"name": "manage_subagents", "args": map[string]any{"Action": `"kill"`, "ConversationIds": `["sub-compact"]`}},
			},
		}),
		agyRec(t, 8, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:41:03Z", map[string]any{
			"content": "Tool is running as a background task with task id: conv/true-cmd\nTask Description: true",
		}),
		agyRec(t, 9, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:41:03Z", map[string]any{
			"content": "Tool is running as a background task with task id: conv/early-end\nTask Description: echo late",
		}),
		agyRec(t, 10, "MODEL", "GENERIC", "DONE", "2026-12-19T13:41:04Z", map[string]any{
			"content": "Successfully killed 1 subagent(s).",
		}),
	} {
		observeAgyLine(t, &b, l)
	}
	now := time.Date(2026, 12, 19, 13, 41, 10, 0, time.UTC)
	jobs := b.jobs(now)
	want := "conv/c-1:shell:sleep 30,conv/c-2:monitor:,conv/true-cmd:shell:true"
	if got := jobIDs(jobs); got != want {
		t.Fatalf("jobs = %s\nwant %s", got, want)
	}
	if jobs[0].Description != "Nap" {
		t.Fatalf("compact description = %q, want Nap", jobs[0].Description)
	}
}

func TestAgySourceReportsBackgroundPairsToolsAndWaitsWhileBehind(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	paddedLog(t, path, maxAgyReadBytes,
		[][]byte{
			agyRec(t, 1, "MODEL", "PLANNER_RESPONSE", "DONE", "2026-12-19T13:42:00Z", map[string]any{
				"tool_calls": []any{
					map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "npm run dev", "WaitMsBeforeAsync": 500, "toolSummary": "Dev server"}},
					map[string]any{"name": "read_file", "args": map[string]any{"Path": "/repo/a.go"}},
				},
			}),
			agyRec(t, 2, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:42:01Z", map[string]any{
				"content": "Created At: 2026-12-19T14:42:01+01:00\nTool is running as a background task with task id: conv/dev\nTask Description: npm run dev",
			}),
			// Duplicate step_index with DONE status must not shift read_file's pairing.
			agyRec(t, 2, "MODEL", "GENERIC", "DONE", "2026-12-19T13:42:01Z", map[string]any{
				"content": "Created At: 2026-12-19T14:42:01+01:00\nTool is running as a background task with task id: conv/dev\nTask Description: npm run dev",
			}),
			agyRec(t, 3, "MODEL", "GENERIC", "DONE", "2026-12-19T13:42:02Z", map[string]any{
				"content": "package a\n",
			}),
		},
		[][]byte{
			agyRec(t, 4, "SYSTEM", "SYSTEM_MESSAGE", "DONE", "2026-12-19T13:43:00Z", map[string]any{
				"content": agySysMsg("2026-12-19T13:43:00Z", "conv/dev", "MESSAGE_PRIORITY_HIGH", "Task id \"conv/dev\" finished with result:\nCommand exited with code 0."),
			}),
		},
	)
	src := &agySource{path: path}
	var (
		br BackgroundReader = src
		bl BacklogReader    = src
	)
	ctx := context.Background()

	msgs, cur, err := src.Read(ctx, Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	var resultTools []string
	for _, m := range msgs {
		if m.Kind == model.KindToolResult {
			resultTools = append(resultTools, m.ToolName)
		}
	}
	if len(resultTools) != 1 || resultTools[0] != "read_file" {
		t.Fatalf("tool_results = %q, want [read_file]", resultTools)
	}
	if !bl.Behind() || jobIDs(br.Background()) != "conv/dev:shell:npm run dev" {
		t.Fatalf("first chunk: behind=%v jobs=%s", bl.Behind(), jobIDs(br.Background()))
	}

	if _, cur, err = src.Read(ctx, cur); err != nil {
		t.Fatalf("Read catch-up: %v", err)
	}
	if bl.Behind() || len(br.Background()) != 0 {
		t.Fatalf("caught up: behind=%v jobs=%s", bl.Behind(), jobIDs(br.Background()))
	}

	// Start a job, then rotate the file: tracker resets.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range [][]byte{
		agyRec(t, 5, "MODEL", "PLANNER_RESPONSE", "DONE", "2026-12-19T13:44:00Z", map[string]any{
			"tool_calls": []any{map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "sleep 99", "WaitMsBeforeAsync": 500}}},
		}),
		agyRec(t, 6, "MODEL", "GENERIC", "RUNNING", "2026-12-19T13:44:00Z", map[string]any{
			"content": "Tool is running as a background task with task id: conv/rot\nTask Description: sleep 99",
		}),
	} {
		if _, err := f.Write(append(l, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	_ = f.Close()
	if _, cur, err = src.Read(ctx, cur); err != nil || jobIDs(br.Background()) != "conv/rot:shell:sleep 99" {
		t.Fatalf("before rotation: err=%v jobs=%s", err, jobIDs(br.Background()))
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, cur, err = src.Read(ctx, cur); err != nil || !bl.Behind() || len(br.Background()) != 0 {
		t.Fatalf("rotation: err=%v behind=%v jobs=%s", err, bl.Behind(), jobIDs(br.Background()))
	}
	if _, _, err = src.Read(ctx, cur); err != nil || bl.Behind() {
		t.Fatalf("after rotation: err=%v behind=%v", err, bl.Behind())
	}
}
