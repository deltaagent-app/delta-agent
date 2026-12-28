package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func mustCreateDelivery(t *testing.T, s *Store, d model.WebhookDelivery) *model.WebhookDelivery {
	t.Helper()
	if d.Destination == "" {
		d.Destination = "default"
	}
	if d.Event == "" {
		d.Event = "done"
	}
	if d.TaskID == "" {
		d.TaskID = "tsk_hook"
	}
	if d.Format == "" {
		d.Format = "generic"
	}
	if len(d.Payload) == 0 {
		d.Payload = json.RawMessage(`{"event":"done"}`)
	}
	if d.MaxAttempts == 0 {
		d.MaxAttempts = 4
	}
	created, err := s.CreateWebhookDelivery(context.Background(), d)
	if err != nil {
		t.Fatalf("CreateWebhookDelivery: %v", err)
	}
	return created
}

func TestWebhookDeliveryLifecycle(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	d := mustCreateDelivery(t, s, model.WebhookDelivery{
		ProjectID: "prj_a", Destination: "ops", Event: "failed", TaskID: "tsk_a",
		RunID: "run_a", TaskTitle: "Fix it", CreatedAt: testBase,
		Payload: json.RawMessage(`{"text":"[failed] Fix it"}`),
	})
	if d.State != model.WebhookPending || d.Attempts != 0 || d.MaxAttempts != 4 ||
		d.NextAttemptAt == nil || !d.NextAttemptAt.Equal(testBase) ||
		d.ProjectID != "prj_a" || d.RunID != "run_a" || d.TaskTitle != "Fix it" ||
		string(d.Payload) != `{"text":"[failed] Fix it"}` || d.LastStatus != 0 {
		t.Fatalf("created = %+v", d)
	}

	due, err := s.DueWebhookDeliveries(ctx, testBase.Add(-time.Second), 10)
	if err != nil || len(due) != 0 {
		t.Fatalf("due before = %v %v", due, err)
	}
	due, err = s.DueWebhookDeliveries(ctx, testBase, 10)
	if err != nil || len(due) != 1 || due[0].ID != d.ID {
		t.Fatalf("due at = %v %v", due, err)
	}

	retryAt := testBase.Add(10 * time.Second)
	ok, err := s.RecordWebhookAttempt(ctx, WebhookAttempt{
		ID: d.ID, State: model.WebhookPending, Attempts: 1, LastStatus: 503,
		LastError: "HTTP 503", NextAttemptAt: &retryAt, At: testBase,
	})
	if err != nil || !ok {
		t.Fatalf("record retry = %v %v", ok, err)
	}
	next, found, err := s.NextWebhookAttemptAt(ctx, testBase)
	if err != nil || !found || !next.Equal(retryAt) {
		t.Fatalf("next = %v %v %v", next, found, err)
	}
	if due, _ := s.DueWebhookDeliveries(ctx, testBase.Add(time.Second), 10); len(due) != 0 {
		t.Fatalf("not due yet: %v", due)
	}

	deliveredAt := retryAt.Add(time.Second)
	ok, err = s.RecordWebhookAttempt(ctx, WebhookAttempt{
		ID: d.ID, State: model.WebhookDelivered, Attempts: 2, LastStatus: 200,
		NextAttemptAt: &retryAt, DeliveredAt: &deliveredAt, At: deliveredAt,
	})
	if err != nil || !ok {
		t.Fatalf("record delivered = %v %v", ok, err)
	}
	got, err := s.GetWebhookDelivery(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != model.WebhookDelivered || got.Attempts != 2 || got.LastStatus != 200 ||
		got.LastError != "" || got.NextAttemptAt != nil || got.DeliveredAt == nil ||
		!got.DeliveredAt.Equal(deliveredAt) || !got.UpdatedAt.Equal(deliveredAt) {
		t.Fatalf("delivered = %+v", got)
	}
	// A settled row is never overwritten by a late writer.
	ok, err = s.RecordWebhookAttempt(ctx, WebhookAttempt{
		ID: d.ID, State: model.WebhookFailed, Attempts: 3, LastError: "late",
	})
	if err != nil || ok {
		t.Fatalf("late write = %v %v", ok, err)
	}
	if _, found, _ := s.NextWebhookAttemptAt(ctx, testBase); found {
		t.Fatal("no pending delivery should be scheduled")
	}

	if _, err := s.GetWebhookDelivery(ctx, "whd_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing = %v", err)
	}
	if _, err := s.CreateWebhookDelivery(ctx, model.WebhookDelivery{
		Destination: "ops", Event: "done", TaskID: "t", Format: "slack", Payload: json.RawMessage("{"),
	}); err == nil {
		t.Fatal("invalid payload accepted")
	}
}

