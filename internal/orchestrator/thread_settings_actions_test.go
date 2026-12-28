package orchestrator

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
)

func projectSettingsCall(project string, fields map[string]any) toolCall {
	in := map[string]any{"project_id": project}
	for k, v := range fields {
		in[k] = v
	}
	return toolCall{changeSettingsName, in}
}

func cardChanges(t *testing.T, a model.AgentAction) map[string][2]any {
	t.Helper()
	var in settingsAsked
	if err := json.Unmarshal(a.Input, &in); err != nil {
		t.Fatal(err)
	}
	out := map[string][2]any{}
	for _, c := range in.Changes {
		out[c.Field] = [2]any{c.From, c.To}
	}
	return out
}

func getProject(t *testing.T, o *Orchestrator, id string) *model.Project {
	t.Helper()
	p, err := o.GetProject(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Every level puts a change of settings on a card with the old and the new
// values, and nothing changes before it is accepted.
func TestChangeSettingsAlwaysWaits(t *testing.T) {
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
		t.Run(string(level), func(t *testing.T) {
			o, _ := projectWorld(t)
			p := createTestProject(t, o, "Atlas", t.TempDir())
			thread := agentThread(t, o, chatOwner, level, p.ID)
			got := actingTurn(t, o, chatOwner, thread, projectSettingsCall(p.ID, map[string]any{
				"name": "Atlas Shop", "description": "", "modules": map[string]any{"issues": false, "library": nil},
			}))[0]
			if got.State != model.ActionWaiting {
				t.Fatalf("answer %+v", got)
			}
			card := lastAction(t, o, chatOwner, thread)
			// What is so already is no change.
			want := map[string][2]any{"name": {"Atlas", "Atlas Shop"}, "modules.issues": {nil, false}}
			if card.Approval != model.ApprovalSetting || !reflect.DeepEqual(cardChanges(t, card), want) {
				t.Fatalf("card %s %s", card.Approval, card.Input)
			}
			if now := getProject(t, o, p.ID); now.Name != "Atlas" || len(now.Modules) != 0 {
				t.Fatalf("changed before approval: %+v", now)
			}
			done, err := accept(t, o, chatOwner, thread, card.ID)
			if err != nil || done.State != model.ActionDone {
				t.Fatalf("accept: %+v, %v", done, err)
			}
			if now := getProject(t, o, p.ID); now.Name != "Atlas Shop" || !reflect.DeepEqual(now.Modules, map[string]bool{"issues": false}) {
				t.Fatalf("after approval: %+v", now)
			}
		})
	}
}

func TestChangeSettingsRejected(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	actingTurn(t, o, chatOwner, thread, projectSettingsCall(p.ID, map[string]any{"archived": true}))
	card := lastAction(t, o, chatOwner, thread)
	got, err := decide(t, o, chatOwner, thread, card.ID, "reject")
	if err != nil || got.State != model.ActionRejected || getProject(t, o, p.ID).Archived {
		t.Fatalf("reject: %+v, %v", got, err)
	}
}

// An archived project can be brought back.
func TestChangeSettingsUnarchives(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	yes := true
	if _, err := o.UpdateProject(t.Context(), p.ID, ProjectInput{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	actingTurn(t, o, chatOwner, thread, projectSettingsCall(p.ID, map[string]any{"archived": false}))
	card := lastAction(t, o, chatOwner, thread)
	if got, err := accept(t, o, chatOwner, thread, card.ID); err != nil || got.State != model.ActionDone || getProject(t, o, p.ID).Archived {
		t.Fatalf("accept: %+v, %v", got, err)
	}
}

// A value that changed before the card was accepted is not overwritten: the
// card asks again with the value of now.
func TestChangeSettingsValueMovedBeforeApproval(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	actingTurn(t, o, chatOwner, thread, projectSettingsCall(p.ID, map[string]any{"name": "Atlas Shop", "description": "Maps."}))
	card := lastAction(t, o, chatOwner, thread)
	if _, err := o.UpdateProject(t.Context(), p.ID, ProjectInput{Name: strp("Atlas Two")}); err != nil {
		t.Fatal(err)
	}
	got, err := accept(t, o, chatOwner, thread, card.ID)
	if err != nil || got.State != model.ActionWaiting || got.Error == "" {
		t.Fatalf("accept: %+v, %v", got, err)
	}
	if now := getProject(t, o, p.ID); now.Name != "Atlas Two" || now.Description != "" {
		t.Fatalf("overwritten: %+v", now)
	}
	if c := cardChanges(t, *got); !reflect.DeepEqual(c["name"], [2]any{"Atlas Two", "Atlas Shop"}) {
		t.Fatalf("card %s", got.Input)
	}
	got, err = accept(t, o, chatOwner, thread, card.ID)
	if now := getProject(t, o, p.ID); err != nil || got.State != model.ActionDone || now.Name != "Atlas Shop" || now.Description != "Maps." {
		t.Fatalf("accept again: %+v, %v", got, err)
	}
}

func TestChangeSpendLimits(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)

	actingTurn(t, o, chatOwner, thread, toolCall{changeLimitsName, map[string]any{"project_id": p.ID, "monthly_limit_cents": 5000}})
	card := lastAction(t, o, chatOwner, thread)
	// Another edit of the same limit before approval: the card asks again.
	status, err := o.ProjectCostStatus(t.Context(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	other := int64(900)
	if err := o.SetProjectCostPolicy(t.Context(), p.ID, status.Revision, model.ProjectCostPolicy{MonthlyLimitCents: &other}); err != nil {
		t.Fatal(err)
	}
	got, err := accept(t, o, chatOwner, thread, card.ID)
	if err != nil || got.State != model.ActionWaiting || !reflect.DeepEqual(cardChanges(t, *got)["monthly_limit_cents"], [2]any{float64(900), float64(5000)}) {
		t.Fatalf("accept: %+v, %v", got, err)
	}
	if got, err = accept(t, o, chatOwner, thread, card.ID); err != nil || got.State != model.ActionDone {
		t.Fatalf("accept again: %+v, %v", got, err)
	}
	if status, err = o.ProjectCostStatus(t.Context(), p.ID); err != nil || *status.MonthlyLimitCents != 5000 {
		t.Fatalf("limit %+v, %v", status, err)
	}

	// All projects together, set and removed again.
	for _, to := range []any{1200, nil} {
		actingTurn(t, o, chatOwner, thread, toolCall{changeLimitsName, map[string]any{"daily_limit_cents": to}})
		card = lastAction(t, o, chatOwner, thread)
		if got, err = accept(t, o, chatOwner, thread, card.ID); err != nil || got.State != model.ActionDone {
			t.Fatalf("accept %v: %+v, %v", to, got, err)
		}
		spend, err := o.SpendStatus(t.Context())
		if err != nil || (to == nil) != (spend.DailyLimitCents == nil) {
			t.Fatalf("after %v: %+v, %v", to, spend.DailyLimitCents, err)
		}
	}

	bad := actingTurn(t, o, chatOwner, thread,
		toolCall{changeLimitsName, map[string]any{"project_id": p.ID, "task_limit_cents": 0}},
		toolCall{changeLimitsName, map[string]any{"project_id": p.ID, "daily_limit_cents": 5}},
		toolCall{changeLimitsName, map[string]any{"alert_percent": 100}},
	)
	for i, a := range bad {
		if !a.failed {
			t.Errorf("call %d: %+v", i, a)
		}
	}
}

// The person's own settings are refused with the exact place to change them.
func TestSettingsThatStayWithThePerson(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	for field, link := range map[string]string{
		"permission_mode":            "/work?project=" + p.ID + "&setting=permission_mode",
		"unattended_permission_mode": "/work?project=" + p.ID + "&setting=unattended_permission_mode",
		"protected_branches":         "/work?project=" + p.ID + "&setting=protected_branches",
		"close_merged_tasks":         "/work?project=" + p.ID + "&setting=close_merged_tasks",
		"runner_id":                  "/work?project=" + p.ID + "&setting=runner",
		"extra_usage":                "/insights/projects?project=" + p.ID + "&setting=extra_usage",
		"delete":                     "/work?setting=delete_project",
		"issue_tracker":              "/issues?project=" + p.ID + "&setting=issue_tracker",
		"import":                     "/library?project=" + p.ID + "&setting=import",
	} {
		for _, name := range []string{changeSettingsName, changeLimitsName} {
			got := actingTurn(t, o, chatOwner, thread, toolCall{name, map[string]any{"project_id": p.ID, field: "x"}})[0]
			if !got.failed || !strings.Contains(got.text, strings.ReplaceAll(link, "&", `\u0026`)) && !strings.Contains(got.text, link) {
				t.Errorf("%s %s: %s", name, field, got.text)
			}
		}
	}
	if acts := actionsIn(settledTurns(t, o, chatOwner, thread)); len(acts) != 0 {
		t.Fatalf("cards %+v", acts)
	}
	read := actingTurn(t, o, chatOwner, thread, toolCall{"get_project_settings", map[string]any{"project_id": p.ID}})[0]
	for _, want := range []string{`"permission_mode"`, "setting=protected_branches", `"limits_of_all_projects"`, `"monthly_limit_cents"`} {
		if read.failed || !strings.Contains(read.text, want) {
			t.Errorf("read lacks %s: %s", want, read.text)
		}
	}
	if strings.Contains(read.text, p.Path) {
		t.Errorf("the read names the folder: %s", read.text)
	}
}

// Only an admin proposes and accepts; others can still read what they reach.
func TestChangeSettingsNeedsAnAdmin(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	limited := limitedPerson(t, o, userauth.RoleOperator, model.ProjectGrant{ProjectID: p.ID, Role: userauth.RoleOperator})
	users, err := o.st.ListUsers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]string{}
	for _, u := range users {
		byName[u.Username] = u.ID
	}
	calls := []toolCall{
		projectSettingsCall(p.ID, map[string]any{"name": "Mine"}),
		{changeLimitsName, map[string]any{"project_id": p.ID, "monthly_limit_cents": 1}},
		{changeLimitsName, map[string]any{"monthly_limit_cents": 1}},
	}
	for who, owner := range map[string]string{"an operator": byName["bob"], "a limited operator": limited} {
		thread := agentThread(t, o, owner, model.AutonomyAutopilot, p.ID)
		for _, got := range actingTurn(t, o, owner, thread, calls...) {
			if !got.failed || !strings.Contains(got.text, "only an admin") {
				t.Errorf("%s: %+v", who, got)
			}
		}
		read := actingTurn(t, o, owner, thread, toolCall{"get_project_settings", map[string]any{"project_id": p.ID}})[0]
		sees := strings.Contains(read.text, "limits_of_all_projects")
		if read.failed || sees != (who == "an operator") {
			t.Errorf("%s reads: %s", who, read.text)
		}
	}

	if _, err := o.CreateUser(t.Context(), CreateUserInput{Username: "dee", Role: userauth.RoleAdmin, Password: "dee-password-1"}); err != nil {
		t.Fatal(err)
	}
	admin := byName["ada"]
	thread := agentThread(t, o, admin, model.AutonomyAutopilot, p.ID)
	actingTurn(t, o, admin, thread, calls[2])
	card := lastAction(t, o, admin, thread)
	role := userauth.RoleOperator
	if _, err := o.UpdateUser(t.Context(), admin, UpdateUserInput{Role: &role}); err != nil {
		t.Fatal(err)
	}
	if _, err := accept(t, o, admin, thread, card.ID); !errors.Is(err, ErrActionRole) {
		t.Fatalf("accepted after losing the role: %v", err)
	}
	if spend, err := o.SpendStatus(t.Context()); err != nil || spend.MonthlyLimitCents != nil {
		t.Fatalf("limit %+v, %v", spend.MonthlyLimitCents, err)
	}
}
