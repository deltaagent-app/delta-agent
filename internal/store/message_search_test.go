package store

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// appendTexts appends assistant text messages to a run.
func appendTexts(t *testing.T, st *Store, runID string, kind model.MessageKind, contents ...string) {
	t.Helper()
	for _, c := range contents {
		if _, err := st.AppendMessage(context.Background(), model.Message{
			RunID: runID, Role: model.RoleAssistant, Kind: kind, Content: c, CreatedAt: testBase,
		}); err != nil {
			t.Fatalf("AppendMessage(%q): %v", c, err)
		}
	}
}

// messageRowid returns the rowid of the message holding content.
func messageRowid(t *testing.T, st *Store, content string) int64 {
	t.Helper()
	var rowid int64
	if err := st.db.QueryRow(`SELECT rowid FROM message WHERE content = ?`, content).Scan(&rowid); err != nil {
		t.Fatalf("rowid of %q: %v", content, err)
	}
	return rowid
}

// ftsMatches counts the search rows that match an FTS5 query.
func ftsMatches(t *testing.T, st *Store, query string) int {
	t.Helper()
	return countRows(t, st, "message_fts", "message_fts MATCH ?", query)
}

// searchRows counts the rows a search table indexes. Counting the table
// itself would count an external-content table's source rows (message for
// message_fts), indexed or not; its docsize shadow table has one row for
// each indexed row.
func searchRows(t *testing.T, st *Store, table string) int {
	t.Helper()
	return countRows(t, st, table+"_docsize", "1")
}

// assertMessageSearchInStep fails unless message_fts indexes exactly the
// stored messages, each with its text: FTS5's integrity-check with rank 1
// compares an external-content index with the table it reads.
func assertMessageSearchInStep(t *testing.T, st *Store) {
	t.Helper()
	if _, err := st.db.Exec(`INSERT INTO message_fts(message_fts, rank) VALUES ('integrity-check', 1)`); err != nil {
		t.Fatalf("message_fts integrity-check: %v", err)
	}
	if indexed, stored := searchRows(t, st, "message_fts"), countRows(t, st, "message", "1"); indexed != stored {
		t.Fatalf("message_fts indexes %d rows, want the %d messages", indexed, stored)
	}
}

// The index keeps no text of its own: it is an external-content table on
// message, which its triggers keep in step.
func TestMessageSearchKeepsNoCopy(t *testing.T) {
	st := newTestStore(t)
	var ddl string
	if err := st.db.QueryRow(`SELECT sql FROM sqlite_master WHERE name = 'message_fts'`).Scan(&ddl); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ddl, "content='message'") {
		t.Errorf("message_fts = %s, want an external-content table on message", ddl)
	}
	if exists, err := tableExists(context.Background(), st.db, "message_fts_content"); err != nil || exists {
		t.Errorf("message_fts_content exists = %v, %v; want no copy of the messages", exists, err)
	}
	for _, trigger := range []string{"message_fts_insert", "message_fts_delete", "message_fts_update"} {
		if n := countRows(t, st, "sqlite_master", "type = 'trigger' AND name = ?", trigger); n != 1 {
			t.Errorf("trigger %s missing", trigger)
		}
	}
}

