package store

import (
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// A thread from before the upgrade counts as read, also one with a reply.
func TestThreadReadUpgrade(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "old.db")
	st := migrateSchema(t, path, 128)
	for _, q := range []string{
		`INSERT INTO agent_thread(id, title, created_at, updated_at, active_at) VALUES ('thr_old', 'Talked', 10, 20, 20)`,
		`INSERT INTO agent_message(thread_id, seq, turn, role, client_id, content, state, created_at) VALUES ('thr_old', 1, 1, 'user', 'a', 'Hi', 'completed', 11)`,
		`INSERT INTO agent_message(thread_id, seq, turn, role, content, created_at) VALUES ('thr_old', 2, 1, 'assistant', 'Which?', 15)`,
	} {
		if _, err := st.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	list, err := st.ListThreads(ctx, model.ActorOperator, "", false)
	if err != nil || len(list) != 1 || list[0].Unread {
		t.Fatalf("%+v, %v", list, err)
	}
}
