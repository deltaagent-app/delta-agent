package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/transcript"
)

// startPingHost is a terminal host that only answers ping, reporting build.
// The returned stop takes it away as `host stop` does.
func startPingHost(t *testing.T, socket string, build buildid.Info) (stop func()) {
	t.Helper()
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen %s: %v", socket, err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				var req struct {
					ID string `json:"id"`
				}
				if err != nil || json.Unmarshal(line, &req) != nil {
					return
				}
				_ = json.NewEncoder(conn).Encode(map[string]any{"id": req.ID, "result": map[string]any{
					"type": "pong", "version": "test", "protocol": 22,
					"capabilities": map[string]any{buildid.CapabilityKey: build},
				}})
			}()
		}
	}()
	stop = func() {
		_ = ln.Close()
		_ = os.Remove(socket)
	}
	t.Cleanup(stop)
	return stop
}

// A saved report about a terminal host that has since been replaced is run
// again on its own, so Health and the rail drop the old host's warning.
func TestHealthChecksFollowAReplacedHost(t *testing.T) {
	// Unix socket paths are short; t.TempDir() can exceed the limit.
	dir, err := os.MkdirTemp("", "hh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "host.sock")

	server := buildid.Info{Version: "test", ID: "bbbbbbbbbbbbbbbb", Started: time.Now().UTC()}
	stale := buildid.Info{ID: "aaaaaaaaaaaaaaaa", Started: server.Started.Add(-time.Hour)}
	stopStale := startPingHost(t, socket, stale)

	client, err := herdr.New(herdr.Config{Session: "host", Socket: socket, Protocol: 22})
	if err != nil {
		t.Fatalf("herdr.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	cfg := config.Defaults()
	cfg.Runtime.Backend = config.BackendDirect
	cfg.Runtime.HostSocket = socket
	orch := orchestrator.New(orchestrator.Deps{
		Config: cfg, Store: newTestStore(t), Bus: events.New(), Herdr: client, Build: server,
		Transcript: transcript.NewRegistry(transcript.Deps{}),
	})
	t.Cleanup(orch.Close)

	// The stand-in for doctor's runtime.host_build.
	var runs atomic.Int32
	checks := func(ctx context.Context, _ health.Options, rep health.Reporter) {
		runs.Add(1)
		c := health.Check{ID: "runtime.host_build", Group: health.GroupRuntime, Status: health.Warn, Title: "Terminal host build"}
		if h := orch.Health(ctx); h.Host != nil && h.Host.Status == string(buildid.Current) {
			c.Status = health.OK
		}
		rep.Check(c)
	}
	s := NewWithOptions(orch, nil, "test", Options{UI: testUI, Checks: checks})
	const poll = 10 * time.Millisecond
	s.health.hostPoll = poll
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	hostCheck := func() health.Status {
		t.Helper()
		rep := getHealthReport(t, srv.URL+"/api/health/checks", nil)
		for _, c := range rep.Checks {
			if c.ID == "runtime.host_build" {
				return c.Status
			}
		}
		t.Fatalf("no host build check in %+v", rep.Checks)
		return ""
	}
	warnings := func() int {
		t.Helper()
		code, _, raw := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/dashboard", nil, nil)
		var dash model.Dashboard
		if code != http.StatusOK || json.Unmarshal(raw, &dash) != nil || dash.Health == nil {
			t.Fatalf("dashboard = %d %s", code, raw)
		}
		return dash.Health.Warn
	}

	if got := hostCheck(); got != health.Warn || warnings() != 1 {
		t.Fatalf("with a stale host: check %s, %d warnings", got, warnings())
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartHealthChecks(ctx)

	// The same host, and then none: nothing new to look at.
	time.Sleep(10 * poll)
	stopStale()
	time.Sleep(10 * poll)
	if n := runs.Load(); n != 1 {
		t.Fatalf("runs = %d before another host answered, want 1", n)
	}

	startPingHost(t, socket, buildid.Info{ID: server.ID, Started: time.Now().UTC()})
	deadline := time.Now().Add(5 * time.Second)
	for warnings() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the dashboard still warns after the host was replaced (%d runs)", runs.Load())
		}
		time.Sleep(poll)
	}
	if got := hostCheck(); got != health.OK {
		t.Fatalf("host check after the replacement = %s", got)
	}
	time.Sleep(10 * poll)
	if n := runs.Load(); n != 2 {
		t.Fatalf("runs = %d, want one more for the new host", n)
	}
}
