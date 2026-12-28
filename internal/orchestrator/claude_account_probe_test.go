package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

func writeProbeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestOpenTranscriptWarnsWhenClaudeRanOnAnotherAccount pins the account check: a run
// pinned to one account whose log lands under another (a shell function
// dropped CLAUDE_CONFIG_DIR) gets a warning on its timeline and is tailed
// from where the log really is.
func TestOpenTranscriptWarnsWhenClaudeRanOnAnotherAccount(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	prev := nativeTranscriptWait
	nativeTranscriptWait = 50 * time.Millisecond
	t.Cleanup(func() { nativeTranscriptWait = prev })

	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	ctx := context.Background()
	rd := filepath.Join(home, ".claude-rd")
	if err := os.MkdirAll(rd, 0o755); err != nil {
		t.Fatal(err)
	}
	acct, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "R&D", ConfigDir: rd})
	if err != nil {
		t.Fatal(err)
	}

	const taskID, runID, session = "tsk_wrong_account", "run_wrong_account", "sess-wrong"
	createTestTask(t, st, taskID, model.TaskRunning)
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "platform", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	// The log is under the default account, not the selected R&D one.
	path := filepath.Join(home, ".claude", "projects", "-repo", session+".jsonl")
	writeProbeFile(t, path, `{"type":"user","uuid":"u1","message":{"role":"user","content":"hi"}}`+"\n")

	octx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ref := transcript.RunRef{
		AgentKind: transcript.AgentClaude, AgentSessionID: session, RepoPath: "/repo", ConfigDir: acct.ConfigDir,
	}
	src, _, err := o.openTranscript(octx, model.Task{ID: taskID}, model.Run{ID: runID}, ref)
	if err != nil {
		t.Fatalf("openTranscript: %v", err)
	}
	defer src.Close()
	msgs, _, err := src.Read(ctx, transcript.Cursor{})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("read tailed log = %+v, %v; want the default account's message", msgs, err)
	}

	conv, _, _ := st.ListMessages(ctx, runID, 0, 100)
	if len(conv) != 1 || conv[0].Kind != model.KindStatus ||
		!strings.Contains(conv[0].Content, `ran on Claude account "Default", not the selected "R&D"`) {
		t.Fatalf("conversation = %+v, want one account warning", conv)
	}
	events, err := st.ListEvents(ctx, taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Type == "claude.account_mismatch" {
			found = true
			if e.Payload["actual_dir"] != filepath.Join(home, ".claude") || e.Payload["selected_account"] != acct.ID {
				t.Fatalf("mismatch payload = %+v", e.Payload)
			}
		}
		if e.Type == "transcript.missing" {
			t.Fatalf("a found log must not also be reported missing: %+v", events)
		}
	}
	if !found {
		t.Fatalf("timeline = %+v, want claude.account_mismatch", events)
	}

	// After a restart the recorded log keeps being tailed, silently.
	src2, _, err := o.openTranscript(octx, model.Task{ID: taskID}, model.Run{ID: runID, TranscriptPath: path}, ref)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	_ = src2.Close()
	if conv, _, _ = st.ListMessages(ctx, runID, 0, 100); len(conv) != 1 {
		t.Fatalf("conversation after reopen = %+v, want no second warning", conv)
	}
}

