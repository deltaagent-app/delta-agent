package orchestrator

import (
	"context"
	"database/sql"
	"testing"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
)

// An agent that opens delta-agent.db and marks its own task done bypasses the
// API's human gate. The server cannot refuse that write, but it notices it,
// reports it on the dashboard and tells clients to refetch.
func TestExternalDBWriteIsReported(t *testing.T) {
	ctx := context.Background()
	o, st, _ := newPhase3Test(t, nil)
	ch, cancel := o.bus.Subscribe()
	defer cancel()

	createSharedTask(t, st, "tsk_gate", t.TempDir())
	if o.CheckExternalDBWrites(ctx) {
		t.Fatal("the server's own write was reported as outside")
	}
	if o.ExternalDBWrites() != nil {
		t.Fatalf("writes before any outside write: %+v", o.ExternalDBWrites())
	}

	other, err := sql.Open("sqlite", st.Path()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.ExecContext(ctx, "UPDATE task SET status = ? WHERE id = 'tsk_gate'", string(model.TaskDone)); err != nil {
		t.Fatal(err)
	}

	if !o.CheckExternalDBWrites(ctx) {
		t.Fatal("outside write not detected")
	}
	if o.CheckExternalDBWrites(ctx) {
		t.Fatal("one outside write reported twice")
	}
	got := o.ExternalDBWrites()
	if got == nil || got.Count != 1 || got.Last.IsZero() || got.First != got.Last {
		t.Fatalf("ExternalDBWrites = %+v", got)
	}
	d, err := o.Dashboard(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if d.ExternalDBWrites == nil || d.ExternalDBWrites.Count != 1 {
		t.Fatalf("dashboard external writes = %+v", d.ExternalDBWrites)
	}
	for {
		select {
		case e := <-ch:
			if e.Type == events.Resync {
				return
			}
		default:
			t.Fatal("no resync published")
		}
	}
}
