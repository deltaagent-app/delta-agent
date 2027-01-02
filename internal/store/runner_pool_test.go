package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestRunnerPoolColumn(t *testing.T) {
	if got := EncodeRunnerPool(false, []string{"gpu"}); got != "" {
		t.Fatalf("no pool encodes as %q", got)
	}
	if got := EncodeRunnerPool(true, nil); got != "[]" {
		t.Fatalf("any runner encodes as %q", got)
	}
	for _, c := range []struct {
		raw    string
		pool   bool
		labels []string
	}{{"", false, nil}, {"[]", true, nil}, {`["gpu","macos"]`, true, []string{"gpu", "macos"}}, {"{oops", true, nil}} {
		pool, labels := DecodeRunnerPool(c.raw)
		if pool != c.pool || !slices.Equal(labels, c.labels) {
			t.Fatalf("DecodeRunnerPool(%q) = %v %v, want %v %v", c.raw, pool, labels, c.pool, c.labels)
		}
	}
}

// Runner labels, a project's pool and a task's pool are stored and read
// back.
func TestRunnerLabelsAndPoolsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	r, err := s.CreateRunner(ctx, RunnerRecord{Name: "gpu-box", TokenSHA256: "sum", Labels: []string{"gpu", "linux"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Labels, []string{"gpu", "linux"}) {
		t.Fatalf("labels = %v", r.Labels)
	}
	r, err = s.UpdateRunner(ctx, r.ID, r.Name, 3, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if r.Labels == nil || len(r.Labels) != 0 || r.MaxConcurrent != 3 {
		t.Fatalf("after update: labels %v limit %d", r.Labels, r.MaxConcurrent)
	}

	p, err := s.CreateProject(ctx, model.Project{
		Name: "pooled", Path: "/srv/pooled", RunnerPool: true, RunnerLabels: []string{"gpu"}, RunnerPath: "~/src/app",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.RunnerPool || !slices.Equal(got.RunnerLabels, []string{"gpu"}) || got.RunnerPath != "~/src/app" {
		t.Fatalf("project pool = %v labels = %v path = %q", got.RunnerPool, got.RunnerLabels, got.RunnerPath)
	}
	got.RunnerPool, got.RunnerLabels = false, nil
	got.UpdatedAt = time.Now().UTC()
	if got, err = s.UpdateProject(ctx, *got); err != nil {
		t.Fatal(err)
	}
	if got.RunnerPool || got.RunnerLabels != nil {
		t.Fatalf("pool kept after it was cleared: %v %v", got.RunnerPool, got.RunnerLabels)
	}
}

// PlaceTask fixes a pooled task's runner once, before it starts, and never
// moves a placed, running or unpooled task.
func TestPlaceTask(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	r := mustCreateRunner(t, s, "box", "sum")
	now := time.Now().UTC()
	for _, task := range []model.Task{
		{ID: "tsk_pool", RunnerPool: true, RunnerLabels: []string{"gpu"}, Status: model.TaskQueued},
		{ID: "tsk_stopped", RunnerPool: true, Status: model.TaskStopped},
		{ID: "tsk_running", RunnerPool: true, Status: model.TaskRunning},
		{ID: "tsk_plain", Status: model.TaskQueued},
	} {
		task.Title, task.Prompt, task.RepoPath, task.AgentKind = task.ID, task.ID, "~/app", "claude"
		task.CreatedAt, task.UpdatedAt = now, now
		if err := s.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PlaceTask(ctx, "tsk_pool", r.ID, "/home/box/app"); err != nil {
		t.Fatalf("PlaceTask: %v", err)
	}
	got, _ := s.GetTask(ctx, "tsk_pool")
	if got.RunnerID != r.ID || got.RepoPath != "/home/box/app" || !got.RunnerPool || !slices.Equal(got.RunnerLabels, []string{"gpu"}) {
		t.Fatalf("placed task = runner %q repo %q pool %v labels %v", got.RunnerID, got.RepoPath, got.RunnerPool, got.RunnerLabels)
	}
	if err := s.PlaceTask(ctx, "tsk_stopped", r.ID, "/home/box/app"); err != nil {
		t.Fatalf("a pooled task stopped before placement: %v", err)
	}
	for _, id := range []string{"tsk_pool", "tsk_running", "tsk_plain", "tsk_missing"} {
		if err := s.PlaceTask(ctx, id, r.ID, "/elsewhere"); !errors.Is(err, ErrAlreadyPlaced) {
			t.Fatalf("PlaceTask(%s): err = %v, want ErrAlreadyPlaced", id, err)
		}
	}
	// A placed task counts as the runner's: it cannot be removed under it.
	if err := s.DeleteRunner(ctx, r.ID); !errors.Is(err, ErrRunnerInUse) {
		t.Fatalf("DeleteRunner: err = %v, want in use", err)
	}
}
