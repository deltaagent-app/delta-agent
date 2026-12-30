package store

import (
	"context"
	"path/filepath"
	"testing"
)

// TestMigration0137KeepsOtherModels: an install that holds an OpenCode Go key
// keeps its models in Claude Code and Codex, any other starts with the apps'
// own models only, and a choice already stored stays.
func TestMigration0137KeepsOtherModels(t *testing.T) {
	const key = "agents.other_models"
	login := func(account string) string {
		return `INSERT INTO agent_login (agent_kind, account, method, secret, created_at, updated_at)
			VALUES ('opencode', '` + account + `', 'api_key', 'sealed', 1, 2)`
	}
	for name, tc := range map[string]struct {
		setup []string
		want  string
	}{
		"new install":       {},
		"another key":       {setup: []string{login("mistral")}},
		"OpenCode Go key":   {setup: []string{login("opencode-go"), login("google")}, want: `["claude","codex"]`},
		"a choice was made": {setup: []string{login("opencode-go"), `INSERT INTO setting_override VALUES ('` + key + `', '[]', 1)`}, want: `[]`},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "before.db")
			db := openSchema(t, path, 136)
			for _, stmt := range tc.setup {
				if _, err := db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			list, err := s.ListSettingOverrides(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, ov := range list {
				if ov.Key == key {
					got = string(ov.Value)
				}
			}
			if got != tc.want {
				t.Fatalf("%s = %q, want %q", key, got, tc.want)
			}
		})
	}
}
