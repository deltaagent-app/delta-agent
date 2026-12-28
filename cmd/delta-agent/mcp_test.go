package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

func runMCPLines(t *testing.T, cli apiCLI, args []string, inputs ...string) ([]map[string]any, string) {
	t.Helper()
	var inBuf bytes.Buffer
	for _, line := range inputs {
		inBuf.WriteString(line)
		inBuf.WriteByte('\n')
	}
	var outBuf, errBuf bytes.Buffer
	cli.in = &inBuf
	cli.out = &outBuf
	cli.errOut = &errBuf
	if code := cli.runMCP(context.Background(), args); code != 0 {
		t.Fatalf("runMCP exited %d: %s", code, errBuf.String())
	}
	var msgs []map[string]any
	scanner := bufio.NewScanner(&outBuf)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			t.Fatalf("invalid JSON-RPC response %q: %v", string(line), err)
		}
		msgs = append(msgs, m)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan output: %v", err)
	}
	return msgs, errBuf.String()
}

func TestMCPInitializePingAndErrors(t *testing.T) {
	_, cli, _, _, _ := newTestAPICLI(t, nil, "")
	msgs, _ := runMCPLines(t, cli, nil,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":3,"method":"ping"}`,
		`not-json`,
		`{"jsonrpc":"1.0","id":4,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":5,"method":"nope"}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"does_not_exist"}}`,
	)
	if len(msgs) != 7 {
		t.Fatalf("got %d responses (notification must be silent): %+v", len(msgs), msgs)
	}
	if res := msgs[0]["result"].(map[string]any); res["protocolVersion"] != "2025-06-18" {
		t.Fatalf("init 1 protocolVersion = %v", res["protocolVersion"])
	}
	if res := msgs[1]["result"].(map[string]any); res["protocolVersion"] != mcpDefaultVersion {
		t.Fatalf("init 2 fallback protocolVersion = %v", res["protocolVersion"])
	}
	if msgs[2]["result"] == nil {
		t.Fatalf("ping result = %+v", msgs[2])
	}
	for idx, wantCode := range map[int]float64{
		3: jsonRPCCodeParseError,
		4: jsonRPCCodeInvalidReq,
		5: jsonRPCCodeMethodMissing,
		6: jsonRPCCodeInvalidParams,
	} {
		errObj, ok := msgs[idx]["error"].(map[string]any)
		if !ok || errObj["code"] != wantCode {
			t.Fatalf("msg[%d] = %+v, want error code %v", idx, msgs[idx], wantCode)
		}
	}
}

func TestMCPToolsAndArtifacts(t *testing.T) {
	fake, cli, _, _, _ := newTestAPICLI(t, map[string]string{
		"DELTA_AGENT_TOKEN":      orchestrator.RunTokenPrefix + "agent",
		"DELTA_AGENT_PROJECT_ID": "prj_atlas",
		"DELTA_AGENT_TASK_ID":    "tsk_agent",
	}, "")

	msgs, _ := runMCPLines(t, cli, nil,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"task_new","arguments":{"title":"Demo","prompt":"Do work","autostart":false}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"task_list","arguments":{"all":true,"status":["needs_input"]}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"task_show","arguments":{"id":"tsk_1","include_messages":true}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"task_reply","arguments":{"id":"tsk_1","text":"Go ahead"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"task_approve","arguments":{"id":"tsk_1","dialog_id":"dlg_abc","option":0}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"task_stop","arguments":{"id":"tsk_1"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"task_done","arguments":{"id":"tsk_1","force":true}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"issue_new","arguments":{"title":"Bug","priority":2,"labels":["cli"]}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"issue_list","arguments":{"priority":[2]}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"project_list","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"artifact_list","arguments":{"task_id":"tsk_1"}}}`,
		`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"artifact_get","arguments":{"id":"art_html"}}}`,
		`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"artifact_get","arguments":{"id":"art_img"}}}`,
		`{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"task_approve","arguments":{"id":"tsk_1","option":0}}}`,
		`{"jsonrpc":"2.0","id":16,"method":"tools/call","params":{"name":"task_done","arguments":{"id":"tsk_1","bogus":1}}}`,
	)
	if len(msgs) != 16 {
		t.Fatalf("got %d responses, want 16", len(msgs))
	}
	tools := msgs[0]["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 12 {
		t.Fatalf("tools count = %d, want 12", len(tools))
	}
	// task_approve with option 0 succeeded and kept option 0.
	var foundOption0, foundSourceTask bool
	for _, r := range fake.requests {
		if r.Path == "/api/tasks/tsk_1/answer" && r.Body["option"] == float64(0) && r.Body["dialog_id"] == "dlg_abc" {
			foundOption0 = true
		}
		if r.Path == "/api/issues" && r.Body["source_task_id"] == "tsk_agent" {
			foundSourceTask = true
		}
	}
	if !foundOption0 || !foundSourceTask {
		t.Fatalf("foundOption0=%v foundSourceTask=%v reqs=%+v", foundOption0, foundSourceTask, fake.requests)
	}
	// artifact_get HTML.
	htmlContent := msgs[12]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(htmlContent, "<h1>Hello</h1>") {
		t.Fatalf("artifact_get html = %s", htmlContent)
	}
	// artifact_get image includes base64 image block.
	imgContent := msgs[13]["result"].(map[string]any)["content"].([]any)
	if len(imgContent) != 2 {
		t.Fatalf("artifact_get image blocks = %d, want 2", len(imgContent))
	}
	imgBlock := imgContent[1].(map[string]any)
	if imgBlock["type"] != "image" || imgBlock["mimeType"] != "image/png" || imgBlock["data"] != base64.StdEncoding.EncodeToString(fake.imageBytes) {
		t.Fatalf("img block = %+v", imgBlock)
	}
	// Validation errors return isError: true.
	for _, idx := range []int{14, 15} {
		if res := msgs[idx]["result"].(map[string]any); res["isError"] != true {
			t.Fatalf("msg[%d] expected isError=true: %+v", idx, res)
		}
	}
}

func TestMCPHumanGatesAndConflictErrors(t *testing.T) {
	fake, cli, _, _, _ := newTestAPICLI(t, map[string]string{
		"DELTA_AGENT_TOKEN": orchestrator.RunTokenPrefix + "agent",
	}, "")
	fake.humanGate = true

	msgs, _ := runMCPLines(t, cli, nil,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"task_approve","arguments":{"id":"tsk_1","dialog_id":"dlg_abc","option":0}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"task_done","arguments":{"id":"tsk_1"}}}`,
	)
	for i := range 2 {
		res := msgs[i]["result"].(map[string]any)
		txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
		if res["isError"] != true || !strings.Contains(txt, "human_gate") {
			t.Fatalf("msg[%d] = %+v, want human_gate error", i, res)
		}
	}

	fake.mu.Lock()
	fake.humanGate = false
	fake.dialogStale = true
	fake.rubricBlock = true
	fake.mu.Unlock()

	msgs, _ = runMCPLines(t, cli, nil,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"task_approve","arguments":{"id":"tsk_1","dialog_id":"dlg_old","option":0}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"task_done","arguments":{"id":"tsk_1"}}}`,
	)
	if txt := msgs[0]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string); !strings.Contains(txt, "dialog_changed") {
		t.Fatalf("stale dialog error = %q", txt)
	}
	if txt := msgs[1]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string); !strings.Contains(txt, "rubric_incomplete") {
		t.Fatalf("rubric error = %q", txt)
	}
}

