package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestTaskUsageCarriesEarlierSubscriptionsInAPI(t *testing.T) {
	srv, _, st := testServerWithHerdr(t)
	ctx := context.Background()
	repo := t.TempDir()
	var project model.Project
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Usage", "path": repo,
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	var created model.TaskView
	if code := doJSONProject(t, http.MethodPost, srv.URL+"/api/tasks", project.ID, map[string]any{
		"prompt": "Switch models when the limit hits", "autostart": false,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create task = %d", code)
	}
	now := time.Now().UTC()
	ended := now.Add(time.Minute)
	for _, run := range []model.Run{
		{
			ID: "run_api_usage_1", TaskID: created.ID, Attempt: 1, HerdrSession: "test",
			AgentKind: "claude", Status: model.RunEnded, StartedAt: now, EndedAt: &ended,
			LastActivityAt: ended,
			Usage:          &model.Usage{Input: 100, Output: 10, CostUSD: 0.4, Model: "claude-sonnet-4-5"},
		},
		{
			ID: "run_api_usage_2", TaskID: created.ID, Attempt: 2, HerdrSession: "test",
			AgentKind: "codex", Status: model.RunEnded, StartedAt: now, EndedAt: &ended,
			LastActivityAt: ended,
			Usage:          &model.Usage{Input: 50, Output: 5, CostUSD: 0.25, Model: "gpt-5"},
		},
	} {
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatalf("CreateRun %s: %v", run.ID, err)
		}
	}

	var detail model.TaskView
	if code := doJSONProject(t, http.MethodGet, srv.URL+"/api/tasks/"+created.ID, project.ID, nil, &detail); code != http.StatusOK {
		t.Fatalf("get detail = %d", code)
	}
	if detail.Usage == nil || detail.Usage.CostUSD != 0.65 ||
		detail.Usage.Input != 150 || detail.Usage.Output != 15 {
		t.Fatalf("detail usage = %+v", detail.Usage)
	}
	if len(detail.Usage.Breakdown) != 2 {
		t.Fatalf("detail breakdown = %+v", detail.Usage.Breakdown)
	}
	if detail.Usage.Breakdown[0].Label != "Claude Code (Default) · claude-sonnet-4-5" ||
		detail.Usage.Breakdown[1].Label != "Codex · gpt-5" {
		t.Fatalf("detail breakdown labels = %+v", detail.Usage.Breakdown)
	}
	if detail.Run == nil || detail.Run.Usage == nil || detail.Run.Usage.CostUSD != 0.25 {
		t.Fatalf("detail latest run usage = %+v", detail.Run)
	}

	raw := getRaw(t, srv.URL+"/api/tasks?limit=500", project.ID)
	if bytes.Contains(raw, []byte(`"input_tokens"`)) {
		t.Fatalf("task list leaks token detail: %s", raw)
	}
	var list struct {
		Tasks []map[string]json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	for _, row := range list.Tasks {
		if string(row["id"]) != `"`+created.ID+`"` {
			continue
		}
		var usage map[string]json.RawMessage
		if err := json.Unmarshal(row["usage"], &usage); err != nil {
			t.Fatalf("decode summary usage: %v", err)
		}
		if len(usage) != 1 || string(usage["cost_usd"]) != "0.65" {
			t.Errorf("summary usage = %s, want only total cost_usd", row["usage"])
		}
		var runSummary struct {
			Usage map[string]json.RawMessage `json:"usage"`
		}
		if err := json.Unmarshal(row["run"], &runSummary); err != nil {
			t.Fatalf("decode summary run: %v", err)
		}
		if len(runSummary.Usage) != 1 || string(runSummary.Usage["cost_usd"]) != "0.25" {
			t.Errorf("summary run usage = %s, want only latest run cost_usd", row["run"])
		}
		return
	}
	t.Fatalf("created task missing from list: %s", raw)
}
