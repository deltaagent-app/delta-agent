package store

import (
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func countFiles(t *testing.T, s *Store, thread string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM agent_file WHERE ? = '' OR thread_id = ?", thread, thread).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestThreadFilesOwnershipLimitsAndCleanup(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	ada, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "ada", Role: "operator"}, PasswordHash: "h"})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "bob", Role: "operator"}, PasswordHash: "h"})
	if err != nil {
		t.Fatal(err)
	}
	th, err := s.CreateThread(ctx, ada.ID, "Files")
	if err != nil {
		t.Fatal(err)
	}
	file := NewThreadFile{Name: "data.csv", Kind: model.FileKindCSV, Content: "a,b\n1,2\n", Size: 8,
		Profile: model.FileProfile{Delimiter: ",", HasHeader: true, Rows: 1, Problems: []model.FileProblem{}}}
	first, err := s.AddThreadFile(ctx, ada.ID, th.ID, file, 2)
	if err != nil || first.Name != "data.csv" || first.Profile.Rows != 1 || first.Size != 8 {
		t.Fatalf("add: %+v %v", first, err)
	}
	second, err := s.AddThreadFile(ctx, ada.ID, th.ID, file, 2)
	if err != nil || second.Name != "data (2).csv" {
		t.Fatalf("same name: %+v %v", second, err)
	}
	if _, err := s.AddThreadFile(ctx, ada.ID, th.ID, file, 2); !errors.Is(err, ErrThreadFilesFull) {
		t.Fatalf("limit: %v", err)
	}
	// Another owner, an empty owner and the operator identity see nothing.
	for _, owner := range []string{bob.ID, "", model.ActorOperator} {
		if _, err := s.ListThreadFiles(ctx, owner, th.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q lists: %v", owner, err)
		}
		if _, err := s.GetThreadFile(ctx, owner, th.ID, first.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q reads: %v", owner, err)
		}
		if err := s.DeleteThreadFile(ctx, owner, th.ID, first.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q deletes: %v", owner, err)
		}
		if _, err := s.AddThreadFile(ctx, owner, th.ID, file, 5); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q adds: %v", owner, err)
		}
	}
	// A file is addressed through its own thread only.
	other, err := s.CreateThread(ctx, ada.ID, "Other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetThreadFile(ctx, ada.ID, other.ID, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("through another thread: %v", err)
	}
	got, err := s.GetThreadFile(ctx, ada.ID, th.ID, first.ID)
	if err != nil || got.Content != file.Content || got.Kind != model.FileKindCSV {
		t.Fatalf("get: %+v %v", got, err)
	}
	if err := s.DeleteThreadFile(ctx, ada.ID, th.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteThreadFile(ctx, ada.ID, th.ID, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("again: %v", err)
	}
	list, err := s.ThreadFileContents(ctx, ada.ID, th.ID)
	if err != nil || len(list) != 1 || list[0].ID != second.ID || list[0].Content != file.Content {
		t.Fatalf("contents: %+v %v", list, err)
	}
	// Archived: no new files, but removing one is always allowed.
	archived := true
	if _, _, err := s.UpdateThread(ctx, ada.ID, th.ID, ThreadPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddThreadFile(ctx, ada.ID, th.ID, file, 5); !errors.Is(err, ErrThreadConflict) {
		t.Fatalf("archived: %v", err)
	}
	var events int
	if err := s.db.QueryRow("SELECT count(*) FROM agent_thread_event WHERE thread_id = ? AND kind IN ('file.added', 'file.removed')", th.ID).Scan(&events); err != nil || events != 3 {
		t.Fatalf("events: %d %v", events, err)
	}

	// Deleting the thread deletes its files; deleting the account its threads.
	if _, err := s.AddThreadFile(ctx, ada.ID, other.ID, file, 5); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteThread(ctx, ada.ID, th.ID); err != nil {
		t.Fatal(err)
	}
	if n := countFiles(t, s, th.ID); n != 0 {
		t.Fatalf("thread deleted, %d files left", n)
	}
	if n := countFiles(t, s, other.ID); n != 1 {
		t.Fatalf("other thread: %d", n)
	}
	if err := s.DeleteUser(ctx, ada.ID); err != nil {
		t.Fatal(err)
	}
	if n := countFiles(t, s, ""); n != 0 {
		t.Fatalf("account deleted, %d files left", n)
	}
}
