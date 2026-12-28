package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
)

func TestForeignRunCannotReadOrResizeTheNewRuntime(t *testing.T) {
	o, st := newTestOrchestrator(t)
	client, err := herdr.NewReconnecting(herdr.Config{
		Session: "current", Socket: filepath.Join(t.TempDir(), "missing.sock"),
	})
	if err != nil {
		t.Fatalf("NewReconnecting: %v", err)
	}
	o.h.Store(client)
	createTestTask(t, st, "tsk_foreign", model.TaskReview)
	if err := st.CreateRun(context.Background(), model.Run{
		ID: "run_foreign", TaskID: "tsk_foreign", Attempt: 1,
		HerdrSession: config.HostSession, PaneID: "pane_foreign",
		Status: model.RunEnded, StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if _, _, err := o.Terminal(context.Background(), "tsk_foreign", 40); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "current runtime") {
		t.Fatalf("Terminal error = %v, want ErrConflict naming the runtime", err)
	}
	if _, err := o.SetTerminalSize(context.Background(), "tsk_foreign", TerminalSize{Rows: 40, Cols: 120}); !errors.Is(err, ErrConflict) {
		t.Fatalf("SetTerminalSize error = %v, want ErrConflict", err)
	}
}

func TestRuntimeSwitchEndsRunsTheOldRuntimeLeft(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	createTestTask(t, st, "tsk_stale", model.TaskRunning)
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_stale", TaskID: "tsk_stale", Attempt: 1,
		HerdrSession: "old-session", PaneID: "pane_stale", Status: model.RunRunning,
		StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	o.failDetachedRuns(config.BackendHerdr, config.BackendDirect)

	task, err := st.GetTask(ctx, "tsk_stale")
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskFailed || !strings.Contains(task.Error, "runtime backend changed") {
		t.Fatalf("task = %s %q, want failed with the switch reason", task.Status, task.Error)
	}
	runs, err := st.ListRuns(ctx, "tsk_stale")
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	if runs[0].Status != model.RunEnded || runs[0].ExitReason != "runtime_switched" {
		t.Fatalf("run = %s %q, want ended/runtime_switched", runs[0].Status, runs[0].ExitReason)
	}
}
