package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/transcript"
)

// newContainerGateway serves ContainerHandler(taskID) of an API server with
// opts, and returns the store to file runs in.
func newContainerGateway(t *testing.T, opts Options, taskID string) (*httptest.Server, func(taskID, token string)) {
	t.Helper()
	installAPIFakeAgent(t, "claude")
	st := newTestStore(t)
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	orch := orchestrator.New(orchestrator.Deps{
		Config: cfg, Store: st, Bus: events.New(), Transcript: transcript.NewRegistry(transcript.Deps{}),
	})
	t.Cleanup(orch.Close)
	opts.UI = testUI
	api := NewWithOptions(orch, nil, "test", opts)
	srv := httptest.NewServer(api.ContainerHandler(taskID))
	t.Cleanup(srv.Close)
	repo := t.TempDir()
	return srv, func(id, token string) { liveRunWithToken(t, st, "", repo, id, token) }
}

func errCode(raw []byte) string {
	s := string(raw)
	i := strings.Index(s, `"code":"`)
	if i < 0 {
		return ""
	}
	s = s[i+len(`"code":"`):]
	return s[:strings.IndexByte(s, '"')]
}

// A container's gateway takes its own task's live run token and nothing
// else: no operator token or cookie, no other task's token, no request
// without one but /api/health, nothing outside /api/. A caller there is
// always the agent, so the human gates stay shut even when the operator's
// token rides along.
func TestContainerHandlerTakesOnlyTheTasksRunToken(t *testing.T) {
	for _, auth := range []bool{true, false} {
		opts := Options{}
		if auth {
			opts.Token = "operator-token"
		}
		srv, file := newContainerGateway(t, opts, "tsk_box")
		file("tsk_box", "plt_run_box")
		file("tsk_other", "plt_run_other")
		c := http.DefaultClient
		for _, tc := range []struct {
			name    string
			method  string
			path    string
			headers map[string]string
			code    int
			errCode string
		}{
			{"health without a token", http.MethodGet, "/api/health", nil, http.StatusOK, ""},
			{"no token", http.MethodGet, "/api/tasks/tsk_box", nil, http.StatusUnauthorized, "unauthorized"},
			{"operator token", http.MethodGet, "/api/tasks/tsk_box", bearer("operator-token"), http.StatusUnauthorized, "unauthorized"},
			{"operator cookie", http.MethodGet, "/api/tasks/tsk_box", map[string]string{"Cookie": authCookieName + "=operator-token"}, http.StatusUnauthorized, "unauthorized"},
			{"unknown run token", http.MethodGet, "/api/tasks/tsk_box", bearer("plt_run_nope"), http.StatusUnauthorized, "unauthorized"},
			{"another task's token", http.MethodGet, "/api/tasks/tsk_box", bearer("plt_run_other"), http.StatusForbidden, "task_scope"},
			{"own token", http.MethodGet, "/api/tasks/tsk_box", bearer("plt_run_box"), http.StatusOK, ""},
			{"own token in X-Platform-Token", http.MethodGet, "/api/tasks/tsk_box", map[string]string{"X-Platform-Token": "plt_run_box"}, http.StatusOK, ""},
			{"own token, a human gate", http.MethodPost, "/api/tasks/tsk_box/done", bearer("plt_run_box"), http.StatusForbidden, "human_gate"},
			{"own token beside the operator's, a human gate", http.MethodPost, "/api/tasks/tsk_box/done",
				map[string]string{"Authorization": "Bearer plt_run_box", "X-Platform-Token": "operator-token", "Cookie": authCookieName + "=operator-token"},
				http.StatusForbidden, "human_gate"},
			{"own token, another task's secrets", http.MethodGet, "/api/tasks/tsk_other/secrets", bearer("plt_run_box"), http.StatusForbidden, "task_scope"},
			{"outside /api/", http.MethodGet, "/", bearer("plt_run_box"), http.StatusNotFound, "not_found"},
		} {
			code, _, raw := doRequest(t, c, tc.method, srv.URL+tc.path, nil, tc.headers)
			if code != tc.code || (tc.errCode != "" && errCode(raw) != tc.errCode) {
				t.Errorf("auth=%v %s: %d %s, want %d %s", auth, tc.name, code, raw, tc.code, tc.errCode)
			}
		}
	}
}

// A gateway no single task owns takes any task's live run token.
func TestContainerHandlerWithoutTaskTakesAnyRunToken(t *testing.T) {
	srv, file := newContainerGateway(t, Options{Token: "operator-token"}, "")
	file("tsk_a", "plt_run_a")
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/tasks/tsk_a", nil, bearer("plt_run_a"))
	if code != http.StatusOK {
		t.Fatalf("any task's token = %d %s", code, raw)
	}
	code, _, _ = doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/tasks/tsk_a", nil, bearer("operator-token"))
	if code != http.StatusUnauthorized {
		t.Fatalf("operator token = %d, want 401", code)
	}
}
