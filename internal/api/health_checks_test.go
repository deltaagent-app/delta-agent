package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/transcript"
)

// stubChecks is a check sequence that counts its runs and records their
// options.
type stubChecks struct {
	runs atomic.Int32
	mu   sync.Mutex
	opts []health.Options
}

func (s *stubChecks) run(_ context.Context, opts health.Options, rep health.Reporter) {
	n := s.runs.Add(1)
	s.mu.Lock()
	s.opts = append(s.opts, opts)
	s.mu.Unlock()
	rep.Fact(health.Fact{Label: "version", Value: "test"})
	rep.Check(health.Check{ID: "runtime.ping", Group: health.GroupRuntime, Status: health.OK, Title: "herdr", Summary: "herdr 0.9.1"})
	rep.Check(health.Check{
		ID: "agent.codex.installed", Group: health.GroupAgents, Status: health.Warn, Title: "Codex",
		Summary: fmt.Sprintf("agent codex not found in PATH (run %d)", n),
		Fix:     &health.Fix{Text: "Install Codex", Command: "npm install -g @openai/codex"},
	})
	rep.Log(health.LogFile{Label: "Server log", Path: "/tmp/server.log"})
}

func (s *stubChecks) last() health.Options {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opts[len(s.opts)-1]
}

func getHealthReport(t *testing.T, url string, headers map[string]string) healthReport {
	t.Helper()
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodGet, url, nil, headers)
	if code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", url, code, raw)
	}
	var rep healthReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return rep
}

func TestHealthChecksRunCacheAndSummary(t *testing.T) {
	stub := &stubChecks{}
	srv, orch, _ := newPhase4Server(t, Options{Checks: stub.run}, nil)
	sub, unsubscribe := orch.Bus().Subscribe()
	defer unsubscribe()

	// The dashboard carries no summary before any run.
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/dashboard", nil, nil)
	var dash model.Dashboard
	if code != http.StatusOK || json.Unmarshal(raw, &dash) != nil || dash.Health != nil {
		t.Fatalf("dashboard before a run = %d %s", code, raw)
	}

	rep := getHealthReport(t, srv.URL+"/api/health/checks", nil)
	if !rep.Available || stub.runs.Load() != 1 || !rep.Full || rep.Deep {
		t.Fatalf("first read: available %v, runs %d, full %v, deep %v", rep.Available, stub.runs.Load(), rep.Full, rep.Deep)
	}
	if rep.Summary.Warn != 1 || rep.Summary.OK != 1 || rep.Summary.Status != health.Warn || !rep.Summary.Ready {
		t.Fatalf("summary = %+v", rep.Summary)
	}
	if len(rep.Checks) != 2 || rep.Checks[1].Fix == nil || rep.Checks[1].Fix.Command == "" {
		t.Fatalf("checks = %+v", rep.Checks)
	}
	if len(rep.Logs) != 1 || rep.Logs[0].Path != "/tmp/server.log" {
		t.Fatalf("logs = %+v", rep.Logs)
	}
	hasUptime := false
	for _, f := range rep.Facts {
		hasUptime = hasUptime || f.Label == "uptime"
	}
	if !hasUptime {
		t.Fatalf("facts lack the server's uptime: %+v", rep.Facts)
	}

	// A plain read serves the last report; fresh runs again.
	getHealthReport(t, srv.URL+"/api/health/checks", nil)
	if n := stub.runs.Load(); n != 1 {
		t.Fatalf("a plain read ran the checks again (%d runs)", n)
	}
	rep = getHealthReport(t, srv.URL+"/api/health/checks?fresh=1", nil)
	if n := stub.runs.Load(); n != 2 || !strings.Contains(rep.Checks[1].Summary, "run 2") {
		t.Fatalf("fresh read: %d runs, %q", n, rep.Checks[1].Summary)
	}

	// Every run, the page's own included, tells the rail to refetch.
	published := 0
	deadline := time.After(5 * time.Second)
	for published < 2 {
		select {
		case ev := <-sub:
			if ev.Type == events.HealthUpdated {
				published++
			}
		case <-deadline:
			t.Fatalf("%d health.updated events for 2 runs", published)
		}
	}

	code, _, raw = doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/dashboard", nil, nil)
	dash = model.Dashboard{}
	if code != http.StatusOK || json.Unmarshal(raw, &dash) != nil || dash.Health == nil ||
		dash.Health.Status != "warn" || dash.Health.Warn != 1 || dash.Health.Fail != 0 || dash.Health.CheckedAt.IsZero() {
		t.Fatalf("dashboard after a run = %d %s", code, raw)
	}
}

func TestHealthChecksDeepIsTheHumans(t *testing.T) {
	stub := &stubChecks{}
	srv, _, _ := newPhase4Server(t, Options{Checks: stub.run}, nil)

	if rep := getHealthReport(t, srv.URL+"/api/health/checks?deep=1", nil); !rep.Deep || !stub.last().Deep {
		t.Fatalf("the human's deep run: report deep %v, run %+v", rep.Deep, stub.last())
	}
	// An agent's token (auth is off, so any run token marks an agent) gets
	// the checks, never the probes that start containers.
	if rep := getHealthReport(t, srv.URL+"/api/health/checks?deep=1&fresh=1", bearer("plt_run_agent")); rep.Deep || stub.last().Deep {
		t.Fatalf("an agent's deep run: report deep %v, run %+v", rep.Deep, stub.last())
	}
}

func TestHealthChecksUnavailableWithoutRunner(t *testing.T) {
	srv, _, _ := newPhase4Server(t, Options{}, nil)
	rep := getHealthReport(t, srv.URL+"/api/health/checks", nil)
	if rep.Available || rep.Checks == nil || rep.Logs == nil {
		t.Fatalf("report without a runner = %+v", rep)
	}
}

