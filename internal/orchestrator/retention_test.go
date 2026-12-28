package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/scratchpad"
	"deltaagent.app/delta-agent/internal/store"
)

func TestRetentionPublishesTaskDeletionsAndUpdatesIssues(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	issue, _, err := st.CreateIssue(ctx, model.Issue{
		ProjectID: project.ID, Title: "Keep the issue", Status: model.IssueInReview,
	}, "ATL")
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}

	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	recent := now.Add(-time.Hour)
	for _, task := range []model.Task{
		{
			ID: "tsk_ret_issue_old", Title: "Old attempt", Prompt: "old",
			RepoPath: project.Path, AgentKind: "claude", ProjectID: project.ID,
			IssueID: issue.ID, Status: model.TaskDone, CreatedAt: old, UpdatedAt: old, FinishedAt: &old,
		},
		{
			ID: "tsk_ret_issue_live", Title: "Queued attempt", Prompt: "next",
			RepoPath: project.Path, AgentKind: "claude", ProjectID: project.ID,
			IssueID: issue.ID, Status: model.TaskQueued, CreatedAt: recent, UpdatedAt: recent,
		},
	} {
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatalf("CreateTask(%s): %v", task.ID, err)
		}
	}

	sub, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()
	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	o.runRetention(ctx)

	if _, err := st.GetTask(ctx, "tsk_ret_issue_old"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old task error = %v, want not found", err)
	}
	deletedSeen, issueSeen := false, false
	deadline := time.NewTimer(testWaitBound(t))
	defer deadline.Stop()
	for !deletedSeen || !issueSeen {
		select {
		case ev := <-sub:
			switch {
			case ev.Type == events.TaskDeleted && ev.TaskID == "tsk_ret_issue_old":
				deletedSeen = true
			case ev.Type == events.IssueUpdated && ev.IssueID == issue.ID:
				issueSeen = true
			}
		case <-deadline.C:
			t.Fatalf("missing notifications: task.deleted=%t issue.updated=%t", deletedSeen, issueSeen)
		}
	}

	allEvents, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	deletions := 0
	for _, event := range allEvents {
		if event.Type != eventTaskDeleted {
			continue
		}
		deletions++
		if event.TaskID != "" || event.Payload["task"] != "tsk_ret_issue_old" ||
			event.Payload["title"] != "Old attempt" || event.Payload["status"] != string(model.TaskDone) ||
			event.Payload["project"] != project.ID || event.Payload["issue"] != issue.ID {
			t.Fatalf("deletion event = %+v", event)
		}
	}
	if deletions != 1 {
		t.Fatalf("task.deleted rows = %d, want 1", deletions)
	}

	issueEvents, err := st.ListIssueEvents(ctx, issue.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	gone, rederived := false, false
	for _, event := range issueEvents {
		switch event.Type {
		case eventIssueTaskGone:
			gone = event.Payload["task"] == "tsk_ret_issue_old" &&
				event.Payload["title"] == "Old attempt" && event.Payload["status"] == string(model.TaskDone)
		case "issue.status":
			rederived = event.Payload["by"] == "task" && event.Payload["task"] == "tsk_ret_issue_old" &&
				event.Payload["from"] == string(model.IssueInReview) && event.Payload["to"] == string(model.IssueInProgress)
		}
	}
	if !gone || !rederived {
		t.Fatalf("issue events = %+v, want task deletion and re-derived status", issueEvents)
	}
	updated, err := st.GetIssue(ctx, issue.ID)
	if err != nil {
		t.Fatalf("the issue must survive: %v", err)
	}
	if updated.Status != model.IssueInProgress {
		t.Fatalf("issue status = %s, want in_progress", updated.Status)
	}

	// Deletion audit rows have no task id, so a later pass must neither remove
	// nor duplicate them.
	o.runRetention(ctx)
	allEvents, err = st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	deletions = 0
	for _, event := range allEvents {
		if event.Type == eventTaskDeleted {
			deletions++
		}
	}
	if deletions != 1 {
		t.Fatalf("task.deleted rows after a second pass = %d, want 1", deletions)
	}
}