// Every way a message is stored, rewritten or deleted keeps its search row in
// step: appends (a re-read transcript line adds no second row), the
// terminal-capture swap, the tool output trim's rewrite and task deletion,
// whose messages go by the run's cascade.
func TestMessageSearchFollowsMessages(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	mustCreateTask(t, st, "tsk_cap", "/r", model.TaskDone, testBase)
	mustCreateRun(t, st, "run_cap", "tsk_cap", 1, model.RunEnded, testBase)
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: "run_cap", Role: model.RoleUser, Kind: model.KindText, Content: "brief echidna", CreatedAt: testBase,
	}); err != nil {
		t.Fatal(err)
	}
	appendTexts(t, st, "run_cap", model.KindTerminal, "terminal kangaroo one", "terminal kangaroo two")
	for range 2 {
		if _, err := st.AppendMessage(ctx, model.Message{
			RunID: "run_cap", Role: model.RoleAssistant, Kind: model.KindText,
			Content: "reread wallaby", SourceKey: "line-1", CreatedAt: testBase,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if n := ftsMatches(t, st, "wallaby"); n != 1 {
		t.Errorf("%d search rows match a transcript line read twice, want 1", n)
	}
	assertMessageSearchInStep(t, st)

	n, err := st.ReplaceTerminalCapture(ctx, "run_cap", []model.Message{{
		Role: model.RoleAssistant, Kind: model.KindText, Content: "native platypus", SourceKey: "k1", CreatedAt: testBase,
	}})
	if err != nil || n != 1 {
		t.Fatalf("ReplaceTerminalCapture = %d, %v", n, err)
	}
	if n := ftsMatches(t, st, "kangaroo"); n != 0 {
		t.Errorf("%d search rows still match the terminal capture", n)
	}
	for _, q := range []string{"echidna", "platypus"} {
		if n := ftsMatches(t, st, q); n != 1 {
			t.Errorf("%d search rows match %q, want 1", n, q)
		}
	}
	assertMessageSearchInStep(t, st)

	if _, err := st.db.Exec(`UPDATE message SET content = 'native numbat' WHERE content = 'native platypus'`); err != nil {
		t.Fatal(err)
	}
	if ftsMatches(t, st, "platypus") != 0 || ftsMatches(t, st, "numbat") != 1 {
		t.Error("a rewritten message's search row still holds its old text")
	}
	hits, err := st.Search(ctx, "", "numbat", 10)
	if err != nil || len(hits.Messages) != 1 || hits.Messages[0].Snippet != "native numbat" {
		t.Errorf("Search(numbat) = %+v, %v; want the rewritten message with its new text", hits.Messages, err)
	}
	assertMessageSearchInStep(t, st)

	if _, err := st.DeleteTask(ctx, "tsk_cap"); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if n := searchRows(t, st, "message_fts"); n != 0 {
		t.Errorf("%d search rows left after the task's messages went", n)
	}
	assertMessageSearchInStep(t, st)
}

// A message the index does not hold, as one stored while a restored copy's
// omitted index was still empty, can still be deleted and rewritten: FTS5
// fails a delete of a row it never indexed, so the triggers skip it.
func TestMessageSearchSkipsUnindexedMessages(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	done := time.Now().UTC().Add(-time.Hour)
	seedRetentionTask(t, st, "tsk_gone", model.TaskDone, &done, "deleteme")
	appendTexts(t, st, "run_tsk_gone", model.KindText, "unindexed wombat")
	seedRetentionTask(t, st, "tsk_kept", model.TaskDone, &done, "keepme")
	appendTexts(t, st, "run_tsk_kept", model.KindText, "unindexed quokka")
	if _, err := st.db.Exec(`INSERT INTO message_fts(message_fts) VALUES ('delete-all')`); err != nil {
		t.Fatal(err)
	}

	if _, err := st.DeleteTask(ctx, "tsk_gone"); err != nil {
		t.Fatalf("DeleteTask of unindexed messages: %v", err)
	}
	if _, err := st.db.Exec(`UPDATE message SET content = 'indexed quokka' WHERE content = 'unindexed quokka'`); err != nil {
		t.Fatalf("rewrite an unindexed message: %v", err)
	}
	// The rewrite indexes the new text.
	if n := ftsMatches(t, st, "indexed"); n != 1 {
		t.Errorf("%d search rows match the rewritten message, want 1", n)
	}
	if err := st.RebuildSearchIndex(ctx); err != nil {
		t.Fatalf("RebuildSearchIndex: %v", err)
	}
	assertMessageSearchInStep(t, st)
}

// Migration 0077 replaces the regular message_fts, with its copy of every
// message, by the external-content index. It indexes each message on its
// own rowid, whatever the old index held (a row an older scrub moved off its
// message's rowid included), and logs its progress.
func TestMigrationMessageSearchExternalContent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v76.db")
	raw := openSchema(t, path, 76)
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	st := migrateSchema(t, path, 76)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	now := testBase.UnixMilli()
	exec(`INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at)
		VALUES ('tsk_v76', 'Old task', 'old prompt', '/repo', 'claude', 'review', ?, ?)`, now, now)
	exec(`INSERT INTO run (id, task_id, attempt, herdr_session, agent_kind, status, last_activity_at)
		VALUES ('run_v76', 'tsk_v76', 1, 's', 'claude', 'ended', ?)`, now)
	contents := []string{"first bandicoot", "second bandicoot", "moved cassowary", "deleted dingo", "last emu"}
	for i, c := range contents {
		id := "msg_v76_" + string(rune('a'+i))
		exec(`INSERT INTO message (id, run_id, seq, role, kind, content, partial, created_at)
			VALUES (?, 'run_v76', ?, 'assistant', 'text', ?, 0, ?)`, id, i+1, c, now)
		exec(`INSERT INTO message_fts(rowid, id, run_id, content)
			SELECT rowid, id, run_id, content FROM message WHERE id = ?`, id)
	}
	// An older scrub could leave a search row off its message's rowid, and
	// a message gap below the highest rowid.
	exec(`DELETE FROM message_fts WHERE rowid = (SELECT rowid FROM message WHERE content = 'moved cassowary')`)
	exec(`INSERT INTO message_fts(rowid, id, run_id, content)
		SELECT 1000, id, run_id, content FROM message WHERE content = 'moved cassowary'`)
	exec(`DELETE FROM message_fts WHERE rowid = (SELECT rowid FROM message WHERE content = 'deleted dingo')`)
	exec(`DELETE FROM message WHERE content = 'deleted dingo'`)

	var logs bytes.Buffer
	st.log = slog.New(slog.NewTextHandler(&logs, nil))
	batch, progress := fillMessageSearchBatch, fillMessageSearchProgress
	fillMessageSearchBatch, fillMessageSearchProgress = 2, 0
	t.Cleanup(func() { fillMessageSearchBatch, fillMessageSearchProgress = batch, progress })
	if err := st.migrateTo(ctx, 77); err != nil {
		t.Fatalf("migrate to 77: %v", err)
	}

	if exists, err := tableExists(ctx, st.db, "message_fts_content"); err != nil || exists {
		t.Errorf("message_fts_content exists = %v, %v after 0077", exists, err)
	}
	assertMessageSearchInStep(t, st)
	for q, want := range map[string]int{"bandicoot": 2, "cassowary": 1, "dingo": 0, "emu": 1} {
		if n := ftsMatches(t, st, q); n != want {
			t.Errorf("%d search rows match %q, want %d", n, q, want)
		}
	}
	var onRowid int
	if err := st.db.QueryRow(`SELECT count(*) FROM message_fts f JOIN message m ON m.rowid = f.rowid
		WHERE message_fts MATCH 'cassowary' AND m.content = 'moved cassowary'`).Scan(&onRowid); err != nil || onRowid != 1 {
		t.Errorf("the moved message's search row is on its rowid: %d, %v", onRowid, err)
	}
	out := logs.String()
	for _, want := range []string{"migrating the database", "rebuilding the message search index", "indexed=", "message search index rebuilt", "messages=4"} {
		if !strings.Contains(out, want) {
			t.Errorf("migration log lacks %q:\n%s", want, out)
		}
	}
	// Deleting the old task after the upgrade goes through the triggers.
	exec(`DELETE FROM task WHERE id = 'tsk_v76'`)
	assertMessageSearchInStep(t, st)
}
