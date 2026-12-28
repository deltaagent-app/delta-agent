//go:build unix

package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// The hook Delta Agent writes for a Claude run copies its input to a record
// and fails the call when it cannot; its settings file runs it before every
// MCP call.
func TestClaudeToolHook(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	run := model.Run{ID: "run_hook", AgentKind: "claude", PermissionMode: model.PermissionAsk}
	args := o.claudeToolHookArgs(run)
	if len(args) != 1 || !strings.HasPrefix(args[0], "--settings=") {
		t.Fatalf("args = %v", args)
	}
	raw, err := os.ReadFile(strings.TrimPrefix(args[0], "--settings="))
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type, Command string
				Timeout       int
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	pre := settings.Hooks["PreToolUse"]
	if len(settings.Hooks) != 1 || len(pre) != 1 || pre[0].Matcher != "mcp__.*" || len(pre[0].Hooks) != 1 ||
		pre[0].Hooks[0].Type != "command" || pre[0].Hooks[0].Timeout != toolHookTimeout {
		t.Fatalf("settings = %s", raw)
	}
	command := pre[0].Hooks[0].Command
	records := o.toolCallRecords(run.ID)

	input := `{"session_id":"s","hook_event_name":"PreToolUse","tool_name":"mcp__probe__echo","tool_input":{"text":"it's $HOME"},"tool_use_id":"toolu_1"}`
	hook := func() (string, error) {
		cmd := exec.Command("/bin/sh", "-c", command)
		cmd.Stdin = strings.NewReader(input)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stderr.String(), err
	}
	if out, err := hook(); err != nil {
		t.Fatalf("hook: %v: %s", err, out)
	}
	entries, err := os.ReadDir(records)
	if err != nil || len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".json") {
		t.Fatalf("records = %v, %v; want one", entries, err)
	}
	got, err := os.ReadFile(filepath.Join(records, entries[0].Name()))
	if err != nil || string(got) != input {
		t.Fatalf("record = %q, %v; want the hook's input", got, err)
	}
	if info, _ := entries[0].Info(); info.Mode().Perm() != 0o600 {
		t.Errorf("record mode = %v, want owner-only", info.Mode().Perm())
	}

	// A record it cannot write fails the call: Claude makes no call on exit 2.
	if err := os.RemoveAll(records); err != nil {
		t.Fatal(err)
	}
	out, err := hook()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(out, toolHookFailure) {
		t.Fatalf("hook without its folder = %v, %q; want exit 2 and the reason", err, out)
	}
}

func TestClaudeToolHookOnlyWhereClaudeMayAsk(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	for _, run := range []model.Run{
		{ID: "run_codex", AgentKind: "codex", PermissionMode: model.PermissionAsk},
		{ID: "run_ro", AgentKind: "claude", PermissionMode: model.PermissionReadOnly},
		{ID: "run_sandbox", AgentKind: "claude", PermissionMode: model.PermissionSandbox},
		{ID: "run_full", AgentKind: "claude", PermissionMode: model.PermissionFull},
	} {
		if args := o.claudeToolHookArgs(run); len(args) != 0 {
			t.Errorf("%s (%s, %s) = %v; want no hook", run.ID, run.AgentKind, run.PermissionMode, args)
		}
	}
	for _, mode := range []string{"", model.PermissionCLI, model.PermissionEdit} {
		if args := o.claudeToolHookArgs(model.Run{ID: "run_" + strings.TrimSpace(mode+"x"), AgentKind: "claude", PermissionMode: mode}); len(args) != 1 {
			t.Errorf("mode %q = %v; want the hook", mode, args)
		}
	}
	// Claude takes one --settings file: a mode that gets the hook must not
	// pass a file of its own.
	for _, mode := range []string{"", model.PermissionCLI, model.PermissionAsk, model.PermissionEdit,
		model.PermissionReadOnly, model.PermissionSandbox, model.PermissionFull} {
		if !claudeModeMayAsk(mode) {
			continue
		}
		for _, arg := range claudePermissionLaunch(mode).Args {
			if strings.HasPrefix(arg, "--settings") {
				t.Errorf("mode %q passes %s beside the hook's settings", mode, arg)
			}
		}
	}
}

// The sweep removes the folders of ended runs, keeps a live run's, and
// prunes the records of its calls that ended.
func TestSweepToolCalls(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	ctx := context.Background()
	const id = "tsk_sweep_tool_calls"
	newRuleProject(t, o, id)
	runID := liveWebhookRun(t, o, id)
	records := setClaudeRun(o, id, claudeToolLog(t, "toolu_ended"))
	claudeToolRecord(t, records, "toolu_ended", "probe", "echo")
	claudeToolRecord(t, records, "toolu_open", "probe", "echo")
	old := time.Now().Add(-2 * toolRecordsPruneAge)
	for _, name := range []string{"call.toolu_ended.json", "call.toolu_open.json"} {
		if err := os.Chtimes(filepath.Join(records, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	ended := o.toolCallRecords("run_ended")
	gone := o.toolCallRecords("run_unknown")
	// Another instance sharing the agent's home keeps its runs beside ours.
	root, err := o.toolCallsRoot()
	if err != nil {
		t.Fatal(err)
	}
	theirs := filepath.Join(filepath.Dir(root), containerInstance("/elsewhere"), "run_theirs", toolCallRecordsDir)
	for _, dir := range []string{ended, gone, theirs} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	if err := o.st.CreateRun(ctx, model.Run{ID: "run_ended", TaskID: id, Attempt: 2, AgentKind: "claude",
		Status: model.RunEnded, StartedAt: now, LastActivityAt: now, EndedAt: &now}); err != nil {
		t.Fatal(err)
	}

	o.sweepToolCalls(ctx)
	for _, dir := range []string{ended, gone} {
		if _, err := os.Stat(filepath.Dir(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was kept: %v", dir, err)
		}
	}
	if _, err := os.Stat(theirs); err != nil {
		t.Errorf("another instance's run folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(records, "call.toolu_open.json")); err != nil {
		t.Errorf("the open call's record: %v", err)
	}
	if _, err := os.Stat(filepath.Join(records, "call.toolu_ended.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the ended call's record was kept: %v", err)
	}
	if o.toolCallRecords(runID) != records {
		t.Fatal("the live run's folder moved")
	}
}
