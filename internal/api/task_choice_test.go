package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
)

type fixedUsage struct{ snap limits.Snapshot }

func (f fixedUsage) Snapshot(context.Context) limits.Snapshot { return f.snap }

// choose over HTTP: a task with its choice, and the typed answer when no
// subscription has room.
func TestCreateTaskWithChoose(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	srv, orch, st := newPhase4Server(t, Options{}, func(c *config.Config) { c.Agents.Allowed = []string{"claude"} })
	person := newPerson(t, srv.URL)
	var atlas, borealis model.Project
	for name, out := range map[string]*model.Project{"Atlas": &atlas, "Borealis": &borealis} {
		if code, raw := person.do(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": name, "path": t.TempDir()}, out); code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", name, code, raw)
		}
	}
	const token = "plt_run_choice-agent"
	ownedRunWithToken(t, st, atlas.ID, atlas.Path, "tsk_choice_agent", token, "")
	agent := agentClient{t: t, base: srv.URL, token: token}
	now := time.Now().UTC()
	resets := now.Add(2 * time.Hour).Truncate(time.Second)
	usage := func(percent float64) {
		orch.SetUsageSource(fixedUsage{limits.Snapshot{GeneratedAt: now, Providers: []limits.Provider{{
			Kind: limits.KindClaude, Label: "Claude", Account: "default", Status: limits.StatusOK, UpdatedAt: &now,
			Windows: []limits.Window{{Key: "weekly", Label: "Weekly", Percent: percent, ResetsAt: &resets}},
		}}}})
	}
	body := map[string]any{
		"prompt": "x", "repo_path": atlas.Path, "project_id": atlas.ID, "autostart": false,
		"choose": map[string]any{"difficulty": "hard", "reason": "changes locking", "named": map[string]any{"subscription": map[string]any{"kind": "claude"}}},
	}
	usage(38)
	var view model.TaskView
	if code, raw := agent.do(http.MethodPost, "/api/tasks", body, &view); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, raw)
	}
	if view.Choice == nil || view.Choice.Limit == nil || view.Choice.Limit.PercentLeft != 62 || view.AgentEffort != "high" {
		t.Fatalf("choice = %+v", view.Choice)
	}
	// Within the agent's own project only.
	other := map[string]any{"prompt": "x", "repo_path": borealis.Path, "project_id": borealis.ID, "choose": body["choose"]}
	agent.wantRefused(http.MethodPost, "/api/tasks", other, http.StatusForbidden, "project_forbidden")

	body["choose"] = map[string]any{"difficulty": "hard", "reason": "changes locking"}
	usage(100)
	code, raw := person.do(http.MethodPost, "/api/tasks", body, nil)
	var answer struct {
		Error struct {
			Code    string `json:"code"`
			Details struct {
				Difficulty    string     `json:"difficulty"`
				ResetsAt      *time.Time `json:"resets_at"`
				Subscriptions []struct {
					Subscription model.UsagePlan `json:"subscription"`
				} `json:"subscriptions"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &answer); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	d := answer.Error.Details
	if code != http.StatusConflict || answer.Error.Code != "no_headroom" || d.Difficulty != "hard" ||
		d.ResetsAt == nil || !d.ResetsAt.Equal(resets) || len(d.Subscriptions) != 1 || d.Subscriptions[0].Subscription.Kind != "claude" {
		t.Fatalf("no room = %d %s", code, raw)
	}
	body["choose"] = map[string]any{"difficulty": "epic", "reason": "x"}
	person.wantRefused(http.MethodPost, "/api/tasks", body, http.StatusBadRequest, "invalid_input")
}
