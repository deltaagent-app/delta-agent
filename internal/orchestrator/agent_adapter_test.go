package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/acp"
	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/transcript"
)

func TestNonBuiltinGeminiAdapterGetsConversationAndApprovals(t *testing.T) {
	home := t.TempDir()
	preset, ok := agentadapter.Preset("gemini")
	if !ok {
		t.Fatal("missing gemini preset")
	}

	o, _ := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	setConfig(o, func(c *config.Config) {
		c.Agents.Custom = []config.CustomAgent{{
			Kind:           preset.Kind,
			Label:          preset.Label,
			Binary:         preset.Binary,
			ResumeArgs:     preset.Launch.ResumeArgs,
			SessionIDFlags: preset.Launch.SessionIDFlags,
			ModelFlag:      preset.Launch.ModelFlag,
			Transcript:     preset.Transcript,
			Status:         preset.Status,
			Dialog:         preset.Dialog,
		}}
	})
	t.Cleanup(func() { agentadapter.UnregisterRuntime("gemini") })
	o.registerCustomAdapters()

	// 1. Capabilities advertise native transcript, resume, approvals, and model.
	transcripts, caps := o.agentCapabilities("gemini")
	if transcripts != "native" {
		t.Fatalf("transcripts = %q, want native", transcripts)
	}
	for _, want := range []string{"structured_tools", "usage", "resume", "approvals", "model"} {
		if !slices.Contains(caps, want) {
			t.Fatalf("missing capability %q in %v", want, caps)
		}
	}

	// 2. Launch/resume/model args come from the unified adapter.
	task := model.Task{AgentKind: "gemini", AgentModel: "gemini-2.5-pro"}
	run := model.Run{AgentKind: "gemini", Resumed: true, AgentSessionID: "gem-1"}
	args, err := o.launchArgs(context.Background(), task, &run)
	if err != nil {
		t.Fatalf("launchArgs: %v", err)
	}
	if !slices.Equal(args, []string{"--resume", "gem-1", "--model", "gemini-2.5-pro"}) {
		t.Fatalf("launchArgs = %v", args)
	}

	// 3. Conversation view reads Gemini CLI's JSONL transcript natively.
	repo := "/work/demo"
	logPath, err := agentadapter.ResolveTranscriptPath(preset.Transcript.PathTemplate, home, "", repo, "gem-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	logBody := `{"id":"1","type":"user","content":"Hello Gemini","timestamp":"2026-12-19T12:00:00Z"}
{"id":"2","type":"gemini","content":"Hello human!","timestamp":"2026-12-19T12:00:01Z"}
`
	if err := os.WriteFile(logPath, []byte(logBody), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := o.tr.For(transcript.RunRef{AgentKind: "gemini", AgentSessionID: "gem-1", RepoPath: repo})
	if err != nil {
		t.Fatalf("tr.For: %v", err)
	}
	defer src.Close()
	msgs, _, err := src.Read(context.Background(), transcript.Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Content != "Hello Gemini" || msgs[1].Content != "Hello human!" {
		t.Fatalf("unexpected conversation: %+v", msgs)
	}

	// 4. Structured ACP approval dialog works without screen scraping.
	perm := acp.RequestPermissionParams{
		SessionID: "acp-1",
		ToolCall: acp.ToolCallSummary{
			ToolCallID: "tc-1",
			Title:      "Run tests",
			Kind:       "execute",
			RawInput:   json.RawMessage(`{"command":"go test ./..."}`),
		},
		Options: []acp.PermissionOption{
			{OptionID: "allow", Name: "Allow once", Kind: acp.PermissionAllowOnce},
			{OptionID: "reject", Name: "Reject", Kind: acp.PermissionRejectOnce},
		},
	}
	d := prompt.FromACPPermission(perm)
	if d == nil || d.Request == nil || d.Request.Kind != model.DialogRequestCommand || d.Request.Allow != 0 {
		t.Fatalf("unexpected ACP approval dialog: %+v", d)
	}

	// Verify ACP transcript also opens via orchestrator registry.
	setConfig(o, func(c *config.Config) {
		c.Agents.Custom = append(c.Agents.Custom, config.CustomAgent{
			Kind:     "goose",
			Label:    "Goose",
			Binary:   "goose",
			Args:     []string{"acp"},
			Protocol: agentadapter.ProtocolACP,
		})
	})
	o.registerCustomAdapters()
	gt, gcaps := o.agentCapabilities("goose")
	if gt != "native" || !slices.Contains(gcaps, "approvals") || !slices.Contains(gcaps, "resume") {
		t.Fatalf("unexpected goose capabilities: transcripts=%q caps=%v", gt, gcaps)
	}
	acpPath, err := transcript.ACPLogPath(home, "acp-1")
	if err != nil {
		t.Fatal(err)
	}
	el, err := acp.OpenEventLog(acpPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = el.Append(acp.LogEntry{Time: time.Now().UTC(), Type: "user", SessionID: "acp-1", Text: "Hi Goose"})
	_ = el.Close()
	asrc, err := o.tr.For(transcript.RunRef{AgentKind: "goose", AgentSessionID: "acp-1"})
	if err != nil {
		t.Fatalf("goose tr.For: %v", err)
	}
	defer asrc.Close()
	amsgs, _, err := asrc.Read(context.Background(), transcript.Cursor{})
	if err != nil || len(amsgs) != 1 || amsgs[0].Content != "Hi Goose" {
		t.Fatalf("unexpected goose messages: %+v err=%v", amsgs, err)
	}
}
