package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestSetRunTransport(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{ID: "tsk_tr", Title: "t", Prompt: "p", RepoPath: "/r", AgentKind: "claude", Status: model.TaskQueued}); err != nil {
		t.Fatal(err)
	}
	run := model.Run{ID: "run_tr", TaskID: "tsk_tr", Attempt: 1, AgentKind: "claude", Status: model.RunStarting,
		Transport: model.TransportStreamJSON, StartedAt: time.Now().UTC()}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunTransport(ctx, run.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetRun(ctx, run.ID); err != nil || got.Transport != "" {
		t.Fatalf("run = %+v, %v", got, err)
	}
	if err := st.SetRunTransport(ctx, "run_none", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown run: %v", err)
	}
}