func TestListWebhookDeliveriesFilters(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	for i, c := range []struct {
		dest  string
		state model.WebhookDeliveryState
		task  string
	}{
		{"default", model.WebhookDelivered, "tsk_1"},
		{"ops", model.WebhookFailed, "tsk_1"},
		{"ops", model.WebhookPending, "tsk_2"},
		{"default", model.WebhookPending, "tsk_3"},
	} {
		mustCreateDelivery(t, s, model.WebhookDelivery{
			ID: fmt.Sprintf("whd_%d", i), Destination: c.dest, State: c.state, TaskID: c.task,
			CreatedAt: testBase.Add(time.Duration(i) * time.Minute),
		})
	}
	ids := func(f WebhookDeliveryFilter) string {
		t.Helper()
		list, err := s.ListWebhookDeliveries(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		out := ""
		for _, d := range list {
			out += d.ID + ","
		}
		return out
	}
	if got := ids(WebhookDeliveryFilter{}); got != "whd_3,whd_2,whd_1,whd_0," {
		t.Fatalf("all = %s", got)
	}
	if got := ids(WebhookDeliveryFilter{Destination: "ops"}); got != "whd_2,whd_1," {
		t.Fatalf("ops = %s", got)
	}
	if got := ids(WebhookDeliveryFilter{State: model.WebhookPending}); got != "whd_3,whd_2," {
		t.Fatalf("pending = %s", got)
	}
	if got := ids(WebhookDeliveryFilter{TaskID: "tsk_1", State: model.WebhookFailed}); got != "whd_1," {
		t.Fatalf("task+state = %s", got)
	}
	if got := ids(WebhookDeliveryFilter{Limit: 1}); got != "whd_3," {
		t.Fatalf("limit = %s", got)
	}
}

func TestPruneWebhookDeliveries(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	// Old settled rows go by age; an old pending row stays.
	mustCreateDelivery(t, s, model.WebhookDelivery{ID: "whd_old_done", State: model.WebhookDelivered, CreatedAt: testBase})
	mustCreateDelivery(t, s, model.WebhookDelivery{ID: "whd_old_failed", State: model.WebhookFailed, CreatedAt: testBase.Add(time.Second)})
	mustCreateDelivery(t, s, model.WebhookDelivery{ID: "whd_old_pending", CreatedAt: testBase.Add(2 * time.Second)})
	for i := 0; i < 5; i++ {
		mustCreateDelivery(t, s, model.WebhookDelivery{
			ID: fmt.Sprintf("whd_new_%d", i), State: model.WebhookDelivered,
			CreatedAt: testBase.Add(time.Hour + time.Duration(i)*time.Second),
		})
	}
	n, err := s.PruneWebhookDeliveries(ctx, testBase.Add(time.Minute), 3)
	if err != nil {
		t.Fatal(err)
	}
	// Age: 2 old settled rows. Count: the newest 3 rows are new_4..new_2, so
	// new_1 and new_0 go; the pending row is kept although it is not in them.
	if n != 4 {
		t.Fatalf("pruned = %d, want 4", n)
	}
	list, err := s.ListWebhookDeliveries(ctx, WebhookDeliveryFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, d := range list {
		got += d.ID + ","
	}
	if got != "whd_new_4,whd_new_3,whd_new_2,whd_old_pending," {
		t.Fatalf("after prune = %s", got)
	}
}

// TestPruneWebhookDeliveriesKeepsLastInserted checks that the count cap keeps
// the rows inserted last even when the wall clock stepped backwards between
// inserts, so created_at runs opposite to insertion order.
func TestPruneWebhookDeliveriesKeepsLastInserted(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	for i := 0; i < 4; i++ {
		mustCreateDelivery(t, s, model.WebhookDelivery{
			ID: fmt.Sprintf("whd_%d", i), State: model.WebhookDelivered,
			CreatedAt: testBase.Add(time.Minute - time.Duration(i)*100*time.Millisecond),
		})
	}
	n, err := s.PruneWebhookDeliveries(ctx, time.Time{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("pruned = %d, want 2", n)
	}
	for i, want := range []bool{false, false, true, true} {
		_, err := s.GetWebhookDelivery(ctx, fmt.Sprintf("whd_%d", i))
		if got := err == nil; got != want {
			t.Fatalf("whd_%d kept = %v (err %v), want %v", i, got, err, want)
		}
	}
}

// TestMigration0024UpgradesExistingDatabase builds a database with every
// migration before 0024, reopens it through Open and checks that the delivery
// log exists, starts empty, and that a pending delivery survives a reopen.
func TestMigration0024UpgradesExistingDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre-webhooks.db")

	db := openSchema(t, path, 23)
	if _, err := db.ExecContext(ctx, `
		INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at)
		VALUES ('tsk_pre', 'legacy', 'p', '/repo', 'claude', 'review', ?, ?)`,
		testBase.UnixMilli(), testBase.UnixMilli()); err != nil {
		t.Fatalf("insert legacy task: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open after upgrade: %v", err)
	}
	if _, err := s.GetTask(ctx, "tsk_pre"); err != nil {
		t.Fatalf("legacy task after upgrade: %v", err)
	}
	list, err := s.ListWebhookDeliveries(ctx, WebhookDeliveryFilter{})
	if err != nil || len(list) != 0 {
		t.Fatalf("log after upgrade = %v %v", list, err)
	}
	mustCreateDelivery(t, s, model.WebhookDelivery{
		ID: "whd_pending", TaskID: "tsk_pre", CreatedAt: testBase,
	})
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if err := reopened.migrate(ctx); err != nil {
		t.Fatalf("migrate after reopen: %v", err)
	}
	due, err := reopened.DueWebhookDeliveries(ctx, testBase.Add(time.Minute), 10)
	if err != nil || len(due) != 1 || due[0].ID != "whd_pending" || due[0].State != model.WebhookPending {
		t.Fatalf("pending after reopen = %+v %v", due, err)
	}
}

func TestRetentionDeletesWebhookDeliveries(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	mustCreateTask(t, s, "tsk_old", "/repo", model.TaskDone, testBase)
	mustCreateTask(t, s, "tsk_live", "/repo", model.TaskReview, testBase)
	if _, err := s.db.ExecContext(ctx, `UPDATE task SET finished_at = ? WHERE id = 'tsk_old'`,
		testBase.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	mustCreateDelivery(t, s, model.WebhookDelivery{ID: "whd_old", TaskID: "tsk_old", State: model.WebhookDelivered})
	mustCreateDelivery(t, s, model.WebhookDelivery{ID: "whd_live", TaskID: "tsk_live", State: model.WebhookDelivered})
	if _, err := s.DeleteTerminalTasksBefore(ctx, testBase.Add(time.Hour), 100); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetWebhookDelivery(ctx, "whd_old"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old delivery after retention = %v", err)
	}
	if _, err := s.GetWebhookDelivery(ctx, "whd_live"); err != nil {
		t.Fatalf("live delivery after retention = %v", err)
	}
}
