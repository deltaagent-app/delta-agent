package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestListStartTargetTasks(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	add := func(id, runnerID, branch, worktree string, status model.TaskStatus) {
		t.Helper()
		if err := s.CreateTask(ctx, model.Task{
			ID: id, Title: id, Prompt: "go on", RepoPath: "/repo", AgentKind: "claude",
			Status: status, RunnerID: runnerID, StartBranch: branch, StartWorktree: worktree,
			CreatedAt: testBase, UpdatedAt: testBase,
		}); err != nil {
			t.Fatalf("CreateTask(%s): %v", id, err)
		}
	}
	add("tsk_queued_branch", "", "feature/a", "", model.TaskQueued)
	add("tsk_queued_worktree", "", "", "/worktrees/b", model.TaskQueued)
	add("tsk_starting", "", "feature/c", "", model.TaskStarting)
	add("tsk_running", "", "feature/d", "", model.TaskRunning)
	add("tsk_stopped", "", "feature/e", "", model.TaskStopped)
	add("tsk_plain", "", "", "", model.TaskQueued)
	add("tsk_runner", "box", "feature/r", "", model.TaskQueued)

	got, err := s.ListStartTargetTasks(ctx, "")
	if err != nil {
		t.Fatalf("ListStartTargetTasks: %v", err)
	}
	var ids []string
	for _, task := range got {
		ids = append(ids, task.ID)
	}
	if strings.Join(ids, ",") != "tsk_queued_branch,tsk_queued_worktree,tsk_starting" {
		t.Fatalf("ListStartTargetTasks = %v, want the queued and starting start targets here", ids)
	}
	if got[0].RunnerID != "" || got[0].RepoPath != "/repo" || got[0].StartBranch != "feature/a" ||
		got[1].StartWorktree != "/worktrees/b" {
		t.Fatalf("start target task fields = %+v", got)
	}
	runner, err := s.ListStartTargetTasks(ctx, "box")
	if err != nil || len(runner) != 1 || runner[0].ID != "tsk_runner" {
		t.Fatalf("ListStartTargetTasks(box) = %+v, %v; want tsk_runner", runner, err)
	}
}