func TestRetentionKeepsTaskUntilWorktreeRemoved(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	repo := t.TempDir()
	worktreePath := t.TempDir()
	for _, task := range []model.Task{
		{
			ID: "tsk_ret_worktree", Title: "Keep until cleanup", Prompt: "old work",
			RepoPath: repo, AgentKind: "claude", Status: model.TaskFailed,
			CreatedAt: old, UpdatedAt: old, FinishedAt: &old,
		},
		{
			ID: "tsk_ret_after_worktree", Title: "Still delete", Prompt: "later work",
			RepoPath: repo, AgentKind: "claude", Status: model.TaskDone,
			CreatedAt: old.Add(time.Minute), UpdatedAt: old.Add(time.Minute), FinishedAt: &old,
		},
	} {
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatalf("CreateTask(%s): %v", task.ID, err)
		}
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_ret_worktree", TaskID: "tsk_ret_worktree", Attempt: 1,
		HerdrSession: "test", AgentKind: "claude", Status: model.RunEnded,
		WorktreePath: worktreePath, Branch: "platform/unmerged", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	o.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	o.runRetention(ctx)

	if _, err := st.GetTask(ctx, "tsk_ret_worktree"); err != nil {
		t.Fatalf("task with an existing worktree was removed: %v", err)
	}
	if _, err := st.GetRun(ctx, "run_ret_worktree"); err != nil {
		t.Fatalf("worktree path and branch record was removed: %v", err)
	}
	if _, err := st.GetTask(ctx, "tsk_ret_after_worktree"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("later deletable task error = %v, want not found", err)
	}
	logText := logs.String()
	for _, want := range []string{
		"retention: task kept because its worktree still exists",
		"tsk_ret_worktree", worktreePath, "platform/unmerged",
	} {
		if !strings.Contains(logText, want) {
			t.Errorf("retention log missing %q:\n%s", want, logText)
		}
	}

	// Removing the checkout makes the task eligible on the next pass, without
	// orphaning the branch or losing the run before cleanup was possible.
	if err := os.RemoveAll(worktreePath); err != nil {
		t.Fatal(err)
	}
	o.runRetention(ctx)
	if _, err := st.GetTask(ctx, "tsk_ret_worktree"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("task after worktree cleanup error = %v, want not found", err)
	}
	if _, err := st.GetRun(ctx, "run_ret_worktree"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("run after worktree cleanup error = %v, want not found", err)
	}
}

func TestRetentionProcessesEveryBoundedBatch(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	recent := now.Add(-time.Hour)

	count := retentionBatchSize + 1
	repo := t.TempDir()
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("tsk_ret_batch_%03d", i)
		if err := st.CreateTask(ctx, model.Task{
			ID: id, Title: id, Prompt: "old", RepoPath: repo, AgentKind: "claude",
			Status: model.TaskDone, CreatedAt: old, UpdatedAt: old, FinishedAt: &old,
		}); err != nil {
			t.Fatalf("CreateTask(%s): %v", id, err)
		}
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_ret_batch_recent", Title: "recent", Prompt: "recent", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskDone, CreatedAt: recent, UpdatedAt: recent, FinishedAt: &recent,
	}); err != nil {
		t.Fatal(err)
	}

	o.runRetention(ctx)
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("tsk_ret_batch_%03d", i)
		if _, err := st.GetTask(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("GetTask(%s) error = %v, want not found", id, err)
		}
	}
	if _, err := st.GetTask(ctx, "tsk_ret_batch_recent"); err != nil {
		t.Fatalf("recent task was deleted: %v", err)
	}
	allEvents, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	deletions := 0
	for _, event := range allEvents {
		if event.Type == eventTaskDeleted {
			deletions++
		}
	}
	if deletions != count {
		t.Fatalf("task.deleted rows = %d, want %d", deletions, count)
	}
}

