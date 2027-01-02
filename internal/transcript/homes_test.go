package transcript

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/homefs"
)

func confinedHome(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "task-homes")
	homefs.Confine(root)
	home := filepath.Join(root, "tsk_a", "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return home
}

// An agent can put a view whose query never ends where a CLI had its table.
func TestALogDatabaseWithAViewIsRefused(t *testing.T) {
	path := filepath.Join(confinedHome(t), "conversation_summaries.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE other (x)`); err != nil {
		t.Fatal(err)
	}
	log, err := openLogDB(path)
	if err != nil {
		t.Fatalf("a database with tables: %v", err)
	}
	_ = log.Close()
	if _, err := db.Exec(`CREATE VIEW Conversation_Summaries AS
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n)
		SELECT 'x' AS workspace_uris, 'y' AS conversation_id FROM n WHERE i < 0`); err != nil {
		t.Fatal(err)
	}
	if log, err := openLogDB(path); err == nil {
		_ = log.Close()
		t.Error("a database with a view in the place of a table was opened")
	}
}

// A line without an end is read up to a limit.
func TestTheSearchForABriefHasALimit(t *testing.T) {
	path := filepath.Join(confinedHome(t), "log.jsonl")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 1<<40); err != nil {
		t.Skip("no sparse files here:", err)
	}
	if _, _, ok := firstClaudeUserText(path); ok {
		t.Error("claude: found a message")
	}
	if _, _, _, _, ok := codexRolloutHead(path); ok {
		t.Error("codex: found a message")
	}
	if _, _, ok := agyConversationHead(path); ok {
		t.Error("agy: found a message")
	}
}
