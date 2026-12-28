package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
)

// TestStatusLinesCarryTheirCode checks that a status line Delta Agent writes is
// stored with its code and values beside the English, and that the values
// read back from the database word the same English.
func TestStatusLinesCarryTheirCode(t *testing.T) {
	o, project, _, _ := newSubtaskTest(t)
	ctx := context.Background()
	parent := startedTask(t, o, CreateTaskInput{Prompt: "lead", ProjectID: project.ID})
	runID := "run_" + parent.ID

	message := subtaskBlock("agent: claude\nkey: review", "Review the export endpoint diff.") + "\n" +
		subtaskBlock("agent: claude\nkey: docs\nafter: missing", "Write the docs.")
	o.captureSubtasks(ctx, parent.ID, runID, message)

	msgs, _, err := o.st.ListMessages(ctx, runID, 0, 50)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	codes := map[string]model.Message{}
	for _, m := range msgs {
		if m.Kind != model.KindStatus {
			continue
		}
		if m.Role != model.RoleSystem || m.ContentMsg == nil {
			t.Fatalf("status line without a code: %+v", m)
		}
		if got := i18n.Render(m.ContentMsg); got != m.Content {
			t.Fatalf("%s renders %q, stored %q", m.ContentMsg.Code, got, m.Content)
		}
		codes[m.ContentMsg.Code] = m
	}
	started, ok := codes["server.status.subtasksStarted"]
	if !ok || started.ContentMsg.Params["count"] != float64(1) ||
		!strings.HasPrefix(started.Content, `Started 1 subtask. claude: "Review the export endpoint diff."`) {
		t.Fatalf("started line = %+v", started)
	}
	after, ok := codes["server.status.subtaskAfterUnknown"]
	if !ok || after.ContentMsg.Params["after"] != "missing" ||
		after.Content != `Subtask not started: "docs": after names "missing", which is not a subtask of this task.` {
		t.Fatalf("after line = %+v (codes %v)", after, codes)
	}
}

// TestPermissionStartStatus keeps the message's branches in step with
// permissionLabels, which the panel's permission-mode field also words.
func TestPermissionStartStatus(t *testing.T) {
	for mode, l := range permissionLabels {
		line := permissionStartStatus(mode)
		if want := "Permissions: " + l[0] + ". " + l[1]; line.text != want {
			t.Errorf("%s: %q, want %q", mode, line.text, want)
		}
		if line.msg == nil || line.msg.Code != "server.status.permissions" || line.msg.Params["mode"] != mode {
			t.Errorf("%s: msg %+v", mode, line.msg)
		}
	}
	if got := permissionStartStatus("custom").text; got != "Permissions: custom. " {
		t.Errorf("unknown mode = %q", got)
	}
}

// TestAutomationStatusLines checks the clause that says how an automation
// started a task against startedThis, for every origin.
func TestAutomationStatusLines(t *testing.T) {
	var origins []automationOrigin
	for _, via := range []string{"", "tsk_root"} {
		for _, name := range []string{"Nightly deps", ""} {
			origins = append(origins,
				automationOrigin{ScheduleID: "sch_1", Name: name, ViaTaskID: via},
				automationOrigin{TriggerID: "trg_1", Name: name, ViaTaskID: via})
		}
	}
	issue := &model.Issue{Identifier: "ABC-7"}
	for _, origin := range origins {
		started := origin.startedThis()
		clause := strings.ToLower(started[:1]) + started[1:]
		if got, want := autoDoneStatus(&origin, nil).text, "Marked done by Delta Agent: "+clause+" and its turn ended."; got != want {
			t.Errorf("done = %q, want %q", got, want)
		}
		if got, want := autoDoneStatus(&origin, issue).text,
			"Marked done by Delta Agent: "+clause+" and its turn ended. Filed ABC-7 in triage for what it left for you."; got != want {
			t.Errorf("done filed = %q, want %q", got, want)
		}
		args := origin.args()
		args["confirmed"], args["total"] = 1, 3
		if got, want := msgAutoDoneHeldRubric.Text(args), "Left in review: "+clause+
			", but its definition of done needs your sign-off (1 of 3 criteria confirmed). Confirm the criteria and mark it done."; got != want {
			t.Errorf("rubric = %q, want %q", got, want)
		}
	}

	origin := &automationOrigin{ScheduleID: "sch_1", Name: "Nightly deps"}
	for _, tc := range []struct {
		reasons          []string
		blocks, issuesOn bool
		want             string
	}{
		{nil, true, true, `Left in review: the schedule "Nightly deps" started this task, but the Issues module was off when its reply was read ` +
			"(Settings > Modules), so Delta Agent filed no issue for what it left. Its agent wrote follow-ups as delta-agent:issue blocks; " +
			"they stay in its reply above. Mark it done once you have dealt with it."},
		{[]string{"Check **lint** failed.", "Its worktree has uncommitted changes on branch `x`."}, false, false,
			`Left in review: the schedule "Nightly deps" started this task, but the Issues module is off in this project ` +
				"(Settings > Modules), so Delta Agent filed no issue for what it left. Check lint failed. " +
				"Its worktree has uncommitted changes on branch x. Mark it done once you have dealt with it."},
	} {
		if got := issuesOffHeldStatus(origin, tc.reasons, tc.blocks, tc.issuesOn).text; got != tc.want {
			t.Errorf("issues off = %q\nwant %q", got, tc.want)
		}
	}
}

