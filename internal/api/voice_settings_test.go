package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// fakeEngine is a transcription endpoint that remembers the bearer token of
// each request and refuses any but want (when want is set).
type fakeEngine struct {
	*httptest.Server
	mu    sync.Mutex
	auths []string
	want  string
}

func newFakeEngine(t *testing.T, want string) *fakeEngine {
	t.Helper()
	e := &fakeEngine{want: want}
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		e.mu.Lock()
		e.auths = append(e.auths, auth)
		e.mu.Unlock()
		if e.want != "" && auth != e.want {
			w.WriteHeader(http.StatusUnauthorized)
			// An endpoint that echoes the key it refused.
			_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key provided: `+auth+`"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"text":"[BLANK_AUDIO]"}`)
	}))
	t.Cleanup(e.Close)
	return e
}

// fresh zeroes v for a decode that may leave out its empty fields.
func fresh[T any](v *T) *T {
	var zero T
	*v = zero
	return v
}

func (e *fakeEngine) lastAuth() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.auths) == 0 {
		return "<none>"
	}
	return e.auths[len(e.auths)-1]
}

func (e *fakeEngine) calls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.auths)
}

// TestVoiceSettingsLive: an admin turns dictation on, keeps a sealed key,
// tests and changes the endpoint from Settings, without a file or a
// restart, and the key never leaves for another endpoint or the response.
func TestVoiceSettingsLive(t *testing.T) {
	const key = "sk-test-0123456789abcdef"
	engine := newFakeEngine(t, key)
	srv, _, _ := newPhase4Server(t, Options{}, nil)
	p := newPerson(t, srv.URL)

	var view orchestrator.VoiceSettings
	if code, raw := p.do(http.MethodGet, "/api/admin/voice", nil, &view); code != 200 || view.Status.Enabled || view.Endpoint.Source != "file" || view.Key.Set {
		t.Fatalf("GET off = %d %s", code, raw)
	}
	// A key belongs to an endpoint: none yet.
	if code, raw := p.do(http.MethodPut, "/api/admin/voice/key", map[string]any{"key": key}, nil); code != http.StatusConflict {
		t.Fatalf("key without an endpoint = %d %s", code, raw)
	}
	if code, raw := p.do(http.MethodPost, "/api/admin/voice/test", map[string]any{}, nil); code != http.StatusConflict || !strings.Contains(string(raw), "voice_off") {
		t.Fatalf("test while off = %d %s", code, raw)
	}
	// Plain http to another machine is refused, as in config.toml.
	if code, raw := p.do(http.MethodPatch, "/api/admin/voice", map[string]any{"transcribe_url": "http://speech.example.test/v1"}, nil); code != http.StatusBadRequest || !strings.Contains(string(raw), "transcribe_url") {
		t.Fatalf("plain http elsewhere = %d %s", code, raw)
	}

	url := engine.URL + "/v1/audio/transcriptions?tenant=secret-query"
	if code, raw := p.do(http.MethodPatch, "/api/admin/voice", map[string]any{
		"transcribe_url": url, "provider": "whisper.cpp here", "language": "NL",
	}, &view); code != 200 || !view.Status.Enabled || !view.Status.Local || view.Endpoint.Source != "override" ||
		view.Endpoint.Value.Language != "nl" || view.Endpoint.Value.TranscribeURL != url {
		t.Fatalf("PATCH on = %d %s", code, raw)
	}
	var status orchestrator.VoiceStatus
	if p.do(http.MethodGet, "/api/voice", nil, &status); !status.Enabled || status.Provider != "whisper.cpp here" {
		t.Fatalf("composer status after PATCH = %+v", status)
	}
	// A provider-only change keeps the URL.
	if code, raw := p.do(http.MethodPatch, "/api/admin/voice", map[string]any{"provider": "whisper here"}, &view); code != 200 || view.Endpoint.Value.TranscribeURL != url {
		t.Fatalf("PATCH provider = %d %s", code, raw)
	}

	// Without a key the endpoint refuses, and the test says so without the
	// URL's query.
	var res orchestrator.VoiceTest
	if code, raw := p.do(http.MethodPost, "/api/admin/voice/test", map[string]any{}, fresh(&res)); code != 200 || res.OK || !res.Sent || !res.Reached || res.Status != 401 || !res.Local {
		t.Fatalf("test without key = %d %s", code, raw)
	}

	if code, raw := p.do(http.MethodPut, "/api/admin/voice/key", map[string]any{"key": "has space"}, nil); code != http.StatusBadRequest {
		t.Fatalf("key with a space = %d %s", code, raw)
	}
	code, raw := p.do(http.MethodPut, "/api/admin/voice/key", map[string]any{"key": key}, &view)
	if code != 200 || !view.Key.Set || view.Key.Sends != orchestrator.VoiceKeySealed || view.Key.OtherEndpoint ||
		view.Key.Host != strings.TrimPrefix(engine.URL, "http://") || strings.Contains(string(raw), key) {
		t.Fatalf("PUT key = %d %s", code, raw)
	}
	if code, raw := p.do(http.MethodPost, "/api/admin/voice/test", map[string]any{}, fresh(&res)); code != 200 || !res.OK || !res.Reached || res.Error != "" {
		t.Fatalf("test with key = %d %s", code, raw)
	}
	if engine.lastAuth() != key {
		t.Fatalf("the test sent %q, want the sealed key", engine.lastAuth())
	}
	if code, raw := postRecording(t, p, "audio/wav", testRecording(1)); code != 200 || engine.lastAuth() != key {
		t.Fatalf("recording = %d %s, auth %q", code, raw, engine.lastAuth())
	}

	// An endpoint that echoes a wrong key gets it back redacted.
	engine.mu.Lock()
	engine.want = "sk-another-key-entirely"
	engine.mu.Unlock()
	if code, raw := p.do(http.MethodPost, "/api/admin/voice/test", map[string]any{}, fresh(&res)); code != 200 || res.OK || res.Status != 401 ||
		strings.Contains(string(raw), key) || strings.Contains(string(raw), "secret-query") || !strings.Contains(res.Error, "[key]") {
		t.Fatalf("echoed key = %d %s", code, raw)
	}
	engine.mu.Lock()
	engine.want = key
	engine.mu.Unlock()

	// Another endpoint does not get the old one's key.
	other := newFakeEngine(t, "")
	if code, raw := p.do(http.MethodPatch, "/api/admin/voice", map[string]any{"transcribe_url": other.URL + "/inference"}, &view); code != 200 ||
		!view.Key.Set || !view.Key.OtherEndpoint || view.Key.Sends != orchestrator.VoiceKeyNone {
		t.Fatalf("PATCH other endpoint = %d %s", code, raw)
	}
	if code, raw := p.do(http.MethodPost, "/api/admin/voice/test", map[string]any{}, fresh(&res)); code != 200 || !res.OK || other.lastAuth() != "" {
		t.Fatalf("test other endpoint = %d %s, auth %q", code, raw, other.lastAuth())
	}

	// Settings history names the endpoint by its host, never its path or query.
	var settings orchestrator.Settings
	p.do(http.MethodGet, "/api/settings", nil, &settings)
	history, _ := json.Marshal(settings.History)
	if !strings.Contains(string(history), `"key":"voice"`) || strings.Contains(string(history), "secret-query") || strings.Contains(string(history), "/inference") {
		t.Fatalf("history = %s", history)
	}

	// Turning off, removing the key and resetting all apply at once.
	if code, raw := p.do(http.MethodPatch, "/api/admin/voice", map[string]any{"transcribe_url": ""}, &view); code != 200 || view.Status.Enabled {
		t.Fatalf("turn off = %d %s", code, raw)
	}
	if code, raw := p.do(http.MethodDelete, "/api/admin/voice/key", nil, &view); code != 200 || view.Key.Set {
		t.Fatalf("DELETE key = %d %s", code, raw)
	}
	if code, raw := p.do(http.MethodPost, "/api/settings/reset", map[string]any{"keys": []string{"voice"}}, nil); code != 200 {
		t.Fatalf("reset = %d %s", code, raw)
	}
	if p.do(http.MethodGet, "/api/admin/voice", nil, &view); view.Endpoint.Source != "file" || view.Status.Enabled {
		t.Fatalf("after reset = %+v", view)
	}
}

