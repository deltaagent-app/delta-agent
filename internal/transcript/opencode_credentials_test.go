package transcript

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenCodeCredentialStored(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	dir := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// No OpenCode yet: none stored, and that is known.
	if stored, ok := OpenCodeCredentialStored(ctx, home, "mistral"); stored || !ok {
		t.Fatalf("empty home = %v, %v", stored, ok)
	}
	// A legacy auth.json before the database exists.
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"mistral":{"type":"api","key":"x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if stored, ok := OpenCodeCredentialStored(ctx, home, "mistral"); !stored || !ok {
		t.Fatalf("auth.json = %v, %v", stored, ok)
	}
	if stored, ok := OpenCodeCredentialStored(ctx, home, "openai"); stored || !ok {
		t.Fatalf("auth.json, other provider = %v, %v", stored, ok)
	}
	// The database decides once it exists; any row counts, inactive too.
	db, err := sql.Open("sqlite", filepath.Join(dir, "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE credential (id text PRIMARY KEY, integration_id text, label text NOT NULL,
		value text NOT NULL, active integer, time_created integer NOT NULL, time_updated integer NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if stored, ok := OpenCodeCredentialStored(ctx, home, "mistral"); stored || !ok {
		t.Fatalf("database without the row = %v, %v", stored, ok)
	}
	if _, err := db.Exec(`INSERT INTO credential VALUES ('c', 'mistral', 'API key', '{}', 0, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if stored, ok := OpenCodeCredentialStored(ctx, home, "mistral"); !stored || !ok {
		t.Fatalf("database with an inactive row = %v, %v", stored, ok)
	}
	// A database without the table cannot tell.
	other := t.TempDir()
	otherDir := filepath.Join(other, ".local", "share", "opencode")
	if err := os.MkdirAll(otherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	odb, err := sql.Open("sqlite", filepath.Join(otherDir, "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer odb.Close()
	if _, err := odb.Exec(`CREATE TABLE session (id text)`); err != nil {
		t.Fatal(err)
	}
	if stored, ok := OpenCodeCredentialStored(ctx, other, "mistral"); stored || ok {
		t.Fatalf("database without the table = %v, %v", stored, ok)
	}
}
