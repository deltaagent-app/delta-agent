package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// Continuing is decided with the send: a refused one marks nothing, and a
// repeat of the send that did neither starts nor marks again.
func TestThreadContinueStoppedTurn(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	const owner = model.ActorOperator
	th, err := s.CreateThread(ctx, owner, "Test")
	if err != nil {
		t.Fatal(err)
	}
	start := func(client string, from int64) (model.AgentMessage, bool, error) {
		return s.StartThreadTurn(ctx, owner, th.ID, client, client, from)
	}
	opener := func() model.AgentMessage {
		t.Helper()
		v, err := s.GetThread(ctx, owner, th.ID)
		if err != nil {
			t.Fatal(err)
		}
		return v.Messages[0]
	}
	if _, _, err := start("a", 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FinishThreadTurn(ctx, owner, th.ID, 1, model.TurnCancelled, "half"); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := s.FinishThreadTurn(ctx, owner, th.ID, 1, model.TurnCancelled, ""); err != nil || changed {
		t.Fatalf("stopped twice: %v %v", changed, err)
	}
	if found, err := s.ListThreads(ctx, owner, "HALF", false); err != nil || len(found) != 1 {
		t.Fatalf("search the kept text: %v %v", found, err)
	}
	if m, _, err := start("b", 0); err != nil || m.Seq != 3 {
		t.Fatal(m, err)
	}
	if _, _, err := start("c", 1); !errors.Is(err, ErrThreadConflict) || opener().Continued {
		t.Fatalf("overlapping send: %v", err)
	}
	if _, _, err := s.FinishThreadTurn(ctx, owner, th.ID, 3, model.TurnCancelled, "  "); err != nil {
		t.Fatal(err)
	}
	for _, seq := range []int64{2, 3, 9} {
		if _, _, err := start("c", seq); !errors.Is(err, ErrThreadConflict) {
			t.Fatalf("continue %d: %v", seq, err)
		}
	}
	for i := range 2 {
		if m, changed, err := start("c", 1); err != nil || changed != (i == 0) || m.Seq != 4 || !opener().Continued {
			t.Fatalf("continue: %+v %v %v", m, changed, err)
		}
	}
}

func TestThreadUpgradeRestartAndBackup(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "upgrade.db")
	old := openSchema(t, path, 86)
	if _, err := old.Exec(`INSERT INTO task(id,title,prompt,repo_path,agent_kind,status,created_at,updated_at)
		VALUES ('legacy','unfiled','keep me','/repo','claude','review',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	open := func(path string) *Store {
		t.Helper()
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	s := open(path)
	const owner = model.ActorOperator
	if list, err := s.ListThreads(ctx, owner, "", false); err != nil || len(list) != 0 {
		t.Fatalf("imported legacy task: %v %v", list, err)
	}
	th, err := s.CreateThread(ctx, owner, "Test")
	if err != nil {
		t.Fatal(err)
	}
	id := th.ID
	if _, err := s.GetThread(ctx, "", id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty owner: %v", err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			m, _, err := s.StartThreadTurn(ctx, owner, id, "first", "question", 0)
			if err != nil || m.Seq != 1 {
				t.Errorf("start: %+v %v", m, err)
			}
		})
	}
	wg.Wait()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(path)
	if m, changed, err := s.StartThreadTurn(ctx, owner, id, "first", "question", 0); err != nil || changed || m.State != "pending" {
		t.Fatalf("replayed after restart: %+v %v %v", m, changed, err)
	}
	for range 8 {
		wg.Go(func() {
			m, _, err := s.FinishThreadTurn(ctx, owner, id, 1, "completed", "answer")
			if err != nil || m.State != "completed" {
				t.Errorf("finish: %+v %v", m, err)
			}
		})
	}
	wg.Wait()
	if m, _, err := s.StartThreadTurn(ctx, owner, id, "next", "more", 0); err != nil || m.Seq != 3 {
		t.Fatalf("next: %+v %v", m, err)
	}
	if _, _, err := s.FinishThreadTurn(ctx, owner, id, 3, "failed", ""); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "copy.db")
	if err := s.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(path)
	view, err := s.GetThread(ctx, owner, id)
	if err != nil || len(view.Messages) != 3 {
		t.Fatalf("restart: %+v %v", view, err)
	}
	for i, m := range view.Messages {
		if m.Seq != int64(i+1) || m.Content != []string{"question", "answer", "more"}[i] ||
			m.State != []string{"completed", "", "failed"}[i] || m.Turn != []int64{1, 1, 3}[i] {
			t.Fatalf("order or state: %+v", view.Messages)
		}
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM agent_thread_event").Scan(&n); err != nil || n != 5 {
		t.Fatalf("events including retries: %d %v", n, err)
	}
	if err := s.DeleteThread(ctx, owner, id); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"agent_thread", "agent_thread_event", "agent_message", "run", "issue"} {
		if err := s.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s: %d %v", table, n, err)
		}
	}
	if err := s.db.QueryRow("SELECT count(*) FROM task WHERE id='legacy' AND project_id IS NULL AND prompt='keep me'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("legacy: %d %v", n, err)
	}
	copy, err := open(backup).GetThread(ctx, owner, id)
	if err != nil || !reflect.DeepEqual(copy, view) {
		t.Fatalf("copy: %+v %v", copy, err)
	}
}
