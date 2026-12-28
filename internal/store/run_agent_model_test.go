package store

import (
	"context"
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// The model a run started with is written when the run is created or once its
// family is resolved, and a later update of the run does not touch it.
func TestRunAgentModel(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	mustCreateTask(t, s, "tsk_1", "/repo/a", model.TaskRunning, testBase)
	run := model.Run{ID: "run_1", TaskID: "tsk_1", Attempt: 1, AgentKind: "claude", Status: model.RunStarting,
		StartedAt: testBase, LastActivityAt: testBase, AgentModelChoice: "claude-opus,newest"}
	if err := s.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	check := func(id string) {
		t.Helper()
		got, err := s.GetRun(ctx, "run_1")
		if err != nil || got.AgentModel != id || got.AgentModelChoice != "claude-opus,newest" {
			t.Fatalf("run = %+v, %v; want model %q", got, err, id)
		}
	}
	check("")
	if err := s.SetRunAgentModel(ctx, "run_1", "claude-opus-5-6"); err != nil {
		t.Fatal(err)
	}
	check("claude-opus-5-6")
	run.Status = model.RunRunning
	if err := s.UpdateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	check("claude-opus-5-6")
	if err := s.SetRunAgentModel(ctx, "run_gone", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown run: %v", err)
	}
}
