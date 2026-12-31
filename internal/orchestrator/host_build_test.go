package orchestrator

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/herdr"
)

// fakeBuildHost answers the few requests the stale-host check makes: ping
// with a build, workspace.list and host.retire. A successful retire stops it
// and removes its socket, as a retired terminal host does.
type fakeBuildHost struct {
	t  *testing.T
	ln net.Listener

	mu         sync.Mutex
	version    string
	protocol   int           // 0: the host's, 22
	build      *buildid.Info // nil: a host from before builds were reported
	workspaces int
	retires    int
}

func startFakeBuildHost(t *testing.T, socket, version string, build *buildid.Info) *fakeBuildHost {
	t.Helper()
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen %s: %v", socket, err)
	}
	f := &fakeBuildHost{t: t, ln: ln, version: version, build: build}
	go f.accept()
	t.Cleanup(func() { _ = ln.Close() })
	return f
}

func (f *fakeBuildHost) accept() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.serve(conn)
	}
}

func (f *fakeBuildHost) serve(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return
	}
	var req struct {
		ID     string `json:"id"`
		Method string `json:"method"`
	}
	if json.Unmarshal(line, &req) != nil {
		return
	}
	frame := map[string]any{"id": req.ID}
	retired := false
	f.mu.Lock()
	switch req.Method {
	case "ping":
		caps := map[string]any{"host": "platform"}
		if f.build != nil {
			caps[buildid.CapabilityKey] = *f.build
		}
		protocol := f.protocol
		if protocol == 0 {
			protocol = 22
		}
		frame["result"] = map[string]any{"type": "pong", "version": f.version, "protocol": protocol, "capabilities": caps}
	case "workspace.list":
		wss := make([]map[string]any, f.workspaces)
		for i := range wss {
			wss[i] = map[string]any{"workspace_id": "w1", "label": "task"}
		}
		frame["result"] = map[string]any{"type": "workspace_list", "workspaces": wss}
	case "host.retire":
		f.retires++
		if f.workspaces > 0 {
			frame["error"] = map[string]any{"code": "busy", "message": "the host runs a workspace"}
		} else {
			frame["result"] = map[string]any{"type": "ok"}
			retired = true
		}
	default:
		frame["error"] = map[string]any{"code": "unknown_method", "message": req.Method}
	}
	f.mu.Unlock()
	_ = json.NewEncoder(conn).Encode(frame)
	if retired {
		// This removes the socket too. Removing it once more could hit the
		// new host's, which may listen on the same path by now.
		_ = f.ln.Close()
	}
}

func (f *fakeBuildHost) retireCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.retires
}

// newHostBuildOrchestrator runs the direct backend against socket, with the
// server's own build started now and built on 7 Dec.
func newHostBuildOrchestrator(t *testing.T, socket string) *Orchestrator {
	t.Helper()
	o, _ := newTestOrchestrator(t)
	cfg := *o.conf()
	cfg.Runtime.Backend = config.BackendDirect
	cfg.Runtime.HostSocket = socket
	o.cfg.Store(&cfg)
	o.build = buildid.Info{
		Version: "30c0d02", ID: "bbbbbbbbbbbbbbbb",
		Built:   time.Date(2026, 12, 7, 18, 33, 0, 0, time.UTC),
		Started: time.Now().UTC(),
	}
	client, err := herdr.New(herdr.Config{Session: "host", Socket: socket, Protocol: 22})
	if err != nil {
		t.Fatalf("herdr.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	o.h.Store(client)
	return o
}

// The build of the host on 7 Dec: started on 6 Dec from an older binary.
func olderHostBuild() *buildid.Info {
	return &buildid.Info{
		ID:      "aaaaaaaaaaaaaaaa",
		Built:   time.Date(2026, 12, 6, 11, 21, 0, 0, time.UTC),
		Started: time.Date(2026, 12, 6, 12, 24, 12, 0, time.UTC),
	}
}

func hostSocket(t *testing.T) string {
	t.Helper()
	// Unix socket paths are short; t.TempDir() can exceed the limit.
	dir, err := os.MkdirTemp("", "hb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "host.sock")
}

func TestHealthComparesTheHostBuild(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		version string
		build   *buildid.Info
		want    string
	}{
		{"older build", "069c8d4", olderHostBuild(), "older"},
		{"host from before builds were reported", "069c8d4", nil, "older"},
		{"the server's build", "30c0d02", &buildid.Info{ID: "bbbbbbbbbbbbbbbb", Started: time.Now().UTC()}, "current"},
		{"newer build", "9f00000", &buildid.Info{ID: "cccccccccccccccc", Built: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), Started: time.Now().UTC()}, "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := hostSocket(t)
			startFakeBuildHost(t, socket, tc.version, tc.build)
			o := newHostBuildOrchestrator(t, socket)
			h := o.Health(ctx)
			if !h.OK || h.Host == nil {
				t.Fatalf("Health = %+v, want an answering host with a build comparison", h)
			}
			if h.Host.Status != tc.want || h.Host.ServerVersion != "30c0d02" || h.Host.ServerBuild != "bbbbbbbbbbbbbbbb" {
				t.Fatalf("Host = %+v, want status %q against server 30c0d02", h.Host, tc.want)
			}
			if (tc.build == nil) != (h.Host.Started == nil) {
				t.Fatalf("Host.Started = %v with build %v", h.Host.Started, tc.build)
			}
		})
	}

	t.Run("herdr backend", func(t *testing.T) {
		socket := hostSocket(t)
		startFakeBuildHost(t, socket, "0.9.0", nil)
		o := newHostBuildOrchestrator(t, socket)
		cfg := *o.conf()
		cfg.Runtime.Backend = config.BackendHerdr
		o.cfg.Store(&cfg)
		if h := o.Health(ctx); h.Host != nil {
			t.Fatalf("herdr Health.Host = %+v, want none: herdr is not Delta Agent's build", h.Host)
		}
	})
}

