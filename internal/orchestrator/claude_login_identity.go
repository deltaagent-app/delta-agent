package orchestrator

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Claude Code stores an account's identity in the .claude.json in its config
// directory (or ~/.claude.json for the default account). Delta Agent reads it
// there and asks Anthropic nothing about a sign-in.

// claudeIdentity is the account identity recorded in a Claude config directory.
type claudeIdentity struct {
	AccountUUID string
	OrgUUID     string
	Email       string
}

func (id claudeIdentity) known() bool {
	return id.AccountUUID != "" || id.OrgUUID != "" || id.Email != ""
}

func (id *claudeIdentity) fill(other claudeIdentity) {
	if id.AccountUUID == "" {
		id.AccountUUID = other.AccountUUID
	}
	if id.OrgUUID == "" {
		id.OrgUUID = other.OrgUUID
	}
	if id.Email == "" {
		id.Email = other.Email
	}
}

// claudeAccountIdentity reads the identity in dir's .claude.json and falls
// back to dir's .credentials.json. The default account keeps .claude.json in
// the home directory, next to ~/.claude rather than inside it.
func claudeAccountIdentity(dir string) claudeIdentity {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return claudeIdentity{}
	}
	dir = filepath.Clean(dir)
	paths := []string{filepath.Join(dir, claudeGlobalConfigName)}
	if def := defaultClaudeConfigDir(); def != "" && dir == filepath.Clean(def) {
		paths = append([]string{filepath.Join(filepath.Dir(def), claudeGlobalConfigName)}, paths...)
	}
	var id claudeIdentity
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var cfg struct {
			OAuthAccount struct {
				AccountUUID      string `json:"accountUuid"`
				OrganizationUUID string `json:"organizationUuid"`
				EmailAddress     string `json:"emailAddress"`
			} `json:"oauthAccount"`
		}
		if json.Unmarshal(raw, &cfg) != nil {
			continue
		}
		id.fill(claudeIdentity{
			AccountUUID: strings.TrimSpace(cfg.OAuthAccount.AccountUUID),
			OrgUUID:     strings.TrimSpace(cfg.OAuthAccount.OrganizationUUID),
			Email:       strings.TrimSpace(cfg.OAuthAccount.EmailAddress),
		})
	}
	if raw, err := os.ReadFile(filepath.Join(dir, claudeCredentialsName)); err == nil {
		var creds struct {
			OAuth struct {
				AccountUUID      string `json:"accountUuid"`
				OrganizationUUID string `json:"organizationUuid"`
			} `json:"claudeAiOauth"`
		}
		if json.Unmarshal(raw, &creds) == nil {
			id.fill(claudeIdentity{
				AccountUUID: strings.TrimSpace(creds.OAuth.AccountUUID),
				OrgUUID:     strings.TrimSpace(creds.OAuth.OrganizationUUID),
			})
		}
	}
	return id
}
