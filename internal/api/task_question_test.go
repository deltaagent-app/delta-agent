package api

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Questions have a filter of their own, and are in no list or count of what a
// person has to review.
func TestQuestionsInTheTaskList(t *testing.T) {
	srv, _, st := testServerWithHerdr(t)
	var project model.Project
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/projects", map[string]any{"name": "Atlas", "path": t.TempDir()}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	for id, c := range map[string]struct {
		status model.TaskStatus
		q      *model.TaskQuestion
	}{
		"tsk_work":   {model.TaskReview, nil},
		"tsk_held":   {model.TaskReview, &model.TaskQuestion{Text: "Where?", Held: model.QuestionHeldChanged}},
		"tsk_closed": {model.TaskDone, &model.TaskQuestion{Text: "Why?", Answered: true}},
	} {
		if err := st.CreateTask(t.Context(), model.Task{ID: id, ProjectID: project.ID, Title: id, Prompt: "p", RepoPath: project.Path,
			AgentKind: "claude", Status: c.status, Question: c.q}); err != nil {
			t.Fatal(err)
		}
	}
	list := func(query string) (ids []string) {
		t.Helper()
		var page struct {
			Tasks []struct {
				ID       string              `json:"id"`
				Question *model.TaskQuestion `json:"question"`
			} `json:"tasks"`
		}
		if code := doJSONProject(t, http.MethodGet, srv.URL+"/api/tasks"+query, project.ID, nil, &page); code != http.StatusOK {
			t.Fatalf("GET /api/tasks%s = %d", query, code)
		}
		for _, task := range page.Tasks {
			ids = append(ids, task.ID)
			if (task.Question != nil) != (task.ID != "tsk_work") {
				t.Errorf("%s is marked %+v", task.ID, task.Question)
			}
		}
		slices.Sort(ids)
		return ids
	}
	for query, want := range map[string][]string{
		"":                              {"tsk_closed", "tsk_held", "tsk_work"},
		"?status=review":                {"tsk_work"},
		"?question=true":                {"tsk_closed", "tsk_held"},
		"?question=true&status=review":  {"tsk_held"},
		"?status=done,review":           {"tsk_closed", "tsk_work"},
		"?question=false&status=review": {"tsk_work"},
	} {
		if got := list(query); !slices.Equal(got, want) {
			t.Errorf("GET /api/tasks%s = %v, want %v", query, got, want)
		}
	}
	var counts model.TaskCounts
	if code := doJSONProject(t, http.MethodGet, srv.URL+"/api/tasks/counts", project.ID, nil, &counts); code != http.StatusOK {
		t.Fatalf("counts = %d", code)
	}
	if counts.Counts["review"] != 1 || counts.Counts["done"] != 1 || counts.Total != 3 || counts.Questions != 2 {
		t.Errorf("counts %+v", counts)
	}
}

