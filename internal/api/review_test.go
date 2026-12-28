package api

import (
	"net/http"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestRubricEndpointsAndDoneGate(t *testing.T) {
	srv, _, _ := testServerWithHerdr(t)
	repo := t.TempDir()

	var rubric model.Rubric
	if code := doJSON(t, "POST", srv.URL+"/api/rubrics", map[string]any{
		"name": "Release ready", "description": "Ship checklist",
		"criteria": []string{"Tests pass", "Docs updated"},
	}, &rubric); code != http.StatusCreated {
		t.Fatalf("create rubric status = %d (%+v)", code, rubric)
	}
	if len(rubric.Criteria) != 2 || rubric.ID == "" {
		t.Fatalf("rubric = %+v", rubric)
	}

	var task model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"prompt": "ship it", "repo_path": repo, "rubric_id": rubric.ID, "autostart": false,
	}, &task); code != http.StatusCreated {
		t.Fatalf("create task status = %d", code)
	}
	if task.RubricID != rubric.ID || len(task.Rubric) != 2 {
		t.Fatalf("task rubric = %+v", task.Task)
	}

	var body errBody
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+task.ID+"/done", map[string]any{}, &body); code != http.StatusConflict {
		t.Fatalf("done with open rubric = %d (%+v)", code, body)
	}
	if body.Error.Code != "rubric_incomplete" {
		t.Fatalf("error code = %q", body.Error.Code)
	}

	for position := 0; position < 2; position++ {
		var updated model.TaskView
		if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+task.ID+"/rubric", map[string]any{
			"position": position, "state": "pass",
		}, &updated); code != http.StatusOK {
			t.Fatalf("check %d status = %d", position, code)
		}
		if len(updated.RubricChecks) != position+1 {
			t.Fatalf("checks = %+v", updated.RubricChecks)
		}
	}

	var done model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+task.ID+"/done", nil, &done); code != http.StatusOK {
		t.Fatalf("done with confirmed rubric = %d", code)
	}
	if done.Status != model.TaskDone {
		t.Fatalf("done status = %s", done.Status)
	}

	var rubrics struct {
		Rubrics []model.Rubric `json:"rubrics"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/rubrics?q=Release", nil, &rubrics); code != http.StatusOK || len(rubrics.Rubrics) != 1 {
		t.Fatalf("list rubrics = %d %+v", code, rubrics.Rubrics)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/rubrics", map[string]any{
		"name": "Empty", "criteria": []string{},
	}, &body); code != http.StatusBadRequest {
		t.Fatalf("empty rubric status = %d", code)
	}
}

func TestLearningEndpoints(t *testing.T) {
	srv, _, st := testServerWithHerdr(t)
	now := time.Now().UTC()
	task := model.Task{
		ID: "tsk_learn_api", Title: "Learn", Prompt: "do it", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskReview, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTask(t.Context(), task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	created, isNew, err := st.CreateLearning(t.Context(), model.Learning{
		TaskID: task.ID, RunID: "run_api", Kind: model.LearningKindMemory,
		Title: "Race detector", Content: "Always run the race detector",
		Category: "convention", Importance: 5, Fingerprint: "api-fp-1",
	})
	if err != nil || !isNew {
		t.Fatalf("CreateLearning = %+v, %v", created, err)
	}
	skill, isNew, err := st.CreateLearning(t.Context(), model.Learning{
		TaskID: task.ID, RunID: "run_api", Kind: model.LearningKindSkill,
		Title: "Flake check", Content: "Run it ten times, then isolate shared state.",
		Summary: "Reproduce and isolate", WhenToUse: "a test flakes",
		Tags: []string{"testing"}, Fingerprint: "api-fp-2",
	})
	if err != nil || !isNew {
		t.Fatalf("CreateLearning skill = %+v, %v", skill, err)
	}

	var list struct {
		Learnings []model.Learning `json:"learnings"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+task.ID+"/learnings", nil, &list); code != http.StatusOK {
		t.Fatalf("task learnings status = %d", code)
	}
	if len(list.Learnings) != 2 {
		t.Fatalf("task learnings = %+v", list.Learnings)
	}

	var accepted struct {
		Learning model.Learning `json:"learning"`
		Memory   model.Memory   `json:"memory"`
	}
	if code := doJSON(t, "POST", srv.URL+"/api/learnings/"+created.ID+"/accept",
		map[string]any{}, &accepted); code != http.StatusOK {
		t.Fatalf("accept memory status = %d", code)
	}
	if accepted.Memory.ID == "" || accepted.Memory.Source != model.MemorySourceLearned ||
		accepted.Learning.Status != model.LearningStatusAccepted {
		t.Fatalf("accepted = %+v", accepted)
	}

	var skillResult struct {
		Learning model.Learning `json:"learning"`
		Skill    model.Skill    `json:"skill"`
	}
	if code := doJSON(t, "POST", srv.URL+"/api/learnings/"+skill.ID+"/accept",
		map[string]any{}, &skillResult); code != http.StatusOK {
		t.Fatalf("accept skill status = %d", code)
	}
	if skillResult.Skill.Name != "Flake check" || skillResult.Learning.AcceptedID != skillResult.Skill.ID {
		t.Fatalf("accepted skill = %+v", skillResult)
	}

	var body errBody
	if code := doJSON(t, "POST", srv.URL+"/api/learnings/"+created.ID+"/accept",
		map[string]any{}, &body); code != http.StatusConflict {
		t.Fatalf("re-accept status = %d", code)
	}

	var inbox struct {
		Learnings []model.Learning `json:"learnings"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/learnings?status=accepted", nil, &inbox); code != http.StatusOK {
		t.Fatalf("inbox status = %d", code)
	}
	if len(inbox.Learnings) != 2 {
		t.Fatalf("accepted inbox = %+v", inbox.Learnings)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/learnings?status=nope", nil, &body); code != http.StatusBadRequest {
		t.Fatalf("bad status filter = %d", code)
	}

	dismissed, isNew, err := st.CreateLearning(t.Context(), model.Learning{
		TaskID: task.ID, RunID: "run_api", Kind: model.LearningKindMemory,
		Content: "Dismiss me", Fingerprint: "api-fp-3",
	})
	if err != nil || !isNew {
		t.Fatalf("CreateLearning dismiss = %+v, %v", dismissed, err)
	}
	var after model.Learning
	if code := doJSON(t, "POST", srv.URL+"/api/learnings/"+dismissed.ID+"/dismiss", nil, &after); code != http.StatusOK {
		t.Fatalf("dismiss status = %d", code)
	}
	if after.Status != model.LearningStatusDismissed {
		t.Fatalf("dismissed = %+v", after)
	}
}
