package store

import (
	"context"
	"testing"
)

func TestBackfillMarker(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	const name = "test-backfill"
	if done, err := s.BackfillDone(ctx, name); err != nil || done {
		t.Fatalf("BackfillDone before mark = %v, %v; want false", done, err)
	}
	if cursor, err := s.BackfillCursor(ctx, name); err != nil || cursor != 0 {
		t.Fatalf("BackfillCursor before save = %d, %v; want 0", cursor, err)
	}
	if needs, err := s.BackfillNeedsMerge(ctx, name); err != nil || needs {
		t.Fatalf("BackfillNeedsMerge before mark = %v, %v; want false", needs, err)
	}
	if err := s.SaveBackfillCursor(ctx, name, 42); err != nil {
		t.Fatalf("SaveBackfillCursor: %v", err)
	}
	if cursor, err := s.BackfillCursor(ctx, name); err != nil || cursor != 42 {
		t.Fatalf("BackfillCursor = %d, %v; want 42", cursor, err)
	}
	if err := s.MarkBackfillNeedsMerge(ctx, name); err != nil {
		t.Fatalf("MarkBackfillNeedsMerge: %v", err)
	}
	if needs, err := s.BackfillNeedsMerge(ctx, name); err != nil || !needs {
		t.Fatalf("BackfillNeedsMerge = %v, %v; want true", needs, err)
	}
	if err := s.SaveBackfillCursor(ctx, name, 84); err != nil {
		t.Fatalf("SaveBackfillCursor update: %v", err)
	}
	if cursor, err := s.BackfillCursor(ctx, name); err != nil || cursor != 84 {
		t.Fatalf("BackfillCursor after update = %d, %v; want 84", cursor, err)
	}
	if needs, err := s.BackfillNeedsMerge(ctx, name); err != nil || !needs {
		t.Fatalf("SaveBackfillCursor cleared the merge mark = %v, %v", needs, err)
	}
	if err := s.MarkBackfillDone(ctx, name); err != nil {
		t.Fatalf("MarkBackfillDone: %v", err)
	}
	if done, err := s.BackfillDone(ctx, name); err != nil || !done {
		t.Fatalf("BackfillDone after mark = %v, %v; want true", done, err)
	}
	if cursor, err := s.BackfillCursor(ctx, name); err != nil || cursor != 0 {
		t.Fatalf("BackfillCursor after done = %d, %v; want 0", cursor, err)
	}
	if needs, err := s.BackfillNeedsMerge(ctx, name); err != nil || needs {
		t.Fatalf("BackfillNeedsMerge after done = %v, %v; want false", needs, err)
	}
	if done, err := s.BackfillDone(ctx, "other"); err != nil || done {
		t.Fatalf("BackfillDone(other) = %v, %v; want false", done, err)
	}
	if _, err := s.BackfillDone(ctx, "  "); err == nil {
		t.Fatal("empty backfill name was accepted")
	}
	if _, err := s.BackfillCursor(ctx, "  "); err == nil {
		t.Fatal("empty backfill name was accepted for a cursor")
	}
	if _, err := s.BackfillNeedsMerge(ctx, "  "); err == nil {
		t.Fatal("empty backfill name was accepted for a merge mark")
	}
	if err := s.SaveBackfillCursor(ctx, "", 1); err == nil {
		t.Fatal("empty backfill name was saved a cursor")
	}
	if err := s.SaveBackfillCursor(ctx, name, -1); err == nil {
		t.Fatal("negative backfill cursor was accepted")
	}
	if err := s.MarkBackfillNeedsMerge(ctx, ""); err == nil {
		t.Fatal("empty backfill name was marked for merge")
	}
	if err := s.MarkBackfillDone(ctx, ""); err == nil {
		t.Fatal("empty backfill name was marked")
	}
}