func TestRunHasUserText(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	repo := t.TempDir()
	mustCreateTask(t, s, "tsk_user_text", repo, model.TaskRunning, testBase)
	mustCreateRun(t, s, "run_user_text", "tsk_user_text", 1, model.RunRunning, testBase)

	has, err := s.RunHasUserText(ctx, "run_user_text")
	if err != nil {
		t.Fatalf("RunHasUserText: %v", err)
	}
	if has {
		t.Fatal("empty run reported user text")
	}

	// Assistant text and tool results are not user prompts.
	for _, m := range []model.Message{
		{RunID: "run_user_text", Role: model.RoleAssistant, Kind: model.KindText, Content: "working on it"},
		{RunID: "run_user_text", Role: model.RoleTool, Kind: model.KindToolResult, Content: "ok"},
	} {
		if _, err := s.AppendMessage(ctx, m); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}
	if has, err = s.RunHasUserText(ctx, "run_user_text"); err != nil {
		t.Fatalf("RunHasUserText: %v", err)
	} else if has {
		t.Fatal("non-user messages reported user text")
	}

	if _, err := s.AppendMessage(ctx, model.Message{
		RunID: "run_user_text", Role: model.RoleUser, Kind: model.KindText, Content: "the original prompt",
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if has, err = s.RunHasUserText(ctx, "run_user_text"); err != nil {
		t.Fatalf("RunHasUserText: %v", err)
	} else if !has {
		t.Fatal("user text message was not detected")
	}
}

func TestLastToolUse(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	repo := t.TempDir()
	mustCreateTask(t, s, "tsk_tool", repo, model.TaskRunning, testBase)
	mustCreateRun(t, s, "run_tool", "tsk_tool", 1, model.RunRunning, testBase)

	tool, err := s.LastToolUse(ctx, "run_tool")
	if err != nil {
		t.Fatalf("LastToolUse: %v", err)
	}
	if tool != "" {
		t.Fatalf("LastToolUse on empty run = %q, want empty", tool)
	}

	for _, m := range []model.Message{
		{RunID: "run_tool", Role: model.RoleAssistant, Kind: model.KindToolUse, ToolName: "Bash", Content: "{}"},
		{RunID: "run_tool", Role: model.RoleAssistant, Kind: model.KindToolUse, ToolName: "Edit", Content: "{}"},
		{RunID: "run_tool", Role: model.RoleAssistant, Kind: model.KindText, ToolName: "Ignored", Content: "text"},
	} {
		if _, err := s.AppendMessage(ctx, m); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}
	tool, err = s.LastToolUse(ctx, "run_tool")
	if err != nil {
		t.Fatalf("LastToolUse: %v", err)
	}
	if tool != "Edit" {
		t.Fatalf("LastToolUse = %q, want the latest tool_use (Edit)", tool)
	}
}

func TestTouchRunOnlyUpdatesActivity(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	repo := t.TempDir()
	mustCreateTask(t, s, "tsk_touch", repo, model.TaskRunning, testBase)
	mustCreateRun(t, s, "run_touch", "tsk_touch", 1, model.RunRunning, testBase)

	before, err := s.GetRun(ctx, "run_touch")
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	at := testBase.Add(3 * time.Minute)
	if err := s.TouchRun(ctx, "run_touch", at); err != nil {
		t.Fatalf("TouchRun: %v", err)
	}
	after, err := s.GetRun(ctx, "run_touch")
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	assertTime(t, "last_activity_at", at, after.LastActivityAt)
	if after.Status != before.Status || after.AgentSessionID != before.AgentSessionID {
		t.Fatalf("TouchRun changed other fields: %+v -> %+v", before, after)
	}

	if err := s.TouchRun(ctx, "run_missing", at); !errors.Is(err, ErrNotFound) {
		t.Fatalf("TouchRun missing run error = %v, want ErrNotFound", err)
	}
}

func TestRunUsageRoundTripAndNarrowUpdate(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	mustCreateTask(t, s, "tsk_usage", t.TempDir(), model.TaskRunning, testBase)

	usage := model.Usage{
		Input: 100, Output: 50, Reasoning: 7, CacheRead: 900, CacheWrite: 20,
		CostUSD: 0.0125, Model: "claude-sonnet-4", ContextWindow: 200000,
	}
	run := model.Run{
		ID: "run_usage", TaskID: "tsk_usage", Attempt: 2, HerdrSession: "s",
		AgentKind: "claude", AgentSessionID: "sess-usage",
		Status: model.RunRunning, StartedAt: testBase,
		LastActivityAt: testBase.Add(time.Minute), Usage: &usage, Resumed: true,
	}
	if err := s.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	got, err := s.GetRun(ctx, "run_usage")
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.Usage == nil || *got.Usage != usage {
		t.Fatalf("usage = %+v, want %+v", got.Usage, usage)
	}
	if !got.Resumed {
		t.Fatal("resumed flag did not round-trip")
	}

	// A full-row update from a stale copy must not roll usage back.
	stale := *got
	stale.Status = model.RunNeedsInput
	stale.Usage = nil
	if err := s.UpdateRun(ctx, stale); err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	after, err := s.GetRun(ctx, "run_usage")
	if err != nil {
		t.Fatalf("GetRun after update: %v", err)
	}
	if after.Usage == nil || *after.Usage != usage {
		t.Fatalf("UpdateRun clobbered usage: %+v", after.Usage)
	}

	// The narrow setter only changes usage columns.
	next := model.Usage{Input: 200, Output: 80, CostUSD: 0.5, Model: "claude-opus"}
	if err := s.SetRunUsage(ctx, "run_usage", next); err != nil {
		t.Fatalf("SetRunUsage: %v", err)
	}
	final, err := s.GetRun(ctx, "run_usage")
	if err != nil {
		t.Fatalf("GetRun after SetRunUsage: %v", err)
	}
	if final.Usage == nil || *final.Usage != next {
		t.Fatalf("usage after SetRunUsage = %+v, want %+v", final.Usage, next)
	}
	if final.Status != after.Status || final.AgentSessionID != after.AgentSessionID ||
		!final.LastActivityAt.Equal(after.LastActivityAt) || !final.Resumed {
		t.Fatalf("SetRunUsage changed other fields: %+v -> %+v", after, final)
	}

	if err := s.SetRunUsage(ctx, "run_missing", next); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetRunUsage missing run error = %v, want ErrNotFound", err)
	}
}

func TestRunUsageZeroIsOmitted(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	mustCreateTask(t, s, "tsk_no_usage", t.TempDir(), model.TaskRunning, testBase)
	mustCreateRun(t, s, "run_no_usage", "tsk_no_usage", 1, model.RunRunning, testBase)

	got, err := s.GetRun(ctx, "run_no_usage")
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.Usage != nil {
		t.Fatalf("usage = %+v, want nil for an unreported run", got.Usage)
	}
}

func TestSetRunPromptDeliveryIDOnlyUpdatesMarker(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	repo := t.TempDir()
	mustCreateTask(t, s, "tsk_marker", repo, model.TaskRunning, testBase)
	mustCreateRun(t, s, "run_marker", "tsk_marker", 1, model.RunRunning, testBase)

	before, err := s.GetRun(ctx, "run_marker")
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if err := s.SetRunPromptDeliveryID(ctx, "run_marker", "initial:4"); err != nil {
		t.Fatalf("SetRunPromptDeliveryID: %v", err)
	}
	after, err := s.GetRun(ctx, "run_marker")
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if after.PromptDeliveryID != "initial:4" {
		t.Fatalf("prompt_delivery_id = %q", after.PromptDeliveryID)
	}
	if after.Status != before.Status || after.AgentSessionID != before.AgentSessionID ||
		!after.LastActivityAt.Equal(before.LastActivityAt) {
		t.Fatalf("marker update changed other fields: %+v -> %+v", before, after)
	}

	if err := s.SetRunPromptDeliveryID(ctx, "run_missing", "initial:1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing run error = %v, want ErrNotFound", err)
	}
}

