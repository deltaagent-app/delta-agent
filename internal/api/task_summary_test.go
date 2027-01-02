package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestTaskListReturnsSummariesAndCounts(t *testing.T) {
	srv, _, st := testServerWithHerdr(t)
	ctx := context.Background()
	repo := t.TempDir()

	var project model.Project
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Atlas", "path": repo,
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	var other model.Project
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Borealis", "path": t.TempDir(),
	}, &other); code != http.StatusCreated {
		t.Fatalf("create other project = %d", code)
	}

	profile := storedAgent(t, st, project.ID, model.AgentProfile{Name: "Mara", AgentKind: "claude"})

	longPrompt := "First line title\n" + strings.Repeat("detail ", 100)
	var created model.TaskView
	if code := doJSONProject(t, http.MethodPost, srv.URL+"/api/tasks", project.ID, map[string]any{
		"prompt": longPrompt, "agent_kind": "claude", "autostart": false,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create task = %d (%+v)", code, created)
	}
	nameAgentOnTask(t, st, created.ID, profile.ID)
	if created.Context == "" {
		t.Fatal("created task has no context")
	}

	now := time.Now().UTC()
	ended := now.Add(time.Minute)
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_summary", TaskID: created.ID, Attempt: 1, HerdrSession: "test",
		AgentKind: "claude", Status: model.RunEnded, StartedAt: now, EndedAt: &ended,
		LastActivityAt: ended, WorktreePath: repo + "/wt", Branch: "platform/summary",
		Usage: &model.Usage{Input: 5000, Output: 200, CostUSD: 1.25, Model: "opus"},
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	base := now.Add(-2 * time.Hour)
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_done", ProjectID: project.ID, Title: "Searchable done", Prompt: "old brief",
		RepoPath: repo, AgentKind: "codex", Status: model.TaskDone,
		CreatedAt: base, UpdatedAt: base,
	}); err != nil {
		t.Fatalf("CreateTask done: %v", err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_failed", ProjectID: project.ID, Title: "Searchable failed",
		Prompt: strings.Repeat("p", 1000), RepoPath: repo, AgentKind: "claude",
		Status: model.TaskFailed, CreatedAt: base.Add(time.Hour), UpdatedAt: base.Add(time.Hour),
	}); err != nil {
		t.Fatalf("CreateTask failed: %v", err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_elsewhere", ProjectID: other.ID, Title: "Searchable elsewhere",
		Prompt: "other", RepoPath: t.TempDir(), AgentKind: "claude", Status: model.TaskQueued,
	}); err != nil {
		t.Fatalf("CreateTask elsewhere: %v", err)
	}

	// List rows are summaries: no context or detail-only aggregates, an
	// excerpted prompt, and a reduced run.
	raw := getRaw(t, srv.URL+"/api/tasks?limit=500", project.ID)
	var rawList struct {
		Tasks []map[string]json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &rawList); err != nil {
		t.Fatalf("decode raw list: %v", err)
	}
	if len(rawList.Tasks) != 3 {
		t.Fatalf("list = %d tasks, want 3: %s", len(rawList.Tasks), raw)
	}
	for _, row := range rawList.Tasks {
		for _, key := range []string{"context", "context_inputs", "rubric", "stats", "children", "checks", "spend"} {
			if _, ok := row[key]; ok {
				t.Errorf("list row carries %q: %s", key, raw)
			}
		}
	}
	var list struct {
		Tasks []model.TaskSummary `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	var got model.TaskSummary
	for _, task := range list.Tasks {
		if task.ID == created.ID {
			got = task
		}
	}
	if got.ID != created.ID {
		t.Fatalf("created task missing from list: %+v", list.Tasks)
	}
	if got.Prompt == longPrompt || len([]rune(got.Prompt)) > 240 || !strings.HasSuffix(got.Prompt, "…") {
		t.Fatalf("summary prompt = %q, want a <=240-rune excerpt", got.Prompt)
	}
	if got.Profile == nil || got.Profile.ID != profile.ID {
		t.Fatalf("summary profile = %+v", got.Profile)
	}
	if got.Run == nil || got.Run.Branch != "platform/summary" || got.Run.WorktreePath != repo+"/wt" ||
		got.Run.Usage == nil || got.Run.Usage.CostUSD != 1.25 || got.Run.EndedAt == nil {
		t.Fatalf("summary run = %+v", got.Run)
	}
	for _, row := range rawList.Tasks {
		if string(row["id"]) == `"`+created.ID+`"` {
			var run map[string]json.RawMessage
			if err := json.Unmarshal(row["run"], &run); err != nil {
				t.Fatalf("decode raw run: %v", err)
			}
			for _, key := range []string{"id", "herdr_session", "agent_kind", "status", "summary"} {
				if _, ok := run[key]; ok {
					t.Errorf("summary run carries %q: %s", key, row["run"])
				}
			}
			var usage map[string]json.RawMessage
			if err := json.Unmarshal(run["usage"], &usage); err != nil {
				t.Fatalf("decode raw usage: %v", err)
			}
			if len(usage) != 1 || string(usage["cost_usd"]) != "1.25" {
				t.Errorf("summary usage = %s, want only cost_usd", run["usage"])
			}
		}
	}

	// The full task, context included, stays on the detail endpoint.
	var detail model.TaskView
	if code := doJSONProject(t, http.MethodGet, srv.URL+"/api/tasks/"+created.ID, project.ID, nil, &detail); code != http.StatusOK {
		t.Fatalf("get detail = %d", code)
	}
	wantPrompt := strings.TrimSpace(longPrompt)
	if detail.Context != created.Context || detail.Prompt != wantPrompt {
		t.Fatalf("detail context/prompt truncated: %d runes / %q", len([]rune(detail.Context)), detail.Prompt)
	}

	// Filters, ordering and paging.
	listIDs := func(path string) []string {
		t.Helper()
		var body struct {
			Tasks []model.TaskSummary `json:"tasks"`
		}
		if code := doJSONProject(t, http.MethodGet, srv.URL+path, project.ID, nil, &body); code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, code)
		}
		ids := make([]string, len(body.Tasks))
		for i, task := range body.Tasks {
			ids[i] = task.ID
		}
		return ids
	}
	if ids := listIDs("/api/tasks?status=done"); len(ids) != 1 || ids[0] != "tsk_done" {
		t.Fatalf("status=done = %v", ids)
	}
	if ids := listIDs("/api/tasks?agent_kind=codex"); len(ids) != 1 || ids[0] != "tsk_done" {
		t.Fatalf("agent_kind=codex = %v", ids)
	}
	if ids := listIDs("/api/tasks?sort=asc&limit=500"); len(ids) != 3 || ids[0] != "tsk_done" || ids[1] != "tsk_failed" || ids[2] != created.ID {
		t.Fatalf("sort=asc = %v", ids)
	}
	if ids := listIDs("/api/tasks?limit=1&offset=1"); len(ids) != 1 || ids[0] != "tsk_failed" {
		t.Fatalf("page 2 = %v", ids)
	}

	// Counts share the filters, ignore status and paging, and cover the
	// whole matching set.
	var counts model.TaskCounts
	if code := doJSONProject(t, http.MethodGet, srv.URL+"/api/tasks/counts?status=done&limit=1", project.ID, nil, &counts); code != http.StatusOK {
		t.Fatalf("counts = %d", code)
	}
	if counts.Total != 3 || counts.Counts[string(model.TaskQueued)] != 1 ||
		counts.Counts[string(model.TaskDone)] != 1 || counts.Counts[string(model.TaskFailed)] != 1 ||
		counts.Counts[string(model.TaskReview)] != 0 {
		t.Fatalf("counts = %+v", counts)
	}
	if code := doJSONProject(t, http.MethodGet, srv.URL+"/api/tasks/counts?agent_kind=claude&q=Searchable", project.ID, nil, &counts); code != http.StatusOK {
		t.Fatalf("filtered counts = %d", code)
	}
	if counts.Total != 1 || counts.Counts[string(model.TaskFailed)] != 1 || counts.Counts[string(model.TaskDone)] != 0 {
		t.Fatalf("filtered counts = %+v", counts)
	}

	// Titles are scoped to the selected project and leave unknown ids out.
	var titles struct {
		Titles map[string]string `json:"titles"`
	}
	if code := doJSONProject(t, http.MethodGet, srv.URL+"/api/tasks/titles?ids="+created.ID+",tsk_done,tsk_missing", project.ID, nil, &titles); code != http.StatusOK {
		t.Fatalf("titles = %d", code)
	}
	if len(titles.Titles) != 2 || titles.Titles[created.ID] != created.Title || titles.Titles["tsk_done"] != "Searchable done" {
		t.Fatalf("titles = %+v", titles.Titles)
	}
	var otherTitles struct {
		Titles map[string]string `json:"titles"`
	}
	if code := doJSONProject(t, http.MethodGet, srv.URL+"/api/tasks/titles?ids="+created.ID+",tsk_elsewhere", other.ID, nil, &otherTitles); code != http.StatusOK {
		t.Fatalf("other project titles = %d", code)
	}
	if len(otherTitles.Titles) != 1 || otherTitles.Titles["tsk_elsewhere"] != "Searchable elsewhere" {
		t.Fatalf("other project titles = %+v", otherTitles.Titles)
	}

	// The other list endpoints use the same summary row.
	for _, path := range []string{
		"/api/queue",
		"/api/profiles/" + profile.ID + "/work?limit=10",
		"/api/search?q=First",
	} {
		raw := getRaw(t, srv.URL+path, project.ID)
		if strings.Contains(string(raw), `"context"`) || strings.Contains(string(raw), `"input_tokens"`) {
			t.Errorf("%s leaks detail fields: %.400s", path, raw)
		}
	}
}

func TestTaskList500StaysUnderOneMegabyte(t *testing.T) {
	srv, _, st := testServerWithHerdr(t)
	ctx := context.Background()
	repo := t.TempDir()
	var project model.Project
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Large", "path": repo,
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	longPrompt := strings.Repeat("brief ", 200)
	longContext := strings.Repeat("context ", 2000) // ~16 KiB
	now := time.Now().UTC()
	for i := 0; i < 500; i++ {
		at := now.Add(time.Duration(i) * time.Second)
		if err := st.CreateTask(ctx, model.Task{
			ID:       "tsk_bulk_" + string(rune('a'+i%26)) + string(rune('0'+i/26)),
			Title:    "Bulk task title with some words to make the row realistic " + string(rune('a'+i%26)),
			Prompt:   longPrompt,
			Context:  longContext,
			RepoPath: repo, AgentKind: "claude", Status: model.TaskDone,
			ProjectID: project.ID, PermissionMode: model.PermissionEdit,
			Rubric:    []string{"criterion one", "criterion two"},
			CreatedAt: at, UpdatedAt: at,
		}); err != nil {
			t.Fatalf("CreateTask %d: %v", i, err)
		}
	}
	raw := getRaw(t, srv.URL+"/api/tasks?limit=500", project.ID)
	t.Logf("/api/tasks?limit=500 with 500 tasks = %d bytes", len(raw))
	if len(raw) >= 1_000_000 {
		t.Fatalf("/api/tasks?limit=500 is %d bytes, want under 1 MB", len(raw))
	}
}

func getRaw(t *testing.T, target, projectID string) []byte {
	t.Helper()
	headers := map[string]string{}
	if projectID != "" {
		headers[projectHeader] = projectID
	}
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodGet, target, nil, headers)
	if code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", target, code, raw)
	}
	return raw
}
