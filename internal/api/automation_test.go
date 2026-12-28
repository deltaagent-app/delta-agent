package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

func TestScheduleAPICRUDAndRunNow(t *testing.T) {
	srv, _, _ := testServerWithHerdr(t)
	repo := t.TempDir()

	var created model.Schedule
	code := doJSON(t, "POST", srv.URL+"/api/schedules", map[string]any{
		"name": "Nightly review", "prompt": "review the repo",
		"repo_path": repo, "agent_kind": "claude", "interval_minutes": 15,
	}, &created)
	if code != http.StatusCreated {
		t.Fatalf("create schedule status = %d (%+v)", code, created)
	}
	if created.ID == "" || created.Name != "Nightly review" || !created.Enabled ||
		created.IntervalMinutes != 15 || created.NextRunAt == nil || created.LastTaskID != "" {
		t.Fatalf("created schedule = %+v", created)
	}
	if created.NextRunAt.Before(time.Now().Add(14 * time.Minute)) {
		t.Fatalf("first next_run_at = %v, want about one interval ahead", created.NextRunAt)
	}

	var list struct {
		Schedules []model.Schedule `json:"schedules"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/schedules", nil, &list); code != http.StatusOK ||
		len(list.Schedules) != 1 || list.Schedules[0].ID != created.ID {
		t.Fatalf("list schedules = %d %+v", code, list.Schedules)
	}

	var got model.Schedule
	if code := doJSON(t, "GET", srv.URL+"/api/schedules/"+created.ID, nil, &got); code != http.StatusOK ||
		got.ID != created.ID || got.NextRunAt == nil {
		t.Fatalf("get schedule = %d %+v", code, got)
	}

	var patched model.Schedule
	if code := doJSON(t, "PATCH", srv.URL+"/api/schedules/"+created.ID,
		map[string]any{"interval_minutes": 30, "name": "Morning review"}, &patched); code != http.StatusOK {
		t.Fatalf("patch schedule status = %d (%+v)", code, patched)
	}
	if patched.Name != "Morning review" || patched.IntervalMinutes != 30 ||
		patched.NextRunAt == nil || patched.NextRunAt.Before(time.Now().Add(29*time.Minute)) {
		t.Fatalf("patched schedule = %+v", patched)
	}

	var ran struct {
		Schedule model.Schedule `json:"schedule"`
		Task     model.TaskView `json:"task"`
	}
	if code := doJSON(t, "POST", srv.URL+"/api/schedules/"+created.ID+"/run", nil, &ran); code != http.StatusOK {
		t.Fatalf("run schedule status = %d (%+v)", code, ran)
	}
	if ran.Task.ID == "" || ran.Task.ScheduleID != created.ID {
		t.Fatalf("run-now task = %+v", ran.Task)
	}
	if ran.Schedule.LastTaskID != ran.Task.ID || ran.Schedule.LastRunAt == nil {
		t.Fatalf("run-now schedule state = %+v", ran.Schedule)
	}
	if patched.NextRunAt == nil || ran.Schedule.NextRunAt == nil ||
		!ran.Schedule.NextRunAt.Equal(*patched.NextRunAt) {
		t.Fatalf("run-now moved next_run_at: before=%v after=%v", patched.NextRunAt, ran.Schedule.NextRunAt)
	}

	var paused model.Schedule
	if code := doJSON(t, "POST", srv.URL+"/api/schedules/"+created.ID+"/pause", nil, &paused); code != http.StatusOK || paused.Enabled {
		t.Fatalf("pause = %d %+v", code, paused)
	}
	var resumed model.Schedule
	if code := doJSON(t, "POST", srv.URL+"/api/schedules/"+created.ID+"/resume", nil, &resumed); code != http.StatusOK ||
		!resumed.Enabled || resumed.NextRunAt == nil || !resumed.NextRunAt.After(time.Now()) {
		t.Fatalf("resume = %d %+v", code, resumed)
	}

	var deleted map[string]any
	if code := doJSON(t, "DELETE", srv.URL+"/api/schedules/"+created.ID, nil, &deleted); code != http.StatusOK ||
		deleted["deleted"] != true {
		t.Fatalf("delete = %d %+v", code, deleted)
	}
	var body errBody
	if code := doJSON(t, "GET", srv.URL+"/api/schedules/"+created.ID, nil, &body); code != http.StatusNotFound {
		t.Fatalf("get deleted schedule = %d", code)
	}
}

// TestSchedulePatchKeepsOmittedWorktree pins the PATCH contract: a body that
// does not name worktree must keep the stored value. The resolver used to
// re-inherit the configured default on every update, so editing only a prompt
// switched a shared-checkout schedule into a worktree one, and the stale
// updated_at hid the change.
func TestSchedulePatchKeepsOmittedWorktree(t *testing.T) {
	srv, _, _ := testServerWithHerdrConfig(t, func(c *config.Config) {
		c.Git.WorktreeRoot = filepath.Join(t.TempDir(), "worktrees")
	})
	repo := t.TempDir()

	var created model.Schedule
	if code := doJSON(t, "POST", srv.URL+"/api/schedules", map[string]any{
		"name": "Sources cleanup", "prompt": "move the sources",
		"repo_path": repo, "agent_kind": "claude", "interval_minutes": 1440,
		"worktree": false,
	}, &created); code != http.StatusCreated || created.Worktree {
		t.Fatalf("create = %d %+v", code, created)
	}

	time.Sleep(5 * time.Millisecond)

	var patched model.Schedule
	if code := doJSON(t, "PATCH", srv.URL+"/api/schedules/"+created.ID,
		map[string]any{"prompt": "move the sources and report absolute paths"}, &patched); code != http.StatusOK {
		t.Fatalf("patch prompt = %d %+v", code, patched)
	}
	if patched.Worktree {
		t.Fatalf("prompt-only PATCH flipped worktree on: %+v", patched)
	}
	if patched.Prompt != "move the sources and report absolute paths" {
		t.Fatalf("prompt not applied: %q", patched.Prompt)
	}
	if !patched.UpdatedAt.After(created.UpdatedAt) {
		t.Fatalf("updated_at = %v, want after %v", patched.UpdatedAt, created.UpdatedAt)
	}

	// PATCH is partial: every field the body did not name must keep its stored
	// value.
	before, after := created, patched
	before.Prompt, after.Prompt = "", ""
	before.UpdatedAt, after.UpdatedAt = time.Time{}, time.Time{}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("prompt-only PATCH changed another field:\nbefore %+v\nafter  %+v", before, after)
	}

	var got model.Schedule
	if code := doJSON(t, "GET", srv.URL+"/api/schedules/"+created.ID, nil, &got); code != http.StatusOK || got.Worktree {
		t.Fatalf("get after patch = %d %+v", code, got)
	}

	// The second reported reproduction: an enabled-only PATCH on a row that is
	// already enabled must not touch worktree either.
	if code := doJSON(t, "PATCH", srv.URL+"/api/schedules/"+created.ID,
		map[string]any{"enabled": true}, &patched); code != http.StatusOK || patched.Worktree {
		t.Fatalf("enabled-only PATCH flipped worktree on: %d %+v", code, patched)
	}
	if code := doJSON(t, "PATCH", srv.URL+"/api/schedules/"+created.ID,
		map[string]any{"worktree": true}, &patched); code != http.StatusOK || !patched.Worktree {
		t.Fatalf("explicit worktree true = %d %+v", code, patched)
	}
	if code := doJSON(t, "PATCH", srv.URL+"/api/schedules/"+created.ID,
		map[string]any{"worktree": false}, &patched); code != http.StatusOK || patched.Worktree {
		t.Fatalf("explicit worktree false = %d %+v", code, patched)
	}
}

// TestScheduleCreateStillInheritsWorktree keeps the create path honest: a new
// schedule without an explicit worktree still takes the configured default.
func TestScheduleCreateStillInheritsWorktree(t *testing.T) {
	srv, _, _ := testServerWithHerdrConfig(t, func(c *config.Config) {
		c.Git.WorktreeRoot = filepath.Join(t.TempDir(), "worktrees")
	})

	var created model.Schedule
	if code := doJSON(t, "POST", srv.URL+"/api/schedules", map[string]any{
		"name": "Inherits", "prompt": "p", "repo_path": t.TempDir(),
		"agent_kind": "claude", "interval_minutes": 60,
	}, &created); code != http.StatusCreated || !created.Worktree {
		t.Fatalf("create = %d %+v, want the configured worktree default", code, created)
	}
}

func TestScheduleAPIValidation(t *testing.T) {
	srv, _, _ := testServerWithHerdr(t)
	repo := t.TempDir()

	var body errBody
	if code := doJSON(t, "POST", srv.URL+"/api/schedules", map[string]any{
		"name": "Bad", "prompt": "p", "repo_path": repo, "interval_minutes": 0,
	}, &body); code != http.StatusBadRequest || body.Error.Code != "invalid_input" {
		t.Fatalf("zero interval = %d %+v", code, body)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/schedules", map[string]any{
		"name": "", "prompt": "p", "repo_path": repo, "interval_minutes": 5,
	}, &body); code != http.StatusBadRequest {
		t.Fatalf("empty name = %d", code)
	}
}

func TestWebhookTestEndpointAndSettings(t *testing.T) {
	received := make(chan []byte, 1)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received <- body
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(hook.Close)

	srv, _, _ := testServerWithHerdrConfig(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = hook.URL
		cfg.Notifications.WebhookFormat = config.WebhookFormatGeneric
		cfg.Notifications.WebhookEvents = []string{"done", "failed"}
	})

	var settings struct {
		WebhookURL     string   `json:"webhook_url"`
		WebhookEvents  []string `json:"webhook_events"`
		WebhookFormat  string   `json:"webhook_format"`
		WebhookEnabled bool     `json:"webhook_enabled"`
		ScheduleCount  int      `json:"schedule_count"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("settings status = %d", code)
	}
	// hook.URL has no path, so redaction leaves scheme and host intact.
	if settings.WebhookURL != hook.URL || !settings.WebhookEnabled ||
		settings.WebhookFormat != "generic" || !strings.Contains(strings.Join(settings.WebhookEvents, ","), "done") ||
		settings.ScheduleCount != 0 {
		t.Fatalf("settings = %+v", settings)
	}

	var result orchestrator.WebhookTestResult
	if code := doJSON(t, "POST", srv.URL+"/api/webhooks/test", nil, &result); code != http.StatusOK ||
		!result.OK || result.Status != http.StatusOK {
		t.Fatalf("webhook test = %d %+v", code, result)
	}
	select {
	case raw := <-received:
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if payload["event"] != "test" {
			t.Fatalf("test payload = %v", payload)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("no webhook payload received")
	}

	// Without a configured URL the test endpoint is invalid input.
	plain, _, _ := testServerWithHerdr(t)
	var body errBody
	if code := doJSON(t, "POST", plain.URL+"/api/webhooks/test", nil, &body); code != http.StatusBadRequest ||
		body.Error.Code != "invalid_input" {
		t.Fatalf("unconfigured webhook test = %d %+v", code, body)
	}
}

func TestDashboardRunCostAndDuration(t *testing.T) {
	srv, _, st := testServerWithHerdr(t)
	ctx := context.Background()
	repo := t.TempDir()
	task := model.Task{
		ID: "tsk_cost", Title: "Costed", Prompt: "p", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskReview,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	started := time.Now().UTC().Add(-90 * time.Second)
	ended := started.Add(60 * time.Second)
	run := model.Run{
		ID: "run_cost", TaskID: task.ID, Attempt: 1, HerdrSession: "test",
		AgentKind: "claude", Status: model.RunEnded, StartedAt: started,
		EndedAt: &ended, LastActivityAt: ended,
		Usage: &model.Usage{CostUSD: 1.25},
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	var dashboard model.Dashboard
	if code := doJSON(t, "GET", srv.URL+"/api/dashboard", nil, &dashboard); code != http.StatusOK {
		t.Fatalf("dashboard status = %d", code)
	}
	found := false
	for _, card := range dashboard.NeedsInput {
		if card.TaskID == task.ID {
			found = true
			if card.CostUSD != 1.25 {
				t.Errorf("cost = %v, want 1.25", card.CostUSD)
			}
			if card.DurationSeconds != 60 {
				t.Errorf("duration = %d, want 60", card.DurationSeconds)
			}
		}
	}
	if !found {
		t.Fatalf("task %s missing from dashboard needs_input: %+v", task.ID, dashboard.NeedsInput)
	}
}

func TestScheduleAPICalendarAndPreview(t *testing.T) {
	srv, _, _ := testServerWithHerdr(t)
	repo := t.TempDir()

	var preview orchestrator.SchedulePreview
	if code := doJSON(t, "POST", srv.URL+"/api/schedules/preview", map[string]any{
		"kind": "calendar", "times": []string{"02:00"}, "weekdays": []string{"mon", "wed"},
		"timezone": "Europe/Amsterdam",
	}, &preview); code != http.StatusOK {
		t.Fatalf("preview status = %d", code)
	}
	if len(preview.NextRuns) != 3 || preview.Timezone != "Europe/Amsterdam" || preview.MissedRun != "skip" {
		t.Fatalf("preview = %+v", preview)
	}
	ams, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	for _, run := range preview.NextRuns {
		local := run.In(ams)
		if local.Format("15:04") != "02:00" || (local.Weekday() != time.Monday && local.Weekday() != time.Wednesday) {
			t.Fatalf("preview run %v is not Mon/Wed 02:00 in Amsterdam", local)
		}
	}

	var created model.Schedule
	if code := doJSON(t, "POST", srv.URL+"/api/schedules", map[string]any{
		"name": "Nightly", "prompt": "p", "repo_path": repo, "agent_kind": "claude",
		"kind": "calendar", "times": []string{"02:00"}, "weekdays": []string{"mon", "wed"},
		"timezone": "Europe/Amsterdam", "missed_run": "run_once",
	}, &created); code != http.StatusCreated {
		t.Fatalf("create calendar schedule = %d", code)
	}
	if created.Kind != "calendar" || created.MissedRun != "run_once" || created.NextRunAt == nil ||
		!created.NextRunAt.Equal(preview.NextRuns[0]) {
		t.Fatalf("created = %+v, want next_run_at %v", created, preview.NextRuns[0])
	}

	// The editor's preview of the saved schedule starts at its stored run.
	if code := doJSON(t, "POST", srv.URL+"/api/schedules/preview", map[string]any{
		"schedule_id": created.ID, "count": 2,
	}, &preview); code != http.StatusOK || len(preview.NextRuns) != 2 ||
		!preview.NextRuns[0].Equal(*created.NextRunAt) {
		t.Fatalf("stored preview = %d %+v", code, preview)
	}

	var body errBody
	if code := doJSON(t, "POST", srv.URL+"/api/schedules/preview", map[string]any{
		"kind": "calendar", "times": []string{"25:00"},
	}, &body); code != http.StatusBadRequest || body.Error.Code != "invalid_input" ||
		!strings.Contains(body.Error.Message, "25:00") {
		t.Fatalf("bad preview = %d %+v", code, body)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/schedules", map[string]any{
		"name": "Forgot kind", "prompt": "p", "repo_path": repo, "times": []string{"02:00"},
	}, &body); code != http.StatusBadRequest || !strings.Contains(body.Error.Message, "calendar") {
		t.Fatalf("times without kind = %d %+v", code, body)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/schedules/preview", map[string]any{
		"schedule_id": "sch_missing",
	}, &body); code != http.StatusNotFound {
		t.Fatalf("preview of a missing schedule = %d", code)
	}
}
