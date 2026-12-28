package orchestrator

import (
	"context"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// dumpTaskState logs what a stuck test needs to tell where the work stopped:
// the task's timeline, its activeRun claims and holds, the fake herdr's state
// and the stacks of the orchestrator's goroutines.
func dumpTaskState(t *testing.T, o *Orchestrator, fake *resumeFakeHerdr, id string) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "=== state of %s at %s ===\n", id, time.Now().Format("15:04:05.000"))

	evs, err := o.st.ListEvents(context.Background(), id, 0)
	if err != nil {
		fmt.Fprintf(&b, "ListEvents: %v\n", err)
	}
	sort.Slice(evs, func(i, j int) bool { return evs[i].ID < evs[j].ID })
	b.WriteString("--- timeline\n")
	for _, ev := range evs {
		fmt.Fprintf(&b, "%d %s %s %v\n", ev.ID, ev.CreatedAt.Format("15:04:05.000"), ev.Type, ev.Payload)
	}

	b.WriteString("--- activeRun\n")
	o.mu.Lock()
	if ar, ok := o.active[id]; ok {
		dlg := "<nil>"
		if ar.dialog != nil {
			dlg = ar.dialog.ID + " " + dialogHeading(ar.dialog)
		}
		fmt.Fprintf(&b, "task=%s run=%s turn=%d lastStatus=%q statusSeq=%d\n",
			ar.task.Status, ar.run.Status, ar.turnID, ar.lastStatus, ar.statusSeq)
		fmt.Fprintf(&b, "screenCheck=%v rewatch=%v unreported=%v answering=%v deferred=%v recoveringTurn=%d\n",
			ar.screenCheck, ar.rewatch, ar.unreported, ar.answering, ar.deferredStatus, ar.recoveringTurn)
		fmt.Fprintf(&b, "initialTyped=%q initialDelivering=%v dialog=%s answeredDialog=%s pending=%q\n",
			ar.initialTyped, ar.initialDelivering, dlg, ar.answeredDialog, ar.pending)
	} else {
		b.WriteString("no active run\n")
	}
	o.mu.Unlock()

	b.WriteString("--- fake herdr\n")
	fake.mu.Lock()
	fmt.Fprintf(&b, "status=%q stall=%v trust=%v question=%v qCursor=%d qAnswer=%d buffered=%v submitted=%d reads=%d\n",
		fake.status, fake.stallPrompts, fake.trust, fake.question, fake.qCursor, fake.qAnswer,
		fake.buffered, fake.submitted, fake.reads)
	fmt.Fprintf(&b, "prompts=%q keys=%v\n", fake.prompts, fake.keys)
	fake.mu.Unlock()

	b.WriteString("--- goroutines (orchestrator)\n")
	buf := make([]byte, 1<<22)
	buf = buf[:runtime.Stack(buf, true)]
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "internal/orchestrator.(*Orchestrator)") {
			b.WriteString(g)
			b.WriteString("\n\n")
		}
	}
	t.Log(b.String())
}

// waitSubmittedOrDump is waitSubmitted that, when the Enter has not arrived
// after dumpAfter, dumps the task's state and fails. An Enter that late is
// lost, not slow: the watch that presses it polls every promptRecoveryPoll.
func waitSubmittedOrDump(t *testing.T, o *Orchestrator, fake *resumeFakeHerdr, id string, n int, dumpAfter time.Duration) {
	t.Helper()
	deadline := time.Now().Add(min(dumpAfter, testWaitBound(t)))
	for fake.submittedTurns() < n {
		if time.Now().After(deadline) {
			dumpTaskState(t, o, fake, id)
			t.Fatalf("turns started by Enter = %d after %v, want %d", fake.submittedTurns(), dumpAfter, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
