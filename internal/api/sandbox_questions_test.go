package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// A question is in the task's view and the dashboard, a person answers it once,
// and no run token does.
func TestSandboxQuestionRoutes(t *testing.T) {
	const human, agent = "operator-token", "plt_run_agent"
	srv, _, st := newPhase4Server(t, Options{Token: human}, nil)
	c, ctx, repo := http.DefaultClient, t.Context(), t.TempDir()
	project, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	liveRunWithToken(t, st, project.ID, repo, "tsk_box", agent)
	run, err := st.LatestRun(ctx, "tsk_box")
	if err != nil {
		t.Fatal(err)
	}
	rule := model.SandboxRule{Want: model.SandboxAsk, Now: model.SandboxAsk}
	if err := st.SetRunSandbox(ctx, run.ID, &model.SandboxRecipe{Version: model.SandboxRecipeVersion, Mode: model.PermissionAsk,
		Hosts: model.SandboxHosts{Other: rule}, Push: rule, API: model.SandboxRule{Want: model.SandboxTask, Now: model.SandboxTask}}); err != nil {
		t.Fatal(err)
	}
	ask := func(host string) string {
		t.Helper()
		q, err := st.CreateSandboxQuestion(ctx, model.SandboxQuestion{ProjectID: project.ID, TaskID: "tsk_box", RunID: run.ID,
			Kind: model.SandboxQuestionHost, Host: host, Port: 443, CreatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		return q.ID
	}
	url := func(id string) string { return srv.URL + "/api/sandbox-questions/" + id + "/answer" }
	id := ask("a.test")
	var view model.TaskView
	if code := doJSONAs(t, human, http.MethodGet, srv.URL+"/api/tasks/tsk_box", nil, &view); code != http.StatusOK ||
		view.PendingSandboxQuestions != 1 || len(view.SandboxQuestions) != 1 || view.SandboxQuestions[0].Host != "a.test" {
		t.Errorf("view = %d %+v", code, view.SandboxQuestions)
	}
	var dash model.Dashboard
	if code := doJSONAs(t, human, http.MethodGet, srv.URL+"/api/dashboard?project_id="+project.ID, nil, &dash); code != http.StatusOK ||
		len(dash.NeedsInput) != 1 || dash.SandboxQuestions != 1 {
		t.Errorf("dashboard = %d %+v", code, dash.NeedsInput)
	}
	for _, answer := range []string{"task", "project", "no"} {
		code, _, raw := doRequest(t, c, http.MethodPost, url(id), map[string]any{"answer": answer}, bearer(agent))
		if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
			t.Errorf("an agent's %s = %d %s", answer, code, raw)
		}
	}
	if code := doJSONAs(t, human, http.MethodPost, url(id), map[string]any{"answer": "maybe"}, nil); code != http.StatusBadRequest {
		t.Errorf("an unknown answer = %d", code)
	}
	var out orchestrator.SandboxAnswered
	if code := doJSONAs(t, human, http.MethodPost, url(id), map[string]any{"answer": "task"}, &out); code != http.StatusOK || out.Question.Status != model.SandboxQuestionAllowed {
		t.Errorf("yes = %d %+v", code, out)
	}
	if code := doJSONAs(t, human, http.MethodPost, url(id), map[string]any{"answer": "no"}, nil); code != http.StatusConflict {
		t.Errorf("a second answer = %d", code)
	}
	if code := doJSONAs(t, human, http.MethodPost, url("sbq_gone"), map[string]any{"answer": "no"}, nil); code != http.StatusNotFound {
		t.Errorf("an unknown question = %d", code)
	}
	// The operator is an admin.
	if code := doJSONAs(t, human, http.MethodPost, url(ask("b.test")), map[string]any{"answer": "project"}, nil); code != http.StatusOK {
		t.Errorf("for the project = %d", code)
	}
	p, err := st.GetProject(ctx, project.ID)
	if err != nil || len(p.SandboxSettings.Hosts) != 1 || p.SandboxSettings.Hosts[0] != "b.test:443" {
		t.Errorf("the project lists %v, %v", p.SandboxSettings.Hosts, err)
	}
	// Only the task's own agent, for a run in the sandbox with a branch.
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/tasks/tsk_box/push-request", map[string]any{"reason": "ci"}, bearer(agent))
	if code != http.StatusConflict {
		t.Errorf("a push without a Git folder = %d %s", code, raw)
	}
}

func doJSONAs(t *testing.T, token, method, url string, body, out any) int {
	t.Helper()
	code, _, raw := doRequest(t, http.DefaultClient, method, url, body, bearer(token))
	if out != nil && code < 300 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	return code
}
