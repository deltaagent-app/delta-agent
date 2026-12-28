//go:build unix

package orchestrator

import (
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// An agent cannot finish work that a usage limit cut off.
func TestLimitIsNotFinishedByAnAgent(t *testing.T) {
	w := newFinishWorld(t)
	if _, err := w.o.st.AppendMessage(t.Context(), limitOf("run_"+w.task)); err != nil {
		t.Fatal(err)
	}
	w.refused("a usage limit", w.finish(), model.FinishLimit)
}

// A merged request does not finish it either.
func TestLimitKeepsAMergedTaskOpen(t *testing.T) {
	w := newMergeWorld(t)
	if _, err := w.o.st.AppendMessage(t.Context(), limitOf("run_merge")); err != nil {
		t.Fatal(err)
	}
	w.rounds()
	if s := w.now().Status; s != model.TaskReview {
		t.Fatalf("the task is %s, want review", s)
	}
	if got := w.shown().Held; got != model.MergeHeldWorking {
		t.Errorf("held for %q, want %q", got, model.MergeHeldWorking)
	}
}
