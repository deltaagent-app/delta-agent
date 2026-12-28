//go:build unix

package orchestrator

import (
	"testing"
)

// A task of a machine that is not connected is unknown, not safe.
func TestDeleteTaskOnUnreachableRunner(t *testing.T) {
	w := newDeleteWorld(t)
	runner, disconnect := connectTestRunnerWith(t, w.o, "box", testRunnerOptions{})
	w.task("tsk_far", "Far", "delta/far")
	for _, q := range []string{`UPDATE task SET runner_id = ? WHERE id = 'tsk_far'`, `UPDATE run SET runner_id = ? WHERE task_id = 'tsk_far'`} {
		w.exec(q, runner)
	}
	disconnect()
	_, card := w.card(w.call(deleteTasksName, "tsk_far"))
	item := shownIn[deleteListAsked](t, card).Items[0]
	if !item.Unsafe || len(item.Branches) != 1 || item.Branches[0].State != branchUnknown || card.Confirm != "Far" {
		t.Fatalf("%+v, card %+v", item, card)
	}
}
