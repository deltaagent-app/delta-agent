package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/transcript"
)

// streamShutdownBound is how long Shutdown may take with a stream open. It
// only has to tell "returns at once" from "waits for the client to leave",
// so it stays far below orchestrator.ShutdownGrace and well above the
// millisecond the fixed path takes.
const streamShutdownBound = 5 * time.Second

// shutdownTestServer wires the API the way runServe does: CloseStreams is
// registered with the http.Server's shutdown hooks.
func shutdownTestServer(t *testing.T) (*httptest.Server, *Server, *orchestrator.Orchestrator) {
	t.Helper()
	cfg := config.Defaults()
	orch := orchestrator.New(orchestrator.Deps{
		Config:     cfg,
		Store:      newTestStore(t),
		Bus:        events.New(),
		Transcript: transcript.NewRegistry(transcript.Deps{}),
	})
	t.Cleanup(orch.Close)
	apiSrv := NewWithOptions(orch, nil, "test", Options{UI: testUI})
	ts := httptest.NewUnstartedServer(apiSrv.Handler())
	ts.Config.RegisterOnShutdown(apiSrv.CloseStreams)
	ts.Start()
	t.Cleanup(ts.Close)
	return ts, apiSrv, orch
}

// An open event stream must not hold graceful shutdown: http.Server.Shutdown
// never cancels request contexts, so before CloseStreams one browser tab kept
// `delta-agent serve` alive for the whole ShutdownGrace.
func TestShutdownReturnsPromptlyWithOpenStream(t *testing.T) {
	ts, _, orch := shutdownTestServer(t)
	br := openSSE(t, ts, "", "")
	if f := readSSEFrame(t, br); f.event != EventReady {
		t.Fatalf("first frame = %+v, want ready", f)
	}
	waitForSubscriber(t, orch)

	ctx, cancel := context.WithTimeout(context.Background(), streamShutdownBound)
	defer cancel()
	start := time.Now()
	if err := ts.Config.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown with an open stream: %v after %s", err, time.Since(start).Round(time.Millisecond))
	}

	// The client sees the stream end, which is what makes EventSource
	// reconnect, and the handler has let go of its bus subscription.
	if _, err := io.ReadAll(br); err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("read after shutdown: %v", err)
	}
	if n := orch.Bus().Subscribers(); n != 0 {
		t.Fatalf("bus subscribers after shutdown = %d, want 0", n)
	}
}

// A stream request that arrives on a kept-alive connection after shutdown
// began is refused instead of opening a stream that would hold it again.
func TestStreamRefusedAfterCloseStreams(t *testing.T) {
	_, apiSrv, orch := shutdownTestServer(t)
	apiSrv.CloseStreams()
	apiSrv.CloseStreams() // idempotent

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/events/stream", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		apiSrv.handleStream(rec, req)
	}()
	select {
	case <-done:
	case <-time.After(streamShutdownBound):
		t.Fatal("stream opened after CloseStreams did not return")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if n := orch.Bus().Subscribers(); n != 0 {
		t.Fatalf("bus subscribers = %d, want 0", n)
	}
}
