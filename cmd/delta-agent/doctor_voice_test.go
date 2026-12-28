package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
)

// TestCheckVoice: doctor reports a dictation endpoint that answers, refuses
// or cannot be reached, never its path or query, and leaves one on another
// machine alone in offline mode.
func TestCheckVoice(t *testing.T) {
	var refuse atomic.Bool
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuse.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"Invalid API key"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"text":"[BLANK_AUDIO]"}`)
	}))
	defer engine.Close()
	host := strings.TrimPrefix(engine.URL, "http://")

	run := func(voice config.VoiceConfig, offline bool) []health.Check {
		t.Helper()
		cfg := config.Defaults()
		cfg.Server.DB = filepath.Join(t.TempDir(), "missing.db")
		cfg.Voice = voice
		cfg.Network.Offline = offline
		var c health.Collector
		checkVoice(t.Context(), checkEnv{cfg: cfg}, &c)
		return c.Report(time.Now(), health.Options{}).Checks
	}

	if got := run(config.VoiceConfig{}, false); len(got) != 0 {
		t.Fatalf("off: %+v", got)
	}
	url := engine.URL + "/v1/audio/transcriptions?tenant=hidden"
	got := run(config.VoiceConfig{TranscribeURL: url}, false)
	if len(got) != 1 || got[0].Status != health.OK || !strings.Contains(got[0].Summary, host) {
		t.Fatalf("answers: %+v", got)
	}
	refuse.Store(true)
	got = run(config.VoiceConfig{TranscribeURL: url}, false)
	if len(got) != 1 || got[0].Status != health.Warn || !strings.Contains(got[0].Summary, "refused the test (HTTP 401)") ||
		!strings.Contains(got[0].Detail, "Invalid API key") || got[0].Fix == nil {
		t.Fatalf("refuses: %+v", got)
	}
	engine.Close()
	got = run(config.VoiceConfig{TranscribeURL: url}, false)
	if len(got) != 1 || got[0].Status != health.Warn || !strings.Contains(got[0].Summary, "cannot be reached") {
		t.Fatalf("unreachable: %+v", got)
	}
	for _, c := range got {
		if strings.Contains(c.Summary+c.Detail, "hidden") || strings.Contains(c.Summary+c.Detail, "/v1/audio") {
			t.Fatalf("shows the URL: %+v", c)
		}
	}
	got = run(config.VoiceConfig{TranscribeURL: "https://speech.example.test/v1/audio/transcriptions"}, true)
	if len(got) != 1 || got[0].Status != health.Info || !strings.Contains(got[0].Summary, "offline") {
		t.Fatalf("offline hosted: %+v", got)
	}
}
