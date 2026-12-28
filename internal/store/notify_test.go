package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestPushDeviceLifecycle(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	d, created, err := s.UpsertPushDevice(ctx, model.PushDevice{
		ID: "psh_one", Endpoint: "https://push.example.com/abc", P256DH: "key", Auth: "auth",
		Label: "Phone", Events: []string{"needs_input"}, Projects: []string{"prj_a"}, Digest: "1h",
	})
	if err != nil || !created {
		t.Fatalf("insert: %v created=%v", err, created)
	}
	if d.Label != "Phone" || d.Digest != "1h" || !slices.Equal(d.Events, []string{"needs_input"}) ||
		!slices.Equal(d.Projects, []string{"prj_a"}) {
		t.Fatalf("device = %+v", d)
	}

	if err := s.RecordPushResult(ctx, d.ID, time.Now(), "push service returned 403"); err != nil {
		t.Fatal(err)
	}
	// The same endpoint again keeps the id and clears the error.
	again, created, err := s.UpsertPushDevice(ctx, model.PushDevice{
		ID: "psh_two", Endpoint: "https://push.example.com/abc", P256DH: "key2", Auth: "auth2",
		Label: "Phone 2", Events: []string{"failed"},
	})
	if err != nil || created || again.ID != "psh_one" || again.P256DH != "key2" || again.LastError != "" ||
		!slices.Equal(again.Events, []string{"failed"}) || len(again.Projects) != 0 {
		t.Fatalf("re-subscribe: %+v created=%v err=%v", again, created, err)
	}

	again.Label, again.IgnoreQuietHours = "Work phone", true
	upd, err := s.UpdatePushDevice(ctx, *again)
	if err != nil || upd.Label != "Work phone" || !upd.IgnoreQuietHours {
		t.Fatalf("update: %+v %v", upd, err)
	}
	if err := s.RecordPushResult(ctx, d.ID, time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetPushDevice(ctx, d.ID); got.LastSuccessAt == nil {
		t.Fatal("last success not recorded")
	}

	if err := s.HoldNotification(ctx, model.NotificationHold{Channel: d.ID, Event: "review", Reason: model.HoldDigest}); err != nil {
		t.Fatal(err)
	}
	ok, err := s.DeletePushDevice(ctx, d.ID)
	if err != nil || !ok {
		t.Fatalf("delete: %v %v", ok, err)
	}
	if held, _ := s.HeldChannels(ctx); len(held) != 0 {
		t.Fatalf("holds survive their device: %+v", held)
	}
	if _, err := s.GetPushDevice(ctx, d.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete: %v", err)
	}
	if _, err := s.UpdatePushDevice(ctx, *again); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update after delete: %v", err)
	}
}

func TestEnsurePushKeyFirstWins(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	if _, err := s.GetPushKey(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fresh store has a key: %v", err)
	}
	first, err := s.EnsurePushKey(ctx, model.PushKey{PrivateKey: "a", PublicKey: "A"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.EnsurePushKey(ctx, model.PushKey{PrivateKey: "b", PublicKey: "B"})
	if err != nil || second.PrivateKey != first.PrivateKey || second.PublicKey != "A" {
		t.Fatalf("second = %+v, %v", second, err)
	}
}

func TestHoldsReleaseIntoOneDelivery(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	for i, ev := range []string{"needs_input", "review", "failed"} {
		reason := model.HoldDigest
		if i == 1 {
			reason = model.HoldQuietHours
		}
		if err := s.HoldNotification(ctx, model.NotificationHold{
			Channel: "ops", Event: ev, TaskID: "tsk_x", Title: "Fix it", Summary: ev, Path: "/tasks/tsk_x",
			Reason: reason, CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.HoldNotification(ctx, model.NotificationHold{Channel: "gone", Event: "done", Reason: model.HoldDigest}); err != nil {
		t.Fatal(err)
	}

	held, err := s.HeldChannels(ctx)
	if err != nil || len(held) != 2 {
		t.Fatalf("held = %+v, %v", held, err)
	}
	if held[0].Channel != "ops" || held[0].Count != 3 || !held[0].Quiet || !held[0].Oldest.Equal(base) {
		t.Fatalf("ops = %+v", held[0])
	}
	if held[1].Quiet {
		t.Fatal("a digest-only channel reported quiet")
	}

	if n, err := s.DeleteHoldsExcept(ctx, []string{"ops"}); err != nil || n != 1 {
		t.Fatalf("DeleteHoldsExcept = %d, %v", n, err)
	}

	holds, err := s.ListHolds(ctx, "ops")
	if err != nil || len(holds) != 3 || holds[0].Event != "needs_input" || holds[2].Event != "failed" {
		t.Fatalf("holds = %+v, %v", holds, err)
	}
	ids := make([]string, 0, len(holds))
	for _, h := range holds {
		ids = append(ids, h.ID)
	}
	d, err := s.ReleaseHolds(ctx, ids, &model.WebhookDelivery{
		ID: "whd_digest", Destination: "ops", Event: "digest", Format: "slack",
		Payload: json.RawMessage(`{"text":"3"}`), MaxAttempts: 4,
	})
	if err != nil || d.ID != "whd_digest" || d.State != model.WebhookPending {
		t.Fatalf("release = %+v, %v", d, err)
	}
	if left, _ := s.ListHolds(ctx, "ops"); len(left) != 0 {
		t.Fatalf("holds left after release: %d", len(left))
	}

	// A delivery that cannot be stored keeps the holds.
	if err := s.HoldNotification(ctx, model.NotificationHold{ID: "nho_keep", Channel: "ops", Event: "done", Reason: model.HoldDigest}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReleaseHolds(ctx, []string{"nho_keep"}, &model.WebhookDelivery{Destination: "ops", Event: "digest", Format: "slack"}); err == nil {
		t.Fatal("a delivery without a payload was stored")
	}
	if left, _ := s.ListHolds(ctx, "ops"); len(left) != 1 {
		t.Fatalf("a failed release deleted holds: %d left", len(left))
	}
}
