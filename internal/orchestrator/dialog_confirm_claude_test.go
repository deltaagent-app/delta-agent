package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/transcript"
)

// The session of the Claude logs and records these tests write.
const claudeToolSession = "c1a0de00-1111-4222-8333-444455556666"

// claudeDottedScreen is Claude Code 2.1.346's approval of the MCP tool
// write_thing of the server demo.dot, prompt/testdata/claude_mcp_dotted.
func claudeDottedScreen(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "prompt", "testdata", "claude_mcp_dotted.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// claudeToolRecord writes the record the run's hook makes of an MCP call
// (as Claude Code 2.1.346 gives the hook its input) to dir.
func claudeToolRecord(t *testing.T, dir, id, server, tool string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"session_id": claudeToolSession, "hook_event_name": "PreToolUse",
		"tool_name": transcript.ClaudeToolName(server, tool), "tool_input": map[string]any{"x": "main"},
		"tool_use_id": id, "mcp_server": map[string]any{"name": server, "source": "dynamic"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "call."+id+transcript.ClaudeRecordExt), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// claudeToolLog writes a Claude log holding the tool_results of ended, and
// returns its path.
func claudeToolLog(t *testing.T, ended ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), claudeToolSession+".jsonl")
	var b strings.Builder
	b.WriteString(`{"type":"user","message":{"role":"user","content":"write the thing"}}` + "\n")
	for _, id := range ended {
		b.WriteString(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + id + `","content":"ok"}]}}` + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// setClaudeRun makes the task's live run read its log at path, and returns
// the folder of the run's MCP call records.
func setClaudeRun(o *Orchestrator, id, path string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	run := &o.active[id].run
	run.AgentKind, run.AgentSessionID, run.TranscriptPath = "claude", claudeToolSession, path
	return o.toolCallRecords(run.ID)
}

func TestConfirmClaudeTool(t *testing.T) {
	req := &model.DialogRequest{Kind: model.DialogRequestTool, Server: "demo.dot", Title: "Write Thing Tool:"}
	call := func(id, server, tool string) transcript.PendingTool {
		return transcript.PendingTool{ID: id, Name: transcript.ClaudeToolName(server, tool), Server: server, Tool: tool}
	}
	cases := []struct {
		name     string
		calls    []transcript.PendingTool
		answered map[string]bool
		tool, id string
		err      error
	}{
		{"one call", []transcript.PendingTool{call("a", "demo.dot", "write_thing")}, nil, "write_thing", "a", nil},
		{"one of several servers", []transcript.PendingTool{call("a", "probe", "echo"), call("b", "demo.dot", "write_thing")}, nil, "write_thing", "b", nil},
		{"the same tool twice", []transcript.PendingTool{call("a", "demo.dot", "write_thing"), call("b", "demo.dot", "write_thing")}, nil, "write_thing", "a", nil},
		// A call a rule answered runs on until its result is logged.
		{"after a call a rule answered", []transcript.PendingTool{call("a", "demo.dot", "read_thing"), call("b", "demo.dot", "write_thing")}, map[string]bool{"a": true}, "write_thing", "b", nil},
		{"no call", nil, nil, "", "", errNotLogged},
		{"another server's call", []transcript.PendingTool{call("a", "probe", "echo")}, nil, "", "", errNotLogged},
		// Either may be the one on screen.
		{"two tools of the server", []transcript.PendingTool{call("a", "demo.dot", "read_thing"), call("b", "demo.dot", "write_thing")}, nil, "", "", errNotNamed},
		{"a record that cannot be read", []transcript.PendingTool{call("a", "demo.dot", "write_thing"), {ID: "call.x.json", Unknown: true}}, nil, "", "", errNotNamed},
		{"a record without the server", []transcript.PendingTool{call("a", "demo.dot", "write_thing"), {ID: "b", Name: "mcp__demo_dot__read_thing"}}, nil, "", "", errNotNamed},
		// demo_dot and demo.dot both name their tools mcp__demo_dot__….
		{"a server named alike", []transcript.PendingTool{call("a", "demo.dot", "write_thing"), call("b", "demo_dot", "read_thing")}, nil, "", "", errNotNamed},
		{"a tool no rule can name", []transcript.PendingTool{call("a", "demo.dot", "_write")}, nil, "", "", errNotNamed},
	}
	for _, c := range cases {
		got, id, err := confirmClaudeTool(req, c.calls, c.answered)
		switch {
		case c.err != nil:
			if !errors.Is(err, c.err) {
				t.Errorf("%s: err = %v, want %v", c.name, err, c.err)
			}
		case err != nil:
			t.Errorf("%s: %v", c.name, err)
		case got.Server != req.Server || got.Tool != c.tool || got.Title != req.Title || id != c.id:
			t.Errorf("%s: = %+v, %s; want %s from %s", c.name, got, id, c.tool, c.id)
		}
	}
	if req.Tool != "" {
		t.Fatal("confirmClaudeTool changed the request it was given")
	}
	// A server whose name only starts like the dialog's is another server.
	short := &model.DialogRequest{Kind: model.DialogRequestTool, Server: "a", Title: "C Tool:"}
	if _, _, err := confirmClaudeTool(short, []transcript.PendingTool{call("x", "a__b", "c")}, nil); !errors.Is(err, errNotLogged) {
		t.Errorf("a__b's call named a's dialog: %v", err)
	}
	for _, r := range []*model.DialogRequest{
		{Kind: model.DialogRequestTool, Server: "demo.dot"},
		{Kind: model.DialogRequestTool, Server: "demo.dot", Title: "Write Thing Tool:", Tool: "write_thing"},
		{Kind: model.DialogRequestTool, Name: "demo_dot_write_thing"},
	} {
		if _, _, err := confirmClaudeTool(r, []transcript.PendingTool{call("a", "demo.dot", "write_thing")}, nil); err == nil {
			t.Errorf("%+v was named as Claude's tool", r)
		}
	}
}

// Claude's MCP approval is answered by a rule for some of the server's
// tools once the run's record of the call names the tool, and only then; a
// rule for the whole server needs no record.
func TestRuleNamesClaudeToolFromItsRecords(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	const id = "tsk_claude_tool"
	proj, _ := newRuleProject(t, o, id)
	runID := liveWebhookRun(t, o, id)
	d := prompt.Parse("claude", claudeDottedScreen(t))
	if d == nil || d.Request == nil || d.Request.Server != "demo.dot" || d.Request.Tool != "" || d.Request.Title == "" {
		t.Fatalf("dialog = %+v; want the server and the title", d)
	}
	records := setClaudeRun(o, id, claudeToolLog(t, "toolu_ended"))
	reset := func() {
		o.mu.Lock()
		o.active[id].ruleAnswering = ""
		o.mu.Unlock()
	}

	// Without a record folder nothing names the tool, and nothing waits.
	if _, err := o.CreateDialogRule(ctx, proj.ID, DialogRuleInput{Kind: strp("tool"), Pattern: strp("demo.dot/read_*")}); err != nil {
		t.Fatal(err)
	}
	if claim, outcome := o.claimRule(id, runID, proj.ID, d, claimFresh); outcome != ruleNone {
		t.Fatalf("without records = %v, %+v; want none", outcome, claim)
	}

	claudeToolRecord(t, records, "toolu_ended", "demo.dot", "read_thing")
	claudeToolRecord(t, records, "toolu_write", "demo.dot", "write_thing")
	if claim, outcome := o.claimRule(id, runID, proj.ID, d, claimOffer); outcome != ruleNone {
		t.Fatalf("a rule for another tool = %v, %+v; want none", outcome, claim)
	}
	if _, err := os.Stat(filepath.Join(records, "call.toolu_ended.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the ended call's record was kept: %v", err)
	}

	if _, err := o.CreateDialogRule(ctx, proj.ID, DialogRuleInput{Kind: strp("tool"), Pattern: strp("demo.dot/write_*")}); err != nil {
		t.Fatal(err)
	}
	claim, outcome := o.claimRule(id, runID, proj.ID, d, claimOffer)
	if outcome != ruleClaimed || !claim.logged || claim.call != "toolu_write" ||
		claim.dialog.Request.Tool != "write_thing" || claim.rule.Pattern != "demo.dot/write_*" {
		t.Fatalf("claim = %v, %+v", outcome, claim)
	}
	if d.Request.Tool != "" {
		t.Fatal("claimRule changed the dialog it was given")
	}

	// A second open call of the server, another tool: either may ask.
	reset()
	claudeToolRecord(t, records, "toolu_read", "demo.dot", "read_thing")
	if claim, outcome := o.claimRule(id, runID, proj.ID, d, claimOffer); outcome != ruleNone {
		t.Fatalf("two tools open = %v, %+v; want none", outcome, claim)
	}

	// A rule for the whole server answers as the screen shows it.
	const whole = "tsk_claude_tool_whole"
	proj2, _ := newRuleProject(t, o, whole)
	runID2 := liveWebhookRun(t, o, whole)
	setClaudeRun(o, whole, claudeToolLog(t))
	if _, err := o.CreateDialogRule(ctx, proj2.ID, DialogRuleInput{Kind: strp("tool"), Pattern: strp("demo.dot")}); err != nil {
		t.Fatal(err)
	}
	claim, outcome = o.claimRule(whole, runID2, proj2.ID, d, claimFresh)
	if outcome != ruleClaimed || claim.logged || claim.dialog.Request.Tool != "" {
		t.Fatalf("a rule for the server = %v, %+v", outcome, claim)
	}
}

// A dialog whose server no record names yet is held for the records to be
// read again, as a wrapped command waits for its log.
func TestClaudeToolWaitsForItsRecord(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	const id = "tsk_claude_tool_wait"
	proj, _ := newRuleProject(t, o, id)
	runID := liveWebhookRun(t, o, id)
	if _, err := o.CreateDialogRule(ctx, proj.ID, DialogRuleInput{Kind: strp("tool"), Pattern: strp("demo.dot/write_*")}); err != nil {
		t.Fatal(err)
	}
	d := prompt.Parse("claude", claudeDottedScreen(t))
	records := setClaudeRun(o, id, claudeToolLog(t))
	claudeToolRecord(t, records, "toolu_other", "probe", "echo")
	if _, outcome := o.claimRule(id, runID, proj.ID, d, claimFresh); outcome != ruleConfirming {
		t.Fatalf("fresh dialog without its call = %v; want it held", outcome)
	}
	claudeToolRecord(t, records, "toolu_write", "demo.dot", "write_thing")
	claim, outcome := o.claimRule(id, runID, proj.ID, d, claimRetry)
	if outcome != ruleClaimed || claim.dialog.Request.Tool != "write_thing" {
		t.Fatalf("retry with the call = %v, %+v", outcome, claim)
	}
}

// The records are read again right before a rule's keys go out, and the
// call then counts as answered: a Claude MCP call asks once.
func TestRecheckClaudeTool(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, nil)
	const id = "tsk_recheck_claude_tool"
	newRuleProject(t, o, id)
	runID := liveWebhookRun(t, o, id)
	records := setClaudeRun(o, id, claudeToolLog(t))
	claudeToolRecord(t, records, "toolu_write", "demo.dot", "write_thing")
	req := &model.DialogRequest{Kind: model.DialogRequestTool, Server: "demo.dot", Title: "Write Thing Tool:", Tool: "write_thing"}
	if call, err := o.recheckRequest(id, runID, req); err != nil || call != "toolu_write" {
		t.Fatalf("recheck = %q, %v; want toolu_write", call, err)
	}
	if _, err := o.recheckRequest(id, runID, req); err == nil {
		t.Fatal("the answered call was named again")
	}
	// The next call of the server is named while the answered one runs.
	claudeToolRecord(t, records, "toolu_read", "demo.dot", "read_thing")
	read := &model.DialogRequest{Kind: model.DialogRequestTool, Server: "demo.dot", Title: "Read Thing Tool:", Tool: "read_thing"}
	if call, err := o.recheckRequest(id, runID, read); err != nil || call != "toolu_read" {
		t.Fatalf("recheck of the next call = %q, %v", call, err)
	}
}

func TestShownDialogKeepsClaudesTool(t *testing.T) {
	shown := &model.Dialog{ID: "d1", Request: &model.DialogRequest{Kind: model.DialogRequestTool, Server: "demo.dot", Title: "Write Thing Tool:"}}
	named := withRequest(shown, &model.DialogRequest{Kind: model.DialogRequestTool, Server: "demo.dot", Title: "Write Thing Tool:", Tool: "write_thing"})
	if got := shownDialog(named, shown, nil); got.Request.Tool != "write_thing" {
		t.Fatalf("read again: %+v", got.Request)
	}
	if asShown(named.Request).Tool != "" {
		t.Fatal("asShown kept the tool the records named")
	}
	codex := &model.DialogRequest{Kind: model.DialogRequestTool, Server: "probe", Tool: "echo"}
	if asShown(codex) != codex {
		t.Fatal("asShown dropped the tool Codex's dialog names")
	}
}

// startClaudeToolTask starts a Claude task blocked on a question no rule
// answers, makes a rule for some of demo.dot's tools, records an open call
// of tool, and shows the approval of demo.dot's write_thing. It returns the
// fake herdr.
func startClaudeToolTask(t *testing.T, id, tool string) (*Orchestrator, *resumeFakeHerdr) {
	t.Helper()
	o, _, fake := newResumeTest(t, false)
	ctx := context.Background()
	proj, _ := newRuleProject(t, o, id)
	fake.setPermission(permissionScreen("make deploy"))
	if _, err := o.StartTask(ctx, id); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	run, err := o.st.LatestRun(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	// The run was started with its hook.
	var settings string
	if files := fake.hookSettingsFiles(); len(files) == 1 {
		settings = files[0]
	}
	raw, err := os.ReadFile(settings)
	if err != nil || !strings.Contains(string(raw), `"PreToolUse"`) || !strings.Contains(string(raw), toolHookScript) {
		t.Fatalf("settings %q = %s, %v; want the run's hook", settings, raw, err)
	}
	if _, err := o.CreateDialogRule(ctx, proj.ID, DialogRuleInput{Kind: strp("tool"), Pattern: strp("demo.dot/write_*")}); err != nil {
		t.Fatal(err)
	}
	records := setClaudeRun(o, id, claudeToolLog(t))
	if info, err := os.Stat(records); err != nil || !info.IsDir() {
		t.Fatalf("record folder: %v", err)
	}
	claudeToolRecord(t, records, "toolu_"+tool, "demo.dot", tool)
	screen := claudeDottedScreen(t)
	fake.setPermission(screen)
	o.setPending(id, run.ID, "", prompt.Parse("claude", screen))
	return o, fake
}

// A rule for some of a server's tools answers Claude's approval of one of
// them through the same path a person's answer takes, and records the tool
// the run's record named.
func TestRuleAnswersClaudeTool(t *testing.T) {
	const id = "tsk_rule_claude_tool"
	o, fake := startClaudeToolTask(t, id, "write_thing")
	deadline := time.Now().Add(testWaitBound(t) + 5*time.Second)
	for !timelineHas(t, o, id, "dialog.answer") {
		if time.Now().After(deadline) {
			t.Fatalf("the rule did not answer the tool; keys sent %v", fake.sentKeys())
		}
		time.Sleep(10 * time.Millisecond)
	}
	ev := waitTimelineEvent(t, o, id, "dialog.answer")
	if ev["by"] != "rule" || ev["server"] != "demo.dot" || ev["tool"] != "write_thing" || ev["call"] != "toolu_write_thing" {
		t.Fatalf("dialog.answer = %v", ev)
	}
	if got := fake.permissionAnswers(); len(got) != 1 || got[0] != 0 {
		t.Fatalf("answers = %v, want the allow-once option", got)
	}
}

// The same approval for another tool of the server stays with a person,
// who is told of it.
func TestRuleLeavesClaudesOtherToolToAPerson(t *testing.T) {
	const id = "tsk_rule_claude_other_tool"
	o, fake := startClaudeToolTask(t, id, "read_thing")
	deadline := time.Now().Add(testWaitBound(t) + 5*time.Second)
	for !notifiedOf(fake, "Write Thing") {
		if time.Now().After(deadline) {
			t.Fatalf("nobody was notified of the dialog; notices %+v", fake.notificationCalls())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := fake.permissionAnswers(); len(got) != 0 {
		t.Fatalf("answers = %v, want none", got)
	}
	if timelineHas(t, o, id, "dialog.answer") {
		t.Fatal("an answer was recorded")
	}
}

// notifiedOf reports whether a desktop notice mentions text.
func notifiedOf(fake *resumeFakeHerdr, text string) bool {
	for _, n := range fake.notificationCalls() {
		if strings.Contains(n.Body, text) || strings.Contains(n.Title, text) {
			return true
		}
	}
	return false
}
