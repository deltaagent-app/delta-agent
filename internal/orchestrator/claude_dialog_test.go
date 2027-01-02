package orchestrator

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/agentbridge"
	"deltaagent.app/delta-agent/internal/model"
)

func claudeRequest(params string) agentbridge.Request {
	return agentbridge.Request{ID: json.RawMessage(`"r1"`), Method: claudeAskTool, Params: json.RawMessage(params)}
}

func TestClaudeApprovals(t *testing.T) {
	for name, tt := range map[string]struct {
		params   string
		title    string
		question string
		context  string
		options  []string
		request  *model.DialogRequest
	}{
		"command": {
			`{"tool_name":"Bash","input":{"command":"go test ./...","description":"Run the tests"},"permission_suggestions":[
				{"type":"addRules","rules":[{"toolName":"Bash","ruleContent":"go test:*"}],"behavior":"allow","destination":"localSettings"},
				{"type":"addDirectories","directories":["/work"],"destination":"session"},
				{"type":"setMode","mode":"acceptEdits","destination":"session"}]}`,
			"Bash command", "Do you want to proceed?", "$ go test ./...\n\nRun the tests",
			[]string{"Yes", "Yes, and don't ask again for Bash(go test:*)", "Yes, and allow access to /work", "Yes, and accept every edit from now on", "No"},
			&model.DialogRequest{Kind: model.DialogRequestCommand, Command: "go test ./..."},
		},
		"suggestions this version does not know": {
			`{"tool_name":"Bash","input":{"command":"ls"},"permission_suggestions":[
				{"type":"addRules","rules":[{"toolName":"Bash"}],"behavior":"deny","destination":"session"},
				{"type":"addRules","rules":[{"toolName":"Bash"}],"behavior":"allow","destination":"elsewhere"},
				{"type":"setMode","mode":"bypassPermissions","destination":"session"},{"type":"new"}]}`,
			"Bash command", "Do you want to proceed?", "$ ls", []string{"Yes", "No"},
			&model.DialogRequest{Kind: model.DialogRequestCommand, Command: "ls"},
		},
		"command outside the sandbox": {
			`{"tool_name":"Bash","input":{"command":"ls","dangerouslyDisableSandbox":true}}`,
			"Bash command (outside the sandbox)", "Do you want to proceed?", "$ ls", []string{"Yes", "No"}, nil,
		},
		"command with a member no rule knows": {
			`{"tool_name":"Bash","input":{"command":"ls","as_root":true}}`,
			"Bash command", "Do you want to proceed?", "$ ls", []string{"Yes", "No"}, nil,
		},
		"command of two lines": {
			`{"tool_name":"Bash","input":{"command":"ls\nrm -r x"}}`,
			"Bash command", "Do you want to proceed?", "$ ls\nrm -r x", []string{"Yes", "No"}, nil,
		},
		"command with a warning": {
			`{"tool_name":"Bash","input":{"command":"ls"},"decision_reason":"A hook asks"}`,
			"Bash command", "Do you want to proceed?", "Reason: A hook asks\n\n$ ls", []string{"Yes", "No"}, nil,
		},
		"edit": {
			`{"tool_name":"Edit","input":{"file_path":"/w/a.txt","old_string":"one\ntwo","new_string":"three","replace_all":true}}`,
			"Edit file", "Do you want to make this edit to /w/a.txt?", "/w/a.txt\n\n- one\n- two\n+ three\n(every occurrence)",
			[]string{"Yes", "No"}, &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: []string{"/w/a.txt"}},
		},
		"write": {
			`{"tool_name":"Write","input":{"file_path":"/w/a.txt","content":"A"}}`,
			"Write file", "Do you want to write /w/a.txt?", "/w/a.txt\n\nA",
			[]string{"Yes", "No"}, &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: []string{"/w/a.txt"}},
		},
		"fetch, by a subagent": {
			`{"tool_name":"WebFetch","agent_id":"a1","input":{"url":"https://example.com/x","prompt":"The title"}}`,
			"Fetch · from a subagent", "Do you want to allow Claude to fetch this content?", "https://example.com/x\n\nThe title",
			[]string{"Yes", "No"}, &model.DialogRequest{Kind: model.DialogRequestFetch, URL: "https://example.com/x"},
		},
		"MCP tool": {
			`{"tool_name":"mcp__my_notes__echo","display_name":"Echo","mcp_server":{"name":"my.notes"},"input":{"text":"hi"}}`,
			"Tool use: my.notes — Echo (MCP)", "Do you want to proceed?", "text: hi",
			[]string{"Yes", "No"}, &model.DialogRequest{Kind: model.DialogRequestTool, Server: "my.notes", Tool: "echo"},
		},
		"MCP tool of another server than it names": {
			`{"tool_name":"mcp__other__echo","mcp_server":{"name":"notes"},"input":{}}`,
			"Tool use: notes — mcp__other__echo (MCP)", "Do you want to proceed?", "", []string{"Yes", "No"}, nil,
		},
		"another tool": {
			`{"tool_name":"WebSearch","display_name":"Web Search","input":{"query":"go"}}`,
			"Web Search", "Do you want to proceed?", "query: go", []string{"Yes", "No"}, nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			ask := claudeAskOf(claudeRequest(tt.params), nil)
			if ask == nil {
				t.Fatal("no dialog")
			}
			d := ask.dialog
			var labels []string
			for _, o := range d.Options {
				labels = append(labels, o.Label)
			}
			if d.Title != tt.title || d.Question != tt.question || d.Context != tt.context {
				t.Errorf("dialog = %q, %q, %q", d.Title, d.Question, d.Context)
			}
			if !reflect.DeepEqual(labels, tt.options) {
				t.Errorf("options = %q", labels)
			}
			if !reflect.DeepEqual(d.Request, tt.request) {
				t.Errorf("request = %+v, want %+v", d.Request, tt.request)
			}
		})
	}
}