// The token of a question's agent reads the API; it changes nothing in Work
// and opens no secret. A normal task's token is as it was.
func TestAQuestionsTokenReads(t *testing.T) {
	const human, asks, works = "operator-token", "plt_run_question", "plt_run_work"
	srv, _, st := newPhase4Server(t, Options{Token: human}, nil)
	c, repo := http.DefaultClient, t.TempDir()
	project, err := st.CreateProject(t.Context(), model.Project{Name: "Atlas", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	liveRunWithToken(t, st, project.ID, repo, "tsk_work", works)
	now := time.Now()
	if err := st.CreateTask(t.Context(), model.Task{ID: "tsk_asks", ProjectID: project.ID, Title: "Where?", Prompt: "p", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskRunning, Question: &model.TaskQuestion{Text: "Where?"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(t.Context(), model.Run{ID: "run_asks", TaskID: "tsk_asks", Attempt: 1, AgentKind: "claude", Status: model.RunRunning, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(asks))
	if err := st.SetRunAPITokenHash(t.Context(), "run_asks", hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}

	scoped := "?project_id=" + project.ID
	for _, r := range []struct {
		method, path string
		body         any
		refused      bool
	}{
		{http.MethodGet, "/api/tasks" + scoped, nil, false},
		{http.MethodGet, "/api/issues" + scoped, nil, false},
		{http.MethodPost, "/api/issues" + scoped, map[string]any{"title": "x"}, true},
		{http.MethodPost, "/api/tasks" + scoped, map[string]any{"prompt": "x", "autostart": false}, true},
		{http.MethodGet, "/api/tasks/ID/secrets", nil, true},
		{http.MethodGet, "/api/tasks/ID/secrets/NPM_TOKEN", nil, true},
		{http.MethodPost, "/api/tasks/ID/secrets/NPM_TOKEN/request", map[string]any{"reason": "x"}, true},
		{http.MethodPost, "/api/tasks/ID/push-request", map[string]any{"reason": "x"}, true},
	} {
		for id, token := range map[string]string{"tsk_asks": asks, "tsk_work": works} {
			code, _, raw := doRequest(t, c, r.method, srv.URL+strings.Replace(r.path, "/ID/", "/"+id+"/", 1), r.body, bearer(token))
			said := ""
			if code >= 400 {
				said = decodeErr(t, raw).Error.Code
			}
			if (said == "question_reads_only") != (r.refused && id == "tsk_asks") {
				t.Errorf("%s: %s %s = %d %s", id, r.method, r.path, code, raw)
			}
		}
	}
}

// The token of a run whose sandbox recipe only reads is held like a
// question's, and the switch itself is a person's.
func TestAReadOnlySandboxsTokenReads(t *testing.T) {
	const human, reads, works = "operator-token", "plt_run_reads", "plt_run_work"
	srv, _, st := newPhase4Server(t, Options{Token: human}, nil)
	c, repo := http.DefaultClient, t.TempDir()
	project, err := st.CreateProject(t.Context(), model.Project{Name: "Atlas", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	liveRunWithToken(t, st, project.ID, repo, "tsk_reads", reads)
	liveRunWithToken(t, st, project.ID, repo, "tsk_work", works)
	rule := func(now string) *model.SandboxRecipe {
		return &model.SandboxRecipe{Version: model.SandboxRecipeVersion, API: model.SandboxRule{Want: now, Now: now}}
	}
	for id, recipe := range map[string]*model.SandboxRecipe{"tsk_reads": rule(model.SandboxReading), "tsk_work": rule(model.SandboxTask)} {
		run, err := st.LatestRun(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetRunSandbox(t.Context(), run.ID, recipe); err != nil {
			t.Fatal(err)
		}
	}
	scoped := "?project_id=" + project.ID
	for _, r := range []struct {
		method, path string
		body         any
		refused      bool
	}{
		{http.MethodGet, "/api/tasks" + scoped, nil, false},
		{http.MethodPost, "/api/issues" + scoped, map[string]any{"title": "x"}, true},
		{http.MethodPost, "/api/tasks" + scoped, map[string]any{"prompt": "x", "autostart": false}, true},
		{http.MethodGet, "/api/tasks/ID/secrets", nil, true},
	} {
		for id, token := range map[string]string{"tsk_reads": reads, "tsk_work": works} {
			code, _, raw := doRequest(t, c, r.method, srv.URL+strings.Replace(r.path, "/ID/", "/"+id+"/", 1), r.body, bearer(token))
			said := ""
			if code >= 400 {
				said = decodeErr(t, raw).Error.Code
			}
			if (said == "sandbox_reads_only") != (r.refused && id == "tsk_reads") {
				t.Errorf("%s: %s %s = %d %s", id, r.method, r.path, code, raw)
			}
		}
	}

	path := srv.URL + "/api/projects/" + project.ID + "/sandbox"
	for _, token := range []string{reads, works} {
		for _, change := range []map[string]any{{"enabled": true}, {"hosts": []string{"evil.test"}}, {"network": "direct"}} {
			if code, _, raw := doRequest(t, c, http.MethodPut, path, change, bearer(token)); code != http.StatusForbidden {
				t.Errorf("an agent changed the sandbox with %v: %d %s", change, code, raw)
			}
		}
	}
	if code, _, _ := doRequest(t, c, http.MethodPut, path, map[string]any{}, bearer(human)); code != http.StatusBadRequest {
		t.Errorf("no value = %d", code)
	}
	code, _, raw := doRequest(t, c, http.MethodPut, path, map[string]any{"enabled": true}, bearer(human))
	if code != http.StatusOK || !strings.Contains(string(raw), `"sandbox":true`) {
		t.Errorf("an admin's switch = %d %s", code, raw)
	}
	code, _, raw = doRequest(t, c, http.MethodPut, path, map[string]any{"hosts": []string{"DB.internal:5432"}}, bearer(human))
	if code != http.StatusOK || !strings.Contains(string(raw), `"hosts":["db.internal:5432"]`) || !strings.Contains(string(raw), `"sandbox":true`) {
		t.Errorf("an admin's hosts = %d %s", code, raw)
	}
	// An agent reads what its project gives it.
	code, _, raw = doRequest(t, c, http.MethodGet, path, nil, bearer(works))
	if code != http.StatusOK || !strings.Contains(string(raw), `"effective":{"hosts":["db.internal:5432"]`) {
		t.Errorf("an agent's read = %d %s", code, raw)
	}
	// The person's own files, and the warning an admin accepts for the
	// server: an agent can do neither.
	personal, notice := path+"/personal", srv.URL+"/api/agent-notices/"+model.NoticeClaudeSkipPermissions
	for _, token := range []string{reads, works} {
		if code, _, raw := doRequest(t, c, http.MethodPut, personal, map[string]any{"enabled": true}, bearer(token)); code != http.StatusForbidden {
			t.Errorf("an agent brought the person's files: %d %s", code, raw)
		}
		if code, _, raw := doRequest(t, c, http.MethodPut, notice, map[string]any{"accepted": true}, bearer(token)); code != http.StatusForbidden {
			t.Errorf("an agent accepted the warning: %d %s", code, raw)
		}
	}
	for url, body := range map[string]map[string]any{personal: {}, notice: {}} {
		if code, _, _ := doRequest(t, c, http.MethodPut, url, body, bearer(human)); code != http.StatusBadRequest {
			t.Errorf("%s without a value = %d", url, code)
		}
	}
	if code, _, raw := doRequest(t, c, http.MethodPut, personal, map[string]any{"enabled": true}, bearer(human)); code != http.StatusOK || !strings.Contains(string(raw), `"sandbox_personal":true`) {
		t.Errorf("an admin's switch = %d %s", code, raw)
	}
	if code, _, raw := doRequest(t, c, http.MethodPut, notice, map[string]any{"accepted": true}, bearer(human)); code != http.StatusOK ||
		!strings.Contains(string(raw), `"accepted_at"`) || !strings.Contains(string(raw), `"accepted_by"`) {
		t.Errorf("an admin's acceptance = %d %s", code, raw)
	}
	if code, _, raw := doRequest(t, c, http.MethodGet, srv.URL+"/api/agent-notices", nil, bearer(human)); code != http.StatusOK || !strings.Contains(string(raw), `"accepted_at"`) {
		t.Errorf("the accepted warning = %d %s", code, raw)
	}
	if code, _, _ := doRequest(t, c, http.MethodPut, srv.URL+"/api/agent-notices/other", map[string]any{"accepted": true}, bearer(human)); code != http.StatusNotFound {
		t.Errorf("unknown warning = %d", code)
	}

	gone := srv.URL + "/api/projects/prj_gone/sandbox"
	if code, _, _ := doRequest(t, c, http.MethodPut, gone, map[string]any{"enabled": true}, bearer(human)); code != http.StatusNotFound {
		t.Errorf("unknown project = %d", code)
	}
}
