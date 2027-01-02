package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func mustCreateRunner(t *testing.T, s *Store, name, sum string) *RunnerRecord {
	t.Helper()
	r, err := s.CreateRunner(context.Background(), RunnerRecord{Name: name, TokenSHA256: sum, MaxConcurrent: 2})
	if err != nil {
		t.Fatalf("CreateRunner(%s): %v", name, err)
	}
	return r
}

// runnerTask creates a task on runnerID ("" is this machine).
func runnerTask(t *testing.T, s *Store, id, runnerID, repo string, status model.TaskStatus) {
	t.Helper()
	now := time.Now().UTC()
	if err := s.CreateTask(context.Background(), model.Task{
		ID: id, Title: id, Prompt: id, RepoPath: repo, AgentKind: "claude",
		Status: status, RunnerID: runnerID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTask(%s): %v", id, err)
	}
}

func TestRunnerLifecycle(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	r := mustCreateRunner(t, s, "gpu-box", "sum-1")
	if r.ID == "" || r.Name != "gpu-box" || r.MaxConcurrent != 2 || r.Agents == nil {
		t.Fatalf("created = %+v", r)
	}
	if _, err := s.CreateRunner(ctx, RunnerRecord{Name: "gpu-box", TokenSHA256: "sum-2"}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("second runner with the name: err = %v, want ErrDuplicate", err)
	}

	got, err := s.RunnerByTokenHash(ctx, "sum-1")
	if err != nil || got.ID != r.ID {
		t.Fatalf("RunnerByTokenHash = %+v, %v", got, err)
	}
	if _, err := s.RunnerByTokenHash(ctx, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty hash: err = %v, want ErrNotFound", err)
	}

	// A new token replaces the old one: the old hash finds nothing.
	if err := s.SetRunnerToken(ctx, r.ID, "sum-3"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RunnerByTokenHash(ctx, "sum-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old hash after rotation: err = %v, want ErrNotFound", err)
	}

	seen := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.RecordRunnerSeen(ctx, r.ID, "gpu-01", "linux/amd64", "v1", "direct", []string{"claude", "codex"}, seen); err != nil {
		t.Fatal(err)
	}
	updated, err := s.UpdateRunner(ctx, r.ID, "gpu-01-box", 0, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "gpu-01-box" || updated.MaxConcurrent != 0 || updated.Hostname != "gpu-01" ||
		!slices.Equal(updated.Agents, []string{"claude", "codex"}) || !updated.LastSeenAt.Equal(seen) {
		t.Fatalf("after seen and update = %+v", updated)
	}

	list, err := s.ListRunners(ctx)
	if err != nil || len(list) != 1 || list[0].ID != r.ID {
		t.Fatalf("ListRunners = %+v, %v", list, err)
	}
}

func TestDeleteRunnerRefusesLiveTasksAndFreesProjects(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	r := mustCreateRunner(t, s, "box", "sum")

	p, err := s.CreateProject(ctx, model.Project{Name: "p", Path: "/srv/p", RunnerID: r.ID, RunnerPath: "/home/dev/p"})
	if err != nil {
		t.Fatal(err)
	}
	runnerTask(t, s, "tsk_live", r.ID, "/home/dev/p", model.TaskReview)
	runnerTask(t, s, "tsk_old", r.ID, "/home/dev/p", model.TaskDone)

	if err := s.DeleteRunner(ctx, r.ID); !errors.Is(err, ErrRunnerInUse) {
		t.Fatalf("delete with a task in review: err = %v, want ErrRunnerInUse", err)
	}
	if err := s.SetTaskStatus(ctx, "tsk_live", model.TaskStopped, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRunner(ctx, r.ID); err != nil {
		t.Fatalf("delete once every task ended: %v", err)
	}
	if _, err := s.GetRunner(ctx, r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetRunner after delete: err = %v", err)
	}
	got, err := s.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.RunnerID != "" || got.RunnerPath != "" {
		t.Fatalf("project still names the deleted runner: %+v", got)
	}
	// Ended tasks keep the id as history.
	task, err := s.GetTask(ctx, "tsk_old")
	if err != nil || task.RunnerID != r.ID {
		t.Fatalf("ended task = %+v, %v", task, err)
	}
	if err := s.DeleteRunner(ctx, r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: err = %v, want ErrNotFound", err)
	}
}

func TestRunnerCountsSeparateMachines(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	r := mustCreateRunner(t, s, "box", "sum")
	now := time.Now().UTC()

	runnerTask(t, s, "tsk_here", "", "/repo", model.TaskRunning)
	runnerTask(t, s, "tsk_there", r.ID, "/repo", model.TaskRunning)
	runnerTask(t, s, "tsk_there2", r.ID, "/repo", model.TaskNeedsInput)
	runnerTask(t, s, "tsk_review", r.ID, "/repo", model.TaskReview)
	for _, id := range []string{"tsk_here", "tsk_there", "tsk_there2", "tsk_review"} {
		mustCreateRun(t, s, "run_"+id, id, 1, model.RunRunning, now)
	}
	if err := s.CreateRun(ctx, model.Run{ID: "run_rnr", TaskID: "tsk_there", Attempt: 2, RunnerID: r.ID,
		HerdrSession: "runner:" + r.ID, Status: model.RunRunning, StartedAt: now, LastActivityAt: now}); err != nil {
		t.Fatal(err)
	}

	slots, err := s.CountSlotRunsByMachine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The same repo path on two machines is two repos; review holds no slot.
	if slots[""]["/repo"] != 1 || slots[r.ID]["/repo"] != 3 {
		t.Fatalf("slots = %v", slots)
	}

	live, err := s.CountLiveTasksByRunner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if live[r.ID] != 3 || live[""] != 0 {
		t.Fatalf("live = %v", live)
	}

	runs, err := s.ActiveRunnerRuns(ctx, r.ID)
	if err != nil || len(runs) != 1 || runs[0].ID != "run_rnr" || runs[0].RunnerID != r.ID {
		t.Fatalf("ActiveRunnerRuns = %+v, %v", runs, err)
	}
}