func TestMCPResources(t *testing.T) {
	fake, cli, _, _, _ := newTestAPICLI(t, map[string]string{"DELTA_AGENT_PROJECT_ID": "prj_atlas"}, "")
	msgs, _ := runMCPLines(t, cli, nil,
		`{"jsonrpc":"2.0","id":1,"method":"resources/templates/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"platform://artifacts/art_html"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"platform://artifacts/art_img"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"platform://artifacts/../secret"}}`,
		`{"jsonrpc":"2.0","id":6,"method":"resources/read","params":{"uri":"platform://other/art_html"}}`,
	)
	tpls := msgs[0]["result"].(map[string]any)["resourceTemplates"].([]any)
	if len(tpls) != 1 {
		t.Fatalf("resourceTemplates = %+v", tpls)
	}
	resources := msgs[1]["result"].(map[string]any)["resources"].([]any)
	if len(resources) != 2 {
		t.Fatalf("resources = %+v", resources)
	}
	html := msgs[2]["result"].(map[string]any)["contents"].([]any)[0].(map[string]any)
	if html["mimeType"] != "text/html" || html["text"] != "<h1>Hello</h1>" {
		t.Fatalf("html resource = %+v", html)
	}
	img := msgs[3]["result"].(map[string]any)["contents"].([]any)[0].(map[string]any)
	if img["mimeType"] != "image/png" || img["blob"] != base64.StdEncoding.EncodeToString(fake.imageBytes) {
		t.Fatalf("img resource = %+v", img)
	}
	for _, idx := range []int{4, 5} {
		errObj, ok := msgs[idx]["error"].(map[string]any)
		if !ok || errObj["code"] != float64(jsonRPCCodeInvalidParams) {
			t.Fatalf("invalid URI msg[%d] = %+v", idx, msgs[idx])
		}
	}
}

func TestMCPReadLineLargePayloadAndLimit(t *testing.T) {
	_, cli, _, _, _ := newTestAPICLI(t, nil, "")
	largePrompt := strings.Repeat("a", 200<<10)
	req, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "task_new",
			"arguments": map[string]any{"title": "Big", "prompt": largePrompt},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := runMCPLines(t, cli, nil, string(req))
	if len(msgs) != 1 {
		t.Fatalf("got %d responses", len(msgs))
	}
	res := msgs[0]["result"].(map[string]any)
	if res["isError"] == true {
		t.Fatalf("large payload failed: %+v", res)
	}
	var tv model.TaskView
	txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if err := json.Unmarshal([]byte(txt), &tv); err != nil || len(tv.Prompt) != len(largePrompt) {
		t.Fatalf("prompt length = %d, want %d (err=%v)", len(tv.Prompt), len(largePrompt), err)
	}

	// Oversized line drains cleanly and the following request still succeeds.
	r := bufio.NewReader(strings.NewReader("12345678901\n{\"ok\":true}\n"))
	if _, err := readMCPLine(r, 8); err != errMCPLineTooLong {
		t.Fatalf("err = %v, want errMCPLineTooLong", err)
	}
	next, err := readMCPLine(r, 64)
	if err != nil || string(bytes.TrimSpace(next)) != `{"ok":true}` {
		t.Fatalf("next = %q, err=%v", string(next), err)
	}
}
