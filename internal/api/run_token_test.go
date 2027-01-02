package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// liveRunWithToken files a running task with a live run that holds token.
func liveRunWithToken(t *testing.T, st *store.Store, projectID, repo, taskID, token string) {
	t.Helper()
	ownedRunWithToken(t, st, projectID, repo, taskID, token, "")
}

// ownedRunWithToken is liveRunWithToken for a task the user ownerID briefed.
func ownedRunWithToken(t *testing.T, st *store.Store, projectID, repo, taskID, token, ownerID string) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, ProjectID: projectID, Title: taskID, Prompt: "p", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskRunning, CreatedByUserID: ownerID,
	}); err != nil {
		t.Fatal(err)
	}
	runID := "run_" + taskID
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "test", AgentKind: "claude",
		Status: model.RunRunning,
	}); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(token))
	if err := st.SetRunAPITokenHash(ctx, runID, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

// A run's token reaches the agent's own task but never a human gate.
func TestRunTokenRefusesHumanGates(t *testing.T) {
	const human = "operator-token"
	const agent = "plt_run_agent-token"
	const otherAgent = "plt_run_other-token"
	srv, _, st := newPhase4Server(t, Options{Token: human}, nil)
	c := http.DefaultClient
	repo := t.TempDir()

	var project model.Project
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &project)
	scoped := "?project_id=" + project.ID
	var open, asks model.Secret
	for _, s := range []struct {
		body map[string]any
		out  *model.Secret
	}{
		{map[string]any{"name": "NPM_TOKEN", "value": "npm-value"}, &open},
		{map[string]any{"name": "PROD_DB", "value": "db-value", "always_ask": true}, &asks},
	} {
		code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/secrets"+scoped, s.body, bearer(human))
		if code != http.StatusCreated {
			t.Fatalf("create secret = %d %s", code, raw)
		}
		_ = json.Unmarshal(raw, s.out)
	}
	var conn model.Connection
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/connections",
		map[string]any{"name": "github", "kind": "api"}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create connection = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &conn)

	liveRunWithToken(t, st, project.ID, repo, "tsk_agent", agent)
	liveRunWithToken(t, st, project.ID, repo, "tsk_other", otherAgent)
	base := srv.URL + "/api/tasks/tsk_agent"

	// The agent's own calls work.
	if code, _, body := doRequest(t, c, http.MethodGet, base+"/secrets/NPM_TOKEN", nil, bearer(agent)); code != http.StatusOK || string(body) != "npm-value" {
		t.Fatalf("read own secret = %d %q", code, body)
	}
	if code, _, body := doRequest(t, c, http.MethodGet, base+"/secrets", nil, bearer(agent)); code != http.StatusOK {
		t.Fatalf("list own secrets = %d %s", code, body)
	}
	var access model.SecretAccess
	code, _, raw = doRequest(t, c, http.MethodPost, base+"/secrets/PROD_DB/request",
		map[string]any{"reason": "check the migration"}, bearer(agent))
	if code != http.StatusCreated {
		t.Fatalf("file own request = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &access)
	if access.Request == nil {
		t.Fatalf("request missing: %s", raw)
	}
	if code, _, body := doRequest(t, c, http.MethodGet, srv.URL+"/api/tasks", nil, bearer(agent)); code != http.StatusOK {
		t.Fatalf("list tasks = %d %s", code, body)
	}

	// Another task's secrets are out of scope.
	for _, target := range []string{"/api/tasks/tsk_other/secrets/NPM_TOKEN", "/api/tasks/tsk_other/secrets"} {
		code, _, body := doRequest(t, c, http.MethodGet, srv.URL+target, nil, bearer(agent))
		if code != http.StatusForbidden || decodeErr(t, body).Error.Code != "task_scope" {
			t.Fatalf("GET %s = %d %s", target, code, body)
		}
	}

	if code, _, body := doRequest(t, c, http.MethodPost, srv.URL+"/api/tasks/tsk_other/push-request", map[string]any{"reason": "x"}, bearer(agent)); code != http.StatusForbidden ||
		decodeErr(t, body).Error.Code != "task_scope" {
		t.Fatalf("a push of another task = %d %s", code, body)
	}

	gates := []struct{ method, path string }{
		{http.MethodPost, "/api/sandbox-questions/sbq_1/answer"},
		{http.MethodPost, "/api/secret-requests/" + access.Request.ID + "/approve"},
		{http.MethodPost, "/api/secret-requests/" + access.Request.ID + "/deny"},
		{http.MethodPost, "/api/secret-requests/" + access.Request.ID + "/revoke"},
		{http.MethodPost, "/api/secrets" + scoped},
		{http.MethodPatch, "/api/secrets/" + asks.ID},
		{http.MethodDelete, "/api/secrets/" + open.ID},
		{http.MethodPost, "/api/connections"},
		{http.MethodPatch, "/api/connections/" + conn.ID},
		{http.MethodDelete, "/api/connections/" + conn.ID},
		{http.MethodPatch, "/api/projects/" + project.ID + "/connections/" + conn.ID},
		{http.MethodPost, "/api/tasks/tsk_agent/done"},
		{http.MethodPost, "/api/tasks/tsk_agent/merge"},
		{http.MethodPost, "/api/tasks/tsk_agent/kept-commits/4e7b20d91c55"},
		{http.MethodPost, "/api/tasks/tsk_agent/pr"},
		{http.MethodPost, "/api/tasks/tsk_agent/switch"},
		{http.MethodPost, "/api/tasks/tsk_other/done"},
		{http.MethodPost, "/api/tasks/tsk_agent/terminal/size"},
		{http.MethodPost, "/api/tasks/tsk_other/terminal/size"},
		{http.MethodPost, "/api/branches/merge"},
		{http.MethodPost, "/api/branches/cleanup-merged"},
		{http.MethodPatch, "/api/settings"},
		{http.MethodGet, "/api/admin/export"},
	}
	body := map[string]any{"always_ask": false, "enabled": false}
	for _, g := range gates {
		code, _, raw := doRequest(t, c, g.method, srv.URL+g.path, body, bearer(agent))
		if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
			t.Errorf("%s %s with run token = %d %s", g.method, g.path, code, raw)
		}
		// Presenting the operator's token as well never widens an agent's reach.
		code, _, raw = doRequest(t, c, g.method, srv.URL+g.path, body,
			map[string]string{"Authorization": "Bearer " + agent, "X-Platform-Token": human})
		if code != http.StatusForbidden {
			t.Errorf("%s %s with both tokens = %d %s", g.method, g.path, code, raw)
		}
	}

	// The always_ask flag and the request are unchanged; the human decides.
	code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+"/api/secrets/"+asks.ID, nil, bearer(human))
	var still model.Secret
	_ = json.Unmarshal(raw, &still)
	if code != http.StatusOK || !still.AlwaysAsk {
		t.Fatalf("secret after refused patch = %d %s", code, raw)
	}
	if code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/secret-requests/"+access.Request.ID+"/approve",
		map[string]any{}, bearer(human)); code != http.StatusOK {
		t.Fatalf("human approve = %d %s", code, raw)
	}
	if code, _, body := doRequest(t, c, http.MethodGet, base+"/secrets/PROD_DB", nil, bearer(agent)); code != http.StatusOK || string(body) != "db-value" {
		t.Fatalf("read approved secret = %d %q", code, body)
	}

	// Unknown run tokens and tokens of ended runs are not credentials.
	if code, _, _ := doRequest(t, c, http.MethodGet, srv.URL+"/api/tasks", nil, bearer("plt_run_unknown")); code != http.StatusUnauthorized {
		t.Fatalf("unknown run token = %d", code)
	}
	run, err := st.GetRun(context.Background(), "run_tsk_other")
	if err != nil {
		t.Fatal(err)
	}
	run.Status = model.RunEnded
	if err := st.UpdateRun(context.Background(), *run); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := doRequest(t, c, http.MethodGet, srv.URL+"/api/tasks", nil, bearer(otherAgent)); code != http.StatusUnauthorized {
		t.Fatalf("ended run token = %d", code)
	}
}

