package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
)

func TestNetworkFacts(t *testing.T) {
	cfg := config.Defaults()
	cfg.Server.DB = filepath.Join(t.TempDir(), "missing.db")
	cfg.Notifications.WebhookURL = "https://example.org/secret"
	read := func() string {
		var c health.Collector
		reportNetwork(t.Context(), cfg, &c)
		var text string
		for _, f := range c.Report(time.Now(), health.Options{}).Facts {
			text += f.Value
		}
		return text
	}
	if s := read(); !strings.Contains(s, "price refresh on") || !strings.Contains(s, "release check off") || strings.Contains(s, "secret") {
		t.Fatalf("online: %s", s)
	}
	cfg.Updates.Check = true
	if s := read(); !strings.Contains(s, "release check on") {
		t.Fatalf("release check on: %s", s)
	}
	cfg.Network.Offline = true
	if s := read(); !strings.Contains(s, "offline") || strings.Contains(s, "price refresh on") {
		t.Fatalf("offline: %s", s)
	}
}
