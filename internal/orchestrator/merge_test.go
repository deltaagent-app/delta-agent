package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

func TestMergeTaskRefusesOtherLiveTaskInRepo(t *testing.T) {
	o, st := newTestOrchestrator(t)
	o.wt = worktree.New(t.TempDir())
	ctx := context.Background()
	repo := newGitRepo(t)
	gitRun(t, repo, "checkout", "-q", "-b", "platform/merge-owner")
	writeTestFile(t, filepath.Join(repo, "owner.txt"), "owner\n")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-q", "-m", "owner work")
	gitRun(t, repo, "checkout", "-q", "main")
	now := time.Now().UTC()

	for _, task := range []model.Task{
		{
			ID: "tsk_merge_owner", Title: "merge me", Prompt: "do work",
			RepoPath: repo, AgentKind: "claude", Status: model.TaskDone,
			CreatedAt: now, UpdatedAt: now, FinishedAt: &now,
		},
		{
			ID: "tsk_merge_other", Title: "still running", Prompt: "do work",
			RepoPath: repo, AgentKind: "claude", Status: model.TaskRunning,
			CreatedAt: now, UpdatedAt: now,
		},
	} {
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatalf("CreateTask(%s): %v", task.ID, err)
		}
	}
	// The merged task's own row is deliberately non-ended too: the count must
	// exclude it and report only the other live task, which works in the
	// shared checkout the merge would change.
	for _, run := range []model.Run{
		{
			ID: "run_merge_owner", TaskID: "tsk_merge_owner", Attempt: 1,
			HerdrSession: "test", AgentKind: "claude", Status: model.RunRunning,
			WorktreePath: filepath.Join(t.TempDir(), "owner"), Branch: "platform/merge-owner",
			BaseBranch: "main", StartedAt: now, LastActivityAt: now,
		},
		{
			ID: "run_merge_other", TaskID: "tsk_merge_other", Attempt: 1,
			HerdrSession: "test", AgentKind: "claude", Status: model.RunRunning,
			StartedAt: now, LastActivityAt: now,
		},
	} {
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatalf("CreateRun(%s): %v", run.ID, err)
		}
	}
	before := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "main"))

	_, err := o.MergeTask(ctx, "tsk_merge_owner")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("MergeTask error = %v, want ErrConflict", err)
	}
	if !strings.Contains(err.Error(), "1 live task(s)") {
		t.Fatalf("MergeTask error = %q, want exactly one live task", err)
	}
	if !strings.Contains(err.Error(), "stop them before merging") {
		t.Fatalf("MergeTask error = %q, want actionable text", err)
	}
	if after := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "main")); after != before {
		t.Fatal("main moved after a refused merge")
	}

	other, err := st.GetRun(ctx, "run_merge_other")
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	other.Status = model.RunEnded
	if err := st.UpdateRun(ctx, *other); err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	if count, err := st.CountActiveRunsForRepo(ctx, repo, "tsk_merge_owner"); err != nil || count != 0 {
		t.Fatalf("count after ending the other run = %d, %v; want 0", count, err)
	}
	res, err := o.MergeTask(ctx, "tsk_merge_owner")
	if err != nil {
		t.Fatalf("MergeTask after the other run ended: %v", err)
	}
	if res.Method != worktree.MergeInCheckout || res.BaseBranch != "main" || res.Branch != "platform/merge-owner" {
		t.Fatalf("merge result = %+v", res)
	}
}