func TestStaleHostIsReplacedOnlyWhenIdle(t *testing.T) {
	ctx := context.Background()

	t.Run("busy host stays", func(t *testing.T) {
		socket := hostSocket(t)
		f := startFakeBuildHost(t, socket, "069c8d4", olderHostBuild())
		f.workspaces = 1
		o := newHostBuildOrchestrator(t, socket)
		o.ensureHost = func(context.Context, config.Config) error { t.Fatal("started a host"); return nil }
		o.replaceStaleHost(ctx)
		if n := f.retireCount(); n != 0 {
			t.Fatalf("retire requests = %d, want none while a workspace runs", n)
		}
	})

	t.Run("host from before build reporting stays", func(t *testing.T) {
		socket := hostSocket(t)
		f := startFakeBuildHost(t, socket, "069c8d4", nil)
		o := newHostBuildOrchestrator(t, socket)
		o.replaceStaleHost(ctx)
		if n := f.retireCount(); n != 0 {
			t.Fatalf("retire requests = %d, want none: such a host does not know the request", n)
		}
	})

	t.Run("host started after the server stays", func(t *testing.T) {
		socket := hostSocket(t)
		build := olderHostBuild()
		build.Started = time.Now().UTC().Add(time.Minute)
		f := startFakeBuildHost(t, socket, "069c8d4", build)
		o := newHostBuildOrchestrator(t, socket)
		o.replaceStaleHost(ctx)
		if n := f.retireCount(); n != 0 {
			t.Fatalf("retire requests = %d, want none for a host this server started", n)
		}
	})

	t.Run("live task holds the host", func(t *testing.T) {
		socket := hostSocket(t)
		f := startFakeBuildHost(t, socket, "069c8d4", olderHostBuild())
		o := newHostBuildOrchestrator(t, socket)
		o.mu.Lock()
		o.starting["tsk_x"] = &startAttempt{}
		o.mu.Unlock()
		defer func() {
			o.mu.Lock()
			delete(o.starting, "tsk_x")
			o.mu.Unlock()
		}()
		o.replaceStaleHost(ctx)
		if n := f.retireCount(); n != 0 {
			t.Fatalf("retire requests = %d, want none while a task starts", n)
		}
	})

	t.Run("idle older host is replaced", func(t *testing.T) {
		socket := hostSocket(t)
		old := startFakeBuildHost(t, socket, "069c8d4", olderHostBuild())
		o := newHostBuildOrchestrator(t, socket)
		var started int
		var startsHeld bool
		o.ensureHost = func(_ context.Context, cfg config.Config) error {
			started++
			startsHeld = o.runtimeChanging()
			if cfg.Runtime.HostSocket != socket {
				t.Errorf("ensureHost socket = %s, want %s", cfg.Runtime.HostSocket, socket)
			}
			startFakeBuildHost(t, socket, "30c0d02", &buildid.Info{ID: o.build.ID, Started: time.Now().UTC()})
			return nil
		}
		o.replaceStaleHost(ctx)
		if n := old.retireCount(); n != 1 {
			t.Fatalf("retire requests = %d, want 1", n)
		}
		if started != 1 || !startsHeld {
			t.Fatalf("new hosts started = %d (starts held: %v), want 1 while starts are held", started, startsHeld)
		}
		if o.runtimeChanging() {
			t.Fatal("starts are still held after the replacement")
		}
		h := o.Health(ctx)
		if h.Host == nil || h.Host.Status != string(buildid.Current) {
			t.Fatalf("Health after the replacement = %+v, want the server's build", h.Host)
		}
		// The new host runs the server's build: nothing more to replace.
		o.replaceStaleHost(ctx)
		if started != 1 {
			t.Fatalf("new hosts started = %d, want still 1", started)
		}
	})
}
