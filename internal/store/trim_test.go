package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
)

// trimNote is the note a test cut marks a row with.
var trimNote = &i18n.Msg{Code: "server.message.outputTrimmed", Params: map[string]any{"size": "6 KB", "days": 7}}

// trimEnds is a test cut: the first and last 16 bytes around a marker.
func trimEnds(content string) (string, *i18n.Msg, bool) {
	return content[:16] + "\n[cut]\n" + content[len(content)-16:], trimNote, true
}

// longOutput is a tool output of about n bytes with head, middle and tail
// words a search can tell apart.
func longOutput(head, middle, tail string, n int) string {
	pad := strings.Repeat("x", n/2)
	return head + " " + strings.Repeat(" ", 16) + pad + " " + middle + " " + pad + " " + strings.Repeat(" ", 16) + tail
}

func appendMessage(t *testing.T, st *Store, m model.Message) {
	t.Helper()
	if m.CreatedAt.IsZero() {
		m.CreatedAt = testBase
	}
	if _, err := st.AppendMessage(context.Background(), m); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
}

func trimTaskIDs(tasks []TrimTask) []string {
	ids := make([]string, len(tasks))
	for i, task := range tasks {
		ids[i] = task.ID
	}
	return ids
}

// A trim covers terminal tasks that finished before the cutoff and that it
// has not been through since; a task that finished again after its mark is
// covered again.
func TestTrimTasksSelectsFinishedUnmarkedTasks(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond) // as stored
	old := now.AddDate(0, 0, -30)
	older := old.Add(-time.Hour)
	recent := now.Add(-time.Hour)
	seedRetentionTask(t, st, "tsk_old_done", model.TaskDone, &older, "a")
	seedRetentionTask(t, st, "tsk_old_failed", model.TaskFailed, &old, "b")
	seedRetentionTask(t, st, "tsk_old_stopped", model.TaskStopped, &old, "c")
	seedRetentionTask(t, st, "tsk_recent", model.TaskDone, &recent, "d")
	seedRetentionTask(t, st, "tsk_review", model.TaskReview, nil, "e")
	cutoff := now.AddDate(0, 0, -7)

	tasks, err := st.TrimTasks(ctx, cutoff, nil, 10)
	if err != nil {
		t.Fatalf("TrimTasks: %v", err)
	}
	want := []string{"tsk_old_done", "tsk_old_failed", "tsk_old_stopped"}
	if got := trimTaskIDs(tasks); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("TrimTasks = %v, want %v, oldest finish first", got, want)
	}
	assertTime(t, "finished_at", older, tasks[0].FinishedAt)

	page, err := st.TrimTasks(ctx, cutoff, &tasks[0], 1)
	if err != nil || len(page) != 1 || page[0].ID != "tsk_old_failed" {
		t.Fatalf("TrimTasks after the first = %v, %v; want tsk_old_failed", trimTaskIDs(page), err)
	}

	if ok, err := st.MarkOutputTrimmed(ctx, "tsk_old_done", older.Add(time.Second), now); err != nil || ok {
		t.Fatalf("MarkOutputTrimmed with another finish = %v, %v; want no mark", ok, err)
	}
	if ok, err := st.MarkOutputTrimmed(ctx, "tsk_old_done", older, now); err != nil || !ok {
		t.Fatalf("MarkOutputTrimmed = %v, %v; want the mark set", ok, err)
	}
	tasks, err = st.TrimTasks(ctx, cutoff, nil, 10)
	if err != nil {
		t.Fatalf("TrimTasks: %v", err)
	}
	if got := trimTaskIDs(tasks); strings.Join(got, ",") != "tsk_old_failed,tsk_old_stopped" {
		t.Fatalf("TrimTasks after the mark = %v, want the marked task left out", got)
	}

	// A task that finished again after its mark is covered again.
	if _, err := st.db.Exec(`UPDATE task SET output_trimmed_at = finished_at - 1 WHERE id = 'tsk_old_done'`); err != nil {
		t.Fatal(err)
	}
	tasks, err = st.TrimTasks(ctx, cutoff, nil, 10)
	if err != nil || len(tasks) != 3 {
		t.Fatalf("TrimTasks after a later finish = %v, %v; want the task back", trimTaskIDs(tasks), err)
	}
}

