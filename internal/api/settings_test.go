package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

func TestSettingsPatchAndReset(t *testing.T) {
	srv, _, _ := testServerWithHerdrConfig(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 4
		c.Queue.MaxPerRepo = 2
		c.Notifications.Webhooks = []config.WebhookDestination{{
			Name: "ops", URL: "https://ops.example.com/hook/opssecret", Format: "generic", Events: []string{"failed"},
		}}
	})

	var settings orchestrator.Settings
	if code := doJSON(t, "GET", srv.URL+"/api/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("GET settings = %d", code)
	}
	if settings.Editable.MaxConcurrent.Source != "file" || settings.Editable.MaxConcurrent.Value != 4 ||
		settings.Editable.RuntimeBackend.Value != config.BackendHerdr ||
		len(settings.WebhookSettings) != 1 || settings.History == nil || len(settings.RestartRequired) == 0 {
		t.Fatalf("initial settings = %+v", settings)
	}
	for _, key := range settings.RestartRequired {
		if key == config.KeyRuntimeBackend {
			t.Fatalf("runtime backend is in restart_required: %v", settings.RestartRequired)
		}
	}

	settings = orchestrator.Settings{}
	if code := doJSON(t, "PATCH", srv.URL+"/api/settings", map[string]any{
		"queue.max_concurrent":   7,
		"storage.retention_days": 14,
		"notifications.webhooks": []map[string]any{
			{"name": "ops", "events": []string{"failed", "done"}},
			{"name": "pager", "url": "https://pager.example.com/p/pagersecret", "format": "generic"},
		},
	}, &settings); code != http.StatusOK {
		t.Fatalf("PATCH settings = %d", code)
	}
	if settings.MaxConcurrent != 7 || settings.Editable.MaxConcurrent.Source != "override" ||
		settings.Editable.MaxConcurrent.FileValue != 4 || settings.Editable.RetentionDays.Value != 14 ||
		len(settings.WebhookDestinations) != 2 || len(settings.History) != 4 {
		t.Fatalf("patched settings = %+v", settings)
	}

	// The response never carries a destination URL beyond scheme and host.
	// The module catalogue's copy names "secrets"; every credential in these
	// URLs ends in "secret", so scan the body without that catalogue.
	code, _, raw := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/settings", nil, nil)
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("GET settings body: %v", err)
	}
	delete(body, "modules")
	scanned, _ := json.Marshal(body)
	if code != http.StatusOK || strings.Contains(string(scanned), "secret") {
		t.Fatalf("GET settings leaks a URL (%d): %s", code, scanned)
	}

	// Validation errors are invalid_input and change nothing.
	for _, body := range []map[string]any{
		{"queue.max_per_repo": 0},
		{"server.token": "x"},
		{"runtime.backend": "inproc"},
		{"git.worktrees": "on"},
		{"notifications.webhooks": []map[string]any{{"name": "new"}}},
		{},
	} {
		var bad errBody
		if code := doJSON(t, "PATCH", srv.URL+"/api/settings", body, &bad); code != http.StatusBadRequest ||
			bad.Error.Code != "invalid_input" {
			t.Fatalf("PATCH %v = %d %+v", body, code, bad)
		}
	}
	var missing errBody
	if code := doJSON(t, "PATCH", srv.URL+"/api/settings", map[string]any{
		"notifications.webhooks": []map[string]any{{"name": "nobody", "remove": true}},
	}, &missing); code != http.StatusNotFound || missing.Error.Code != "not_found" {
		t.Fatalf("remove unknown = %d %+v", code, missing)
	}
	var badJSON errBody
	if code := doJSON(t, "PATCH", srv.URL+"/api/settings", []int{1}, &badJSON); code != http.StatusBadRequest ||
		badJSON.Error.Code != "invalid_json" {
		t.Fatalf("PATCH array = %d %+v", code, badJSON)
	}

	settings = orchestrator.Settings{}
	if code := doJSON(t, "POST", srv.URL+"/api/settings/reset", map[string]any{
		"keys": []string{"queue.max_concurrent", "notifications.webhooks.pager"},
	}, &settings); code != http.StatusOK {
		t.Fatalf("reset = %d", code)
	}
	if settings.MaxConcurrent != 4 || settings.Editable.MaxConcurrent.Source != "file" ||
		settings.Editable.RetentionDays.Source != "override" || len(settings.WebhookDestinations) != 1 {
		t.Fatalf("after reset = %+v", settings)
	}
	var bad errBody
	if code := doJSON(t, "POST", srv.URL+"/api/settings/reset", map[string]any{"keys": []string{"server.addr"}}, &bad); code != http.StatusBadRequest ||
		bad.Error.Code != "invalid_input" || !strings.Contains(bad.Error.Message, "restart") {
		t.Fatalf("reset server.addr = %d %+v", code, bad)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/settings/reset", map[string]any{}, &bad); code != http.StatusBadRequest {
		t.Fatalf("reset without keys = %d", code)
	}
}

// TestSettingsNeedTheOperatorToken checks that settings changes sit behind the
// Delta Agent token and that a trigger secret, which only opens the fire
// endpoint, cannot reach them.
func TestSettingsNeedTheOperatorToken(t *testing.T) {
	env := newTriggerEnv(t, "operator-token")
	trg := env.create(map[string]any{"name": "Hook", "prompt": "p"})

	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/settings", nil},
		{"PATCH", "/api/settings", map[string]any{"queue.max_concurrent": 9}},
		{"POST", "/api/settings/reset", map[string]any{"keys": []string{"queue.max_concurrent"}}},
	} {
		for name, headers := range map[string]map[string]string{
			"no credential":   nil,
			"trigger secret":  {"X-Platform-Trigger-Secret": trg.Secret},
			"secret as token": {"X-Platform-Token": trg.Secret},
		} {
			code, _, raw := doRequest(t, http.DefaultClient, tc.method, env.srv.URL+tc.path, tc.body, headers)
			if code != http.StatusUnauthorized || decodeErr(t, raw).Error.Code != "unauthorized" {
				t.Fatalf("%s %s with %s = %d %s", tc.method, tc.path, name, code, raw)
			}
		}
	}
	var settings orchestrator.Settings
	if code := env.callInto("PATCH", "/api/settings", map[string]any{"queue.max_concurrent": 9}, &settings); code != http.StatusOK ||
		settings.MaxConcurrent != 9 {
		t.Fatalf("PATCH with the token = %d %+v", code, settings.Editable.MaxConcurrent)
	}
}
