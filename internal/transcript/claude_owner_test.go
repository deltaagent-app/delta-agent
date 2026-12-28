package transcript

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClaudeSessionOwner(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	body := `{"type":"permission-mode","permissionMode":"auto"}` + "\n" +
		`{"type":"user","message":{"content":"mentions \"session-owner\" in text"}}` + "\n" +
		`{"type":"session-owner","accountUuid":"acct-1","sessionId":"s"}` + "\n" +
		`{"type":"session-owner","accountUuid":"acct-2","sessionId":"s"}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := ClaudeSessionOwner(path); err != nil || got != "acct-1" {
		t.Fatalf("ClaudeSessionOwner = %q, %v; want acct-1", got, err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user"}`+"\n"+`{"type":"session-owner","accou`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := ClaudeSessionOwner(path); err != nil || got != "" {
		t.Fatalf("ClaudeSessionOwner(partial) = %q, %v; want none yet", got, err)
	}
}
