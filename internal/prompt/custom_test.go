package prompt

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/acp"
	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/model"
)

var acpOptions = []acp.PermissionOption{
	{OptionID: "always", Name: "Always allow", Kind: acp.PermissionAllowAlways},
	{OptionID: "once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
	{OptionID: "no", Name: "Reject", Kind: acp.PermissionRejectOnce},
}

func TestFromACPPermission(t *testing.T) {
	command := func(c string) *model.DialogRequest {
		return &model.DialogRequest{Kind: model.DialogRequestCommand, Command: c, Allow: 1}
	}
	edit := func(paths ...string) *model.DialogRequest {
		return &model.DialogRequest{Kind: model.DialogRequestEdit, Paths: paths, Allow: 1}
	}
	for name, tc := range map[string]struct {
		call  string
		shows string
		want  *model.DialogRequest
	}{
		"command": {
			`{"kind":"execute","title":"x","rawInput":{"command":"go test ./...","cwd":"/repo","description":"Runs tests"}}`,
			"$ go test ./...\n\nRuns tests\n\nIn /repo", command("go test ./..."),
		},
		"command with more to it": {
			`{"kind":"execute","rawInput":{"command":"ls","sandbox":false}}`, `"sandbox": false`, nil,
		},
		"two commands":          {`{"kind":"execute","rawInput":{"command":"ls","cmd":"rm -rf /"}}`, "rm -rf /", nil},
		"command of two lines":  {`{"kind":"execute","rawInput":{"command":"ls\nrm -rf /"}}`, "rm -rf /", nil},
		"command as words":      {`{"kind":"execute","rawInput":{"command":["bash","-lc","ls"]}}`, "$ bash -lc ls", nil},
		"command only in title": {`{"kind":"execute","title":"rm -rf build"}`, "rm -rf build", nil},
		"edit": {
			`{"kind":"edit","title":"Edit main.go","locations":[{"path":"main.go","line":3}],"content":[{"type":"diff","path":"main.go","oldText":"a\n","newText":"b\nc\n"}]}`,
			"main.go\n- a\n+ b\n+ c", edit("main.go"),
		},
		"edit of a file only the input names": {
			`{"kind":"edit","locations":[{"path":"a.go"}],"rawInput":{"filePath":"/etc/passwd","content":"x"}}`, "/etc/passwd", edit("a.go", "/etc/passwd"),
		},
		"patch":  {`{"kind":"edit","locations":[{"path":"a.go"}],"rawInput":{"patchText":"*** Update File: b.go"}}`, "b.go", nil},
		"move":   {`{"kind":"move","locations":[{"path":"a.go"}],"rawInput":{"to":"/etc/x"}}`, "/etc/x", nil},
		"nobody": {`{"kind":"edit","title":"Edit something"}`, "Edit something", nil},
		"fetch": {
			`{"kind":"fetch","rawInput":{"url":"https://example.com/docs"}}`, "https://example.com/docs",
			&model.DialogRequest{Kind: model.DialogRequestFetch, URL: "https://example.com/docs", Allow: 1},
		},
		"fetch that sends":                {`{"kind":"fetch","rawInput":{"url":"https://example.com","body":"secret"}}`, "secret", nil},
		"arguments that look like a tool": {`{"kind":"other","name":"run","rawInput":{"server":"github","tool":"get_me"}}`, "github", nil},
	} {
		t.Run(name, func(t *testing.T) {
			var call acp.PermissionCall
			if err := json.Unmarshal([]byte(tc.call), &call); err != nil {
				t.Fatal(err)
			}
			d := FromACPPermission(call, acpOptions)
			if d == nil || len(d.Options) != 3 || d.Options[2].Label != "Reject" || d.Title == "" || d.Question == "" {
				t.Fatalf("dialog = %+v", d)
			}
			if !strings.Contains(d.Context, tc.shows) {
				t.Errorf("context = %q, want %q in it", d.Context, tc.shows)
			}
			if !reflect.DeepEqual(d.Request, tc.want) {
				t.Errorf("request = %+v, want %+v", d.Request, tc.want)
			}
		})
	}

	call := acp.PermissionCall{ToolCall: acp.ToolCall{Kind: "execute", RawInput: json.RawMessage(`{"command":"ls"}`)}}
	if d := FromACPPermission(call, acpOptions[:1]); d == nil || d.Request != nil {
		t.Errorf("without an option to allow it once: %+v", d)
	}
	if d := FromACPPermission(call, nil); d != nil {
		t.Errorf("without options: %+v", d)
	}
	if got := ResolveACPPermissionOutcome(acpOptions, 1); got.Outcome != acp.OutcomeSelected || got.OptionID != "once" {
		t.Errorf("outcome = %+v", got)
	}
	if got := ResolveACPPermissionOutcome(acpOptions, -1); got.Outcome != acp.OutcomeCancelled || got.OptionID != "" {
		t.Errorf("outcome = %+v", got)
	}
}

func TestDeclarativeDialogApprovalParsing(t *testing.T) {
	kind := "custom-decl-dialog"
	t.Cleanup(func() { agentadapter.UnregisterRuntime(kind) })

	err := agentadapter.RegisterRuntime(agentadapter.Spec{
		Kind: kind,
		Dialog: agentadapter.DialogSpec{
			Layout:        "list",
			AllowLabels:   []string{"Yes, allow once"},
			CommandPrefix: "$ ",
		},
	})
	if err != nil {
		t.Fatalf("RegisterRuntime: %v", err)
	}

	capture := `Allow execution?
$ go test ./...
❯ 1. Yes, allow once
  2. No, cancel
`
	d := Parse(kind, capture)
	if d == nil {
		t.Fatal("expected parsed dialog")
	}
	if d.Request == nil {
		t.Fatalf("expected declarative DialogRequest, got nil (dialog=%+v)", d)
	}
	if d.Request.Kind != model.DialogRequestCommand || d.Request.Command != "go test ./..." {
		t.Fatalf("unexpected request: %+v", d.Request)
	}
}
