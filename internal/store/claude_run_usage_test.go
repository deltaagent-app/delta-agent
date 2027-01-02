package store

import (
	"context"
	"testing"
	"time"
)

func TestClaudeRunUsageKeepsTheNewest(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	save := func(read time.Time, windows string) {
		t.Helper()
		if err := s.SaveClaudeRunUsage(ctx, ClaudeRunUsage{Account: "default", SignIn: "token", RunStartedAt: at, ReadAt: read, Windows: windows}); err != nil {
			t.Fatal(err)
		}
	}
	save(at, "[1]")
	save(at.Add(time.Minute), "[2]")
	save(at.Add(-time.Minute), "[0]") // another run's older reading
	list, err := s.ListClaudeRunUsage(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if u := list[0]; u.Account != "default" || u.Windows != "[2]" || !u.ReadAt.Equal(at.Add(time.Minute)) || !u.RunStartedAt.Equal(at) {
		t.Fatalf("reading = %+v; want the newest", u)
	}
	// Another machine and another sign-in keep readings of their own.
	for _, u := range []ClaudeRunUsage{{RunnerID: "rnr_1", Account: "default", SignIn: "own"}, {Account: "default", SignIn: "own"}} {
		u.RunStartedAt, u.ReadAt, u.Windows = at, at, "[3]"
		if err := s.SaveClaudeRunUsage(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if list, err := s.ListClaudeRunUsage(ctx); err != nil || len(list) != 3 {
		t.Fatalf("list = %+v, %v; want three readings", list, err)
	}
	if err := s.DeleteRunnerClaudeRunUsage(ctx, "rnr_1"); err != nil {
		t.Fatal(err)
	}
	if list, err := s.ListClaudeRunUsage(ctx); err != nil || len(list) != 2 {
		t.Fatalf("after removing the runner = %+v, %v", list, err)
	}
	if err := s.SaveClaudeRunUsage(ctx, ClaudeRunUsage{Account: "default"}); err == nil {
		t.Fatal("a reading without windows was stored")
	}
	if err := s.DeleteClaudeRunUsage(ctx, "default"); err != nil {
		t.Fatal(err)
	}
	if list, err := s.ListClaudeRunUsage(ctx); err != nil || len(list) != 0 {
		t.Fatalf("after delete = %+v, %v", list, err)
	}
}
