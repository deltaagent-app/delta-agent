package store

import (
	"context"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestNotifyPrefsAndWatchesFollowTheirRows(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	admin, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "root", Role: "admin"}, PasswordHash: "h0"})
	if err != nil {
		t.Fatal(err)
	}
	ada, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "ada", Role: "operator"}, PasswordHash: "h1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"tsk_a", "tsk_b"} {
		if err := s.CreateTask(ctx, model.Task{ID: id, Title: id, Prompt: "p", RepoPath: "/r", AgentKind: "claude", Status: model.TaskDone}); err != nil {
			t.Fatal(err)
		}
	}

	// Preferences: stored whole, replaced whole.
	if _, err := s.PutNotifyPrefs(ctx, model.NotifyPrefs{UserID: ada.ID, Tasks: "mine", Events: []string{"review"}, Push: false, Desktop: true, QuietHours: `{"enabled":false}`}); err != nil {
		t.Fatalf("PutNotifyPrefs: %v", err)
	}
	if _, err := s.PutNotifyPrefs(ctx, model.NotifyPrefs{UserID: ada.ID, Tasks: "all", Push: true}); err != nil {
		t.Fatalf("PutNotifyPrefs again: %v", err)
	}
	prefs, err := s.ListNotifyPrefs(ctx)
	if err != nil || len(prefs) != 1 || prefs[0].Tasks != "all" || !prefs[0].Push || prefs[0].Desktop ||
		len(prefs[0].Events) != 0 || prefs[0].QuietHours != "" || prefs[0].UpdatedAt.IsZero() {
		t.Fatalf("prefs = %+v, %v", prefs, err)
	}

	// Watches: once per person and task.
	if added, err := s.WatchTask(ctx, "tsk_a", ada.ID); err != nil || !added {
		t.Fatalf("WatchTask = %v, %v", added, err)
	}
	if added, _ := s.WatchTask(ctx, "tsk_a", ada.ID); added {
		t.Fatal("watching twice added a second watch")
	}
	_, _ = s.WatchTask(ctx, "tsk_b", ada.ID)
	_, _ = s.WatchTask(ctx, "tsk_b", admin.ID)
	if ws, _ := s.WatchedTasks(ctx, ada.ID); len(ws) != 2 {
		t.Fatalf("ada watches %+v", ws)
	}
	if removed, _ := s.UnwatchTask(ctx, "tsk_a", admin.ID); removed {
		t.Fatal("unwatching what nobody watched removed something")
	}

	// A device owned by ada, with something held for it.
	dev, _, err := s.UpsertPushDevice(ctx, model.PushDevice{ID: "psh_ada", UserID: ada.ID, Endpoint: "https://push.example/ada", P256DH: "k", Auth: "a"})
	if err != nil || dev.UserID != ada.ID {
		t.Fatalf("UpsertPushDevice = %+v, %v", dev, err)
	}
	if err := s.HoldNotification(ctx, model.NotificationHold{Channel: dev.ID, Event: "review", Reason: model.HoldDigest}); err != nil {
		t.Fatal(err)
	}

	// Deleting a task drops its watches; deleting the account the rest.
	if _, err := s.DeleteTask(ctx, "tsk_b"); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if ws, _ := s.TaskWatchers(ctx, "tsk_b"); len(ws) != 0 {
		t.Fatalf("a deleted task keeps watchers %+v", ws)
	}
	if err := s.DeleteUser(ctx, ada.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if ws, _ := s.WatchedTasks(ctx, ada.ID); len(ws) != 0 {
		t.Fatalf("a deleted account keeps watches %+v", ws)
	}
	if prefs, _ := s.ListNotifyPrefs(ctx); len(prefs) != 0 {
		t.Fatalf("a deleted account keeps prefs %+v", prefs)
	}
	if devices, _ := s.ListPushDevices(ctx); len(devices) != 0 {
		t.Fatalf("a deleted account keeps devices %+v", devices)
	}
	if held, _ := s.HeldChannels(ctx); len(held) != 0 {
		t.Fatalf("a deleted account's device keeps holds %+v", held)
	}
}
