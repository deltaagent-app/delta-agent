//go:build unix

package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// The open shell call of a run's log is read here, for the server's
// auto-answer rule; a log that is not there yet says so by its code.
func TestTranscriptPending(t *testing.T) {
	r := testRunner(t)
	line := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	log := filepath.Join(t.TempDir(), "s.jsonl")
	data := line(map[string]any{"type": "user", "sessionId": "s", "message": map[string]any{"role": "user", "content": "go"}}) +
		line(map[string]any{"type": "assistant", "sessionId": "s", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_1", "name": "Bash", "input": map[string]any{"command": "make test"}},
		}}})
	if err := os.WriteFile(log, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	want, err := transcript.PendingCommands(t.Context(), transcript.AgentClaude, log, "s")
	if err != nil || len(want) != 1 {
		t.Fatalf("the fixture has no open call: %v, %v", want, err)
	}

	rec := httptest.NewRecorder()
	body, _ := json.Marshal(runnerapi.PendingRequest{What: runnerapi.PendingCommands, Kind: transcript.AgentClaude, Path: log, Session: "s"})
	r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, runnerapi.PathTranscriptPending, bytes.NewReader(body)))
	var out runnerapi.PendingResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("pending: %d %s", rec.Code, rec.Body)
	}
	if len(out.Commands) != 1 || out.Commands[0] != want[0] {
		t.Fatalf("pending = %+v, want %+v", out.Commands, want)
	}

	rec, out = httptest.NewRecorder(), runnerapi.PendingResponse{}
	body, _ = json.Marshal(runnerapi.PendingRequest{What: runnerapi.PendingOpenCalls, Kind: transcript.AgentClaude, Path: log, Session: "s"})
	r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, runnerapi.PathTranscriptPending, bytes.NewReader(body)))
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("open calls: %d %s", rec.Code, rec.Body)
	}
	if len(out.Open) != 1 || out.Open[0].ID != "toolu_1" || out.Open[0].Tool != "Bash" || out.Open[0].Question {
		t.Fatalf("open calls = %+v, want the Bash call, which is no question", out.Open)
	}

	status, code := call(t, r, runnerapi.PathTranscriptPending, runnerapi.PendingRequest{
		What: runnerapi.PendingCommands, Kind: transcript.AgentClaude, Path: filepath.Join(t.TempDir(), "none.jsonl"),
	})
	if status != http.StatusNotFound || code != runnerapi.CodeNoTranscript {
		t.Fatalf("a log not there yet: %d %q", status, code)
	}
	status, code = call(t, r, runnerapi.PathTranscriptPending, runnerapi.PendingRequest{
		What: runnerapi.PendingClaudeTools, Kind: transcript.AgentClaude, Path: log, Session: "s",
		Records: filepath.Join(t.TempDir(), "calls"),
	})
	if status != http.StatusNotFound || code != runnerapi.CodeNoToolRecords {
		t.Fatalf("no record folder: %d %q", status, code)
	}
	if status, _ := call(t, r, runnerapi.PathTranscriptPending, runnerapi.PendingRequest{What: "everything"}); status != http.StatusBadRequest {
		t.Fatalf("an unknown read: %d", status)
	}
}

// A runner's container gateway forwards Delta Agent's API to the server with
// the run's own token only.
func TestGatewayAPIAdmitsTheRunTokenOnly(t *testing.T) {
	type seen struct{ path, auth, cookie, platformToken string }
	got := make(chan seen, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got <- seen{req.URL.Path, req.Header.Get("Authorization"), req.Header.Get("Cookie"), req.Header.Get("X-Platform-Token")}
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(server.Close)
	r := testRunner(t)
	r.opts.ServerURL = server.URL + "/"
	token := "plt_run_abc"
	sum := sha256.Sum256([]byte(token))
	gw := &runnerGateway{token: hex.EncodeToString(sum[:])}
	api, err := r.gatewayAPI(gw)
	if err != nil {
		t.Fatal(err)
	}
	send := func(path string, header map[string]string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := send("/api/tasks/tsk_1", map[string]string{
		"Authorization": "Bearer " + token, "Cookie": "platform_session=x", "X-Platform-Token": "operator",
	}); code != http.StatusOK {
		t.Fatalf("the run token: %d", code)
	}
	if s := <-got; s.path != "/api/tasks/tsk_1" || s.auth != "Bearer "+token || s.cookie != "" || s.platformToken != "" {
		t.Fatalf("forwarded %+v", s)
	}
	if code := send("/api/tasks", map[string]string{"X-Platform-Token": token}); code != http.StatusOK {
		t.Fatalf("the run token in X-Platform-Token: %d", code)
	}
	if s := <-got; s.auth != "Bearer "+token || s.platformToken != "" {
		t.Fatalf("forwarded %+v", s)
	}
	for name, header := range map[string]map[string]string{
		"no token":           nil,
		"another run's":      {"Authorization": "Bearer plt_run_other"},
		"the operator token": {"Authorization": "Bearer operator-token"},
	} {
		if code := send("/api/tasks", header); code != http.StatusUnauthorized {
			t.Fatalf("%s: %d", name, code)
		}
	}
	if code := send("/", map[string]string{"Authorization": "Bearer " + token}); code != http.StatusNotFound {
		t.Fatalf("outside /api/: %d", code)
	}
	// Health needs no token and gets none.
	if code := send("/api/health", map[string]string{"Cookie": "platform_session=x"}); code != http.StatusOK {
		t.Fatalf("health: %d", code)
	}
	if s := <-got; s.auth != "" || s.cookie != "" {
		t.Fatalf("health forwarded %+v", s)
	}
	select {
	case s := <-got:
		t.Fatalf("a refused request reached the server: %+v", s)
	default:
	}
}
