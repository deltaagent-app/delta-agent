package api

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// The push routes: the public key, subscribing from a page (origin from the
// header), routing edits, the held list, and the human gate.
func TestPushRoutes(t *testing.T) {
	const human = "operator-token"
	const agent = "plt_run_push-agent"
	srv, _, st := newPhase4Server(t, Options{Token: human}, nil)
	c := http.DefaultClient
	auth := map[string]string{"X-Platform-Token": human}

	code, _, raw := doRequest(t, c, http.MethodGet, srv.URL+"/api/push", nil, auth)
	if code != http.StatusOK {
		t.Fatalf("GET /api/push = %d %s", code, raw)
	}
	var info orchestrator.PushInfo
	_ = json.Unmarshal(raw, &info)
	if key, err := base64.RawURLEncoding.DecodeString(info.PublicKey); err != nil || len(key) != 65 || len(info.Devices) != 0 {
		t.Fatalf("push info = %s", raw)
	}

	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	authSecret := make([]byte, 16)
	_, _ = rand.Read(authSecret)
	sub := map[string]any{
		"endpoint": "https://push.example.com/send/devicesecret",
		"keys": map[string]any{
			"p256dh": base64.RawURLEncoding.EncodeToString(ua.PublicKey().Bytes()),
			"auth":   base64.RawURLEncoding.EncodeToString(authSecret),
		},
		"label": "Phone",
	}
	// The page's own origin: the API refuses any other (origin check).
	withOrigin := map[string]string{"X-Platform-Token": human, "Origin": srv.URL}
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/push/devices", sub, withOrigin)
	if code != http.StatusCreated {
		t.Fatalf("subscribe = %d %s", code, raw)
	}
	var dev orchestrator.PushDeviceView
	_ = json.Unmarshal(raw, &dev)
	if dev.Label != "Phone" || dev.Origin != srv.URL || dev.Endpoint != "https://push.example.com" {
		t.Fatalf("device = %s", raw)
	}
	if strings.Contains(string(raw), "devicesecret") {
		t.Fatalf("device leaks its endpoint: %s", raw)
	}
	// Subscribing again is the same device.
	if code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/push/devices", sub, withOrigin); code != http.StatusOK {
		t.Fatalf("resubscribe = %d %s", code, raw)
	}
	if code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/push/devices",
		map[string]any{"endpoint": "http://push.example.com/x", "keys": sub["keys"]}, auth); code != http.StatusBadRequest {
		t.Fatalf("http endpoint = %d %s", code, raw)
	}

	code, _, raw = doRequest(t, c, http.MethodPatch, srv.URL+"/api/push/devices/"+dev.ID,
		map[string]any{"events": []string{"needs_input"}, "digest": "30m", "ignore_quiet_hours": true}, auth)
	if code != http.StatusOK {
		t.Fatalf("PATCH device = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &dev)
	if strings.Join(dev.Events, ",") != "needs_input" || dev.Digest != "30m" || !dev.IgnoreQuietHours {
		t.Fatalf("patched device = %s", raw)
	}
	if code, _, raw := doRequest(t, c, http.MethodPatch, srv.URL+"/api/push/devices/psh_missing",
		map[string]any{"label": "x"}, auth); code != http.StatusNotFound {
		t.Fatalf("PATCH missing = %d %s", code, raw)
	}

	code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+"/api/notifications/held", nil, auth)
	if code != http.StatusOK || !strings.Contains(string(raw), `"held":[]`) || !strings.Contains(string(raw), `"active":false`) {
		t.Fatalf("held = %d %s", code, raw)
	}
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/notifications/held/release", nil, auth)
	if code != http.StatusOK || strings.TrimSpace(string(raw)) != `{"released":0}` {
		t.Fatalf("release = %d %s", code, raw)
	}
	if code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/notifications/held/release",
		map[string]any{"channel": "nope"}, auth); code != http.StatusNotFound {
		t.Fatalf("release unknown = %d %s", code, raw)
	}
	// A tab asks before its browser notification: quiet hours are off and
	// the desktop takes every project here.
	code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+"/api/notifications/desktop?project_id=prj_any", nil, auth)
	if code != http.StatusOK || strings.TrimSpace(string(raw)) != `{"alert":true}` {
		t.Fatalf("desktop = %d %s", code, raw)
	}

	// An agent reads the key and the held list, but cannot subscribe,
	// change, test or remove a device, or release what is held.
	liveRunWithToken(t, st, "", t.TempDir(), "tsk_push_agent", agent)
	for _, path := range []string{"/api/push", "/api/notifications/held"} {
		if code, _, raw := doRequest(t, c, http.MethodGet, srv.URL+path, nil, bearer(agent)); code != http.StatusOK {
			t.Fatalf("agent GET %s = %d %s", path, code, raw)
		}
	}
	for _, call := range []struct{ method, path string }{
		{http.MethodPost, "/api/push/devices"},
		{http.MethodPatch, "/api/push/devices/" + dev.ID},
		{http.MethodPost, "/api/push/devices/" + dev.ID + "/test"},
		{http.MethodDelete, "/api/push/devices/" + dev.ID},
		{http.MethodPost, "/api/notifications/held/release"},
	} {
		code, _, raw := doRequest(t, c, call.method, srv.URL+call.path, map[string]any{}, bearer(agent))
		if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
			t.Fatalf("agent %s %s = %d %s", call.method, call.path, code, raw)
		}
	}

	if code, _, raw := doRequest(t, c, http.MethodDelete, srv.URL+"/api/push/devices/"+dev.ID, nil, auth); code != http.StatusNoContent {
		t.Fatalf("DELETE device = %d %s", code, raw)
	}
	if code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/push/devices/"+dev.ID+"/test", nil, auth); code != http.StatusNotFound {
		t.Fatalf("test removed device = %d %s", code, raw)
	}
}

func TestWebmanifestMimeType(t *testing.T) {
	if got := mime.TypeByExtension(".webmanifest"); got != "application/manifest+json" {
		t.Fatalf(".webmanifest = %q", got)
	}
}

// The PWA files are served from the UI build with their own types, without
// the token, and revalidated so a new build's service worker installs.
func TestPWAFilesServed(t *testing.T) {
	_, orch := testServer(t)
	ui := fstest.MapFS{
		"index.html":           {Data: []byte("<html></html>")},
		"sw.js":                {Data: []byte("self.addEventListener('push', () => {})")},
		"manifest.webmanifest": {Data: []byte(`{"name":"Delta Agent"}`)},
		"assets/app.js":        {Data: []byte("x")},
	}
	srv := httptest.NewServer(NewWithOptions(orch, nil, "test", Options{UI: ui, Token: "tok"}).Handler())
	t.Cleanup(srv.Close)
	for path, wantType := range map[string]string{
		"/sw.js":                "text/javascript",
		"/manifest.webmanifest": "application/manifest+json",
	} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), wantType) ||
			resp.Header.Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s = %d %q %q", path, resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"))
		}
	}
	resp, err := http.Get(srv.URL + "/assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Cache-Control") != immutableAssetCache {
		t.Fatalf("asset Cache-Control = %q", resp.Header.Get("Cache-Control"))
	}
}
