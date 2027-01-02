package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/transcript"
)

// TestLimitsEndpointReportsUnavailableProviders uses an empty home so the
// handler never reads the developer's agent credentials or reaches a network.
func TestLimitsEndpointReportsUnavailableProviders(t *testing.T) {
	st := newTestStore(t)
	cfg := config.Defaults()
	orch := orchestrator.New(orchestrator.Deps{
		Config:     cfg,
		Store:      st,
		Bus:        events.New(),
		Transcript: transcript.NewRegistry(transcript.Deps{}),
	})
	t.Cleanup(orch.Close)

	home := t.TempDir()
	// An empty PATH keeps the collector from starting an installed codex or agy:
	// agy fills home with files and could still be writing during its removal.
	t.Setenv("PATH", t.TempDir())
	collector := limits.New(limits.Options{
		Home:             home,
		CodexHome:        filepath.Join(home, ".codex"),
		OpenCodeStateDir: filepath.Join(home, ".local", "state", "opencode"),
		Claude:           orch.ClaudeUsageRows,
	})
	srv := httptest.NewServer(NewWithOptions(orch, nil, "test", Options{Limits: collector}).Handler())
	t.Cleanup(srv.Close)

	var snap limits.Snapshot
	if code := doJSON(t, "GET", srv.URL+"/api/limits", nil, &snap); code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if len(snap.Providers) != 4 {
		t.Fatalf("providers = %d, want 4", len(snap.Providers))
	}
	for _, provider := range snap.Providers {
		if provider.Status != limits.StatusUnavailable {
			t.Errorf("%s status = %q, want unavailable", provider.Kind, provider.Status)
		}
		if provider.Reason == "" {
			t.Errorf("%s has no reason", provider.Kind)
		}
		if provider.Windows == nil {
			t.Errorf("%s windows is nil; the API must emit an array", provider.Kind)
		}
	}

	input := limits.RedeemInput{
		Kind: "opencode", ResetID: "reset-1", Remaining: 1, RequestID: "9a049c5c-2587-49a5-b952-b1d9c025be28",
	}
	var refusal errBody
	if code := doJSON(t, "POST", srv.URL+"/api/limits/reset", input, &refusal); code != http.StatusBadRequest ||
		refusal.Error.Code != "invalid_input" {
		t.Fatalf("unsupported reset returned %d, %+v", code, refusal)
	}
	input.Kind, input.Account = "claude", "removed"
	if code := doJSON(t, "POST", srv.URL+"/api/limits/reset", input, &refusal); code != http.StatusConflict ||
		refusal.Error.Code != "reset_unavailable" {
		t.Fatalf("a Claude reset returned %d, %+v; want it pointed to Claude", code, refusal)
	}
}

func TestOfflineLimitsAndActions(t *testing.T) {
	cfg := config.Defaults()
	cfg.Network.Offline = true
	o := orchestrator.New(orchestrator.Deps{Config: cfg, Store: newTestStore(t)})
	t.Cleanup(o.Close)
	srv := httptest.NewServer(New(o, nil, "test").Handler())
	defer srv.Close()
	var snap limits.Snapshot
	if code := doJSON(t, "GET", srv.URL+"/api/limits?refresh=1", nil, &snap); code != 200 || !snap.Offline || snap.Providers == nil || len(snap.Providers) > 0 {
		t.Fatalf("limits: %d %#v", code, snap)
	}
	for _, path := range []string{"/api/limits/reset", "/api/webhooks/test", "/api/admin/sign-in/oidc-check"} {
		var body errBody
		if code := doJSON(t, "POST", srv.URL+path, map[string]string{}, &body); code != 409 || body.Error.Code != "network_offline" {
			t.Errorf("%s: %d %#v", path, code, body)
		}
	}
}
