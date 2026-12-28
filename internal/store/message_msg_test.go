package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
)

// newMsgTestRun creates a task and its run for the content_msg tests.
func newMsgTestRun(t *testing.T, st *Store, runID string) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_" + runID, Title: "Status lines", Prompt: "p", RepoPath: "/repo",
		AgentKind: "claude", Status: model.TaskRunning, CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: "tsk_" + runID, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: testBase, LastActivityAt: testBase,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
}

// TestMessageContentMsgRoundTrip checks that a status line's Msg is stored
// beside its English and read back by every path that returns messages,
// numbers included, and that a message without one reads back without one.
func TestMessageContentMsgRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	newMsgTestRun(t, st, "run_msg")

	status := model.Message{
		RunID: "run_msg", Role: model.RoleSystem, Kind: model.KindStatus,
		Content: "Started 2 subtasks. a; b. They run through the queue; follow them under Subtasks.",
		ContentMsg: &i18n.Msg{Code: "server.status.subtasksStarted", Params: map[string]any{
			"count": 2, "subtasks": "a; b",
		}},
		CreatedAt: testBase,
	}
	if _, err := st.AppendMessage(ctx, status); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: "run_msg", Role: model.RoleAssistant, Kind: model.KindText, Content: "done", CreatedAt: testBase,
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	msgs, _, err := st.ListMessages(ctx, "run_msg", 0, 10)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("ListMessages = %+v, %v", msgs, err)
	}
	got := msgs[0].ContentMsg
	if got == nil || got.Code != "server.status.subtasksStarted" || got.Params["subtasks"] != "a; b" ||
		got.Params["count"] != float64(2) || msgs[0].Content != status.Content {
		t.Fatalf("status row = %+v (msg %+v)", msgs[0], got)
	}
	if msgs[1].ContentMsg != nil {
		t.Fatalf("reply has a msg: %+v", msgs[1].ContentMsg)
	}

	// The search index keeps the English.
	hits, err := st.Search(ctx, "", "queue", 10)
	if err != nil || len(hits.Messages) != 1 || hits.Messages[0].Kind != model.KindStatus {
		t.Fatalf("Search = %+v, %v", hits.Messages, err)
	}

	exp, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	var exported *model.Message
	for i := range exp.Messages {
		if exp.Messages[i].RunID == "run_msg" && exp.Messages[i].Kind == model.KindStatus {
			exported = &exp.Messages[i]
		}
	}
	if exported == nil || exported.ContentMsg == nil || exported.ContentMsg.Code != "server.status.subtasksStarted" {
		t.Fatalf("exported status = %+v", exported)
	}

	// A recovered transcript keeps the Msg of its status lines too.
	if _, err := st.ReplaceTerminalCapture(ctx, "run_msg", []model.Message{{
		Role: model.RoleSystem, Kind: model.KindStatus, Content: "Context compacted", SourceKey: "c:1",
		ContentMsg: &i18n.Msg{Code: "server.status.contextCompacted"},
	}}); err != nil {
		t.Fatalf("ReplaceTerminalCapture: %v", err)
	}
	last, err := st.LastMessage(ctx, "run_msg")
	if err != nil || last == nil || last.ContentMsg == nil || last.ContentMsg.Code != "server.status.contextCompacted" ||
		last.ContentMsg.Params != nil {
		t.Fatalf("LastMessage = %+v, %v", last, err)
	}
}

// TestMigration0063MessageContentMsg checks that messages written before
// the migration read back with no Msg, and their English unchanged.
func TestMigration0063MessageContentMsg(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	raw := openSchema(t, path, 61)
	now := toMillis(testBase)
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at)
			VALUES ('tsk_old', 'Old', 'p', '/repo', 'claude', 'review', ?, ?)`, []any{now, now}},
		{`INSERT INTO run (id, task_id, attempt, herdr_session, agent_kind, status, started_at, last_activity_at)
			VALUES ('run_old', 'tsk_old', 1, 's', 'claude', 'ended', ?, ?)`, []any{now, now}},
		{`INSERT INTO message (id, run_id, seq, role, kind, content, partial, created_at)
			VALUES ('msg_old', 'run_old', 1, 'system', 'status', 'Resumed the previous agent session.', 0, ?)`, []any{now}},
	} {
		if _, err := raw.Exec(stmt.sql, stmt.args...); err != nil {
			t.Fatalf("%s: %v", stmt.sql, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open after migration: %v", err)
	}
	defer st.Close()

	msgs, _, err := st.ListMessages(ctx, "run_old", 0, 10)
	if err != nil || len(msgs) != 1 || msgs[0].ContentMsg != nil || msgs[0].Content != "Resumed the previous agent session." {
		t.Fatalf("migrated messages = %+v, %v", msgs, err)
	}
}

// TestScrubMasksContentMsg checks that the secret scrub reads a status
// line's Msg as a JSON column beside its English and rewrites both.
func TestScrubMasksContentMsg(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	newMsgTestRun(t, st, "run_scrub")
	const secret = "sk_live_scrubbed_value"
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: "run_scrub", Role: model.RoleSystem, Kind: model.KindStatus,
		Content:    "Answered: " + secret,
		ContentMsg: &i18n.Msg{Code: "server.status.answered", Params: map[string]any{"answer": secret}},
		CreatedAt:  testBase,
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if cols := ScrubColumns(ScrubMessages); len(cols) != 2 || cols[1].Name != "content_msg" || !cols[1].JSON {
		t.Fatalf("scrub columns = %+v", cols)
	}
	batch, err := st.ScrubPage(ctx, ScrubMessages, ScrubQuery{Limit: 10})
	if err != nil || len(batch.Rows) != 1 {
		t.Fatalf("ScrubPage = %+v, %v", batch, err)
	}
	row := batch.Rows[0]
	for i := range row.Fields {
		row.Fields[i] = strings.ReplaceAll(row.Fields[i], secret, "[secret S]")
	}
	if _, err := st.ScrubRewrite(ctx, ScrubMessages, []ScrubRow{row}); err != nil {
		t.Fatalf("ScrubRewrite: %v", err)
	}
	last, err := st.LastMessage(ctx, "run_scrub")
	if err != nil || last.Content != "Answered: [secret S]" || last.ContentMsg == nil ||
		last.ContentMsg.Params["answer"] != "[secret S]" {
		t.Fatalf("scrubbed = %+v (%+v), %v", last, last.ContentMsg, err)
	}
}
