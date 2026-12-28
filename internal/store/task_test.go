package store

import (
	"context"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestCountDoneSince(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	mk := func(id string, status model.TaskStatus, finished *time.Time) {
		t.Helper()
		created := midnight.Add(-48 * time.Hour)
		if err := s.CreateTask(ctx, model.Task{
			ID:         id,
			Title:      "task " + id,
			Prompt:     "do it",
			RepoPath:   "/repo",
			AgentKind:  "claude",
			Status:     status,
			CreatedAt:  created,
			UpdatedAt:  created,
			FinishedAt: finished,
		}); err != nil {
			t.Fatalf("CreateTask(%s): %v", id, err)
		}
	}

	yesterday := midnight.Add(-time.Hour)
	atMidnight := midnight
	today := midnight.Add(2 * time.Hour)

	mk("tsk_yesterday", model.TaskDone, &yesterday)
	mk("tsk_at_midnight", model.TaskDone, &atMidnight)
	mk("tsk_today", model.TaskDone, &today)
	// A done task without finished_at cannot be placed in today and must be
	// excluded rather than counted as "now".
	mk("tsk_no_finished", model.TaskDone, nil)
	// A failure finished today is not completed work.
	mk("tsk_failed_today", model.TaskFailed, &today)

	got, err := s.CountDoneSince(ctx, midnight)
	if err != nil {
		t.Fatalf("CountDoneSince: %v", err)
	}
	if got != 2 {
		t.Fatalf("CountDoneSince(midnight) = %d, want 2 (midnight and today, not yesterday)", got)
	}

	got, err = s.CountDoneSince(ctx, today.Add(time.Hour))
	if err != nil {
		t.Fatalf("CountDoneSince(future): %v", err)
	}
	if got != 0 {
		t.Fatalf("CountDoneSince(future) = %d, want 0", got)
	}

	got, err = s.CountDoneSince(ctx, midnight.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("CountDoneSince(yesterday): %v", err)
	}
	if got != 3 {
		t.Fatalf("CountDoneSince(yesterday) = %d, want 3 completed tasks", got)
	}
}
