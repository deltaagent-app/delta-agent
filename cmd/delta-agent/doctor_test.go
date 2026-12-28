package main

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/herdr"
)

func TestWaitLifecycleEventsIgnoresOtherEvents(t *testing.T) {
	ch := make(chan herdr.Event, 4)
	ch <- herdr.Event{Event: "pane.exited"}
	ch <- herdr.Event{Event: "pane.agent_status_changed"}
	ch <- herdr.Event{Event: "pane.agent_status_changed"}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	n, err := waitLifecycleEvents(ctx, ch, time.Second)
	if err != nil {
		t.Fatalf("waitLifecycleEvents: %v", err)
	}
	if n != 2 {
		t.Fatalf("count = %d, want 2", n)
	}
}

func TestWaitLifecycleEventsFailsOnTimeout(t *testing.T) {
	ch := make(chan herdr.Event)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	start := time.Now()
	if _, err := waitLifecycleEvents(ctx, ch, 50*time.Millisecond); err == nil {
		t.Fatal("expected a timeout error when no lifecycle event arrives")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("waited %s for a 50ms timeout", elapsed)
	}
}

func TestWaitLifecycleEventsFailsOnClosedStream(t *testing.T) {
	ch := make(chan herdr.Event)
	close(ch)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if _, err := waitLifecycleEvents(ctx, ch, time.Second); err == nil {
		t.Fatal("expected an error when the event stream closes")
	}
}

func TestDrainLifecycleEvents(t *testing.T) {
	ch := make(chan herdr.Event, 3)
	ch <- herdr.Event{Event: "pane.agent_status_changed"}
	ch <- herdr.Event{Event: "pane.exited"}
	ch <- herdr.Event{Event: "pane.agent_status_changed"}
	close(ch)

	if n := drainLifecycleEvents(ch); n != 2 {
		t.Fatalf("drained %d lifecycle events, want 2", n)
	}
}

func TestCheckHostBuild(t *testing.T) {
	self := buildid.Info{Version: "30c0d02", ID: "bbbbbbbbbbbbbbbb", Built: time.Date(2026, 12, 7, 18, 33, 0, 0, time.UTC)}
	older := map[string]any{buildid.CapabilityKey: map[string]any{
		"id": "aaaaaaaaaaaaaaaa", "built": "2026-12-06T11:21:00Z", "started": "2026-12-06T12:24:12Z",
	}}
	for _, tc := range []struct {
		name string
		pong herdr.Pong
		want []string
		not  []string
	}{
		{"current", herdr.Pong{Version: "30c0d02", Capabilities: map[string]any{buildid.CapabilityKey: map[string]any{"id": "bbbbbbbbbbbbbbbb"}}},
			[]string{"OK    terminal host runs this build (30c0d02)"}, []string{"WARN"}},
		{"older, replaceable", herdr.Pong{Version: "069c8d4", Capabilities: older},
			[]string{"WARN  terminal host is older than this build: it runs 069c8d4, started 6 Dec", "this binary is 30c0d02", "ends the 5 agents", "replaces it on its own"},
			nil},
		{"older, before build reporting", herdr.Pong{Version: "069c8d4", Capabilities: map[string]any{"host": "platform"}},
			[]string{"WARN  terminal host is older than this build: it runs 069c8d4, this binary", "cannot replace it on its own"},
			[]string{"started"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := health.Format(checkHostBuild(self, &tc.pong, 5))
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("output lacks %q:\n%s", w, out)
				}
			}
			for _, n := range tc.not {
				if strings.Contains(out, n) {
					t.Errorf("output has %q:\n%s", n, out)
				}
			}
		})
	}
}

type doctorFakeRuntime struct {
	client *herdr.Client

	mu           sync.Mutex
	handler      func(method string, params json.RawMessage) (any, *herdr.APIError)
	eventConns   []net.Conn
	eventWriteMu sync.Mutex
}