// TrimRewrite cuts only the task's untrimmed tool results over the size,
// marks them, and keeps the search index in step: the cut text no longer
// matches, the kept ends still do, and other messages are untouched.
func TestTrimRewriteCutsToolResultsAndTheirSearchRows(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	cutoff := now.AddDate(0, 0, -7)
	seedRetentionTask(t, st, "tsk_trim", model.TaskDone, &old, "needle")
	seedRetentionTask(t, st, "tsk_other", model.TaskDone, &old, "other")
	run := "run_tsk_trim"

	long := longOutput("alpaca", "wombat", "zebra", 6000)
	appendMessage(t, st, model.Message{RunID: run, Role: model.RoleTool, Kind: model.KindToolResult, Content: long})
	appendMessage(t, st, model.Message{RunID: run, Role: model.RoleTool, Kind: model.KindToolResult, Content: "short quokka result"})
	appendMessage(t, st, model.Message{RunID: run, Role: model.RoleAssistant, Kind: model.KindToolUse, ToolName: "Write",
		Content: longOutput("write", "kookaburra", "input", 6000)})
	appendMessage(t, st, model.Message{RunID: run, Role: model.RoleAssistant, Kind: model.KindText,
		Content: longOutput("reply", "platypus", "text", 6000)})
	appendMessage(t, st, model.Message{RunID: "run_tsk_other", Role: model.RoleTool, Kind: model.KindToolResult,
		Content: longOutput("another", "echidna", "task", 6000)})
	indexed := searchRows(t, st, "message_fts")

	outputs, err := st.TrimOutputs(ctx, "tsk_trim", 4096)
	if err != nil {
		t.Fatalf("TrimOutputs: %v", err)
	}
	if len(outputs) != 1 || outputs[0].Bytes != int64(len(long)) {
		t.Fatalf("TrimOutputs = %+v, want the one long tool result of %d bytes", outputs, len(long))
	}

	// A rowid of another task, or of a message that is no tool result, is
	// skipped.
	other, err := st.TrimOutputs(ctx, "tsk_other", 4096)
	if err != nil || len(other) != 1 {
		t.Fatalf("TrimOutputs(other) = %+v, %v", other, err)
	}
	text := messageRowid(t, st, longOutput("reply", "platypus", "text", 6000))
	res, err := st.TrimRewrite(ctx, "tsk_trim", cutoff, 4096, []int64{outputs[0].RowID, other[0].RowID, text}, trimEnds)
	if err != nil {
		t.Fatalf("TrimRewrite: %v", err)
	}
	cut, _, _ := trimEnds(long)
	if res.Rows != 1 || res.Saved != int64(len(long)-len(cut)) {
		t.Fatalf("TrimRewrite = %+v, want 1 row and %d bytes", res, len(long)-len(cut))
	}

	msgs, _, err := st.ListMessages(ctx, run, 0, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var trimmed *model.Message
	for i := range msgs {
		if msgs[i].ContentMsg != nil {
			if trimmed != nil {
				t.Fatalf("more than one message marked trimmed")
			}
			trimmed = &msgs[i]
		}
	}
	if trimmed == nil || trimmed.Kind != model.KindToolResult || trimmed.Content != cut {
		t.Fatalf("trimmed message = %+v, want the cut tool result", trimmed)
	}
	if trimmed.ContentMsg.Code != trimNote.Code || trimmed.ContentMsg.Params["size"] != "6 KB" {
		t.Errorf("note = %+v, want %+v", trimmed.ContentMsg, trimNote)
	}

	for query, want := range map[string]int{
		"wombat": 0, "alpaca": 1, "zebra": 1, // the cut result
		"quokka": 1, "kookaburra": 1, "platypus": 1, "echidna": 1, // untouched
	} {
		if n := ftsMatches(t, st, query); n != want {
			t.Errorf("%d search rows match %q, want %d", n, query, want)
		}
	}
	if n := searchRows(t, st, "message_fts"); n != indexed {
		t.Errorf("%d search rows, want still one per message (%d)", n, indexed)
	}
	assertMessageSearchInStep(t, st)

	// Trimmed rows are not listed again, and a second rewrite changes
	// nothing.
	if again, err := st.TrimOutputs(ctx, "tsk_trim", 4096); err != nil || len(again) != 0 {
		t.Fatalf("TrimOutputs after the trim = %+v, %v; want none", again, err)
	}
	if res, err := st.TrimRewrite(ctx, "tsk_trim", cutoff, 4096, []int64{outputs[0].RowID}, trimEnds); err != nil || res.Rows != 0 {
		t.Fatalf("second TrimRewrite = %+v, %v; want nothing", res, err)
	}
}

// A task revived after it was listed is left as it is.
func TestTrimRewriteRefusesATaskNoLongerFinished(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	seedRetentionTask(t, st, "tsk_revived", model.TaskDone, &old, "x")
	long := longOutput("alpaca", "wombat", "zebra", 6000)
	appendMessage(t, st, model.Message{RunID: "run_tsk_revived", Role: model.RoleTool, Kind: model.KindToolResult, Content: long})
	outputs, err := st.TrimOutputs(ctx, "tsk_revived", 4096)
	if err != nil || len(outputs) != 1 {
		t.Fatalf("TrimOutputs = %+v, %v", outputs, err)
	}
	if err := st.SetTaskStatus(ctx, "tsk_revived", model.TaskRunning, ""); err != nil {
		t.Fatalf("SetTaskStatus: %v", err)
	}
	_, err = st.TrimRewrite(ctx, "tsk_revived", now.AddDate(0, 0, -7), 4096, []int64{outputs[0].RowID}, trimEnds)
	if !errors.Is(err, ErrTaskChanged) {
		t.Fatalf("TrimRewrite = %v, want ErrTaskChanged", err)
	}
	if n := countRows(t, st, "message", "content = ?", long); n != 1 {
		t.Errorf("the output changed for a task that runs again")
	}
	if n := ftsMatches(t, st, "wombat"); n != 1 {
		t.Errorf("%d search rows match the output, want 1", n)
	}
}

// Merging the index in steps ends, and search still finds what is left and
// nothing that was cut.
func TestMergeMessageSearchRunsToTheEnd(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	seedRetentionTask(t, st, "tsk_merge", model.TaskDone, &old, "x")
	// Each message is its own transaction, so each adds an index segment.
	for i := 0; i < 20; i++ {
		appendMessage(t, st, model.Message{RunID: "run_tsk_merge", Role: model.RoleTool, Kind: model.KindToolResult,
			Content: longOutput("alpaca", "wombat", "zebra", 6000)})
	}
	outputs, err := st.TrimOutputs(ctx, "tsk_merge", 4096)
	if err != nil || len(outputs) != 20 {
		t.Fatalf("TrimOutputs = %d, %v", len(outputs), err)
	}
	ids := make([]int64, len(outputs))
	for i, o := range outputs {
		ids[i] = o.RowID
	}
	if res, err := st.TrimRewrite(ctx, "tsk_merge", now.AddDate(0, 0, -7), 4096, ids, trimEnds); err != nil || res.Rows != 20 {
		t.Fatalf("TrimRewrite = %+v, %v", res, err)
	}

	if _, err := st.MergeMessageSearch(ctx, 0, true); err == nil {
		t.Fatal("MergeMessageSearch with no pages: want an error")
	}
	steps, worked := 0, true
	for ; worked && steps < 100; steps++ {
		worked, err = st.MergeMessageSearch(ctx, 4, steps == 0)
		if err != nil {
			t.Fatalf("MergeMessageSearch step %d: %v", steps, err)
		}
	}
	if worked {
		t.Fatalf("merge still had work after %d steps", steps)
	}
	if steps < 2 {
		t.Errorf("merge took %d steps, want it to have merged something", steps)
	}
	if n := ftsMatches(t, st, "wombat"); n != 0 {
		t.Errorf("%d search rows match the cut text", n)
	}
	if n := ftsMatches(t, st, "alpaca"); n != 20 {
		t.Errorf("%d search rows match the kept start, want 20", n)
	}
	if res, err := st.db.Exec(`INSERT INTO message_fts(message_fts) VALUES ('integrity-check')`); err != nil {
		t.Errorf("integrity-check after the merge: %v (%v)", err, res)
	}
}
