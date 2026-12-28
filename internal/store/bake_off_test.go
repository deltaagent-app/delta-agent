package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestCreateBakeOffCopiesImagesAtomically(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	body := []byte("image bytes")
	if _, err := st.CreateImage(ctx, model.Image{
		ID: "img_source", ProjectID: "prj_a", Name: "brief.png", MIME: "image/png",
	}, body); err != nil {
		t.Fatal(err)
	}
	b := model.BakeOff{ID: "bko_images", Title: "Images", Prompt: "compare", RepoPath: "/repo"}
	tasks := []model.Task{
		{ID: "tsk_a", Title: "A", Prompt: b.Prompt, RepoPath: b.RepoPath, AgentKind: "claude", BakeOffID: b.ID,
			ImageRefs: []model.ImageRef{{ID: "img_a", Name: "brief.png", MIME: "image/png", Size: int64(len(body))}}},
		{ID: "tsk_b", Title: "B", Prompt: b.Prompt, RepoPath: b.RepoPath, AgentKind: "codex", BakeOffID: b.ID,
			ImageRefs: []model.ImageRef{{ID: "img_b", Name: "brief.png", MIME: "image/png", Size: int64(len(body))}}},
	}
	copies := map[string][]BakeOffImageCopy{
		"tsk_a": {{SourceID: "img_source", ID: "img_a"}},
		"tsk_b": {{SourceID: "img_source", ID: "img_b"}},
	}
	if err := st.CreateBakeOff(ctx, b, tasks, copies); err != nil {
		t.Fatal(err)
	}
	for taskID, imageID := range map[string]string{"tsk_a": "img_a", "tsk_b": "img_b"} {
		image, got, err := st.GetImageData(ctx, imageID)
		if err != nil || image.TaskID != taskID || !bytes.Equal(got, body) {
			t.Fatalf("image %s = %+v, %q, %v", imageID, image, got, err)
		}
	}
	if _, err := st.DeleteTask(ctx, "tsk_a"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetImage(ctx, "img_a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted contender's image: %v, want ErrNotFound", err)
	}
	if image, _, err := st.GetImageData(ctx, "img_b"); err != nil || image.TaskID != "tsk_b" {
		t.Fatalf("remaining contender's image = %+v, %v", image, err)
	}

	// A missing source rolls back copies and tasks already written.
	rollback := model.BakeOff{ID: "bko_rollback", Title: "Rollback", Prompt: "compare", RepoPath: "/repo"}
	rollbackTasks := []model.Task{
		{ID: "tsk_c", Title: "C", Prompt: rollback.Prompt, RepoPath: rollback.RepoPath, AgentKind: "claude", BakeOffID: rollback.ID,
			ImageRefs: []model.ImageRef{{ID: "img_c", Name: "brief.png", MIME: "image/png"}}},
		{ID: "tsk_d", Title: "D", Prompt: rollback.Prompt, RepoPath: rollback.RepoPath, AgentKind: "codex", BakeOffID: rollback.ID,
			ImageRefs: []model.ImageRef{{ID: "img_d", Name: "brief.png", MIME: "image/png"}}},
	}
	if err := st.CreateBakeOff(ctx, rollback, rollbackTasks, map[string][]BakeOffImageCopy{
		"tsk_c": {{SourceID: "img_source", ID: "img_c"}},
		"tsk_d": {{SourceID: "img_missing", ID: "img_d"}},
	}); err == nil {
		t.Fatal("missing source image accepted")
	}
	if _, err := st.GetBakeOff(ctx, rollback.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rolled-back bake-off: %v", err)
	}
	for _, id := range []string{"tsk_c", "tsk_d", "img_c", "img_d"} {
		if id == "tsk_c" || id == "tsk_d" {
			_, err := st.GetTask(ctx, id)
			if !errors.Is(err, ErrNotFound) {
				t.Fatalf("rolled-back %s: %v", id, err)
			}
		} else if _, err := st.GetImage(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("rolled-back %s: %v", id, err)
		}
	}
}

