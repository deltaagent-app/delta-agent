package orchestrator

import (
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Reconcile keeps the last run of each group and supersedes the rest. A retry
// whose started_at stepped back behind the run it replaced (WSL2 steps the
// wall clock every 30 s) is still the newest by attempt.
func TestGroupActiveRunsOrdersByAttemptWhenClockStepsBack(t *testing.T) {
	base := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	groups, ids := groupActiveRuns([]model.Run{
		{ID: "run_retry", TaskID: "tsk_a", Attempt: 2, StartedAt: base.Add(-250 * time.Millisecond)},
		{ID: "run_first", TaskID: "tsk_a", Attempt: 1, StartedAt: base},
	})
	if len(ids) != 1 || ids[0] != "tsk_a" {
		t.Fatalf("ids = %v, want [tsk_a]", ids)
	}
	group := groups["tsk_a"]
	if len(group) != 2 || group[0].ID != "run_first" || group[1].ID != "run_retry" {
		t.Fatalf("group = %+v, want run_first then run_retry", group)
	}
}