func TestRunAPITokenHash(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	mustCreateTask(t, s, "tsk_token", t.TempDir(), model.TaskRunning, testBase)
	mustCreateRun(t, s, "run_token", "tsk_token", 1, model.RunRunning, testBase)

	if got, err := s.RunAPITokenHash(ctx, "run_token"); err != nil || got != "" {
		t.Fatalf("hash of a run without a token = %q, %v; want none", got, err)
	}
	for _, want := range []string{"first", "second"} {
		if err := s.SetRunAPITokenHash(ctx, "run_token", want); err != nil {
			t.Fatalf("SetRunAPITokenHash: %v", err)
		}
		if got, err := s.RunAPITokenHash(ctx, "run_token"); err != nil || got != want {
			t.Fatalf("hash = %q, %v; want %q", got, err, want)
		}
	}
	if _, err := s.RunAPITokenHash(ctx, "run_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing run error = %v, want ErrNotFound", err)
	}
}

func TestCreateRunStartingIsAtomic(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	mustCreateTask(t, s, "tsk_atomic_start", t.TempDir(), model.TaskQueued, testBase)
	run := model.Run{
		ID: "run_atomic_start", TaskID: "tsk_atomic_start", Attempt: 1,
		HerdrSession: "s", AgentKind: "claude", StartedAt: testBase, LastActivityAt: testBase,
	}
	if err := s.CreateRunStarting(ctx, run); err != nil {
		t.Fatalf("CreateRunStarting: %v", err)
	}
	task, err := s.GetTask(ctx, "tsk_atomic_start")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != model.TaskStarting {
		t.Fatalf("task status = %s, want starting", task.Status)
	}
	stored, err := s.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if stored.Status != model.RunStarting {
		t.Fatalf("run status = %s, want starting", stored.Status)
	}

	// A missing task makes the status write fail after the insert: the whole
	// transaction must roll back, leaving no orphan run row.
	orphan := model.Run{
		ID: "run_atomic_orphan", TaskID: "tsk_missing", Attempt: 1,
		HerdrSession: "s", AgentKind: "claude", StartedAt: testBase, LastActivityAt: testBase,
	}
	if err := s.CreateRunStarting(ctx, orphan); err == nil {
		t.Fatal("CreateRunStarting with a missing task succeeded")
	}
	if _, err := s.GetRun(ctx, orphan.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("orphan run survived rollback: %v", err)
	}

	// A cancelled context writes neither row nor status.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	cancelledRun := model.Run{
		ID: "run_atomic_cancelled", TaskID: "tsk_atomic_start", Attempt: 2,
		HerdrSession: "s", AgentKind: "claude", StartedAt: testBase, LastActivityAt: testBase,
	}
	if err := s.CreateRunStarting(cancelled, cancelledRun); err == nil {
		t.Fatal("CreateRunStarting with a cancelled context succeeded")
	}
	if _, err := s.GetRun(ctx, cancelledRun.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancelled run survived: %v", err)
	}
	task, err = s.GetTask(ctx, "tsk_atomic_start")
	if err != nil {
		t.Fatalf("GetTask after cancel: %v", err)
	}
	if task.Status != model.TaskStarting {
		t.Fatalf("cancelled call clobbered task status: %s", task.Status)
	}
}

func TestEndedRunsFiltersByKindAndOrdersByAttempt(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	repo := t.TempDir()
	mustCreateTask(t, s, "tsk_b", repo, model.TaskReview, testBase)
	mustCreateTask(t, s, "tsk_a", repo, model.TaskReview, testBase)
	// Attempt 2 started earlier than attempt 1 would sort wrong by time.
	mustCreateRun(t, s, "run_b2", "tsk_b", 2, model.RunEnded, testBase)
	mustCreateRun(t, s, "run_b1", "tsk_b", 1, model.RunEnded, testBase.Add(time.Minute))
	mustCreateRun(t, s, "run_a1", "tsk_a", 1, model.RunEnded, testBase)
	mustCreateRun(t, s, "run_a2", "tsk_a", 2, model.RunRunning, testBase.Add(time.Hour))
	if err := s.CreateRun(ctx, model.Run{
		ID: "run_codex", TaskID: "tsk_a", Attempt: 3, HerdrSession: "s",
		AgentKind: "codex", Status: model.RunEnded, StartedAt: testBase,
	}); err != nil {
		t.Fatalf("CreateRun codex: %v", err)
	}

	runs, err := s.EndedRuns(ctx, "claude")
	if err != nil {
		t.Fatalf("EndedRuns: %v", err)
	}
	var ids []string
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	want := []string{"run_a1", "run_b1", "run_b2"}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("EndedRuns(claude) = %v, want %v", ids, want)
	}
	if runs[0].TranscriptPath == "" {
		t.Fatalf("EndedRuns did not scan the transcript path: %+v", runs[0])
	}
}