// TestVoiceKeyFileStillWorks: a config.toml with api_key_file keeps sending
// it while Settings holds no key for the endpoint, and a sealed key for the
// endpoint takes its place.
func TestVoiceKeyFileStillWorks(t *testing.T) {
	engine := newFakeEngine(t, "")
	path := filepath.Join(t.TempDir(), "voice.key")
	if err := os.WriteFile(path, []byte("file-key-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, _, _ := newPhase4Server(t, Options{}, func(c *config.Config) {
		c.Voice = config.VoiceConfig{TranscribeURL: engine.URL, APIKeyFile: path}
	})
	p := newPerson(t, srv.URL)
	var view orchestrator.VoiceSettings
	code, raw := p.do(http.MethodGet, "/api/admin/voice", nil, &view)
	if code != 200 || !view.Key.File || view.Key.Sends != orchestrator.VoiceKeyFile || strings.Contains(string(raw), path) {
		t.Fatalf("GET = %d %s", code, raw)
	}
	var res orchestrator.VoiceTest
	if p.do(http.MethodPost, "/api/admin/voice/test", map[string]any{}, fresh(&res)); !res.OK || engine.lastAuth() != "file-key-123" {
		t.Fatalf("test = %+v, auth %q", res, engine.lastAuth())
	}
	if code, raw := p.do(http.MethodPut, "/api/admin/voice/key", map[string]any{"key": "sealed-key-456"}, &view); code != 200 || view.Key.Sends != orchestrator.VoiceKeySealed {
		t.Fatalf("PUT key = %d %s", code, raw)
	}
	if p.do(http.MethodPost, "/api/admin/voice/test", map[string]any{}, fresh(&res)); !res.OK || engine.lastAuth() != "sealed-key-456" {
		t.Fatalf("test = %+v, auth %q", res, engine.lastAuth())
	}

	// A key file that cannot be read is reported, and nothing is sent.
	if code, raw := p.do(http.MethodDelete, "/api/admin/voice/key", nil, nil); code != 200 {
		t.Fatalf("DELETE key = %d %s", code, raw)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	before := engine.calls()
	if p.do(http.MethodPost, "/api/admin/voice/test", map[string]any{}, fresh(&res)); res.OK || res.Sent || !strings.Contains(res.Error, "api_key_file") || engine.calls() != before {
		t.Fatalf("missing key file = %+v (calls %d→%d)", res, before, engine.calls())
	}
}

// TestVoiceTestOfflineHosted: offline mode refuses a test of an endpoint on
// another machine, as it refuses a recording.
func TestVoiceTestOfflineHosted(t *testing.T) {
	srv, _, _ := newPhase4Server(t, Options{}, func(c *config.Config) {
		c.Voice = config.VoiceConfig{TranscribeURL: "https://speech.example.test/v1/audio/transcriptions"}
		c.Network.Offline = true
	})
	p := newPerson(t, srv.URL)
	if code, raw := p.do(http.MethodPost, "/api/admin/voice/test", map[string]any{}, nil); code != http.StatusConflict || !strings.Contains(string(raw), "network_offline") {
		t.Fatalf("offline hosted test = %d %s", code, raw)
	}
}