func newDoctorFakeRuntime(t *testing.T, handler func(method string, params json.RawMessage) (any, *herdr.APIError)) *doctorFakeRuntime {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "rt.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	rt := &doctorFakeRuntime{handler: handler}
	t.Cleanup(func() {
		_ = ln.Close()
		rt.mu.Lock()
		conns := append([]net.Conn(nil), rt.eventConns...)
		rt.mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go rt.serveConn(conn)
		}
	}()
	c, err := herdr.New(herdr.Config{Socket: sock})
	if err != nil {
		t.Fatalf("herdr.New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	rt.client = c
	return rt
}

func (rt *doctorFakeRuntime) serveConn(conn net.Conn) {
	var req struct {
		ID     string          `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		_ = conn.Close()
		return
	}
	if req.Method == "events.subscribe" {
		rt.mu.Lock()
		rt.eventConns = append(rt.eventConns, conn)
		rt.mu.Unlock()
		rt.eventWriteMu.Lock()
		_ = json.NewEncoder(conn).Encode(map[string]any{
			"id":     req.ID,
			"result": map[string]any{"type": "subscription_started"},
		})
		rt.eventWriteMu.Unlock()
		return
	}
	defer conn.Close()
	res, apiErr := rt.handler(req.Method, req.Params)
	var resp map[string]any
	if apiErr != nil {
		resp = map[string]any{
			"id":    req.ID,
			"error": map[string]string{"code": apiErr.Code, "message": apiErr.Message},
		}
	} else {
		resp = map[string]any{"id": req.ID, "result": res}
	}
	_ = json.NewEncoder(conn).Encode(resp)
}

func (rt *doctorFakeRuntime) emitStatus(paneID, wsID, status string) {
	frame := map[string]any{
		"event": "pane.agent_status_changed",
		"data": map[string]any{
			"pane_id":      paneID,
			"workspace_id": wsID,
			"agent":        "claude",
			"agent_status": status,
		},
	}
	rt.mu.Lock()
	conns := append([]net.Conn(nil), rt.eventConns...)
	rt.mu.Unlock()
	rt.eventWriteMu.Lock()
	defer rt.eventWriteMu.Unlock()
	for _, c := range conns {
		_ = json.NewEncoder(c).Encode(frame)
	}
}

func shortenDoctorTiming(t *testing.T) {
	t.Helper()
	oldTimeout, oldPoll, oldBlocked := doctorUnblockedTimeout, doctorUnblockedPoll, doctorBlockedConfirm
	oldPromptWin, oldPromptPoll := doctorPromptNotReadyWindow, doctorPromptNotReadyPoll
	doctorUnblockedTimeout = 500 * time.Millisecond
	doctorUnblockedPoll = 5 * time.Millisecond
	doctorBlockedConfirm = 40 * time.Millisecond
	doctorPromptNotReadyWindow = 200 * time.Millisecond
	doctorPromptNotReadyPoll = 5 * time.Millisecond
	t.Cleanup(func() {
		doctorUnblockedTimeout, doctorUnblockedPoll, doctorBlockedConfirm = oldTimeout, oldPoll, oldBlocked
		doctorPromptNotReadyWindow, doctorPromptNotReadyPoll = oldPromptWin, oldPromptPoll
	})
}

// Reproduces a stuck doctor --e2e: after accepting folder trust, the terminal host reports
// status "working" while uiSeen is still false and rejects agent.prompt with
// agent_not_ready ("has not drawn its input yet"). doctorE2E must wait until
// the agent reaches idle before prompting.
func TestDoctorE2EWaitsForInputAfterTrust(t *testing.T) {
	shortenDoctorTiming(t)

	var (
		mu             sync.Mutex
		status         = "blocked"
		uiSeen         = false
		trustAccepted  = false
		workingPolls   = 0
		promptCalls    = 0
		promptBeforeUI = false
		readText       = "Quick safety check:\nDo you trust this folder?\n"
		rt             *doctorFakeRuntime
	)
	rt = newDoctorFakeRuntime(t, func(method string, params json.RawMessage) (any, *herdr.APIError) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "workspace.create":
			return map[string]any{
				"type":      "workspace_created",
				"workspace": map[string]any{"workspace_id": "w1", "label": "doctor"},
				"tab":       map[string]any{"tab_id": "w1:t1"},
				"root_pane": map[string]any{"pane_id": "w1:p1"},
			}, nil
		case "workspace.close":
			return map[string]any{"type": "ok"}, nil
		case "agent.start":
			return map[string]any{
				"type":  "agent_started",
				"agent": map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": status},
			}, nil
		case "agent.send_keys":
			trustAccepted = true
			status = "working"
			uiSeen = false
			go rt.emitStatus("w1:p1", "w1", "working")
			return map[string]any{"type": "agent_keys_sent"}, nil
		case "agent.get":
			if trustAccepted && !uiSeen {
				workingPolls++
				if workingPolls >= 3 {
					status = "idle"
					uiSeen = true
					go rt.emitStatus("w1:p1", "w1", "idle")
				}
			}
			return map[string]any{
				"type":  "agent_info",
				"agent": map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": status},
			}, nil
		case "agent.read":
			return map[string]any{
				"type": "pane_read",
				"read": map[string]any{"pane_id": "w1:p1", "text": readText},
			}, nil
		case "agent.prompt":
			promptCalls++
			if !uiSeen {
				promptBeforeUI = true
				return nil, &herdr.APIError{Code: "agent_not_ready", Message: "agent has not drawn its input yet"}
			}
			readText = "OK\n"
			go rt.emitStatus("w1:p1", "w1", "idle")
			return map[string]any{
				"type":  "agent_prompted",
				"agent": map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": "idle"},
			}, nil
		default:
			return nil, &herdr.APIError{Code: "method_not_found", Message: method}
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := doctorE2E(ctx, rt.client, "claude"); err != nil {
		t.Fatalf("doctorE2E: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if promptBeforeUI {
		t.Fatal("agent.prompt was called while uiSeen was false")
	}
	if promptCalls != 1 {
		t.Fatalf("promptCalls = %d, want 1", promptCalls)
	}
}

func TestDoctorE2ETimeoutAfterTrustReportsTimeout(t *testing.T) {
	shortenDoctorTiming(t)
	doctorUnblockedTimeout = 80 * time.Millisecond

	var (
		mu     sync.Mutex
		status = "blocked"
	)
	rt := newDoctorFakeRuntime(t, func(method string, params json.RawMessage) (any, *herdr.APIError) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "workspace.create":
			return map[string]any{
				"type":      "workspace_created",
				"workspace": map[string]any{"workspace_id": "w1", "label": "doctor"},
				"tab":       map[string]any{"tab_id": "w1:t1"},
				"root_pane": map[string]any{"pane_id": "w1:p1"},
			}, nil
		case "workspace.close":
			return map[string]any{"type": "ok"}, nil
		case "agent.start":
			return map[string]any{
				"type":  "agent_started",
				"agent": map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": status},
			}, nil
		case "agent.send_keys":
			status = "working"
			return map[string]any{"type": "agent_keys_sent"}, nil
		case "agent.get":
			return map[string]any{
				"type":  "agent_info",
				"agent": map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": status},
			}, nil
		case "agent.read":
			return map[string]any{
				"type": "pane_read",
				"read": map[string]any{"pane_id": "w1:p1", "text": "Do you trust this folder?\n"},
			}, nil
		default:
			return nil, &herdr.APIError{Code: "method_not_found", Message: method}
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := doctorE2E(ctx, rt.client, "claude")
	if err == nil {
		t.Fatal("expected timeout error when agent stays working after trust")
	}
	if strings.Contains(err.Error(), "still blocked") {
		t.Fatalf("error = %q, must not blame blocked when timed out while working", err)
	}
	if !strings.Contains(err.Error(), "timed out while status was working") {
		t.Fatalf("error = %q, want timeout while working", err)
	}
}

func TestWaitUnblockedIgnoresWorkingAndResetsBlockedDebounce(t *testing.T) {
	shortenDoctorTiming(t)

	var (
		mu       sync.Mutex
		statuses = []string{"blocked", "working", "working", "blocked", "idle"}
		idx      = 0
	)
	rt := newDoctorFakeRuntime(t, func(method string, params json.RawMessage) (any, *herdr.APIError) {
		mu.Lock()
		defer mu.Unlock()
		st := statuses[idx]
		if idx < len(statuses)-1 {
			idx++
		}
		return map[string]any{
			"type":  "agent_info",
			"agent": map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": st},
		}, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got, err := waitUnblocked(ctx, rt.client, "w1:p1", 500*time.Millisecond)
	if err != nil {
		t.Fatalf("waitUnblocked: %v", err)
	}
	if got != "idle" {
		t.Fatalf("status = %q, want idle", got)
	}
}

func TestPromptWhenReady(t *testing.T) {
	shortenDoctorTiming(t)
	params := herdr.AgentPromptParams{Target: "doctor-1", Text: "OK"}

	t.Run("retries agent_not_ready", func(t *testing.T) {
		var mu sync.Mutex
		calls := 0
		rt := newDoctorFakeRuntime(t, func(method string, _ json.RawMessage) (any, *herdr.APIError) {
			mu.Lock()
			defer mu.Unlock()
			calls++
			if calls < 3 {
				return nil, &herdr.APIError{Code: "agent_not_ready", Message: "not ready"}
			}
			return map[string]any{"type": "agent_prompted"}, nil
		})
		if err := promptWhenReady(context.Background(), rt.client, params, 200*time.Millisecond); err != nil {
			t.Fatalf("promptWhenReady: %v", err)
		}
		if calls != 3 {
			t.Fatalf("calls = %d, want 3", calls)
		}
	})

	t.Run("returns other errors immediately", func(t *testing.T) {
		var mu sync.Mutex
		calls := 0
		rt := newDoctorFakeRuntime(t, func(method string, _ json.RawMessage) (any, *herdr.APIError) {
			mu.Lock()
			defer mu.Unlock()
			calls++
			return nil, &herdr.APIError{Code: "agent_blocked", Message: "blocked"}
		})
		err := promptWhenReady(context.Background(), rt.client, params, 200*time.Millisecond)
		if !herdr.IsCode(err, "agent_blocked") {
			t.Fatalf("err = %v, want agent_blocked", err)
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
	})

	t.Run("gives up after timeout", func(t *testing.T) {
		rt := newDoctorFakeRuntime(t, func(method string, _ json.RawMessage) (any, *herdr.APIError) {
			return nil, &herdr.APIError{Code: "agent_not_ready", Message: "still not ready"}
		})
		err := promptWhenReady(context.Background(), rt.client, params, 30*time.Millisecond)
		if !herdr.IsCode(err, "agent_not_ready") {
			t.Fatalf("err = %v, want agent_not_ready", err)
		}
	})
}