// TestWatchClaudeOwnerWarnsOnForeignOwner covers a log in the selected
// directory whose session-owner names another account.
func TestWatchClaudeOwnerWarnsOnForeignOwner(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	rd := filepath.Join(home, ".claude-rd")
	writeProbeFile(t, filepath.Join(rd, ".claude.json"), `{"oauthAccount":{"accountUuid":"rd-uuid"}}`)
	writeProbeFile(t, filepath.Join(home, ".claude.json"), `{"oauthAccount":{"accountUuid":"default-uuid"}}`)
	if _, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "R&D", ConfigDir: rd}); err != nil {
		t.Fatal(err)
	}
	const taskID, runID = "tsk_owner", "run_owner"
	createTestTask(t, st, taskID, model.TaskRunning)
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "platform", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	ref := transcript.RunRef{AgentKind: transcript.AgentClaude, AgentSessionID: "s", RepoPath: "/repo", ConfigDir: rd}

	same := filepath.Join(rd, "projects", "-repo", "same.jsonl")
	writeProbeFile(t, same, `{"type":"session-owner","accountUuid":"rd-uuid","sessionId":"s"}`+"\n")
	o.watchClaudeOwner(ctx, taskID, runID, ref, same)
	if conv, _, _ := st.ListMessages(ctx, runID, 0, 100); len(conv) != 0 {
		t.Fatalf("matching owner warned: %+v", conv)
	}

	foreign := filepath.Join(rd, "projects", "-repo", "s.jsonl")
	writeProbeFile(t, foreign, `{"type":"permission-mode"}`+"\n"+`{"type":"session-owner","accountUuid":"default-uuid","sessionId":"s"}`+"\n")
	o.watchClaudeOwner(ctx, taskID, runID, ref, foreign)
	conv, _, _ := st.ListMessages(ctx, runID, 0, 100)
	if len(conv) != 1 || !strings.Contains(conv[0].Content, `ran on Claude account "Default", not the selected "R&D"`) {
		t.Fatalf("conversation = %+v, want one owner warning", conv)
	}
}

// A task whose account has a held sign-in is not warned when its log lands
// under another account directory: the held token decides the spending
// account, and the log is still tailed from where it is.
func TestOpenTranscriptSkipsMismatchWarningWithHeldLogin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	prev := nativeTranscriptWait
	nativeTranscriptWait = 50 * time.Millisecond
	t.Cleanup(func() { nativeTranscriptWait = prev })

	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	ctx := context.Background()
	rd := filepath.Join(home, ".claude-rd")
	writeProbeFile(t, filepath.Join(rd, ".claude.json"), `{"oauthAccount":{"accountUuid":"rd-uuid"}}`)
	writeProbeFile(t, filepath.Join(home, ".claude.json"), `{"oauthAccount":{"accountUuid":"default-uuid"}}`)
	acct, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "R&D", ConfigDir: rd})
	if err != nil {
		t.Fatal(err)
	}
	o.claudeLoginProbe = func(context.Context, string, string) (claudeTokenOwner, error) {
		return claudeTokenOwner{AccountUUID: "rd-uuid"}, nil
	}
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{
		Kind: "claude", Account: acct.ID, Method: model.LoginOAuthToken, Value: heldClaudeWorkToken,
	}); err != nil {
		t.Fatal(err)
	}

	const taskID, runID, session = "tsk_held_wrong_account", "run_held_wrong_account", "sess-held-wrong"
	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, Title: taskID, Prompt: "do it", RepoPath: "/repo", AgentKind: "claude",
		AgentAccount: acct.ID, AgentConfigDir: rd, Status: model.TaskRunning,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "platform", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	// The log is under the default account, not the selected R&D one.
	path := filepath.Join(home, ".claude", "projects", "-repo", session+".jsonl")
	writeProbeFile(t, path, `{"type":"user","uuid":"u1","message":{"role":"user","content":"hi"}}`+"\n")

	octx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ref := transcript.RunRef{
		AgentKind: transcript.AgentClaude, AgentSessionID: session, RepoPath: "/repo", ConfigDir: acct.ConfigDir,
	}
	src, _, err := o.openTranscript(octx, model.Task{ID: taskID}, model.Run{ID: runID}, ref)
	if err != nil {
		t.Fatalf("openTranscript: %v", err)
	}
	defer src.Close()
	msgs, _, err := src.Read(ctx, transcript.Cursor{})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("read tailed log = %+v, %v; want the default account's message", msgs, err)
	}
	if conv, _, _ := st.ListMessages(ctx, runID, 0, 100); len(conv) != 0 {
		t.Fatalf("conversation = %+v, want no mismatch warning with a held sign-in", conv)
	}
	events, err := st.ListEvents(ctx, taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Type == "claude.account_mismatch" {
			t.Fatalf("timeline = %+v, want no mismatch warning with a held sign-in", events)
		}
	}
}