func TestSetBakeOffDecisionRejectsClosedTaskIDMismatch(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	b := model.BakeOff{
		ID: "bko_mismatch", Title: "Mismatch", Prompt: "compare", RepoPath: "/repo",
		TaskIDs: []string{"tsk_a", "tsk_b"}, CreatedAt: testBase, UpdatedAt: testBase,
	}
	tasks := []model.Task{
		{ID: "tsk_a", Title: "A", Prompt: b.Prompt, RepoPath: b.RepoPath, AgentKind: "claude", BakeOffID: b.ID, Status: model.TaskQueued},
		{ID: "tsk_b", Title: "B", Prompt: b.Prompt, RepoPath: b.RepoPath, AgentKind: "codex", BakeOffID: b.ID, Status: model.TaskQueued},
	}
	if err := s.CreateBakeOff(ctx, b, tasks, nil); err != nil {
		t.Fatal(err)
	}

	at := testBase.Add(time.Hour)
	for _, tc := range []struct {
		name     string
		decision model.BakeOffDecision
	}{
		{"keep without task", model.BakeOffDecision{}},
		{"close with task", model.BakeOffDecision{Closed: true, TaskID: "tsk_a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			applied, err := s.SetBakeOffDecision(ctx, b.ID, tc.decision, at)
			if err == nil || applied {
				t.Fatalf("SetBakeOffDecision = %v, %v, want false and an error", applied, err)
			}
			got, err := s.GetBakeOff(ctx, b.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Decision != nil || got.KeptTaskID != "" || got.KeptAt != nil {
				t.Fatalf("refused decision changed bake-off: %+v", got)
			}
		})
	}

	applied, err := s.SetBakeOffDecision(ctx, b.ID, model.BakeOffDecision{Closed: true}, at)
	if err != nil || !applied {
		t.Fatalf("valid close after refusals = %v, %v", applied, err)
	}
}

func TestSetBakeOffDecisionCloseHasNoKeptTask(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	b := model.BakeOff{
		ID: "bko_close", Title: "Close", Prompt: "compare", RepoPath: "/repo",
		TaskIDs: []string{"tsk_a", "tsk_b"}, CreatedAt: testBase, UpdatedAt: testBase,
	}
	tasks := []model.Task{
		{ID: "tsk_a", Title: "A", Prompt: b.Prompt, RepoPath: b.RepoPath, AgentKind: "claude", BakeOffID: b.ID, Status: model.TaskQueued},
		{ID: "tsk_b", Title: "B", Prompt: b.Prompt, RepoPath: b.RepoPath, AgentKind: "codex", BakeOffID: b.ID, Status: model.TaskQueued},
	}
	if err := s.CreateBakeOff(ctx, b, tasks, nil); err != nil {
		t.Fatal(err)
	}

	at := testBase.Add(time.Hour)
	applied, err := s.SetBakeOffDecision(ctx, b.ID, model.BakeOffDecision{
		Closed: true,
		Discarded: []model.BakeOffDiscard{
			{TaskID: "tsk_a", PriorStatus: model.TaskQueued, Stopped: true},
			{TaskID: "tsk_b", PriorStatus: model.TaskQueued, Stopped: true},
		},
	}, at)
	if err != nil || !applied {
		t.Fatalf("SetBakeOffDecision close = %v, %v", applied, err)
	}

	var keptID sql.NullString
	var keptAt sql.NullInt64
	var decision string
	if err := s.db.QueryRowContext(ctx,
		`SELECT kept_task_id, kept_at, decision FROM bake_off WHERE id = ?`, b.ID,
	).Scan(&keptID, &keptAt, &decision); err != nil {
		t.Fatal(err)
	}
	if keptID.Valid || keptAt.Valid {
		t.Fatalf("close stored kept_task_id=%+v kept_at=%+v, want NULL", keptID, keptAt)
	}
	got, err := s.GetBakeOff(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.KeptTaskID != "" || got.KeptAt != nil || got.Decision == nil || !got.Decision.Closed ||
		got.Decision.TaskID != "" || len(got.Decision.Discarded) != 2 {
		t.Fatalf("closed bake-off = %+v", got)
	}
	if got.Decision.DecidedAt == nil || !got.Decision.DecidedAt.Equal(at) {
		t.Fatalf("decided_at = %v, want %v", got.Decision.DecidedAt, at)
	}
	if applied, err := s.SetBakeOffDecision(ctx, b.ID, model.BakeOffDecision{TaskID: "tsk_a"}, at); err != nil || applied {
		t.Fatalf("keep after close = %v, %v, want false, nil", applied, err)
	}
}
