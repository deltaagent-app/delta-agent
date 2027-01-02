package orchestrator

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/agentbridge"
	"deltaagent.app/delta-agent/internal/model"
)

func codexRequest(method, params string) agentbridge.Request {
	return agentbridge.Request{ID: json.RawMessage("3"), Method: method, Params: json.RawMessage(params)}
}

func labels(d model.Dialog) []string {
	var out []string
	for _, opt := range d.Options {
		out = append(out, opt.Label)
	}
	return out
}

func TestCodexAskOf(t *testing.T) {
	edit := codexRequest(codexAskEdit, `{"itemId":"i"}`)
	edit.Changes = []agentbridge.Change{{Path: "/w/a.txt", Kind: "add", Diff: "one\n"}, {Path: "/w/b.txt", Kind: "update", Moved: "/w/c.txt"}}
	grant := edit
	grant.Params = json.RawMessage(`{"itemId":"i","grantRoot":"/etc"}`)

	for name, tt := range map[string]struct {
		req     agentbridge.Request
		labels  []string
		request *model.DialogRequest
		context string
	}{
		"command": {
			req:     codexRequest(codexAskCommand, `{"command":"/usr/bin/zsh -lc 'git status'","reason":"Look?","proposedExecpolicyAmendment":["git","status"]}`),
			labels:  []string{"Yes, proceed", "Yes, and don't ask again for commands that start with `git status`", codexNoLabel},
			request: &model.DialogRequest{Kind: model.DialogRequestCommand, Command: "git status"},
			context: "Reason: Look?\n\n$ git status",
		},
		"command with listed decisions": {
			req:     codexRequest(codexAskCommand, `{"command":"ls","availableDecisions":["decline","accept","acceptForSession","tomorrow"]}`),
			labels:  []string{"No, continue without running it", "Yes, proceed", "Yes, and don't ask again for this command in this session"},
			request: &model.DialogRequest{Kind: model.DialogRequestCommand, Command: "ls", Allow: 1},
		},
		// What a rule could misread stays with a person.
		"command on two lines": {
			req:     codexRequest(codexAskCommand, `{"command":"/bin/bash -lc 'git status\nrm -r /'"}`),
			labels:  []string{"Yes, proceed", codexNoLabel},
			context: "$ git status\nrm -r /",
		},
		"command in another shell": {
			req:     codexRequest(codexAskCommand, `{"command":"/work/zsh -lc 'git status'"}`),
			labels:  []string{"Yes, proceed", codexNoLabel},
			request: &model.DialogRequest{Kind: model.DialogRequestCommand, Command: "/work/zsh -lc 'git status'"},
		},
		"command with more permissions": {
			req:    codexRequest(codexAskCommand, `{"command":"ls","additionalPermissions":{"network":{"enabled":true}}}`),
			labels: []string{"Yes, proceed", codexNoLabel},
		},
		"input to a running command": {
			req:    codexRequest(codexAskCommand, `{"kind":"writeStdin","command":"yes"}`),
			labels: []string{"Yes, proceed", codexNoLabel},
		},
		"part of a command": {
			req:    codexRequest(codexAskCommand, `{"approvalId":"a1","command":"ls"}`),
			labels: []string{"Yes, proceed", codexNoLabel},
		},
		"network": {
			req: codexRequest(codexAskCommand, `{"command":"curl x","networkApprovalContext":{"host":"example.com","protocol":"https"},
				"availableDecisions":["accept","acceptForSession",{"applyNetworkPolicyAmendment":{"network_policy_amendment":{"action":"allow","host":"example.com"}}},"cancel"]}`),
			labels: []string{"Yes, just this once", "Yes, and allow this host for this conversation", "Yes, and allow example.com in the future", codexNoLabel},
		},
		"edit": {
			req:     edit,
			labels:  []string{"Yes, proceed", "Yes, and don't ask again for these files", codexNoLabel},
			request: &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: []string{"/w/a.txt", "/w/b.txt", "/w/c.txt"}},
			context: "/w/a.txt (add)\none\n\n/w/b.txt → /w/c.txt",
		},
		"edit that wants a folder": {
			req:    grant,
			labels: []string{"Yes, proceed", "Yes, and don't ask again for these files", codexNoLabel},
		},
		"permissions": {
			req:    codexRequest(codexAskPermissions, `{"reason":"fetch","permissions":{"network":{"enabled":true},"fileSystem":null}}`),
			labels: []string{"Yes, grant these permissions for this turn", "Yes, grant these permissions for this session", "No, continue without permissions"},
		},
		"MCP tool": {
			req: codexRequest(codexAskTool, `{"serverName":"notes","mode":"form","message":"Run it?","requestedSchema":{"properties":{}},
				"_meta":{"codex_approval_kind":"mcp_tool_call","persist":"session","tool_name":"echo","tool_params":{"text":"hi","n":2}}}`),
			labels:  []string{"Allow", "Allow for this session", "Cancel"},
			request: &model.DialogRequest{Kind: model.DialogRequestTool, Server: "notes", Tool: "echo"},
			context: "n: 2\ntext: hi",
		},
		"MCP form": {
			req:    codexRequest(codexAskTool, `{"serverName":"notes","mode":"form","message":"Your name?","requestedSchema":{"properties":{"name":{"type":"string"}}}}`),
			labels: []string{"Decline", "Cancel"},
		},
		"MCP link": {
			req:     codexRequest(codexAskTool, `{"serverName":"notes","mode":"url","message":"Sign in","url":"https://example.com/in"}`),
			labels:  []string{"Done", "Decline", "Cancel"},
			context: "https://example.com/in",
		},
	} {
		t.Run(name, func(t *testing.T) {
			ask := codexAskOf(tt.req, nil)
			if ask == nil {
				t.Fatal("no dialog")
			}
			if got := labels(ask.dialog); !reflect.DeepEqual(got, tt.labels) {
				t.Errorf("options = %q, want %q", got, tt.labels)
			}
			if !reflect.DeepEqual(ask.dialog.Request, tt.request) {
				t.Errorf("request = %+v, want %+v", ask.dialog.Request, tt.request)
			}
			if tt.context != "" && ask.dialog.Context != tt.context {
				t.Errorf("context = %q, want %q", ask.dialog.Context, tt.context)
			}
			if len(ask.choices) != len(ask.dialog.Options) || ask.dialog.ID == "" || !ask.dialog.Cancelable {
				t.Errorf("dialog = %+v with %d choices", ask.dialog, len(ask.choices))
			}
		})
	}
	for _, req := range []agentbridge.Request{
		codexRequest("item/tool/call", `{}`),
		codexRequest("execCommandApproval", `{"command":["ls"]}`),
		codexRequest(codexAskCommand, `[]`),
		codexRequest(codexAskQuestion, `{"questions":[]}`),
	} {
		if ask := codexAskOf(req, nil); ask != nil {
			t.Errorf("%s became %+v", req.Method, ask.dialog)
		}
	}
}