func TestRetentionNotifiesBakeOffRivals(t *testing.T) {
	o, st, _, repo, _ := newBakeOffTest(t, func(c *config.Config) {
		c.Storage.RetentionDays = 7
	})
	ctx := context.Background()
	view := createTestBakeOff(t, o, repo, false)
	deletedID, rivalID := contenderIDs(view)
	old := time.Now().UTC().AddDate(0, 0, -30)
	deleted, err := st.GetTask(ctx, deletedID)
	if err != nil {
		t.Fatal(err)
	}
	deleted.Status = model.TaskFailed
	deleted.Error = "failed"
	deleted.FinishedAt = &old
	deleted.UpdatedAt = old
	if err := st.UpdateTask(ctx, *deleted); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}

	sub, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()
	o.runRetention(ctx)
	if _, err := st.GetTask(ctx, deletedID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted contender error = %v, want not found", err)
	}
	payload := eventPayload(t, st, rivalID, eventBakeOffContenderDeleted)
	if payload["bake_off"] != view.ID || payload["task"] != deletedID || payload["title"] != deleted.Title {
		t.Fatalf("contender_deleted payload = %v", payload)
	}
	got, err := o.GetBakeOff(ctx, view.ID)
	if err != nil {
		t.Fatalf("GetBakeOff: %v", err)
	}
	if !got.Contenders[0].Deleted || got.Contenders[0].Task != nil || got.Contenders[1].Deleted {
		t.Fatalf("columns after retention = %+v", got.Contenders)
	}
	deadline := time.NewTimer(testWaitBound(t))
	defer deadline.Stop()
	for {
		select {
		case ev := <-sub:
			if ev.Type == events.TaskUpdated && ev.TaskID == rivalID {
				return
			}
		case <-deadline.C:
			t.Fatal("no task.updated notification for the rival")
		}
	}
}

func TestRetentionKeepsClosedIssueStatus(t *testing.T) {
	for _, status := range []model.IssueStatus{model.IssueDone, model.IssueCancelled} {
		t.Run(string(status), func(t *testing.T) {
			o, st := newTestOrchestrator(t)
			ctx := context.Background()
			project := createTestProject(t, o, "Atlas", t.TempDir())
			issue, _, err := st.CreateIssue(ctx, model.Issue{
				ProjectID: project.ID, Title: "Closed issue", Status: status,
			}, "ATL")
			if err != nil {
				t.Fatal(err)
			}
			old := time.Now().UTC().AddDate(0, 0, -30)
			if err := st.CreateTask(ctx, model.Task{
				ID: "tsk_ret_closed", Title: "Old attempt", Prompt: "old",
				RepoPath: project.Path, AgentKind: "claude", ProjectID: project.ID,
				IssueID: issue.ID, Status: model.TaskDone, CreatedAt: old, UpdatedAt: old, FinishedAt: &old,
			}); err != nil {
				t.Fatal(err)
			}
			setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
			o.runRetention(ctx)

			updated, err := st.GetIssue(ctx, issue.ID)
			if err != nil {
				t.Fatal(err)
			}
			if updated.Status != status {
				t.Fatalf("closed issue status = %s, want %s", updated.Status, status)
			}
			events, err := st.ListIssueEvents(ctx, issue.ID, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 || events[0].Type != eventIssueTaskGone || events[0].Payload["task"] != "tsk_ret_closed" {
				t.Fatalf("closed issue events = %+v, want only task deletion activity", events)
			}
		})
	}
}

func TestRetentionCancelsDeletedTaskChecks(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	old := time.Now().UTC().AddDate(0, 0, -30)
	const id = "tsk_ret_checks"
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Old failure", Prompt: "old", RepoPath: t.TempDir(), AgentKind: "claude",
		Status: model.TaskFailed, CreatedAt: old, UpdatedAt: old, FinishedAt: &old,
	}); err != nil {
		t.Fatal(err)
	}
	gen := o.checks.bump(id, nil)
	checkCtx, batch, ok := o.checks.register(id, gen)
	if !ok {
		t.Fatal("register check batch")
	}
	defer o.checks.release(id, batch)

	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	o.runRetention(ctx)
	if o.checks.running(id) {
		t.Fatal("retention left the deleted task's check batch running")
	}
	select {
	case <-checkCtx.Done():
		if cause := context.Cause(checkCtx); !errors.Is(cause, errTaskDeleted) {
			t.Fatalf("check cancellation cause = %v, want errTaskDeleted", cause)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("deleted task's check batch was not cancelled")
	}
}

