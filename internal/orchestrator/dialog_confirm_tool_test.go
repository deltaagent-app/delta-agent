package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/transcript"
)

// The session of the OpenCode logs these tests write.
const opencodeTestSession = "ses_run"

// opencodeToolScreen is OpenCode 2.3.0's approval of the MCP tool read_note
// of the server my_probe, prompt/testdata/opencode_mcp_underscore.
func opencodeToolScreen(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "prompt", "testdata", "opencode_mcp_underscore.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// opencodeScript is an execute item running code, as OpenCode 2.3.0 writes
// it while a tool call of the script waits for its approval.
func opencodeScript(id, code string) string {
	b, err := json.Marshal(map[string]any{
		"type": "tool", "id": id, "name": "execute", "executed": false,
		"state": map[string]any{"status": "running", "input": map[string]any{"code": code}, "metadata": map[string]any{}},
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// opencodeDirect is a tool item as OpenCode 2.3.0 writes a call of an MCP
// server with "codemode": false while its approval is asked: named as the
// approval names it.
func opencodeDirect(id, name string) string {
	return `{"type":"tool","id":"` + id + `","name":"` + name + `","executed":false,` +
		`"state":{"status":"running","input":{"text":"n1"},"metadata":{}}}`
}

// fakeMCPServers makes the run's OpenCode server list the MCP servers of
// lists for a directory, and fail for any other; it counts the look-ups.
func fakeMCPServers(o *Orchestrator, lists map[string][]string) *atomic.Int32 {
	var n atomic.Int32
	o.opencodeMCPList = func(_ context.Context, src runLog, dir string) ([]string, error) {
		n.Add(1)
		if list, ok := lists[dir]; ok && src.kind == "opencode" {
			return list, nil
		}
		return nil, fmt.Errorf("no OpenCode server for %s in %q", src.kind, dir)
	}
	return &n
}

// opencodeLog writes an OpenCode 2.3 database whose session's current turn
// holds the tool items given as JSON, and returns its path.
func opencodeLog(t *testing.T, items ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE session_v2 (id text PRIMARY KEY, parent_id text, directory text NOT NULL, time_created integer NOT NULL)`,
		`CREATE TABLE session_message (id text PRIMARY KEY, session_id text NOT NULL, type text NOT NULL,
			seq integer NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL)`,
		`INSERT INTO session_v2 VALUES ('` + opencodeTestSession + `', NULL, '/repo', 1)`,
		`INSERT INTO session_message VALUES ('msg_u', '` + opencodeTestSession + `', 'user', 1, 1, 1, '{"text":"call the tool"}')`,
		`INSERT INTO session_message VALUES ('msg_a', '` + opencodeTestSession + `', 'assistant', 2, 2, 2,
			'{"time":{"created":2},"content":[` + strings.ReplaceAll(strings.Join(items, ","), "'", "''") + `]}')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return path
}

// setOpenCodeRun makes the task's live run an OpenCode one whose log is at
// path.
func setOpenCodeRun(o *Orchestrator, id, path string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	run := &o.active[id].run
	run.AgentKind, run.AgentSessionID, run.TranscriptPath = "opencode", opencodeTestSession, path
}

func TestConfirmTool(t *testing.T) {
	req := &model.DialogRequest{Kind: model.DialogRequestTool, Name: "my_probe_read_note"}
	split := func(id, server, tool string) transcript.PendingTool {
		return transcript.PendingTool{ID: id, Name: server + "_" + tool, Server: server, Tool: tool}
	}
	// A direct call the run's MCP servers split (splitDirectTools).
	direct := func(id, server, tool string) transcript.PendingTool {
		c := split(id, server, tool)
		c.Direct, c.Dir = true, "/repo"
		return c
	}
	cases := []struct {
		name         string
		calls        []transcript.PendingTool
		answered     map[string]bool
		server, tool string
		id           string
		isDirect     bool
		err          error
	}{
		{"one call", []transcript.PendingTool{split("a", "my_probe", "read_note")}, nil, "my_probe", "read_note", "a", false, nil},
		{"one of several", []transcript.PendingTool{split("a", "probe", "echo"), split("b", "my_probe", "read_note"), {ID: "c", Name: "shell"}}, nil, "my_probe", "read_note", "b", false, nil},
		{"the same tool twice", []transcript.PendingTool{split("a", "my_probe", "read_note"), split("a", "my_probe", "read_note")}, nil, "my_probe", "read_note", "a", false, nil},
		{"no call", nil, nil, "", "", "", false, errNotLogged},
		{"another tool", []transcript.PendingTool{split("a", "probe", "echo")}, nil, "", "", "", false, errNotLogged},
		// The name fits two servers: my/probe_read_note and my_probe/read_note.
		{"two splits", []transcript.PendingTool{split("a", "my_probe", "read_note"), split("b", "my", "probe_read_note")}, nil, "", "", "", false, errNotNamed},
		// A server whose tools OpenCode exposes directly logs the call as the
		// dialog names it; one the run's MCP servers did not split is whole.
		{"a direct call left whole", []transcript.PendingTool{split("a", "my_probe", "read_note"), {ID: "b", Name: "my_probe_read_note", Direct: true}}, nil, "", "", "", false, errNotNamed},
		{"only a direct call left whole", []transcript.PendingTool{{ID: "b", Name: "my_probe_read_note", Direct: true}}, nil, "", "", "", false, errNotNamed},
		// A script that picks its tool at run time may be what asks.
		{"a script the log cannot read", []transcript.PendingTool{split("a", "my_probe", "read_note"), {ID: "b", Unknown: true}}, nil, "", "", "", false, errNotNamed},
		{"a tool no rule can name", []transcript.PendingTool{{ID: "a", Name: "my_probe_read_note", Server: "my_probe", Tool: "read note"}}, nil, "", "", "", false, errNotNamed},
		// A direct call, split by the run's MCP servers, asks once: one a
		// rule answered is not counted again; a script's call is.
		{"a direct call", []transcript.PendingTool{direct("a", "my_probe", "read_note")}, nil, "my_probe", "read_note", "a", true, nil},
		{"a direct call and a script", []transcript.PendingTool{split("a", "my_probe", "read_note"), direct("b", "my_probe", "read_note")}, nil, "my_probe", "read_note", "a", false, nil},
		{"a direct call answered", []transcript.PendingTool{direct("a", "my_probe", "read_note")}, map[string]bool{"a": true}, "", "", "", false, errNotLogged},
		{"a direct call answered and a new one", []transcript.PendingTool{direct("a", "my_probe", "read_note"), direct("b", "my_probe", "read_note")}, map[string]bool{"a": true}, "my_probe", "read_note", "b", true, nil},
		{"a script answered", []transcript.PendingTool{split("a", "my_probe", "read_note")}, map[string]bool{"a": true}, "my_probe", "read_note", "a", false, nil},
		{"a direct call split otherwise", []transcript.PendingTool{split("a", "my_probe", "read_note"), direct("b", "my", "probe_read_note")}, nil, "", "", "", false, errNotNamed},
	}
	for _, c := range cases {
		got, id, isDirect, err := confirmTool(req, c.calls, c.answered)
		switch {
		case c.err != nil:
			if !errors.Is(err, c.err) {
				t.Errorf("%s: err = %v, want %v", c.name, err, c.err)
			}
		case err != nil:
			t.Errorf("%s: %v", c.name, err)
		case got.Server != c.server || got.Tool != c.tool || got.Name != req.Name || id != c.id || isDirect != c.isDirect:
			t.Errorf("%s: = %+v, %s, direct %v; want %s/%s from %s", c.name, got, id, isDirect, c.server, c.tool, c.id)
		}
	}
	if req.Server != "" || req.Tool != "" {
		t.Fatal("confirmTool changed the request it was given")
	}
	for _, r := range []*model.DialogRequest{
		{Kind: model.DialogRequestTool, Server: "probe"},
		{Kind: model.DialogRequestTool, Name: "my_probe_read_note", Server: "my_probe", Tool: "read_note"},
		{Kind: model.DialogRequestCommand, Lines: []string{"go test"}},
	} {
		if _, _, _, err := confirmTool(r, []transcript.PendingTool{split("a", "my_probe", "read_note")}, nil); err == nil {
			t.Errorf("%+v was confirmed as an unsplit tool", r)
		}
	}
}

// OpenCode's approval of an MCP tool is answered by a rule for that tool
// once its log splits the name, and only by a rule for the server the log
// names: "my_probe_read_note" read as my/probe_read_note would be allowed by
// a rule for the server my.
func TestRuleSplitsOpenCodeToolFromItsLog(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	const id = "tsk_opencode_tool"
	proj, _ := newRuleProject(t, o, id)
	runID := liveWebhookRun(t, o, id)
	d := prompt.Parse("opencode", opencodeToolScreen(t))
	if d == nil || d.Request == nil || d.Request.Name != "my_probe_read_note" || d.Request.Server != "" {
		t.Fatalf("dialog = %+v; want the tool's name and no server", d)
	}
	// A rule for the server the name starts with, which is not the call's.
	if _, err := o.CreateDialogRule(ctx, proj.ID, DialogRuleInput{Kind: strp("tool"), Pattern: strp("my/probe_*")}); err != nil {
		t.Fatal(err)
	}
	log := opencodeLog(t, opencodeScript("call_exec", "return await tools.my_probe.read_note({ text: \"n2\" })"))
	setOpenCodeRun(o, id, log)
	if claim, outcome := o.claimRule(id, runID, proj.ID, d, claimOffer); outcome != ruleNone || claim != nil {
		t.Fatalf("a rule for the server my = %v, %+v; want none", outcome, claim)
	}

	if _, err := o.CreateDialogRule(ctx, proj.ID, DialogRuleInput{Kind: strp("tool"), Pattern: strp("my_probe/read_*")}); err != nil {
		t.Fatal(err)
	}
	claim, outcome := o.claimRule(id, runID, proj.ID, d, claimOffer)
	if outcome != ruleClaimed || !claim.logged || claim.call != "call_exec" ||
		claim.dialog.Request.Server != "my_probe" || claim.dialog.Request.Tool != "read_note" || claim.rule.Pattern != "my_probe/read_*" {
		t.Fatalf("claim = %v, %+v", outcome, claim)
	}
	if d.Request.Server != "" {
		t.Fatal("claimRule changed the dialog it was given")
	}

	// The same call, read with a script that may call anything, or with a
	// second call the name fits, is not split.
	fakeMCPServers(o, map[string][]string{"/repo": {"my", "my_probe"}})
	for name, items := range map[string][]string{
		"a script the log cannot read": {opencodeScript("call_exec", "return await tools.my_probe.read_note({})"), opencodeScript("call_dyn", "return await tools[s][t]({})")},
		"two servers the name fits":    {opencodeScript("call_exec", "await tools.my_probe.read_note({}); await tools.my.probe_read_note({})")},
		"a direct call of the name":    {opencodeScript("call_exec", "return await tools.my_probe.read_note({})"), `{"type":"tool","id":"call_direct","name":"my_probe_read_note","state":{"status":"running","input":{}}}`},
	} {
		o.mu.Lock()
		o.active[id].ruleAnswering = ""
		o.mu.Unlock()
		setOpenCodeRun(o, id, opencodeLog(t, items...))
		if claim, outcome := o.claimRule(id, runID, proj.ID, d, claimOffer); outcome != ruleNone {
			t.Errorf("%s: = %v, %+v; want none", name, outcome, claim)
		}
	}
}

// A dialog just read, whose call is not in the log yet, is held for the log
// to be read again, as a wrapped command is; one offered to a new rule is
// left alone.
func TestOpenCodeToolWaitsForItsLog(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	const id = "tsk_opencode_tool_wait"
	proj, _ := newRuleProject(t, o, id)
	runID := liveWebhookRun(t, o, id)
	if _, err := o.CreateDialogRule(ctx, proj.ID, DialogRuleInput{Kind: strp("tool"), Pattern: strp("my_probe")}); err != nil {
		t.Fatal(err)
	}
	d := prompt.Parse("opencode", opencodeToolScreen(t))
	setOpenCodeRun(o, id, opencodeLog(t))
	if _, outcome := o.claimRule(id, runID, proj.ID, d, claimOffer); outcome != ruleNone {
		t.Fatalf("offer without the call = %v; want none", outcome)
	}
	if _, outcome := o.claimRule(id, runID, proj.ID, d, claimFresh); outcome != ruleConfirming {
		t.Fatalf("fresh dialog without the call = %v; want it held for the log", outcome)
	}
	o.mu.Lock()
	confirming := o.active[id].ruleConfirming
	o.mu.Unlock()
	if confirming != d.ID {
		t.Fatalf("confirming = %q, want %s", confirming, d.ID)
	}
	setOpenCodeRun(o, id, opencodeLog(t, opencodeScript("call_exec", "return await tools.my_probe.read_note({})")))
	claim, outcome := o.claimRule(id, runID, proj.ID, d, claimRetry)
	if outcome != ruleClaimed || claim.dialog.Request.Server != "my_probe" {
		t.Fatalf("retry with the call = %v, %+v", outcome, claim)
	}

	// No tool rule: the log is not read, and nothing is held.
	const other = "tsk_opencode_tool_norule"
	proj2, _ := newRuleProject(t, o, other)
	runID2 := liveWebhookRun(t, o, other)
	if _, err := o.CreateDialogRule(ctx, proj2.ID, DialogRuleInput{Kind: strp("command"), Pattern: strp("go test ./...")}); err != nil {
		t.Fatal(err)
	}
	setOpenCodeRun(o, other, opencodeLog(t))
	if _, outcome := o.claimRule(other, runID2, proj2.ID, d, claimFresh); outcome != ruleNone {
		t.Fatalf("without a tool rule = %v; want none", outcome)
	}
}

// The log is read again right before a rule's keys go out. An OpenCode
// script asks once for each call it makes, so the same call may be answered
// again.
func TestRecheckTool(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, nil)
	const id = "tsk_recheck_tool"
	newRuleProject(t, o, id)
	runID := liveWebhookRun(t, o, id)
	req := &model.DialogRequest{Kind: model.DialogRequestTool, Name: "my_probe_read_note", Server: "my_probe", Tool: "read_note"}

	setOpenCodeRun(o, id, opencodeLog(t, opencodeScript("call_exec", "for (const n of ['a', 'b']) await tools.my_probe.read_note({ text: n })")))
	for range 2 {
		if call, err := o.recheckRequest(id, runID, req); err != nil || call != "call_exec" {
			t.Fatalf("recheck = %q, %v; want call_exec", call, err)
		}
	}
	setOpenCodeRun(o, id, opencodeLog(t, opencodeScript("call_exec", "await tools.my.probe_read_note({})")))
	if _, err := o.recheckRequest(id, runID, req); err == nil {
		t.Fatal("recheck passed on a log that splits the name otherwise")
	}
	setOpenCodeRun(o, id, "")
	if _, err := o.recheckRequest(id, runID, req); err == nil {
		t.Fatal("recheck passed without a log")
	}
}

func TestShownDialogKeepsTheSplitTool(t *testing.T) {
	shown := &model.Dialog{ID: "d1", Request: &model.DialogRequest{Kind: model.DialogRequestTool, Name: "my_probe_read_note"}}
	split := withRequest(shown, &model.DialogRequest{Kind: model.DialogRequestTool, Name: "my_probe_read_note", Server: "my_probe", Tool: "read_note"})
	if got := shownDialog(nil, shown, &ruleClaim{dialog: split}); got.Request.Server != "my_probe" {
		t.Fatalf("with a claim: %+v", got.Request)
	}
	if got := shownDialog(split, shown, nil); got.Request.Server != "my_probe" || got.Request.Tool != "read_note" {
		t.Fatalf("read again: %+v", got.Request)
	}
	other := &model.Dialog{ID: "d2", Request: shown.Request}
	if got := shownDialog(split, other, nil); got.Request.Server != "" {
		t.Fatalf("another dialog took the split: %+v", got.Request)
	}
}

// A rule answers OpenCode's MCP approval through the same path a person's
// answer takes, and records the tool the log named.
func TestRuleAnswersOpenCodeTool(t *testing.T) {
	o, _, fake := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_rule_opencode_tool"
	proj, _ := newRuleProject(t, o, id)
	// The agent starts blocked on a question no rule answers, then asks for
	// the tool.
	fake.setPermission(permissionScreen("make deploy"))
	if _, err := o.StartTask(ctx, id); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if _, err := o.CreateDialogRule(ctx, proj.ID, DialogRuleInput{Kind: strp("tool"), Pattern: strp("my_probe/read_*")}); err != nil {
		t.Fatal(err)
	}
	setOpenCodeRun(o, id, opencodeLog(t, opencodeScript("call_exec", "return await tools.my_probe.read_note({ text: \"n2\" })")))
	run, err := o.st.LatestRun(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	screen := opencodeToolScreen(t)
	fake.setPermission(screen)
	o.setPending(id, run.ID, "", prompt.Parse("opencode", screen))

	deadline := time.Now().Add(testWaitBound(t) + 5*time.Second)
	for !timelineHas(t, o, id, "dialog.answer") {
		if time.Now().After(deadline) {
			t.Fatalf("the rule did not answer the tool; keys sent %v", fake.sentKeys())
		}
		time.Sleep(10 * time.Millisecond)
	}
	ev := waitTimelineEvent(t, o, id, "dialog.answer")
	if ev["by"] != "rule" || ev["server"] != "my_probe" || ev["tool"] != "read_note" || ev["call"] != "call_exec" {
		t.Fatalf("dialog.answer = %v", ev)
	}
}

// The direct calls of the dialog's name are split by the MCP servers the
// run's OpenCode server has configured for their session, looked up once
// per directory, and only when the split can decide.
func TestSplitDirectTools(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, nil)
	src := runLog{kind: "opencode", pane: "pane_x"}
	const name = "my_probe_read_note"
	direct := func(id, name, dir string) transcript.PendingTool {
		return transcript.PendingTool{ID: id, Name: name, Direct: true, Dir: dir}
	}
	script := transcript.PendingTool{ID: "b", Name: name, Server: "my_probe", Tool: "read_note"}
	n := fakeMCPServers(o, map[string][]string{
		"/repo":  {"context7", "my_probe", "my.dot", "probe", "treg"},
		"/two":   {"my", "my_probe"},
		"/none":  {"probe"},
		"/empty": {},
	})

	calls := []transcript.PendingTool{direct("a", name, "/repo"), script, direct("c", name, "/repo"), direct("d", "probe_echo", "/repo"), {ID: "e", Name: "shell", Direct: true, Dir: "/repo"}}
	before := slices.Clone(calls)
	got, err := o.splitDirectTools(src, name, calls, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(calls)
	want[0].Server, want[0].Tool = "my_probe", "read_note"
	want[2].Server, want[2].Tool = "my_probe", "read_note"
	if !reflect.DeepEqual(got, want) || n.Load() != 1 {
		t.Fatalf("split = %+v after %d look-ups; want %+v after one", got, n.Load(), want)
	}
	if !reflect.DeepEqual(calls, before) {
		t.Fatal("splitDirectTools changed the calls it was given")
	}

	// Nothing to split, or a script that leaves the request unnamed anyway:
	// no look-up.
	n.Store(0)
	for label, calls := range map[string][]transcript.PendingTool{
		"no direct call":         {script},
		"another name":           {direct("d", "probe_echo", "/repo")},
		"answered by a rule":     {direct("a", name, "/two")},
		"a script the log hides": {direct("a", name, "/two"), {ID: "x", Unknown: true}},
	} {
		got, err := o.splitDirectTools(src, name, calls, map[string]bool{"a": label == "answered by a rule"})
		if err != nil || !reflect.DeepEqual(got, calls) {
			t.Errorf("%s: = %+v, %v; want the calls as they were", label, got, err)
		}
	}
	if n.Load() != 0 {
		t.Fatalf("%d look-ups without a direct call to split", n.Load())
	}

	// Two servers that fit, none, servers that cannot be read, or a call
	// without its session's directory leave the request unnamed.
	for label, dir := range map[string]string{
		"two servers fit": "/two", "no server fits": "/none", "no servers": "/empty",
		"the servers cannot be read": "/gone", "no directory": "",
	} {
		if got, err := o.splitDirectTools(src, name, []transcript.PendingTool{script, direct("a", name, dir)}, nil); !errors.Is(err, errNotNamed) {
			t.Errorf("%s: = %+v, %v; want errNotNamed", label, got, err)
		}
	}
	// Each session is split by its own directory's servers.
	if _, err := o.splitDirectTools(src, name, []transcript.PendingTool{direct("a", name, "/repo"), direct("c", name, "/two")}, nil); !errors.Is(err, errNotNamed) {
		t.Fatalf("a subagent in a directory where two servers fit: %v; want errNotNamed", err)
	}
}

// A direct call (an MCP server with "codemode": false) is answered by a
// rule for the server and tool that exactly one of the run's configured MCP
// servers names, and by no rule when two of them fit the name.
func TestRuleSplitsDirectOpenCodeTool(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	const id = "tsk_opencode_direct"
	proj, _ := newRuleProject(t, o, id)
	runID := liveWebhookRun(t, o, id)
	d := prompt.Parse("opencode", opencodeToolScreen(t))
	for _, pattern := range []string{"my/probe_*", "my_probe/read_*"} {
		if _, err := o.CreateDialogRule(ctx, proj.ID, DialogRuleInput{Kind: strp("tool"), Pattern: strp(pattern)}); err != nil {
			t.Fatal(err)
		}
	}
	setOpenCodeRun(o, id, opencodeLog(t, opencodeDirect("call_direct", "my_probe_read_note")))
	claim := func(servers ...string) (*ruleClaim, ruleOutcome) {
		o.mu.Lock()
		o.active[id].ruleAnswering = ""
		o.mu.Unlock()
		fakeMCPServers(o, map[string][]string{"/repo": servers})
		return o.claimRule(id, runID, proj.ID, d, claimOffer)
	}

	// The servers OpenCode 2.3.0 listed for the probe project.
	c, outcome := claim("context7", "my_probe", "my.dot", "probe", "treg")
	if outcome != ruleClaimed || !c.logged || c.call != "call_direct" || c.rule.Pattern != "my_probe/read_*" ||
		c.dialog.Request.Server != "my_probe" || c.dialog.Request.Tool != "read_note" {
		t.Fatalf("claim = %v, %+v", outcome, c)
	}
	if d.Request.Server != "" {
		t.Fatal("claimRule changed the dialog it was given")
	}
	// With only my configured, the call is my's tool probe_read_note, and
	// the rule for my answers it.
	if c, outcome := claim("my", "probe"); outcome != ruleClaimed || c.rule.Pattern != "my/probe_*" ||
		c.dialog.Request.Server != "my" || c.dialog.Request.Tool != "probe_read_note" {
		t.Fatalf("with my configured: %v, %+v", outcome, c)
	}
	// my and my_probe both fit: either may be asking.
	if c, outcome := claim("my", "my_probe"); outcome != ruleNone {
		t.Fatalf("two servers fit: %v, %+v; want none", outcome, c)
	}
	if c, outcome := claim(); outcome != ruleNone {
		t.Fatalf("no servers: %v, %+v; want none", outcome, c)
	}
	o.mu.Lock()
	o.active[id].ruleAnswering = ""
	o.mu.Unlock()
	fakeMCPServers(o, nil)
	if c, outcome := o.claimRule(id, runID, proj.ID, d, claimOffer); outcome != ruleNone {
		t.Fatalf("servers that cannot be read: %v, %+v; want none", outcome, c)
	}
}

// A rule answers a direct call through the path a person's answer takes,
// records the tool it split, and does not answer that call again: a direct
// call asks once.
func TestRuleAnswersDirectOpenCodeTool(t *testing.T) {
	o, _, fake := newResumeTest(t, false)
	ctx := context.Background()
	const id = "tsk_rule_opencode_direct"
	proj, _ := newRuleProject(t, o, id)
	fakeMCPServers(o, map[string][]string{"/repo": {"context7", "my_probe", "probe"}})
	fake.setPermission(permissionScreen("make deploy"))
	if _, err := o.StartTask(ctx, id); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if _, err := o.CreateDialogRule(ctx, proj.ID, DialogRuleInput{Kind: strp("tool"), Pattern: strp("my_probe/read_*")}); err != nil {
		t.Fatal(err)
	}
	setOpenCodeRun(o, id, opencodeLog(t, opencodeDirect("call_direct", "my_probe_read_note")))
	run, err := o.st.LatestRun(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	screen := opencodeToolScreen(t)
	fake.setPermission(screen)
	d := prompt.Parse("opencode", screen)
	o.setPending(id, run.ID, "", d)

	deadline := time.Now().Add(testWaitBound(t) + 5*time.Second)
	for !timelineHas(t, o, id, "dialog.answer") {
		if time.Now().After(deadline) {
			t.Fatalf("the rule did not answer the direct tool; keys sent %v", fake.sentKeys())
		}
		time.Sleep(10 * time.Millisecond)
	}
	ev := waitTimelineEvent(t, o, id, "dialog.answer")
	if ev["by"] != "rule" || ev["server"] != "my_probe" || ev["tool"] != "read_note" || ev["call"] != "call_direct" {
		t.Fatalf("dialog.answer = %v", ev)
	}
	o.mu.Lock()
	ar := o.active[id]
	answered, src := maps.Clone(ar.ruleCalls), o.runLogOf(ar.run)
	o.mu.Unlock()
	if !answered["call_direct"] {
		t.Fatal("the direct call a rule answered is not counted as answered")
	}
	// The call is still open in the log while its tool runs: the same
	// approval drawn again is not the rule's.
	named, call, _, err := o.confirmRequest(src, asShown(d.Request), answered)
	if !errors.Is(err, errNotLogged) {
		t.Fatalf("the answered call read again = %+v, %s, %v; want errNotLogged", named, call, err)
	}
}
