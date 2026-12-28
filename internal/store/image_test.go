package store

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestImageLifecycle(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	data := []byte("\x89PNG\r\n\x1a\nbody")
	img, err := st.CreateImage(ctx, model.Image{ID: "img_a", ProjectID: "prj_a", Name: "a.png", MIME: "image/png"}, data)
	if err != nil {
		t.Fatalf("CreateImage: %v", err)
	}
	if img.Size != int64(len(data)) || img.CreatedAt.IsZero() {
		t.Fatalf("created = %+v", img)
	}
	got, body, err := st.GetImageData(ctx, "img_a")
	if err != nil || !bytes.Equal(body, data) || got.Name != "a.png" || got.ProjectID != "prj_a" || got.TaskID != "" {
		t.Fatalf("GetImageData = %+v, %q, %v", got, body, err)
	}
	if _, err := st.GetImage(ctx, "img_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: err = %v", err)
	}
	if _, err := st.CreateImage(ctx, model.Image{MIME: "image/png"}, nil); err == nil {
		t.Fatal("empty image accepted")
	}

	// A task row claims the images its brief carries; a later link keeps the
	// first owner.
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_a", Title: "a", Prompt: "a", RepoPath: "/r", AgentKind: "claude",
		ImageRefs: []model.ImageRef{{ID: "img_a", Name: "a.png", MIME: "image/png", Size: 12}},
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	task, err := st.GetTask(ctx, "tsk_a")
	if err != nil || len(task.ImageRefs) != 1 || task.ImageRefs[0].ID != "img_a" || task.ImageRefs[0].Size != 12 {
		t.Fatalf("task image refs = %+v, %v", task, err)
	}
	if err := st.LinkImages(ctx, "tsk_b", []string{"img_a"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetImage(ctx, "img_a"); got.TaskID != "tsk_a" {
		t.Fatalf("owner = %q, want tsk_a", got.TaskID)
	}

	// Only unsent uploads past the cutoff are pruned.
	old := time.Now().UTC().Add(-48 * time.Hour)
	for _, id := range []string{"img_old", "img_old_sent"} {
		if _, err := st.CreateImage(ctx, model.Image{ID: id, MIME: "image/png", CreatedAt: old}, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.LinkImages(ctx, "tsk_a", []string{"img_old_sent"}); err != nil {
		t.Fatal(err)
	}
	n, err := st.DeleteUnsentImagesBefore(ctx, time.Now().UTC().Add(-24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("pruned %d, %v; want 1", n, err)
	}
	if _, err := st.GetImage(ctx, "img_old"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale upload survived: %v", err)
	}
	if _, err := st.DeleteUnsentImagesBefore(ctx, time.Time{}); err == nil {
		t.Fatal("zero cutoff accepted")
	}
}

func TestRetentionDeletesTaskImages(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	old := time.Now().UTC().AddDate(0, 0, -30)
	seedRetentionTask(t, st, "tsk_old", model.TaskDone, &old, "old")
	recent := time.Now().UTC().Add(-time.Hour)
	seedRetentionTask(t, st, "tsk_recent", model.TaskDone, &recent, "recent")
	for id, task := range map[string]string{"img_old": "tsk_old", "img_recent": "tsk_recent"} {
		if _, err := st.CreateImage(ctx, model.Image{ID: id, MIME: "image/png"}, []byte("x")); err != nil {
			t.Fatal(err)
		}
		if err := st.LinkImages(ctx, task, []string{id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.DeleteTerminalTasksBefore(ctx, time.Now().UTC().AddDate(0, 0, -7), 100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetImage(ctx, "img_old"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old task image survived: %v", err)
	}
	if _, err := st.GetImage(ctx, "img_recent"); err != nil {
		t.Fatalf("recent task image: %v", err)
	}
}
