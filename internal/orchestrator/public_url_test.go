package orchestrator

import (
	"testing"

	"deltaagent.app/delta-agent/internal/config"
)

// Links in messages use [notifications] public_url, then [server]
// public_url (the remote access switch), then the listener.
func TestPublicBaseURLFallsBackToServerPublicURL(t *testing.T) {
	o := &Orchestrator{}
	set := func(notify, server, addr string) {
		cfg := config.Config{}
		cfg.Notifications.PublicURL = notify
		cfg.Server.PublicURL = server
		cfg.Server.Addr = addr
		o.cfg.Store(&cfg)
	}
	set("", "", "0.0.0.0:8789")
	if got := o.publicBaseURL(); got != "http://127.0.0.1:8789" {
		t.Fatalf("listener fallback = %q", got)
	}
	set("", "https://p.example.com", "127.0.0.1:8789")
	if got := o.publicBaseURL(); got != "https://p.example.com" {
		t.Fatalf("server public_url = %q", got)
	}
	set("https://links.example.com", "https://p.example.com", "127.0.0.1:8789")
	if got := o.publicBaseURL(); got != "https://links.example.com" {
		t.Fatalf("notifications public_url = %q", got)
	}
}