// With auth off the run token is not needed to get in, but presenting it still
// marks the caller as an agent.
func TestRunTokenGatesWithAuthOff(t *testing.T) {
	const agent = "plt_run_agent-token"
	srv, _, st := newPhase4Server(t, Options{}, nil)
	c := http.DefaultClient
	repo := t.TempDir()
	var project model.Project
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, nil)
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &project)
	liveRunWithToken(t, st, project.ID, repo, "tsk_agent", agent)

	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/secrets?project_id="+project.ID,
		map[string]any{"name": "K", "value": "v"}, bearer(agent))
	if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("create secret with run token = %d %s", code, raw)
	}
	if code, _, raw := doRequest(t, c, http.MethodGet, srv.URL+"/api/tasks/tsk_agent/secrets", nil, bearer(agent)); code != http.StatusOK {
		t.Fatalf("own secrets = %d %s", code, raw)
	}
	// A stale run token gets nothing task-scoped.
	code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+"/api/tasks/tsk_agent/secrets", nil, bearer("plt_run_stale"))
	if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "task_scope" {
		t.Fatalf("stale token secrets = %d %s", code, raw)
	}
}

func TestHumanGateMatcher(t *testing.T) {
	cases := []struct {
		method, path string
		want         bool
	}{
		{"POST", "/api/tasks/tsk_1/done", true},
		{"POST", "/api/tasks/tsk_1/messages", false},
		{"GET", "/api/tasks/tsk_1/pr", false},
		{"GET", "/api/tasks/tsk_1/kept-commits", false},
		{"POST", "/api/tasks/tsk_1/kept-commits/abc", true},
		{"POST", "/api/tasks/tsk_1/pr", true},
		{"POST", "/api/tasks/tsk_1/switch", true},
		{"GET", "/api/tasks/tsk_1/switch-options", false},
		{"POST", "/api/tasks/tsk_1/move", true},
		{"POST", "/api/tasks/tsk_1/retry", false},
		{"POST", "/api/tasks/tsk_1/terminal/size", true},
		{"POST", "/api/branches/cleanup-merged", true},
		{"GET", "/api/branches", false},
		{"GET", "/api/tasks/tsk_1/terminal", false},
		{"POST", "/api/secret-requests/sr_1/approve", true},
		{"POST", "/api/secret-requests", false},
		{"POST", "/api/sandbox-questions/sbq_1/answer", true},
		{"POST", "/api/tasks/tsk_1/push-request", false},
		{"GET", "/api/secrets", false},
		{"GET", "/api/secrets/sec_1", false},
		{"PATCH", "/api/secrets/sec_1", true},
		{"PATCH", "/api/projects/prj_1/connections/con_1", true},
		{"POST", "/api/connections/catalog/github", true},
		{"GET", "/api/connections/catalog", false},
		{"GET", "/api/projects/prj_1", false},
		{"GET", "/api/projects/prj_1/cost-policy", false},
		{"PUT", "/api/projects/prj_1/cost-policy", true},
		{"PUT", "/api/projects/prj_1/sandbox", true},
		{"PUT", "/api/projects/prj_1/sandbox/personal", true},
		{"GET", "/api/projects/prj_1/sandbox/move", true},
		{"POST", "/api/projects/prj_1/sandbox/move", true},
		{"GET", "/api/projects/prj_1/sandbox/moves", true},
		{"GET", "/api/projects/prj_1/sandbox", false},
		{"PUT", "/api/agent-notices/claude_skip_permissions", true},
		{"GET", "/api/agent-notices", false},
		{"GET", "/api/spend-policy", false},
		{"PUT", "/api/spend-policy", true},
		{"GET", "/api/agent-accounts", false},
		{"PUT", "/api/agent-accounts", true},
		{"GET", "/api/agent-billing", false},
		{"PUT", "/api/agent-billing", true},
		{"GET", "/api/agent-logins", false},
		{"PUT", "/api/agent-logins", true},
		{"DELETE", "/api/agent-logins", true},
		{"DELETE", "/api/issues/iss_1", true},
		{"DELETE", "/api/issues/iss_1/tasks/tsk_1", false},
		{"PATCH", "/api/issues/iss_1", false},
		{"GET", "/api/issues/tracker", false},
		{"PUT", "/api/issues/tracker", true},
		{"DELETE", "/api/issues/tracker", true},
		{"POST", "/api/issues/tracker/sync", true},
		{"POST", "/api/issues/tracker/test", true},
		{"POST", "/api/issues/iss_1/external", true},
		{"POST", "/api/issues/iss_1/comments", true},
		{"GET", "/api/admin/export", true},
		{"POST", "/api/admin/backup", true},
		{"GET", "/api/admin/backups", true},
		{"GET", "/api/admin/backups/delta-agent-20261208-100000.db", true},
		{"GET", "/api/admin/backups/delta-agent-20261208-100000.db.gz", true},
		{"DELETE", "/api/admin/backups/delta-agent-20261208-100000.db.gz", true},
		{"POST", "/api/schedules", false},
		{"POST", "/api/tasks", false},
		{"POST", "/api/skill-sources", true},
		{"POST", "/api/skill-sources/sks_1/pull", true},
		{"POST", "/api/skill-sources/scan", false},
		{"GET", "/api/skill-sources", false},
		{"GET", "/api/dialog-rules", false},
		{"GET", "/api/dialog-rules/drl_1", false},
		{"POST", "/api/dialog-rules", true},
		{"PATCH", "/api/dialog-rules/drl_1", true},
		{"DELETE", "/api/dialog-rules/drl_1", true},
		{"POST", "/api/projects/clone", true},
		{"GET", "/api/projects/clone/options", true},
		{"GET", "/api/projects/clone/jobs/cln_1", true},
		{"DELETE", "/api/projects/clone/jobs/cln_1", true},
		{"GET", "/api/projects/prj_1", false},
		{"POST", "/api/projects/sample", true},
		{"POST", "/api/projects", true},
		{"GET", "/api/projects/places", true},
		{"GET", "/api/projects/prj_1/sandbox/move", true},
		{"POST", "/api/projects/prj_1/sandbox/move", true},
		{"GET", "/api/projects/prj_1/sandbox/moves", true},
		{"GET", "/api/setup", false},
		{"GET", "/api/registry-logins", false},
		{"POST", "/api/registry-logins", true},
		{"PATCH", "/api/registry-logins/rgl_1", true},
		{"DELETE", "/api/registry-logins/rgl_1", true},
	}
	for _, tc := range cases {
		if got := humanGate(tc.method, tc.path); got != tc.want {
			t.Errorf("humanGate(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

// No agent chooses or changes where a project runs: a real run token is refused
// on every route that could, whatever it sends, and nothing changes.
func TestRunTokenCannotChooseWhereAProjectRuns(t *testing.T) {
	const human = "operator-token"
	const agent = "plt_run_agent-token"
	data := t.TempDir()
	srv, _, st := newPhase4Server(t, Options{Token: human}, func(cfg *config.Config) { cfg.Storage.DataDir = data })
	c := http.DefaultClient
	repo := t.TempDir()
	var project model.Project
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	if err := json.Unmarshal(raw, &project); err != nil {
		t.Fatal(err)
	}
	liveRunWithToken(t, st, project.ID, repo, "tsk_agent", agent)
	one, parent := "/api/projects/"+project.ID, t.TempDir()
	for _, choice := range []string{"sandbox", "host"} {
		for _, r := range []struct {
			method, path string
			body         any
		}{
			{"POST", "/api/projects", map[string]any{"runs_in": choice, "name": "Pulse", "path": t.TempDir()}},
			{"POST", "/api/projects/sample", map[string]any{"runs_in": choice}},
			{"POST", "/api/projects/clone", map[string]any{"runs_in": choice, "url": "https://git.example.com/a.git", "parent": parent}},
			{"GET", "/api/projects/places", nil},
			{"PATCH", one, map[string]any{"runs_in": choice}},
			{"PUT", one + "/sandbox", map[string]any{"enabled": choice == "sandbox"}},
			{"GET", one + "/sandbox/move?to=" + choice, nil},
			{"POST", one + "/sandbox/move", map[string]any{"to": choice, "revision": "x"}},
			{"GET", one + "/sandbox/moves", nil},
			{"POST", "/api/threads/thr_1/actions/act_1", map[string]any{"decision": "accept", "runs_in": choice}},
			{"POST", "/api/threads/thr_1/plans/pln_1/approve", map[string]any{"revision": 1, "runs_in": choice}},
		} {
			code, _, raw := doRequest(t, c, r.method, srv.URL+r.path, r.body, bearer(agent))
			if code != http.StatusForbidden {
				t.Errorf("%s %s with %s = %d %s, want 403", r.method, r.path, choice, code, raw)
			}
		}
	}
	projects, err := st.ListProjects(context.Background(), store.ProjectFilter{IncludeArchived: true})
	if err != nil || len(projects) != 1 || projects[0].Sandbox {
		t.Errorf("projects = %+v, %v", projects, err)
	}
	if left, _ := os.ReadDir(filepath.Join(data, "samples")); len(left) != 0 {
		t.Errorf("a sample was written: %v", left)
	}
	if left, _ := os.ReadDir(parent); len(left) != 0 {
		t.Errorf("a clone was made: %v", left)
	}
	// The person gets the refusal that names both values.
	for _, path := range []string{"/api/projects", "/api/projects/sample", "/api/projects/clone"} {
		code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+path, map[string]any{"name": "Pulse", "path": t.TempDir(), "url": "https://git.example.com/a.git"}, bearer(human))
		if path != "/api/projects" {
			code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+path, map[string]any{}, bearer(human))
		}
		e := decodeErr(t, raw).Error
		if code != http.StatusBadRequest || e.Code != "invalid_input" || !strings.Contains(e.Message, `"sandbox"`) || !strings.Contains(e.Message, `"host"`) {
			t.Errorf("POST %s without the choice = %d %s", path, code, raw)
		}
	}
	if code, _, raw := doRequest(t, c, http.MethodGet, srv.URL+"/api/projects/places", nil, bearer(human)); code != http.StatusOK || !strings.Contains(string(raw), `"blocked"`) {
		t.Errorf("places = %d %s", code, raw)
	}
}

// The gates that depend on the body or on who created a row are decided by
// the orchestrator from the caller the guard passes on.
func TestRunTokenBodyAndOwnershipGates(t *testing.T) {
	const human = "operator-token"
	const agent = "plt_run_agent-token"
	const otherAgent = "plt_run_other-token"
	srv, _, st := newPhase4Server(t, Options{Token: human}, nil)
	c := http.DefaultClient
	repo := t.TempDir()

	var project model.Project
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &project)
	scoped := "?project_id=" + project.ID
	liveRunWithToken(t, st, project.ID, repo, "tsk_agent", agent)
	liveRunWithToken(t, st, project.ID, repo, "tsk_other", otherAgent)

	expect := func(token, method, path string, body any, want int, gate bool) []byte {
		t.Helper()
		code, _, raw := doRequest(t, c, method, srv.URL+path, body, bearer(token))
		isGate := code == http.StatusForbidden && decodeErr(t, raw).Error.Code == "human_gate"
		if gate != isGate || (!gate && want != 0 && code != want) {
			t.Fatalf("%s %s = %d %s; want gate=%v status=%d", method, path, code, raw, gate, want)
		}
		return raw
	}
	issue := func(status string) model.IssueDetail {
		t.Helper()
		var out model.IssueDetail
		raw := expect(human, http.MethodPost, "/api/issues"+scoped,
			map[string]any{"title": "issue " + status, "status": status}, http.StatusCreated, false)
		_ = json.Unmarshal(raw, &out)
		return out
	}
	open, triage, closed := issue("backlog"), issue("triage"), issue("done")
	no := false

	// Issue status: never close, reopen or leave triage; other edits are fine.
	expect(agent, http.MethodPatch, "/api/issues/"+open.ID, map[string]any{"status": "done"}, 0, true)
	expect(agent, http.MethodPatch, "/api/issues/"+open.ID, map[string]any{"status": "cancelled"}, 0, true)
	expect(agent, http.MethodPost, "/api/issues/"+open.ID+"/move", map[string]any{"status": "done"}, 0, true)
	expect(agent, http.MethodPatch, "/api/issues/"+closed.ID, map[string]any{"status": "todo"}, 0, true)
	expect(agent, http.MethodPost, "/api/issues/"+closed.ID+"/move", map[string]any{"status": "backlog"}, 0, true)
	expect(agent, http.MethodPatch, "/api/issues/"+triage.ID, map[string]any{"status": "backlog"}, 0, true)
	expect(agent, http.MethodPost, "/api/issues"+scoped, map[string]any{"title": "x", "status": "done"}, 0, true)
	expect(agent, http.MethodPatch, "/api/issues/"+open.ID, map[string]any{"status": "todo", "title": "groomed"}, http.StatusOK, false)
	expect(agent, http.MethodPatch, "/api/issues/"+closed.ID, map[string]any{"title": "renamed"}, http.StatusOK, false)
	expect(agent, http.MethodPatch, "/api/issues/"+triage.ID, map[string]any{"priority": 2}, http.StatusOK, false)
	expect(agent, http.MethodPost, "/api/issues"+scoped, map[string]any{"title": "filed"}, http.StatusCreated, false)
	if got, err := st.GetIssue(context.Background(), closed.ID); err != nil || got.Status != model.IssueDone {
		t.Fatalf("closed issue after refused reopen = %+v %v", got, err)
	}

	// Starting an issue: never one that would reopen or skip triage.
	expect(agent, http.MethodPost, "/api/issues/"+closed.ID+"/start", map[string]any{"autostart": false}, 0, true)
	expect(agent, http.MethodPost, "/api/issues/"+triage.ID+"/start", map[string]any{"autostart": false}, 0, true)
	var started orchestratorIssueStart
	raw = expect(agent, http.MethodPost, "/api/issues/"+open.ID+"/start", map[string]any{"autostart": false}, http.StatusCreated, false)
	_ = json.Unmarshal(raw, &started)
	if started.Task.CreatedByTaskID != "tsk_agent" {
		t.Fatalf("issue start task created_by_task_id = %q", started.Task.CreatedByTaskID)
	}

	// Tasks: the agent's own task is the human's to control.
	own := "/api/tasks/tsk_agent"
	expect(agent, http.MethodPost, own+"/stop", map[string]any{}, 0, true)
	expect(agent, http.MethodPost, own+"/retry", map[string]any{}, 0, true)
	expect(agent, http.MethodDelete, own, nil, 0, true)
	expect(agent, http.MethodPost, own+"/messages", map[string]any{"text": "carry on"}, 0, true)

	// A task the human created is out of reach, except for a message.
	var humanTask, agentTask model.TaskView
	raw = expect(human, http.MethodPost, "/api/tasks"+scoped, map[string]any{"prompt": "human work", "autostart": no}, http.StatusCreated, false)
	_ = json.Unmarshal(raw, &humanTask)
	if humanTask.CreatedByTaskID != "" {
		t.Fatalf("human task created_by_task_id = %q", humanTask.CreatedByTaskID)
	}
	for _, m := range []struct{ method, suffix string }{
		{http.MethodPost, "/stop"}, {http.MethodPost, "/retry"}, {http.MethodDelete, ""},
	} {
		expect(agent, m.method, "/api/tasks/"+humanTask.ID+m.suffix, map[string]any{}, 0, true)
	}
	// No live agent there, but the refusal is not a gate.
	expect(agent, http.MethodPost, "/api/tasks/"+humanTask.ID+"/messages", map[string]any{"text": "hi"}, http.StatusConflict, false)

	// A task the agent created is its own to stop and delete, and no other
	// agent's.
	raw = expect(agent, http.MethodPost, "/api/tasks"+scoped, map[string]any{"prompt": "delegated", "autostart": no}, http.StatusCreated, false)
	_ = json.Unmarshal(raw, &agentTask)
	if agentTask.CreatedByTaskID != "tsk_agent" {
		t.Fatalf("agent task created_by_task_id = %q", agentTask.CreatedByTaskID)
	}
	expect(otherAgent, http.MethodPost, "/api/tasks/"+agentTask.ID+"/stop", map[string]any{}, 0, true)
	expect(otherAgent, http.MethodDelete, "/api/tasks/"+agentTask.ID, nil, 0, true)
	expect(agent, http.MethodPost, "/api/tasks/"+agentTask.ID+"/stop", map[string]any{}, http.StatusOK, false)
	expect(agent, http.MethodDelete, "/api/tasks/"+agentTask.ID, nil, http.StatusOK, false)

	// The human passes every one of these.
	expect(human, http.MethodPatch, "/api/issues/"+closed.ID, map[string]any{"status": "todo"}, http.StatusOK, false)
	expect(human, http.MethodPost, "/api/tasks/"+humanTask.ID+"/stop", map[string]any{}, http.StatusOK, false)
	expect(human, http.MethodDelete, "/api/tasks/"+humanTask.ID, nil, http.StatusOK, false)
}

type orchestratorIssueStart struct {
	Task model.TaskView `json:"task"`
}

// With [server] token_sha256 the server holds only the hash of the operator's
// token and still accepts the token itself, as a header or a session cookie.
func TestOperatorTokenFromHash(t *testing.T) {
	const human = "operator-token"
	sum := sha256.Sum256([]byte(human))
	srv, _, _ := newPhase4Server(t, Options{TokenSHA256: hex.EncodeToString(sum[:])}, nil)
	c := http.DefaultClient
	if code, _, _ := doRequest(t, c, http.MethodGet, srv.URL+"/api/tasks", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("no token = %d", code)
	}
	if code, _, _ := doRequest(t, c, http.MethodGet, srv.URL+"/api/tasks", nil, bearer(hex.EncodeToString(sum[:]))); code != http.StatusUnauthorized {
		t.Fatalf("the hash itself = %d", code)
	}
	if code, _, raw := doRequest(t, c, http.MethodGet, srv.URL+"/api/tasks", nil, bearer(human)); code != http.StatusOK {
		t.Fatalf("operator token = %d %s", code, raw)
	}
	code, hdr, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/auth/session", map[string]any{"token": human}, nil)
	if code != http.StatusOK {
		t.Fatalf("session = %d %s", code, raw)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/tasks", nil)
	for _, line := range hdr.Values("Set-Cookie") {
		header := http.Header{"Set-Cookie": {line}}
		for _, ck := range (&http.Response{Header: header}).Cookies() {
			req.AddCookie(ck)
		}
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("session cookie = %d", resp.StatusCode)
	}
}
