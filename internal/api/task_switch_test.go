package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
)

func createSwitchAPITask(t *testing.T, st *store.Store, id string, edit func(*model.Task)) string {
	t.Helper()
	task := model.Task{
		ID: id, Title: "API switch", Prompt: "switch me", RepoPath: t.TempDir(),
		AgentKind: "claude", AgentModel: "claude-sonnet-5", AgentEffort: "medium",
		Status: model.TaskReview, UsageLimited: true,
	}
	if edit != nil {
		edit(&task)
	}
	if err := st.CreateTask(context.Background(), task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return id
}

func TestTaskSwitchEndpoints(t *testing.T) {
	srv, _, st := testServerWithHerdrConfig(t, nil)
	installAPIFakeAgent(t, "codex")
	ctx := context.Background()
	id := createSwitchAPITask(t, st, "tsk_api_switch", nil)
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_api_old", TaskID: id, Attempt: 1, HerdrSession: "test",
		AgentKind: "claude", Status: model.RunEnded, ExitReason: "completed",
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	oldMsg := model.Message{
		RunID: "run_api_old", Role: model.RoleAssistant, Kind: model.KindText,
		Content: "I finished half the work.", CreatedAt: time.Now().UTC(),
	}
	if _, err := st.AppendMessage(ctx, oldMsg); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	var opts orchestrator.SwitchOptions
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+id+"/switch-options", nil, &opts); code != http.StatusOK {
		t.Fatalf("switch-options status = %d", code)
	}
	foundClaude, foundCodex := false, false
	for _, sub := range opts.Subscriptions {
		switch sub.Kind {
		case "claude":
			foundClaude = true
			if sub.Account != orchestrator.DefaultClaudeAccountID || !sub.Current || sub.Usage != "unknown" {
				t.Fatalf("claude option = %+v", sub)
			}
		case "codex":
			foundCodex = true
			if sub.Current || sub.Usage != "unknown" {
				t.Fatalf("codex option = %+v", sub)
			}
		}
	}
	if !foundClaude || !foundCodex {
		t.Fatalf("switch options = %+v, want claude and codex", opts.Subscriptions)
	}

	var switched model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+id+"/switch", map[string]any{
		"agent_kind": "codex", "agent_model": "gpt-5", "agent_effort": "high",
	}, &switched); code != http.StatusOK {
		t.Fatalf("switch status = %d (%+v)", code, switched)
	}
	if switched.ID != id || switched.AgentKind != "codex" || switched.AgentAccount != "" ||
		switched.AgentConfigDir != "" || switched.AgentModel != "gpt-5" || switched.AgentEffort != "high" {
		t.Fatalf("switch response = %+v", switched)
	}
	if switched.UsageLimited || switched.QueueHold != nil {
		t.Fatalf("switch response kept usage limit state: limited=%v hold=%+v", switched.UsageLimited, switched.QueueHold)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		var view model.TaskView
		if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+id, nil, &view); code != http.StatusOK {
			t.Fatalf("get task status = %d", code)
		}
		if view.Status == model.TaskReview {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("switched task status = %s, want review", view.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	persisted, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.AgentKind != "codex" || persisted.AgentModel != "gpt-5" ||
		persisted.AgentEffort != "high" || persisted.UsageLimited || persisted.QueueHold != nil {
		t.Fatalf("persisted task = %+v", persisted)
	}
	runs, err := st.ListRuns(ctx, id)
	if err != nil || len(runs) != 2 || runs[0].ID != "run_api_old" ||
		runs[1].AgentKind != "codex" || runs[1].Attempt != 2 || runs[1].Resumed {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	if !strings.Contains(runs[1].Handoff, "This task was switched from Claude Code (Default) · claude-sonnet-5 to Codex · gpt-5") ||
		!strings.Contains(runs[1].Handoff, "I finished half the work.") {
		t.Fatalf("handoff = %q", runs[1].Handoff)
	}

	// Missing task.
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/tasks/tsk_missing_switch/switch-options"},
		{"POST", "/api/tasks/tsk_missing_switch/switch"},
	} {
		code, _, raw := doRequest(t, http.DefaultClient, tc.method, srv.URL+tc.path,
			map[string]any{"agent_kind": "codex"}, nil)
		if code != http.StatusNotFound || decodeErr(t, raw).Error.Code != "not_found" {
			t.Fatalf("%s %s = %d %s, want 404 not_found", tc.method, tc.path, code, raw)
		}
	}

	// Invalid input on another task that is still eligible.
	badID := createSwitchAPITask(t, st, "tsk_api_switch_bad_input", nil)
	for _, body := range []map[string]any{
		{},
		{"agent_kind": "bogus"},
		{"agent_kind": "codex", "agent_account": "cacct_x"},
		{"agent_kind": "claude", "agent_account": "cacct_missing"},
		{"agent_kind": "claude", "agent_model": "bad model!"},
		{"agent_kind": "codex", "agent_model": "gpt-5", "agent_effort": "turbo!"},
	} {
		code, _, raw := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/tasks/"+badID+"/switch", body, nil)
		if code != http.StatusBadRequest || decodeErr(t, raw).Error.Code != "invalid_input" {
			t.Fatalf("switch %v = %d %s, want 400 invalid_input", body, code, raw)
		}
	}

	// A task that has not hit a usage limit, is done, or is starting cannot switch.
	for _, tc := range []struct {
		name   string
		status model.TaskStatus
		mark   bool
		want   string
	}{
		{"not_limited", model.TaskReview, false, "has not hit a usage limit"},
		{"done", model.TaskDone, true, "is done"},
		{"starting", model.TaskStarting, true, "is starting"},
	} {
		tid := createSwitchAPITask(t, st, "tsk_api_switch_"+tc.name, func(task *model.Task) {
			task.Status = tc.status
			task.UsageLimited = tc.mark
		})
		code, _, raw := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/tasks/"+tid+"/switch",
			map[string]any{"agent_kind": "codex", "agent_model": "gpt-5"}, nil)
		if code != http.StatusConflict || decodeErr(t, raw).Error.Code != "illegal_transition" ||
			!strings.Contains(string(raw), tc.want) {
			t.Fatalf("%s switch = %d %s, want 409 illegal_transition mentioning %q", tc.name, code, raw, tc.want)
		}
	}
}