func TestRetentionFinishesCommittedBatchAfterCancellation(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	issue, _, err := st.CreateIssue(ctx, model.Issue{
		ProjectID: project.ID, Title: "Retention cancellation", Status: model.IssueTodo,
	}, "ATL")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().AddDate(0, 0, -30)
	count := retentionBatchSize + 1
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("tsk_ret_cancel_%03d", i)
		if err := st.CreateTask(ctx, model.Task{
			ID: id, Title: id, Prompt: "old", RepoPath: project.Path, AgentKind: "claude",
			ProjectID: project.ID, IssueID: issue.ID, Status: model.TaskDone,
			CreatedAt: old, UpdatedAt: old, FinishedAt: &old,
		}); err != nil {
			t.Fatalf("CreateTask(%s): %v", id, err)
		}
	}
	addScratchpadRun(t, o, model.Task{ID: "tsk_ret_cancel_000"}, 1, "claude",
		"3054167c-1cd9-4aac-88e3-427fc1e6255f", "")
	cleaned := false
	o.scratchpadClean = func(context.Context, scratchpad.Request) (scratchpad.Result, error) {
		cleaned = true
		return scratchpad.Result{Status: scratchpad.StatusCleaned}, nil
	}

	// Hold issueMu so the first committed deletion blocks in its issue sync
	// after publishing task.deleted. Cancel from the subscriber at that point:
	// the rest of the committed batch must still be audited, but the next store
	// batch must not start.
	o.issueMu.Lock()
	sub, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cancelled := make(chan struct{})
	returned := make(chan struct{})
	go func() {
		defer func() {
			cancel()
			close(cancelled)
			o.issueMu.Unlock()
		}()
		// Cancelling before the first deletion is published would stop retention
		// before it commits anything, so cancel on that signal and nothing else:
		// a timer here would cancel a pass that is only slow and fail the test
		// for the wrong reason. A pass that returns without publishing ends the
		// wait, and one that hangs is reported by the test binary's -timeout.
		for {
			select {
			case ev := <-sub:
				if ev.Type == events.TaskDeleted {
					return
				}
			case <-returned:
				return
			}
		}
	}()
	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	o.runRetention(ctx)
	close(returned)
	<-cancelled
	if cleaned {
		t.Fatal("cancelled retention still invoked scratchpad cleanup")
	}
	verifyCtx := context.Background()

	for i := 0; i < retentionBatchSize; i++ {
		id := fmt.Sprintf("tsk_ret_cancel_%03d", i)
		if _, err := st.GetTask(verifyCtx, id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("GetTask(%s) error = %v, want the committed batch deleted", id, err)
		}
	}
	lastID := fmt.Sprintf("tsk_ret_cancel_%03d", retentionBatchSize)
	if _, err := st.GetTask(verifyCtx, lastID); err != nil {
		t.Fatalf("task from the next batch was deleted after cancellation: %v", err)
	}
	allEvents, err := st.ListEvents(verifyCtx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	deletions := 0
	for _, event := range allEvents {
		if event.Type == eventTaskDeleted {
			deletions++
		}
	}
	if deletions != retentionBatchSize {
		t.Fatalf("task.deleted rows = %d, want the full committed batch (%d)", deletions, retentionBatchSize)
	}
	issueEvents, err := st.ListIssueEvents(verifyCtx, issue.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	gone := 0
	for _, event := range issueEvents {
		if event.Type == eventIssueTaskGone {
			gone++
		}
	}
	if gone != retentionBatchSize {
		t.Fatalf("issue.task_deleted rows = %d, want the full committed batch (%d)", gone, retentionBatchSize)
	}
}

func TestRetentionCloseWaitsForCommittedBatchAudit(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	issue, _, err := st.CreateIssue(ctx, model.Issue{
		ProjectID: project.ID, Title: "Retention shutdown", Status: model.IssueInReview,
	}, "ATL")
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	now := time.Now().UTC()
	// A queued attempt must keep the issue in progress after the old, committed
	// batch is deleted. This makes the shutdown test prove that status follow-up
	// ran, rather than only proving that activity rows were written.
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_ret_close_queued", Title: "Next attempt", Prompt: "next",
		RepoPath: project.Path, AgentKind: "claude", ProjectID: project.ID,
		IssueID: issue.ID, Status: model.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTask(queued): %v", err)
	}
	old := now.AddDate(0, 0, -30)
	for i := 0; i < retentionBatchSize; i++ {
		id := fmt.Sprintf("tsk_ret_close_%03d", i)
		if err := st.CreateTask(ctx, model.Task{
			ID: id, Title: id, Prompt: "old", RepoPath: project.Path, AgentKind: "claude",
			ProjectID: project.ID, IssueID: issue.ID, Status: model.TaskDone,
			CreatedAt: old, UpdatedAt: old, FinishedAt: &old,
		}); err != nil {
			t.Fatalf("CreateTask(%s): %v", id, err)
		}
	}

	// Block the first committed deletion in its issue sync, after task.deleted
	// has been published. Close must cancel the next batch but remain blocked
	// until every task in the committed batch has finished its audit.
	o.issueMu.Lock()
	locked := true
	defer func() {
		if locked {
			o.issueMu.Unlock()
		}
	}()
	sub, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()
	// Close stops waiting for retention after retentionCloseWait. Raise that
	// bound to the test's own hang bound, so the test checks that Close waits
	// for the audit rather than how fast the machine is.
	previousWait := retentionCloseWait
	retentionCloseWait = testWaitBound(t)
	t.Cleanup(func() { retentionCloseWait = previousWait })
	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	o.StartRetention(ctx)
	deadline := time.NewTimer(testWaitBound(t))
	defer deadline.Stop()
	for {
		select {
		case ev := <-sub:
			if ev.Type == events.TaskDeleted {
				goto deleted
			}
		case <-deadline.C:
			t.Fatal("retention did not publish task.deleted")
		}
	}

deleted:
	closed := make(chan struct{})
	go func() {
		o.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Close returned before the committed retention batch finished its audit")
	case <-time.After(100 * time.Millisecond):
	}
	o.issueMu.Unlock()
	locked = false
	// Close bounds its own wait for retention by retentionCloseWait, so it
	// returns without a timer here. If that bound expired first, the audit
	// checks below report the rows it left unwritten.
	<-closed

	verifyCtx := context.Background()
	for i := 0; i < retentionBatchSize; i++ {
		id := fmt.Sprintf("tsk_ret_close_%03d", i)
		if _, err := st.GetTask(verifyCtx, id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("GetTask(%s) error = %v, want the committed batch deleted", id, err)
		}
	}
	allEvents, err := st.ListEvents(verifyCtx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	deletions := 0
	for _, event := range allEvents {
		if event.Type == eventTaskDeleted {
			deletions++
		}
	}
	if deletions != retentionBatchSize {
		t.Fatalf("task.deleted rows after Close = %d, want %d", deletions, retentionBatchSize)
	}
	issueEvents, err := st.ListIssueEvents(verifyCtx, issue.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	gone, rederived := 0, false
	for _, event := range issueEvents {
		switch event.Type {
		case eventIssueTaskGone:
			gone++
		case "issue.status":
			rederived = event.Payload["by"] == "task" &&
				event.Payload["from"] == string(model.IssueInReview) &&
				event.Payload["to"] == string(model.IssueInProgress)
		}
	}
	if gone != retentionBatchSize {
		t.Fatalf("issue.task_deleted rows after Close = %d, want %d", gone, retentionBatchSize)
	}
	if !rederived {
		t.Fatalf("issue events = %+v, want status re-derived from the remaining queued task", issueEvents)
	}
	updated, err := st.GetIssue(verifyCtx, issue.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != model.IssueInProgress {
		t.Fatalf("issue status after Close = %s, want %s", updated.Status, model.IssueInProgress)
	}
}

func TestRetentionCloseKeepsBatchAuditAheadOfSlowScratchpadCleanup(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "retention.db")
	writeTestStoreTemplate(t, dbPath)
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	o := New(Deps{Config: cfg, Store: st, Bus: events.New()})
	t.Cleanup(o.Close)

	project := createTestProject(t, o, "Atlas", t.TempDir())
	issue, _, err := st.CreateIssue(ctx, model.Issue{
		ProjectID: project.ID, Title: "Retention shutdown", Status: model.IssueInReview,
	}, "ATL")
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	old := time.Now().UTC().AddDate(0, 0, -30)
	for i := 0; i < retentionBatchSize; i++ {
		id := fmt.Sprintf("tsk_ret_slow_%03d", i)
		task := model.Task{
			ID: id, Title: id, Prompt: "old", RepoPath: project.Path, AgentKind: "claude",
			ProjectID: project.ID, IssueID: issue.ID, Status: model.TaskDone,
			CreatedAt: old, UpdatedAt: old, FinishedAt: &old,
		}
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatalf("CreateTask(%s): %v", id, err)
		}
		addScratchpadRun(t, o, task, 1, "claude", "3054167c-1cd9-4aac-88e3-427fc1e6255f", "")
	}

	previousWait := retentionCloseWait
	retentionCloseWait = 25 * time.Millisecond
	t.Cleanup(func() { retentionCloseWait = previousWait })

	cleanupStarted := make(chan struct{})
	releaseCleanup := make(chan struct{})
	var started sync.Once
	o.scratchpadClean = func(context.Context, scratchpad.Request) (scratchpad.Result, error) {
		started.Do(func() { close(cleanupStarted) })
		// Model a slow cleaner that ignores cancellation and outlives Close's
		// shortened wait. The whole batch must already be audited by now.
		<-releaseCleanup
		return scratchpad.Result{Status: scratchpad.StatusCleaned}, nil
	}
	released := false
	release := func() {
		if !released {
			close(releaseCleanup)
			released = true
		}
	}
	// Close cancels retention on the normal path. Cancel here as well, so a
	// test that fails before Close still stops the loop instead of reporting a
	// second, misleading failure from the wait below.
	runCtx, stopRetention := context.WithCancel(ctx)
	defer func() {
		release()
		stopRetention()
		done := make(chan struct{})
		go func() {
			o.retentionWG.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(testWaitBound(t)):
			t.Fatal("retention did not stop after scratchpad cleanup was released")
		}
	}()

	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	o.StartRetention(runCtx)
	select {
	case <-cleanupStarted:
	case <-time.After(testWaitBound(t)):
		t.Fatal("retention did not start scratchpad cleanup")
	}

	// Reproduce shutdown: Close times out while the cleaner is still running,
	// then main closes the store. Reopen it to inspect the durable audit.
	o.Close()
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	verifyStore, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	t.Cleanup(func() { _ = verifyStore.Close() })
	release()

	verifyCtx := context.Background()
	allEvents, err := verifyStore.ListEvents(verifyCtx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	deletions := 0
	for _, event := range allEvents {
		if event.Type == eventTaskDeleted {
			deletions++
		}
	}
	if deletions != retentionBatchSize {
		t.Fatalf("task.deleted rows at store close = %d, want %d", deletions, retentionBatchSize)
	}
	issueEvents, err := verifyStore.ListIssueEvents(verifyCtx, issue.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	gone := 0
	for _, event := range issueEvents {
		if event.Type == eventIssueTaskGone {
			gone++
		}
	}
	if gone != retentionBatchSize {
		t.Fatalf("issue.task_deleted rows at store close = %d, want %d", gone, retentionBatchSize)
	}
}
