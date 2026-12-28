//go:build integration

package herdr

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestIntegrationPing talks to a real Herdr session if one is present. It never
// starts or stops a server.
//
// Run with:
//
//	go test -tags=integration ./internal/herdr/ -run Integration -v
//
// Set HERDR_INTEGRATION_SESSION to target a named session; the default session
// is used otherwise.
func TestIntegrationPing(t *testing.T) {
	session := os.Getenv("HERDR_INTEGRATION_SESSION")
	if session == "" {
		session = "default"
	}
	socket, err := SocketPath(session)
	if err != nil {
		t.Fatalf("SocketPath: %v", err)
	}
	if _, err := os.Stat(socket); err != nil {
		t.Skipf("no live Herdr session %q at %s: %v", session, socket, err)
	}

	c, err := New(Config{Session: session, Socket: socket, AutoStart: false})
	if err != nil {
		t.Skipf("connect to live Herdr session %q: %v", session, err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pong, err := c.Ping(ctx)
	if err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if pong.Protocol == 0 || pong.Version == "" {
		t.Fatalf("unexpected pong: %+v", pong)
	}
	t.Logf("herdr %s protocol %d, capabilities=%v", pong.Version, pong.Protocol, pong.Capabilities)
}
