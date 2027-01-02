package orchestrator

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudeAccountIdentity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeProbeFile(t, filepath.Join(home, ".claude.json"),
		`{"oauthAccount":{"accountUuid":"default-uuid","organizationUuid":"default-org","emailAddress":"Me@Example.com"}}`)
	def := filepath.Join(home, ".claude")
	id := claudeAccountIdentity(def)
	if id.AccountUUID != "default-uuid" || id.OrgUUID != "default-org" || !strings.EqualFold(id.Email, "me@example.com") {
		t.Fatalf("default identity = %+v", id)
	}
	if got := claudeOAuthAccountUUID(def); got != "default-uuid" {
		t.Fatalf("claudeOAuthAccountUUID = %q", got)
	}

	// An added account keeps .claude.json inside its config directory.
	work := filepath.Join(home, ".claude-work")
	writeProbeFile(t, filepath.Join(work, ".claude.json"),
		`{"oauthAccount":{"accountUuid":"work-uuid","organizationUuid":"work-org","emailAddress":"work@example.com"}}`)
	if id := claudeAccountIdentity(work); id.AccountUUID != "work-uuid" || id.OrgUUID != "work-org" || id.Email != "work@example.com" {
		t.Fatalf("work identity = %+v", id)
	}

	// A directory with only .credentials.json still names its account.
	cred := filepath.Join(home, ".claude-cred")
	writeProbeFile(t, filepath.Join(cred, ".credentials.json"),
		`{"claudeAiOauth":{"accountUuid":"cred-uuid","organizationUuid":"cred-org"}}`)
	if id := claudeAccountIdentity(cred); id.AccountUUID != "cred-uuid" || id.OrgUUID != "cred-org" {
		t.Fatalf("credentials identity = %+v", id)
	}
	if id := claudeAccountIdentity(t.TempDir()); id.known() || claudeOAuthAccountUUID(filepath.Join(home, "missing")) != "" {
		t.Fatalf("unknown directory identity = %+v", id)
	}
}
