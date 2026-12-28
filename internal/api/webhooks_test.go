package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

func TestWebhookDeliveriesAPI(t *testing.T) {
	var opsHits atomic.Int32
	ops := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		opsHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ops.Close)
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(legacy.Close)

	srv, _, st := testServerWithHerdrConfig(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = legacy.URL + "/services/T1/B2/secret"
		cfg.Notifications.Webhooks = []config.WebhookDestination{{
			Name: "ops", URL: ops.URL + "/hook?token=hush", Format: config.WebhookFormatGeneric,
			Events: []string{"failed"},
		}}
	})
	ctx := context.Background()

	// Settings and the destinations list never return the secret path.
	var settings struct {
		WebhookDestinations []orchestrator.WebhookDestinationView `json:"webhook_destinations"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("settings = %d", code)
	}
	if len(settings.WebhookDestinations) != 2 ||
		settings.WebhookDestinations[0].Name != "default" || !settings.WebhookDestinations[0].Legacy ||
		settings.WebhookDestinations[0].Endpoint != legacy.URL+"/…" ||
		settings.WebhookDestinations[1].Name != "ops" || settings.WebhookDestinations[1].Format != "generic" ||
		strings.Join(settings.WebhookDestinations[1].Events, ",") != "failed" {
		t.Fatalf("settings destinations = %+v", settings.WebhookDestinations)
	}
	var dests struct {
		Destinations []orchestrator.WebhookDestinationView `json:"destinations"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/webhooks/destinations", nil, &dests); code != http.StatusOK ||
		len(dests.Destinations) != 2 {
		t.Fatalf("destinations = %d %+v", code, dests)
	}
	raw, _ := json.Marshal(dests)
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "hush") {
		t.Fatalf("destinations leak the URL: %s", raw)
	}
	// The whole settings body, including the legacy webhook_url field.
	var settingsRaw map[string]any
	if code := doJSON(t, "GET", srv.URL+"/api/settings", nil, &settingsRaw); code != http.StatusOK {
		t.Fatalf("settings = %d", code)
	}
	if settingsRaw["webhook_url"] != legacy.URL+"/…" {
		t.Fatalf("settings webhook_url = %v", settingsRaw["webhook_url"])
	}
	// The module catalogue's copy names "secrets"; the URLs are what matter.
	delete(settingsRaw, "modules")
	raw, _ = json.Marshal(settingsRaw)
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "hush") {
		t.Fatalf("settings leak the URL: %s", raw)
	}

	// Test per destination.
	var result orchestrator.WebhookTestResult
	if code := doJSON(t, "POST", srv.URL+"/api/webhooks/test", map[string]any{"destination": "ops"}, &result); code != http.StatusOK ||
		!result.OK || result.Destination != "ops" || opsHits.Load() != 1 {
		t.Fatalf("test ops = %d %+v (hits %d)", code, result, opsHits.Load())
	}
	var body errBody
	if code := doJSON(t, "POST", srv.URL+"/api/webhooks/test", map[string]any{"destination": "nope"}, &body); code != http.StatusNotFound ||
		body.Error.Code != "not_found" {
		t.Fatalf("test unknown = %d %+v", code, body)
	}

	// The log: a failed and a pending delivery.
	failed, err := st.CreateWebhookDelivery(ctx, model.WebhookDelivery{
		Destination: "ops", Event: "failed", TaskID: "tsk_a", Format: "generic",
		Payload: json.RawMessage(`{"event":"failed"}`), MaxAttempts: 4,
		State: model.WebhookFailed, Attempts: 4, LastStatus: 502, LastError: "webhook returned 502",
		CreatedAt: time.Now().Add(-time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	pending, err := st.CreateWebhookDelivery(ctx, model.WebhookDelivery{
		Destination: "default", Event: "done", TaskID: "tsk_b", Format: "slack",
		Payload: json.RawMessage(`{"text":"[done]"}`), MaxAttempts: 4, Attempts: 1,
		LastStatus: 503, NextAttemptAt: &later,
	})
	if err != nil {
		t.Fatal(err)
	}

	var list struct {
		Deliveries []model.WebhookDelivery `json:"deliveries"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/webhooks/deliveries", nil, &list); code != http.StatusOK ||
		len(list.Deliveries) != 2 || list.Deliveries[0].ID != pending.ID {
		t.Fatalf("list = %d %+v", code, list)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/webhooks/deliveries?destination=ops&state=failed&limit=5", nil, &list); code != http.StatusOK ||
		len(list.Deliveries) != 1 || list.Deliveries[0].ID != failed.ID ||
		list.Deliveries[0].LastStatus != 502 || list.Deliveries[0].Attempts != 4 {
		t.Fatalf("filtered list = %d %+v", code, list)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/webhooks/deliveries?state=sent", nil, &body); code != http.StatusBadRequest ||
		body.Error.Code != "invalid_input" {
		t.Fatalf("bad state = %d %+v", code, body)
	}

	// Redeliver: 201 with the new delivery, linked to the original.
	var again model.WebhookDelivery
	if code := doJSON(t, "POST", srv.URL+"/api/webhooks/deliveries/"+failed.ID+"/redeliver", nil, &again); code != http.StatusCreated ||
		again.RedeliveryOf != failed.ID || again.State != model.WebhookDelivered ||
		again.Attempts != 1 || again.LastStatus != 200 || again.Destination != "ops" {
		t.Fatalf("redeliver = %d %+v", code, again)
	}
	if opsHits.Load() != 2 {
		t.Fatalf("ops hits = %d", opsHits.Load())
	}
	if code := doJSON(t, "POST", srv.URL+"/api/webhooks/deliveries/"+pending.ID+"/redeliver", nil, &body); code != http.StatusConflict ||
		body.Error.Code != "illegal_transition" {
		t.Fatalf("redeliver pending = %d %+v", code, body)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/webhooks/deliveries/whd_missing/redeliver", nil, &body); code != http.StatusNotFound ||
		body.Error.Code != "not_found" {
		t.Fatalf("redeliver missing = %d %+v", code, body)
	}
}
