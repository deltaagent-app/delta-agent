package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMigration0031AddsAgentAccountDefaults checks that existing templates and
// profiles survive the additive migration and can store a Claude account pin.
func TestMigration0031AddsAgentAccountDefaults(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v30.db")
	raw := openSchema(t, path, 30)
	now := time.Now().UTC()
	if _, err := raw.Exec(`
		INSERT INTO template (id, name, prompt, agent_kind, created_at, updated_at)
		VALUES ('tpl_old', 'Old', 'prompt', 'claude', ?, ?)`, toMillis(now), toMillis(now)); err != nil {
		t.Fatalf("insert legacy template: %v", err)
	}
	if _, err := raw.Exec(`
		INSERT INTO agent_profile (id, name, agent_kind, created_at, updated_at)
		VALUES ('prf_old', 'Old', 'claude', ?, ?)`, toMillis(now), toMillis(now)); err != nil {
		t.Fatalf("insert legacy profile: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open after migration: %v", err)
	}
	defer st.Close()
	tpl, err := st.GetTemplate(ctx, "tpl_old")
	if err != nil || tpl.AgentAccount != "" {
		t.Fatalf("legacy template = %+v, %v; want no account pin", tpl, err)
	}
	profile, err := st.GetProfile(ctx, "prf_old")
	if err != nil || profile.AgentAccount != "" {
		t.Fatalf("legacy profile = %+v, %v; want no account pin", profile, err)
	}
	legacyJSON, err := json.Marshal(tpl)
	if err != nil || strings.Contains(string(legacyJSON), `"agent_account"`) {
		t.Fatalf("legacy template JSON should omit its unset pin: %s, %v", legacyJSON, err)
	}

	tpl.AgentAccount = "default"
	if _, err := st.UpdateTemplate(ctx, *tpl); err != nil {
		t.Fatalf("UpdateTemplate: %v", err)
	}
	profile.AgentAccount = "cacct_work"
	if _, err := st.UpdateProfile(ctx, *profile); err != nil {
		t.Fatalf("UpdateProfile: %v", err)
	}
	if got, err := st.GetTemplate(ctx, tpl.ID); err != nil || got.AgentAccount != "default" {
		t.Fatalf("template account round trip = %+v, %v", got, err)
	}
	if got, err := st.GetProfile(ctx, profile.ID); err != nil || got.AgentAccount != "cacct_work" {
		t.Fatalf("profile account round trip = %+v, %v", got, err)
	}

	exported, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(exported.Templates) != 1 || exported.Templates[0].AgentAccount != "default" ||
		len(exported.Profiles) != 1 || exported.Profiles[0].AgentAccount != "cacct_work" {
		t.Fatalf("export lost account pins: templates=%+v profiles=%+v", exported.Templates, exported.Profiles)
	}
	encoded, err := json.Marshal(exported)
	if err != nil || !strings.Contains(string(encoded), `"agent_account":"default"`) {
		t.Fatalf("JSON export lost explicit default pin: %s, %v", encoded, err)
	}
}