func TestHealthFix(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.Chmod(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	loose := filepath.Join(dataDir, "delta-agent.db")
	if err := os.WriteFile(loose, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, _, _ := newPhase4Server(t, Options{}, func(cfg *config.Config) { cfg.Storage.DataDir = dataDir })

	// An agent never performs a fix.
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/health/fix",
		map[string]string{"action": "state.secure"}, bearer("plt_run_agent"))
	if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("agent fix = %d %s", code, raw)
	}

	code, _, raw = doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/health/fix",
		map[string]string{"action": "state.secure"}, nil)
	if code != http.StatusOK {
		t.Fatalf("state.secure = %d %s", code, raw)
	}
	// The panel words what the fix says from its catalogue.
	var done struct {
		Message    string    `json:"message"`
		MessageMsg *i18n.Msg `json:"message_msg"`
	}
	if err := json.Unmarshal(raw, &done); err != nil || done.Message == "" || i18n.Render(done.MessageMsg) != done.Message {
		t.Fatalf("state.secure answer = %s (%v)", raw, err)
	}
	// A directory keeps its group execute bit: the ACL mask of an agent
	// user's traverse grant (config.SecureStateDir).
	for path, want := range map[string]fs.FileMode{dataDir: 0o710, loose: 0o600} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s mode = %v (%v), want %04o", path, info.Mode().Perm(), err, want)
		}
	}

	code, _, raw = doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/health/fix",
		map[string]string{"action": "container.home.secure"}, nil)
	if code != http.StatusBadRequest || decodeErr(t, raw).Error.Code != "invalid_input" {
		t.Fatalf("container fix with containers off = %d %s", code, raw)
	}
	code, _, raw = doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/health/fix",
		map[string]string{"action": "rm -rf"}, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("unknown fix = %d %s", code, raw)
	}
}

// The one-click way out of a herdr that cannot be used is the live switch
// Settings makes.
func TestHealthFixUsesTheTerminalHost(t *testing.T) {
	installAPIFakeAgent(t, "claude")
	var asked []string
	orch := orchestrator.New(orchestrator.Deps{
		Config: config.Defaults(), Store: newTestStore(t), Bus: events.New(),
		Transcript: transcript.NewRegistry(transcript.Deps{}),
		RuntimeClient: func(cfg config.Config) (*herdr.Client, error) {
			asked = append(asked, cfg.Runtime.Backend)
			return herdr.NewReconnecting(herdr.Config{Socket: filepath.Join(t.TempDir(), "absent.sock")})
		},
	})
	t.Cleanup(orch.Close)
	srv := httptest.NewServer(NewWithOptions(orch, nil, "test", Options{UI: testUI}).Handler())
	t.Cleanup(srv.Close)
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/health/fix",
		map[string]string{"action": health.ActionUseHost}, nil)
	if code != http.StatusOK || !strings.Contains(string(raw), "built-in terminal host") {
		t.Fatalf("use the host = %d %s", code, raw)
	}
	if got := orch.Config().Runtime.Backend; got != config.BackendDirect || len(asked) != 1 || asked[0] != config.BackendDirect {
		t.Fatalf("backend = %q, clients built for %v", got, asked)
	}
}

func TestHealthDiagnostics(t *testing.T) {
	stub := &stubChecks{}
	srv, _, _ := newPhase4Server(t, Options{Checks: stub.run}, nil)
	code, header, raw := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/health/diagnostics", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("diagnostics = %d %s", code, raw)
	}
	if !strings.HasPrefix(header.Get("Content-Type"), "text/plain") ||
		!strings.Contains(header.Get("Content-Disposition"), `attachment; filename="delta-agent-diagnostics-`) {
		t.Fatalf("headers = %v", header)
	}
	body := string(raw)
	for _, want := range []string{
		"Delta Agent diagnostics", "server       test on",
		"OK    herdr 0.9.1", "WARN  agent codex not found in PATH",
		"fix: Install Codex: npm install -g @openai/codex", "\nReady: a task can run.\n",
		"server log   /tmp/server.log", "no token, prompt, secret or log line",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("diagnostics lack %q:\n%s", want, body)
		}
	}
}

func TestErrorHint(t *testing.T) {
	notFound := fmt.Errorf("herdr: find binary %q: %w", "herdr", &os.PathError{Op: "exec", Path: "herdr", Err: errors.New("executable file not found in $PATH")})
	cases := []struct {
		name, code string
		err        error
		want       string
		wantCode   string
	}{
		{"herdr missing", "internal_error", notFound, "herdr is not installed", "server.hint.herdrMissing"},
		{"socket refused", "herdr_unavailable", fmt.Errorf("herdr: dial: %w", syscall.ECONNREFUSED), "cannot reach its runtime", "server.hint.runtimeUnreachable"},
		{"closed client", "herdr_unavailable", herdr.ErrClosed, "cannot reach its runtime", "server.hint.runtimeUnreachable"},
		{"disk full", "internal_error", fmt.Errorf("write: %w", syscall.ENOSPC), "disk is full", "server.hint.diskFull"},
		{"unknown internal", "internal_error", errors.New("boom"), "unexpected error", "server.hint.unexpected"},
		{"a human message keeps no hint", "invalid_input", errors.New("title is required"), "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, msg := errorHint(tc.code, tc.err)
			if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
				t.Fatalf("errorHint(%s, %v) = %q, want %q", tc.code, tc.err, got, tc.want)
			}
			code := ""
			if msg != nil {
				code = msg.Code
			}
			if code != tc.wantCode {
				t.Fatalf("errorHint(%s, %v) code = %q, want %q", tc.code, tc.err, code, tc.wantCode)
			}
		})
	}
}
