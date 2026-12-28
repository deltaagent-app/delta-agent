package prompt

import (
	"encoding/json"
	"testing"

	"deltaagent.app/delta-agent/internal/acp"
	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/model"
)

func TestFromACPPermissionAndResolveOutcome(t *testing.T) {
	req := acp.RequestPermissionParams{
		SessionID: "ses-1",
		ToolCall: acp.ToolCallSummary{
			ToolCallID: "tc-cmd",
			Title:      "Run shell command",
			Kind:       "execute",
			RawInput:   json.RawMessage(`{"command":"go test ./..."}`),
		},
		Options: []acp.PermissionOption{
			{OptionID: "opt-allow", Name: "Allow once", Kind: acp.PermissionAllowOnce},
			{OptionID: "opt-always", Name: "Always allow", Kind: acp.PermissionAllowAlways},
			{OptionID: "opt-reject", Name: "Reject", Kind: acp.PermissionRejectOnce},
		},
	}
	d := FromACPPermission(req)
	if d == nil {
		t.Fatal("expected dialog")
	}
	if d.Request == nil {
		t.Fatal("expected structured DialogRequest")
	}
	if d.Request.Kind != model.DialogRequestCommand || d.Request.Command != "go test ./..." || d.Request.Allow != 0 {
		t.Fatalf("unexpected command request: %+v", d.Request)
	}
	outcome := ResolveACPPermissionOutcome(req, d.Request.Allow)
	if outcome.Outcome != acp.OutcomeSelected || outcome.OptionID != "opt-allow" {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
	cancelled := ResolveACPPermissionOutcome(req, -1)
	if cancelled.Outcome != acp.OutcomeCancelled {
		t.Fatalf("expected cancelled, got %+v", cancelled)
	}

	// Edit permission request.
	edit := acp.RequestPermissionParams{
		ToolCall: acp.ToolCallSummary{
			ToolCallID: "tc-edit",
			Title:      "Edit file",
			Kind:       "edit",
			Locations:  []acp.ToolLocation{{Path: "main.go", Line: 10}},
		},
		Options: []acp.PermissionOption{{OptionID: "a", Name: "Allow once", Kind: acp.PermissionAllowOnce}},
	}
	ed := FromACPPermission(edit)
	if ed == nil || ed.Request == nil || ed.Request.Kind != model.DialogRequestEdit || ed.Request.Paths[0] != "main.go" {
		t.Fatalf("unexpected edit dialog: %+v", ed)
	}

	// Fetch permission request.
	fetch := acp.RequestPermissionParams{
		ToolCall: acp.ToolCallSummary{
			ToolCallID: "tc-fetch",
			Title:      "Fetch URL",
			Kind:       "fetch",
			RawInput:   json.RawMessage(`{"url":"https://example.com/docs"}`),
		},
		Options: []acp.PermissionOption{{OptionID: "a", Name: "Allow once", Kind: acp.PermissionAllowOnce}},
	}
	fd := FromACPPermission(fetch)
	if fd == nil || fd.Request == nil || fd.Request.Kind != model.DialogRequestFetch || fd.Request.URL != "https://example.com/docs" {
		t.Fatalf("unexpected fetch dialog: %+v", fd)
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