// TestModuleStatusLines checks the module sentences against moduleOffReason,
// which still words a trigger's skip.
func TestModuleStatusLines(t *testing.T) {
	old := map[string]string{
		modules.Artifacts: "Artifact not published", modules.Library: "Learning not proposed",
		modules.Issues: "Issue not filed", modules.Insights: "Block not used",
	}
	for key, what := range old {
		want := what + ": " + moduleOffReason(key) + ". The block stays in the reply above."
		if got := msgBlockHeld.Text(i18n.Args{"module": key, "label": moduleLabel(key)}); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
	if got, want := msgSubtasksFleetOff.Text(nil), "Subtask not started: "+moduleOffReason(modules.Fleet)+". Nothing was delegated."; got != want {
		t.Errorf("fleet off = %q, want %q", got, want)
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&PausedError{Pause: model.Pause{ProjectID: "prj_1", ProjectName: "Atlas"}}, "project Atlas is paused"},
		{&PausedError{}, "Delta Agent is paused"},
	} {
		want := fmt.Sprintf("Subtask not started: %s. Nothing was delegated; ask again in a later reply once it is resumed.", tc.err)
		if got := subtasksPausedStatus(tc.err).text; got != want || !strings.Contains(got, tc.want) {
			t.Errorf("paused = %q, want %q", got, want)
		}
	}
	if got := msgSubtaskBlocksDropped.Text(i18n.Args{"count": 1}); !strings.Contains(got, "1 block was malformed") {
		t.Errorf("dropped = %q", got)
	}
}

// TestAnsweredByRuleLine checks the wording of each request and rule kind,
// and that an answer is masked in the English and in the values alike.
func TestAnsweredByRuleLine(t *testing.T) {
	line := func(r *model.DialogRequest, rule model.DialogRule) string {
		args := requestArgs(r, 300)
		for k, v := range ruleArgs(rule, 200) {
			args[k] = v
		}
		args["answer"] = "Yes"
		return msgAnsweredByRule.Text(args)
	}
	for _, tc := range []struct {
		r    *model.DialogRequest
		rule model.DialogRule
		want string
	}{
		{&model.DialogRequest{Kind: model.DialogRequestCommand, Command: "go test ./..."},
			model.DialogRule{Kind: model.DialogRuleCommand, Match: model.DialogMatchPrefix, Pattern: "go test"},
			"Answered by rule: run go test ./... (commands starting with go test). Chose “Yes”."},
		{&model.DialogRequest{Kind: model.DialogRequestCommand, Lines: []string{"make", "build"}},
			model.DialogRule{Kind: model.DialogRuleCommand, Match: model.DialogMatchExact, Pattern: "make build"},
			"Answered by rule: run make build (the command make build). Chose “Yes”."},
		{&model.DialogRequest{Kind: model.DialogRequestFetch, URL: "https://go.dev/doc"},
			model.DialogRule{Kind: model.DialogRuleFetch, Pattern: "go.dev"},
			"Answered by rule: fetch https://go.dev/doc (fetches from go.dev). Chose “Yes”."},
		{&model.DialogRequest{Kind: model.DialogRequestTool, Tool: "search", Server: "docs"},
			model.DialogRule{Kind: model.DialogRuleTool, Pattern: "docs/search"},
			"Answered by rule: use the tool search of the MCP server docs (tools search of the MCP server docs). Chose “Yes”."},
		{&model.DialogRequest{Kind: model.DialogRequestTool, Name: "mcp__docs__search"},
			model.DialogRule{Kind: model.DialogRuleTool, Pattern: "docs"},
			"Answered by rule: use the MCP tool mcp__docs__search (every tool of the MCP server docs). Chose “Yes”."},
		{&model.DialogRequest{Kind: model.DialogRequestTool, Server: "docs"},
			model.DialogRule{Kind: model.DialogRuleTool, Pattern: "docs"},
			"Answered by rule: use a tool of the MCP server docs (every tool of the MCP server docs). Chose “Yes”."},
		{&model.DialogRequest{Kind: model.DialogRequestEdit, Paths: []string{"a.go", "b.go"}},
			model.DialogRule{Kind: model.DialogRuleEdit, Pattern: "*.go"},
			"Answered by rule: edit a.go, b.go (edits matching *.go). Chose “Yes”."},
		{nil, model.DialogRule{Kind: model.DialogRuleEdit, Pattern: "*.go"},
			"Answered by rule: allow (edits matching *.go). Chose “Yes”."},
	} {
		if got := line(tc.r, tc.rule); got != tc.want {
			t.Errorf("line = %q\nwant %q", got, tc.want)
		}
	}

	token := "ghp_" + strings.Repeat("a1B2", 9)
	masked := sayStatus(msgAnswered, i18n.Args{"answer": token}).masked(nil)
	if strings.Contains(masked.text, token) || strings.Contains(fmt.Sprint(masked.msg.Params["answer"]), token) {
		t.Fatalf("answer not masked: %q %+v", masked.text, masked.msg)
	}
}
