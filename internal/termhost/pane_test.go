package termhost

import (
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/vt"
)

// verdictPane is a pane with no process behind it, for driving
// applyVerdictLocked by hand.
func verdictPane(kind string) (*pane, *agent) {
	h := &Host{subs: make(map[*subscriber]struct{})}
	p := &pane{host: h, id: "p1", term: vt.New(10, 40, vt.Options{}), statusCh: make(chan struct{})}
	a := &agent{name: "a", kind: kind, running: true, status: statusUnknown}
	p.agent = a
	return p, a
}

func TestDialogBeforeUIReadsWorkingUntilPromptShows(t *testing.T) {
	p, a := verdictPane("claude")
	t0 := time.Now()
	none := verdict{}
	p.applyVerdictLocked(a, none, t0)
	if a.status != statusUnknown {
		t.Fatalf("before any UI: %s, want unknown", a.status)
	}
	p.applyVerdictLocked(a, verdict{state: statusBlocked}, t0.Add(time.Second))
	if a.status != statusBlocked || a.uiSeen {
		t.Fatalf("trust dialog: status %s uiSeen %v, want blocked without the UI seen", a.status, a.uiSeen)
	}
	// The dialog is answered and the agent sets up behind it: an
	// unrecognised screen reads working, never idle, and the dialog is gone
	// at once so the answer is confirmed.
	for _, d := range []time.Duration{1100, 1500, 5000, 20000} {
		p.applyVerdictLocked(a, none, t0.Add(d*time.Millisecond))
		if a.status != statusWorking || a.uiSeen {
			t.Fatalf("setup at %dms: status %s uiSeen %v, want working without the UI seen", d, a.status, a.uiSeen)
		}
	}
	// The input box shows: idle once it holds.
	at := t0.Add(21 * time.Second)
	p.applyVerdictLocked(a, verdict{state: statusIdle}, at)
	if a.status != statusWorking {
		t.Fatalf("first idle frame: %s, want working until it settles", a.status)
	}
	p.applyVerdictLocked(a, verdict{state: statusIdle}, at.Add(idleSettle))
	if a.status != statusIdle || !a.uiSeen {
		t.Fatalf("settled idle: status %s uiSeen %v", a.status, a.uiSeen)
	}
	// From now on an unrecognised screen is the agent's own and reads idle.
	p.applyVerdictLocked(a, none, at.Add(time.Second))
	if a.status != statusIdle {
		t.Fatalf("unrecognised screen after the UI: %s, want idle", a.status)
	}
}

func TestDialogBeforeUIFallsBackToUnknown(t *testing.T) {
	p, a := verdictPane("claude")
	t0 := time.Now()
	p.applyVerdictLocked(a, verdict{state: statusBlocked}, t0)
	p.applyVerdictLocked(a, verdict{}, t0.Add(100*time.Millisecond))
	if a.status != statusWorking {
		t.Fatalf("right after the dialog: %s, want working", a.status)
	}
	p.applyVerdictLocked(a, verdict{}, t0.Add(100*time.Millisecond+setupGrace))
	if a.status != statusUnknown {
		t.Fatalf("after setupGrace: %s, want unknown", a.status)
	}
}

func TestDialogAfterUIReturnsToIdle(t *testing.T) {
	p, a := verdictPane("claude")
	t0 := time.Now()
	p.applyVerdictLocked(a, verdict{state: statusIdle}, t0)
	p.applyVerdictLocked(a, verdict{state: statusBlocked}, t0.Add(time.Second))
	p.applyVerdictLocked(a, verdict{}, t0.Add(2*time.Second))
	p.applyVerdictLocked(a, verdict{}, t0.Add(2*time.Second+idleSettle))
	if a.status != statusIdle {
		t.Fatalf("unrecognised screen after a mid-session dialog: %s, want idle", a.status)
	}
}