// With a held sign-in, a session-owner record naming another account does not
// warn: the stored token decides which plan the run spends.
func TestWatchClaudeOwnerSkipsForeignOwnerWithHeldLogin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	rd := filepath.Join(home, ".claude-rd")
	writeProbeFile(t, filepath.Join(rd, ".claude.json"), `{"oauthAccount":{"accountUuid":"rd-uuid"}}`)
	writeProbeFile(t, filepath.Join(home, ".claude.json"), `{"oauthAccount":{"accountUuid":"default-uuid"}}`)
	acct, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "R&D", ConfigDir: rd})
	if err != nil {
		t.Fatal(err)
	}
	o.claudeLoginProbe = func(context.Context, string, string) (claudeTokenOwner, error) {
		return claudeTokenOwner{AccountUUID: "rd-uuid"}, nil
	}
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{
		Kind: "claude", Account: acct.ID, Method: model.LoginOAuthToken, Value: heldClaudeWorkToken,
	}); err != nil {
		t.Fatal(err)
	}
	const taskID, runID = "tsk_held_owner", "run_held_owner"
	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, Title: taskID, Prompt: "do it", RepoPath: "/repo", AgentKind: "claude",
		AgentAccount: acct.ID, AgentConfigDir: rd, Status: model.TaskRunning,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "platform", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(rd, "projects", "-repo", "s.jsonl")
	writeProbeFile(t, foreign, `{"type":"session-owner","accountUuid":"default-uuid","sessionId":"s"}`+"\n")
	ref := transcript.RunRef{AgentKind: transcript.AgentClaude, AgentSessionID: "s", RepoPath: "/repo", ConfigDir: rd}
	o.watchClaudeOwner(ctx, taskID, runID, ref, foreign)
	if conv, _, _ := st.ListMessages(ctx, runID, 0, 100); len(conv) != 0 {
		t.Fatalf("conversation = %+v, want no owner warning with a held sign-in", conv)
	}
}

// TestOpenTranscriptFindsLogUnderServerConfigDir pins the config-dir case: a
// default-account run whose pane kept the server's inherited
// CLAUDE_CONFIG_DIR (not an added account) is still found and tailed, with a
// mismatch warning, instead of being reported missing forever.
func TestOpenTranscriptFindsLogUnderServerConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	inherited := filepath.Join(home, ".claude-rd")
	t.Setenv("CLAUDE_CONFIG_DIR", inherited)
	prev := nativeTranscriptWait
	nativeTranscriptWait = 50 * time.Millisecond
	t.Cleanup(func() { nativeTranscriptWait = prev })

	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	ctx := context.Background()

	const taskID, runID, session = "tsk_inherited", "run_inherited", "sess-inherited"
	createTestTask(t, st, taskID, model.TaskRunning)
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "platform", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(inherited, "projects", "-repo", session+".jsonl")
	writeProbeFile(t, path, `{"type":"user","uuid":"u1","message":{"role":"user","content":"hi"}}`+"\n")

	octx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ref := transcript.RunRef{
		AgentKind: transcript.AgentClaude, AgentSessionID: session, RepoPath: "/repo",
		ConfigDir: filepath.Join(home, ".claude"),
	}
	src, _, err := o.openTranscript(octx, model.Task{ID: taskID}, model.Run{ID: runID}, ref)
	if err != nil {
		t.Fatalf("openTranscript: %v", err)
	}
	defer src.Close()
	msgs, _, err := src.Read(ctx, transcript.Cursor{})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("read tailed log = %+v, %v; want the inherited directory's message", msgs, err)
	}
	events, err := st.ListEvents(ctx, taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Type == "claude.account_mismatch" && e.Payload["actual_dir"] == inherited {
			found = true
		}
		if e.Type == "transcript.missing" {
			t.Fatalf("a found log must not also be reported missing: %+v", events)
		}
	}
	if !found {
		t.Fatalf("timeline = %+v, want claude.account_mismatch naming %s", events, inherited)
	}
}
