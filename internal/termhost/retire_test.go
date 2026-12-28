//go:build linux || darwin

package termhost

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/herdr"
)

// A host reports its build in its ping and retires only while it runs no
// workspace; once retired it stops serving and removes its socket.
func TestHostRetiresOnlyWhenIdle(t *testing.T) {
	th := startTestHost(t)
	c := th.client
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pong, err := c.Ping(ctx)
	if err != nil {
		t.Fatal(err)
	}
	build, reported := buildid.FromCapabilities(pong.Version, pong.Capabilities)
	if !reported || build.Started.IsZero() || build.Version != "test" {
		t.Fatalf("ping build = %+v (reported %v), want the host's start time and version", build, reported)
	}

	ws, _, err := c.WorkspaceCreate(ctx, herdr.WorkspaceCreateParams{Cwd: th.dir, Label: "busy"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RetireHost(ctx); !herdr.IsCode(err, "busy") {
		t.Fatalf("RetireHost with a workspace = %v, want busy", err)
	}
	if _, err := c.Ping(ctx); err != nil {
		t.Fatalf("a refused retire stopped the host: %v", err)
	}
	if err := c.WorkspaceClose(ctx, ws.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	if err := c.RetireHost(ctx); err != nil {
		t.Fatalf("RetireHost on an idle host = %v", err)
	}
	select {
	case <-th.stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the retired host kept serving")
	}
	if _, err := os.Stat(th.socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket after retire: %v, want it removed", err)
	}
	if pid := PID(th.socket); pid != 0 {
		t.Fatalf("PID after retire = %d, want the lock released", pid)
	}
}

// Once retired, a host creates no workspace, even one whose request was
// already on its way.
func TestRetiredHostRefusesWorkspaces(t *testing.T) {
	h := New(Options{Shell: "/bin/sh", Env: []string{"PATH=/usr/bin:/bin"}})
	defer h.Close()
	h.mu.Lock()
	h.creating = 1
	h.mu.Unlock()
	if _, err := h.retire(); err == nil {
		t.Fatal("retire while a workspace is being created succeeded")
	}
	h.mu.Lock()
	h.creating = 0
	h.mu.Unlock()
	if _, err := h.retire(); err != nil {
		t.Fatalf("retire on an idle host: %v", err)
	}
	_, err := h.workspaceCreate([]byte(`{"cwd":"/"}`))
	var ae *apiError
	if !errors.As(err, &ae) || ae.Code != "shutting_down" {
		t.Fatalf("workspace.create after retire = %v, want shutting_down", err)
	}
}
