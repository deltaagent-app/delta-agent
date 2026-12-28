package store

import (
	"context"
	"database/sql"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// DataVersion moves for another connection's commit and for nothing else:
// not for the store's own writes, not for an outside reader.
func TestDataVersionSeesOnlyOutsideWrites(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	base, err := s.DataVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, model.Task{ID: "tsk_dv", Title: "t", Prompt: "p", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskReview, CreatedAt: testBase, UpdatedAt: testBase}); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.DataVersion(ctx); v != base {
		t.Fatalf("own write moved data_version %d -> %d", base, v)
	}

	other, err := sql.Open("sqlite", s.Path()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var n int
	if err := other.QueryRowContext(ctx, "SELECT count(*) FROM task").Scan(&n); err != nil || n != 1 {
		t.Fatalf("outside read: n=%d err=%v", n, err)
	}
	if v, _ := s.DataVersion(ctx); v != base {
		t.Fatalf("outside read moved data_version %d -> %d", base, v)
	}

	if _, err := other.ExecContext(ctx, "UPDATE task SET status = 'done' WHERE id = 'tsk_dv'"); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.DataVersion(ctx); v == base {
		t.Fatal("outside write did not move data_version")
	}
}