func TestTaskSwitchProjectPolicyAndPauseMapping(t *testing.T) {
	srv, _, st := testServerWithHerdrConfig(t, nil)
	installAPIFakeAgent(t, "codex")
	ctx := context.Background()

	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Policy", "path": t.TempDir(),
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	id := createSwitchAPITask(t, st, "tsk_api_switch_policy", func(task *model.Task) {
		task.ProjectID = project.ID
	})
	var policy model.ProjectCostStatus
	if code := doJSON(t, "GET", srv.URL+"/api/projects/"+project.ID+"/cost-policy", nil, &policy); code != http.StatusOK {
		t.Fatalf("get cost policy = %d", code)
	}
	if code := doJSON(t, "PUT", srv.URL+"/api/projects/"+project.ID+"/cost-policy", map[string]any{
		"revision":            policy.Revision,
		"allowed_agent_kinds": []string{"claude"},
	}, nil); code != http.StatusNoContent {
		t.Fatalf("set cost policy = %d", code)
	}

	code, _, raw := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/tasks/"+id+"/switch",
		map[string]any{"agent_kind": "codex", "agent_model": "gpt-5"}, nil)
	if code != http.StatusConflict || decodeErr(t, raw).Error.Code != "project_agent_restricted" {
		t.Fatalf("restricted switch = %d %s, want 409 project_agent_restricted", code, raw)
	}
	// The options endpoint filters out the restricted kind too.
	var opts orchestrator.SwitchOptions
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+id+"/switch-options", nil, &opts); code != http.StatusOK {
		t.Fatalf("restricted options = %d", code)
	}
	if len(opts.Subscriptions) != 1 || opts.Subscriptions[0].Kind != "claude" {
		t.Fatalf("restricted options = %+v", opts.Subscriptions)
	}

	if code := doJSON(t, "POST", srv.URL+"/api/pause", map[string]any{"reason": "maintenance"}, nil); code != http.StatusOK {
		t.Fatalf("pause = %d", code)
	}
	code, _, raw = doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/tasks/"+id+"/switch",
		map[string]any{"agent_kind": "claude", "agent_model": "claude-sonnet-5"}, nil)
	if code != http.StatusConflict || decodeErr(t, raw).Error.Code != "paused" {
		t.Fatalf("paused switch = %d %s, want 409 paused", code, raw)
	}
	got, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.AgentKind != "claude" || !got.UsageLimited || got.AgentModel != "claude-sonnet-5" {
		t.Fatalf("refused switches changed the task: %+v", got)
	}
}

// What a usage limit stopped is told, and switched, only to people who reach
// the project; a viewer reads it and switches nothing.
func TestLimitStopKeepsToTheProject(t *testing.T) {
	w := newMembershipWorld(t)
	resets := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	for _, id := range []string{w.atlasTask, w.borealisTask} {
		if _, err := w.st.SetTaskQueueHold(t.Context(), id, &model.QueueHold{Reason: model.QueueHoldUsageExhausted, Kind: "claude", Account: "default",
			Window: "5-hour", ResetsAt: &resets, Since: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	for _, who := range []*person{w.bob, w.cy} {
		var view model.TaskView
		if code, raw := who.do(http.MethodGet, "/api/tasks/"+w.atlasTask, nil, &view); code != http.StatusOK {
			t.Fatalf("read = %d %s", code, raw)
		}
		if stop := view.LimitStop; stop == nil || !stop.Queued || stop.Label != "Claude Code (Default)" || stop.Window != "5-hour" ||
			stop.ResetsAt == nil || !stop.ResetsAt.Equal(resets) {
			t.Fatalf("limit_stop = %+v", view.LimitStop)
		}
		var opts orchestrator.SwitchOptions
		if code, raw := who.do(http.MethodGet, "/api/tasks/"+w.atlasTask+"/switch-options", nil, &opts); code != http.StatusOK ||
			opts.LimitStop == nil || opts.Recommended == nil && opts.NoneReason == "" {
			t.Fatalf("switch-options = %d %s", code, raw)
		}
		for _, call := range [][2]string{{http.MethodGet, ""}, {http.MethodGet, "/switch-options"}, {http.MethodPost, "/switch"}} {
			code, raw := who.do(call[0], "/api/tasks/"+w.borealisTask+call[1], map[string]any{"agent_kind": "claude"}, nil)
			if code != http.StatusNotFound && code != http.StatusForbidden || strings.Contains(string(raw), "Claude Code") || strings.Contains(string(raw), "Borealis") {
				t.Errorf("%s %s out of reach = %d %s", call[0], call[1], code, raw)
			}
		}
	}
	if code, raw := w.cy.do(http.MethodPost, "/api/tasks/"+w.atlasTask+"/switch", map[string]any{"agent_kind": "claude"}, nil); code != http.StatusForbidden {
		t.Errorf("a viewer switches = %d %s", code, raw)
	}
}
