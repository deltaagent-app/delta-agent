package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func taskWithStatus(t *testing.T, st *Store, id string, status model.TaskStatus, limited bool) {
	t.Helper()
	if err := st.CreateTask(context.Background(), model.Task{
		ID: id, Title: id, Prompt: "do " + id, RepoPath: "/repo", AgentKind: "claude",
		Status: status, UsageLimited: limited, CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatalf("CreateTask %s: %v", id, err)
	}
}

func TestSetTaskUsageLimited(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if _, err := st.SetTaskUsageLimited(ctx, "", true); err == nil {
		t.Fatal("empty id accepted")
	}
	taskWithStatus(t, st, "tsk_limit", model.TaskReview, false)

	changed, err := st.SetTaskUsageLimited(ctx, "tsk_limit", true)
	if err != nil || !changed {
		t.Fatalf("mark = %v, %v; want changed", changed, err)
	}
	got, err := st.GetTask(ctx, "tsk_limit")
	if err != nil || !got.UsageLimited {
		t.Fatalf("task after mark = %+v, %v", got, err)
	}
	// Marking again is a no-op, so callers write one timeline event.
	if changed, err := st.SetTaskUsageLimited(ctx, "tsk_limit", true); err != nil || changed {
		t.Fatalf("repeat mark = %v, %v; want unchanged", changed, err)
	}
	if changed, err := st.SetTaskUsageLimited(ctx, "tsk_limit", false); err != nil || !changed {
		t.Fatalf("clear = %v, %v; want changed", changed, err)
	}
	if got, _ := st.GetTask(ctx, "tsk_limit"); got.UsageLimited {
		t.Fatal("marker survived clear")
	}
	if changed, err := st.SetTaskUsageLimited(ctx, "tsk_limit", false); err != nil || changed {
		t.Fatalf("repeat clear = %v, %v; want unchanged", changed, err)
	}
	if changed, err := st.SetTaskUsageLimited(ctx, "tsk_missing", true); err != nil || changed {
		t.Fatalf("missing task mark = %v, %v; want unchanged", changed, err)
	}

	// A done task never becomes limited, but an existing marker can be cleared.
	taskWithStatus(t, st, "tsk_done", model.TaskDone, false)
	if changed, err := st.SetTaskUsageLimited(ctx, "tsk_done", true); err != nil || changed {
		t.Fatalf("mark done = %v, %v; want refused", changed, err)
	}
	if got, _ := st.GetTask(ctx, "tsk_done"); got.UsageLimited {
		t.Fatal("done task was marked usage limited")
	}
	taskWithStatus(t, st, "tsk_done_limited", model.TaskDone, true)
	if changed, err := st.SetTaskUsageLimited(ctx, "tsk_done_limited", false); err != nil || !changed {
		t.Fatalf("clear done = %v, %v; want cleared", changed, err)
	}
	if got, _ := st.GetTask(ctx, "tsk_done_limited"); got.UsageLimited {
		t.Fatal("done task marker was not cleared")
	}
}

func TestSwitchTaskAppliesAndClearsHold(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	resets := testBase.Add(time.Hour)
	hold := &model.QueueHold{
		Reason: model.QueueHoldUsageExhausted, Kind: "claude", Account: "default",
		ResetsAt: &resets, Since: testBase,
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_switch", Title: "switch me", Prompt: "do", RepoPath: "/repo",
		AgentKind: "claude", AgentAccount: "cacct_old", AgentConfigDir: "/old/config",
		AgentModel: "claude-old", AgentEffort: "high", Status: model.TaskQueued,
		UsageLimited: true, QueueHold: hold, CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	at := testBase.Add(2 * time.Minute)
	res, err := st.SwitchTask(ctx, "tsk_switch", "codex", "", "", "gpt-5", "medium", at)
	if err != nil {
		t.Fatalf("SwitchTask: %v", err)
	}
	if !res.Applied || res.Status != model.TaskQueued {
		t.Fatalf("SwitchTask result = %+v, want applied queued", res)
	}
	if res.PrevHold == nil || res.PrevHold.Reason != model.QueueHoldUsageExhausted ||
		res.PrevHold.Kind != "claude" || res.PrevHold.Account != "default" ||
		res.PrevHold.ResetsAt == nil || !res.PrevHold.ResetsAt.Equal(resets) {
		t.Fatalf("PrevHold = %+v", res.PrevHold)
	}
	got, err := st.GetTask(ctx, "tsk_switch")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.AgentKind != "codex" || got.AgentAccount != "" || got.AgentConfigDir != "" ||
		got.AgentModel != "gpt-5" || got.AgentEffort != "medium" {
		t.Fatalf("switched fields = %+v", got)
	}
	if !got.UpdatedAt.Equal(at) {
		t.Fatalf("updated_at = %s, want %s", got.UpdatedAt, at)
	}
	if got.QueueHold != nil || got.UsageLimited {
		t.Fatalf("hold/marker survived switch: hold=%+v limited=%v", got.QueueHold, got.UsageLimited)
	}

	// A queued task without a hold reports none.
	res, err = st.SwitchTask(ctx, "tsk_switch", "claude", "", "/home/u/.claude", "", "", at.Add(time.Minute))
	if err != nil || !res.Applied || res.PrevHold != nil {
		t.Fatalf("second SwitchTask = %+v, %v; want applied without hold", res, err)
	}
	got, _ = st.GetTask(ctx, "tsk_switch")
	if got.AgentKind != "claude" || got.AgentAccount != "" || got.AgentConfigDir != "/home/u/.claude" ||
		got.AgentModel != "" || got.AgentEffort != "" {
		t.Fatalf("claude switch fields = %+v", got)
	}
}

func TestSwitchTaskLeavesDoneTaskAlone(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_done", Title: "done", Prompt: "do", RepoPath: "/repo",
		AgentKind: "claude", AgentAccount: "cacct_old", AgentConfigDir: "/old",
		AgentModel: "claude-old", Status: model.TaskDone, UsageLimited: true,
		CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	res, err := st.SwitchTask(ctx, "tsk_done", "codex", "", "", "gpt-5", "", testBase.Add(time.Minute))
	if err != nil {
		t.Fatalf("SwitchTask: %v", err)
	}
	if res.Applied || res.Status != model.TaskDone || res.PrevHold != nil {
		t.Fatalf("done SwitchTask = %+v, want not applied", res)
	}
	got, _ := st.GetTask(ctx, "tsk_done")
	if got.AgentKind != "claude" || got.AgentModel != "claude-old" || got.AgentAccount != "cacct_old" || !got.UsageLimited {
		t.Fatalf("done task changed: %+v", got)
	}

	if _, err := st.SwitchTask(ctx, "", "codex", "", "", "", "", time.Now()); err == nil {
		t.Fatal("empty id accepted")
	}
	if _, err := st.SwitchTask(ctx, "tsk_missing", "codex", "", "", "", "", time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing task error = %v, want ErrNotFound", err)
	}
}
