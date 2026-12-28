package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestRunBaseTreeAndPRURL(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	mustCreateTask(t, st, "tsk_snap", "/repo", model.TaskQueued, testBase)

	run := model.Run{
		ID: "run_snap", TaskID: "tsk_snap", Attempt: 1, HerdrSession: "s",
		AgentKind: "claude", Status: model.RunStarting,
		StartedAt: testBase, LastActivityAt: testBase, BaseTree: "tree1",
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if err := st.SetRunBaseTree(ctx, run.ID, "tree2"); err != nil {
		t.Fatalf("SetRunBaseTree: %v", err)
	}
	if err := st.SetRunPRURL(ctx, run.ID, "https://example.test/pull/1"); err != nil {
		t.Fatalf("SetRunPRURL: %v", err)
	}
	// A full-row update from an older copy must not roll the narrow fields back.
	run.Status = model.RunRunning
	if err := st.UpdateRun(ctx, run); err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	got, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.BaseTree != "tree2" || got.PRURL != "https://example.test/pull/1" || got.Status != model.RunRunning {
		t.Fatalf("run = %+v", got)
	}
	if err := st.SetRunBaseTree(ctx, "run_missing", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetRunBaseTree(missing) = %v", err)
	}
	if err := st.SetRunPRURL(ctx, "", "x"); err == nil {
		t.Fatal("SetRunPRURL without an id should fail")
	}
}

func TestTaskToolInputs(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	mustCreateTask(t, st, "tsk_tools", "/repo", model.TaskQueued, testBase)
	mustCreateTask(t, st, "tsk_other", "/repo", model.TaskQueued, testBase)
	for i, id := range []string{"run_t1", "run_t2", "run_o1"} {
		task := "tsk_tools"
		if id == "run_o1" {
			task = "tsk_other"
		}
		if err := st.CreateRun(ctx, model.Run{
			ID: id, TaskID: task, Attempt: i + 1, HerdrSession: "s", AgentKind: "claude",
			StartedAt: testBase, LastActivityAt: testBase,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add := func(runID, tool, content string, kind model.MessageKind) {
		t.Helper()
		if _, err := st.AppendMessage(ctx, model.Message{
			RunID: runID, Role: model.RoleAssistant, Kind: kind, ToolName: tool,
			Content: content, CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	add("run_t1", "Edit", `{"file_path":"/repo/a.go"}`, model.KindToolUse)
	add("run_t1", "Read", `{"file_path":"/repo/b.go"}`, model.KindToolUse)
	add("run_t2", "apply_patch", `0123456789`, model.KindToolUse)
	add("run_t2", "Edit", `result text`, model.KindToolResult)
	add("run_o1", "Edit", `{"file_path":"/repo/other.go"}`, model.KindToolUse)

	got, err := st.TaskToolInputs(ctx, "tsk_tools", []string{"EDIT", "apply_patch"}, 4, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ToolName != "Edit" || got[0].Content != `{"fi` ||
		got[1].ToolName != "apply_patch" || got[1].Content != "0123" {
		t.Fatalf("tool inputs = %+v", got)
	}
	limited, err := st.TaskToolInputs(ctx, "tsk_tools", []string{"edit", "apply_patch"}, 0, 1)
	if err != nil || len(limited) != 1 || limited[0].Content != `{"file_path":"/repo/a.go"}` {
		t.Fatalf("limited = %+v, %v", limited, err)
	}
}
