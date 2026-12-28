package store

import (
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// Branches ship their migrations out of order: a database can have the later
// one (114) before the tasks of agents (113). It still gets that one, and
// keeps what it held. Those after 114 build on 113.
func TestAgentTasksMigrateAfterLaterOnes(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "gap.db")
	st := migrateSchema(t, path, 112)
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		// 114 shipped without this one. Those after it were built on it.
		if m.version != 114 {
			continue
		}
		if _, err := st.db.ExecContext(ctx, m.script); err != nil {
			t.Fatalf("migration %d without 113: %v", m.version, err)
		}
		if _, err := st.db.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES (?, 0)`, m.version); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.db.ExecContext(ctx, `INSERT INTO agent_builtin(owner_user_id, autonomy, chat_kind, chat_model, updated_at) VALUES (NULL, 'ask', 'claude', 'opus', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	b, err := st.BuiltinAgent(ctx, model.ActorOperator)
	if err != nil || b.Autonomy != model.AutonomyAsk || b.Limits != (model.AgentLimits{}) || b.Choice.Model != "opus" {
		t.Fatalf("after the upgrade %+v, %v", b, err)
	}
	if n, err := st.OpenAgentTasks(ctx, model.ActorOperator, "", ""); err != nil || n != 0 {
		t.Fatalf("open tasks %d, %v", n, err)
	}
}