func TestCodexAskQuestionPages(t *testing.T) {
	req := codexRequest(codexAskQuestion, `{"questions":[
		{"id":"a","header":"Name","question":"Your name?","options":null},
		{"id":"b","header":"Key","question":"Which?","isSecret":true,"options":[{"label":"One","description":"first"}]}]}`)
	first := codexAskOf(req, nil)
	if first.last || !first.dialog.Options[0].Input || len(first.dialog.Steps) != 2 {
		t.Fatalf("first page = %+v", first.dialog)
	}
	pages := first.answerPage(nil, []int{0}, "Sam")
	second := codexAskOf(req, pages)
	if !second.last || second.dialog.ID == first.dialog.ID || second.dialog.Question != "Which?" || !second.dialog.Steps[0].Done {
		t.Fatalf("second page = %+v", second.dialog)
	}
	got := second.answerPage(pages, []int{0}, "").Answers
	want := map[string]askAnswer{"a": {Answers: []string{"user_note: Sam"}}, "b": {Answers: []string{"One"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("answers = %v, want %v", got, want)
	}
	// Pages of another request do not count.
	other := req
	other.ID = json.RawMessage("4")
	if ask := codexAskOf(other, pages); ask.question.ID != "a" {
		t.Fatalf("another request starts at %q", ask.question.ID)
	}
}

func TestSplitShellWords(t *testing.T) {
	for in, want := range map[string][]string{
		`a b`:                 {"a", "b"},
		`/bin/sh -lc 'a  b'`:  {"/bin/sh", "-lc", "a  b"},
		`x "a \"b\" \c" ''`:   {"x", `a "b" \c`, ""},
		`it\'s 'a'"b"c`:       {"it's", "abc"},
		`sh -lc 'don'"'"'t'`:  {"sh", "-lc", "don't"},
		`open 'quote`:         nil,
		`trailing backslash\`: nil,
	} {
		got, ok := splitShellWords(in)
		if ok != (want != nil) || (ok && !reflect.DeepEqual(got, want)) {
			t.Errorf("%s = %q, %v, want %q", in, got, ok, want)
		}
	}
}

func TestCodexLaunchOf(t *testing.T) {
	got, err := codexLaunchOf([]string{"resume", "abc", "--no-daemon", "-c", "a=1", "-m", "gpt", "-s", "read-only", "-a", "never", "-c", "b=2"})
	want := codexLaunch{Args: []string{"-c", "a=1", "-c", "b=2"}, Resume: "abc", Model: "gpt", Sandbox: "read-only", Approval: "never"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("launch = %+v, %v", got, err)
	}
	for _, args := range [][]string{{"--full-auto"}, {"--search", "x"}, {"-s"}} {
		if _, err := codexLaunchOf(args); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
}

func TestCodexPolicyOf(t *testing.T) {
	for name, tt := range map[string]struct {
		launch   codexLaunch
		config   string
		sandbox  string
		approval string
		err      string
	}{
		"mode of the task":       {codexLaunch{Sandbox: "read-only", Approval: "on-request"}, `{"sandbox_mode":"danger-full-access","approval_policy":"never"}`, "readOnly", `"on-request"`, ""},
		"task over permissions":  {codexLaunch{Sandbox: "read-only"}, `{"default_permissions":"mine"}`, "readOnly", "", ""},
		"own settings":           {codexLaunch{}, `{"sandbox_mode":"workspace-write","approval_policy":"untrusted"}`, "workspaceWrite", `"untrusted"`, ""},
		"nothing set":            {codexLaunch{}, `{"approval_policy":null}`, "readOnly", "", ""},
		"trusted folder":         {codexLaunch{}, `{"projects":{"/repo":{"trust_level":"trusted"}}}`, "workspaceWrite", "", ""},
		"other folder trusted":   {codexLaunch{}, `{"projects":{"/":{"trust_level":"trusted"}}}`, "readOnly", "", ""},
		"own permission profile": {codexLaunch{}, `{"default_permissions":"mine"}`, "", "", "default_permissions"},
		"unknown sandbox":        {codexLaunch{Sandbox: "loose"}, `{}`, "", "", "loose"},
	} {
		t.Run(name, func(t *testing.T) {
			var cfg codexConfig
			if err := json.Unmarshal([]byte(tt.config), &cfg); err != nil {
				t.Fatal(err)
			}
			p, err := codexPolicyOf(tt.launch, cfg, "/worktree", "/repo")
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("err = %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil || p.Sandbox["type"] != tt.sandbox || string(p.Approval) != tt.approval {
				t.Fatalf("policy = %v %s, %v", p.Sandbox, p.Approval, err)
			}
		})
	}
}