func TestClaudeApprovalReplies(t *testing.T) {
	ask := claudeAskOf(claudeRequest(`{"tool_name":"Bash","input":{"command":"ls"},"permission_suggestions":[
		{"type":"setMode","mode":"acceptEdits","destination":"session"}]}`), nil)
	reply := func(r askReply) string {
		raw, err := json.Marshal(r.result)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if got := reply(ask.choices[0]); got != `{"behavior":"allow","updatedInput":{"command":"ls"}}` {
		t.Errorf("yes = %s", got)
	}
	if got := reply(ask.choices[1]); got != `{"behavior":"allow","updatedInput":{"command":"ls"},"updatedPermissions":[{"type":"setMode","mode":"acceptEdits","destination":"session"}]}` {
		t.Errorf("yes for good = %s", got)
	}
	for _, r := range []askReply{ask.choices[2], ask.choices[2].with(""), ask.cancel} {
		if got := reply(r); !strings.Contains(got, `"behavior":"deny"`) || !strings.Contains(got, `"interrupt":true`) {
			t.Errorf("no = %s", got)
		}
	}
	if got := reply(ask.choices[2].with("use make")); !strings.Contains(got, `the user said:\nuse make`) || strings.Contains(got, "interrupt") {
		t.Errorf("no, with what to do instead = %s", got)
	}
}

func TestClaudeRefusesWhatItCannotShow(t *testing.T) {
	for _, req := range []agentbridge.Request{
		{ID: json.RawMessage(`"1"`), Method: "elicitation", Params: json.RawMessage(`{}`)},
		claudeRequest(`{"input":{}}`),
		claudeRequest(`{"tool_name":"NewForm","requires_user_interaction":true,"input":{}}`),
		claudeRequest(`{"tool_name":"AskUserQuestion","requires_user_interaction":true,"input":{"questions":[]}}`),
		claudeRequest(`{"tool_name":"ExitPlanMode","input":"x"}`),
	} {
		if ask := claudeAskOf(req, nil); ask != nil {
			t.Errorf("%s %s became %+v", req.Method, req.Params, ask.dialog)
		}
	}
}

func TestClaudeQuestionPages(t *testing.T) {
	req := claudeRequest(`{"tool_name":"AskUserQuestion","input":{"questions":[
		{"question":"Which colour?","header":"Colour","options":[{"label":"Blue","description":"Calm"},{"label":"Red"}]},
		{"question":"Which extras?","header":"Extras","multiSelect":true,"options":[{"label":"Shadow"},{"label":"Icon"}]}]}}`)
	first := claudeAskOf(req, nil)
	if d := first.dialog; d.Title != "Question 1/2" || d.Question != "Which colour?" || d.Multi || len(d.Options) != 3 || !d.Options[2].Input || first.last {
		t.Fatalf("first = %+v", d)
	}
	pages := first.answerPage(nil, []int{2}, "green")
	second := claudeAskOf(req, pages)
	if d := second.dialog; d.Question != "Which extras?" || !d.Multi || d.Options[0].Checked == nil || !second.last || d.ID == first.dialog.ID {
		t.Fatalf("second = %+v", d)
	}
	answers := func(picked []int, text string) any {
		raw, _ := json.Marshal(second.question.reply(second.answerPage(pages, picked, text).Answers))
		var got struct {
			Behavior string
			Input    struct {
				Questions []any
				Answers   map[string]string
			} `json:"updatedInput"`
		}
		if json.Unmarshal(raw, &got) != nil || got.Behavior != "allow" || len(got.Input.Questions) != 2 {
			t.Fatalf("reply = %s", raw)
		}
		return got.Input.Answers
	}
	if got, want := answers([]int{0, 1, 2}, "glow"), (map[string]string{"Which colour?": "green", "Which extras?": "Shadow, Icon, glow"}); !reflect.DeepEqual(got, want) {
		t.Errorf("answers = %v", got)
	}
	if got, want := answers([]int{}, ""), (map[string]string{"Which colour?": "green", "Which extras?": "(none of the options)"}); !reflect.DeepEqual(got, want) {
		t.Errorf("no extras = %v", got)
	}

	one := 0
	for name, ans := range map[string]DialogAnswer{
		"one option of several":    {Option: &one},
		"an option that is not":    {Selected: []int{7}},
		"own words without a word": {Selected: []int{2}},
		"words nobody asked for":   {Selected: []int{0}, Text: "x"},
	} {
		if _, err := second.pick(ans); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	if _, err := first.pick(DialogAnswer{Selected: []int{0}}); err == nil {
		t.Error("several options for a question with one answer")
	}
}

func TestClaudePlan(t *testing.T) {
	ask := claudeAskOf(claudeRequest(`{"tool_name":"ExitPlanMode","requires_user_interaction":true,"auto_mode_offered":true,"input":{"plan":"# Plan"}}`), nil)
	if d := ask.dialog; d.Context != "# Plan" || len(d.Options) != 4 || d.Options[0].Label != "Yes, and use auto mode" || !d.Options[3].Input {
		t.Fatalf("dialog = %+v", d)
	}
	raw, _ := json.Marshal(ask.choices[2].result)
	if string(raw) != `{"behavior":"allow","updatedInput":{"plan":"# Plan"}}` {
		t.Errorf("approve by hand = %s", raw)
	}
	raw, _ = json.Marshal(ask.choices[3].with("add a test").result)
	if !strings.Contains(string(raw), `"deny"`) || !strings.Contains(string(raw), "add a test") {
		t.Errorf("change the plan = %s", raw)
	}
	if ask := claudeAskOf(claudeRequest(`{"tool_name":"ExitPlanMode","input":{"plan":"x"}}`), nil); len(ask.dialog.Options) != 3 {
		t.Errorf("auto mode is offered where Claude does not: %+v", ask.dialog.Options)
	}
}
