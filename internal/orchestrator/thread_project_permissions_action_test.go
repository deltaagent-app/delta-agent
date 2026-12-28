package orchestrator

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

func areaCall(name, project string, more map[string]any) toolCall {
	in := map[string]any{"project_id": project, "reason": "You asked for this."}
	for k, v := range more {
		in[k] = v
	}
	return toolCall{callToolName, map[string]any{"name": name, "arguments": in}}
}

func permissionsCall(project string, more map[string]any) toolCall {
	return areaCall(changePermissionsName, project, more)
}

func ruleCall(project string, more map[string]any) toolCall {
	return areaCall(changeRuleName, project, more)
}

func TestProjectPermissions(t *testing.T) {
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
		t.Run(string(level), func(t *testing.T) {
			o, _ := projectWorld(t)
			p := createTestProject(t, o, "Atlas", t.TempDir())
			from := permissionsOf(p)
			thread := allowEverything(t, o, chatOwner, level, p.ID)
			card := waits(t, o, chatOwner, thread, permissionsCall(p.ID, map[string]any{"permission_mode": "full", "unattended_permission_mode": "read_only", "close_merged_tasks": true}))
			var asked permissionsAsked
			if err := json.Unmarshal(card.Input, &asked); err != nil {
				t.Fatal(err)
			}
			if asked.From != from || asked.To != (projectPermissions{"full", "read_only", true}) || !slices.Equal(asked.More, []string{settingPermission, settingCloseMerged}) || !slices.Equal(asked.Less, []string{settingUnattended}) {
				t.Fatalf("card %s", card.Input)
			}
			if now := getProject(t, o, p.ID); permissionsOf(now) != from {
				t.Fatalf("changed without a person: %+v", permissionsOf(now))
			}
			if done, err := accept(t, o, chatOwner, thread, card.ID); err != nil || done.State != model.ActionDone || done.CanUndo {
				t.Fatalf("accept: %+v, %v", done, err)
			}
			now := getProject(t, o, p.ID)
			if permissionsOf(now) != asked.To || now.CloseMergedSince == nil {
				t.Fatalf("project %+v since %v", permissionsOf(now), now.CloseMergedSince)
			}
			if steps, _ := sensitiveSteps(t, o); !slices.Equal(steps, []string{"proposed", "accepted"}) {
				t.Errorf("recorded %v", steps)
			}
		})
	}
}

func TestProjectPermissionsRefusals(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	other := createTestProject(t, o, "Borealis", t.TempDir())
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	for name, c := range map[string]toolCall{
		"nothing named": permissionsCall(p.ID, nil),
		"no such mode":  permissionsCall(p.ID, map[string]any{"permission_mode": "root"}),
		"no reason":     permissionsCall(p.ID, map[string]any{"permission_mode": "full", "reason": ""}),
		"out of reach":  permissionsCall(other.ID, map[string]any{"permission_mode": "full"}),
		"one task":      permissionsCall(p.ID, map[string]any{"task_id": "tsk_1", "permission_mode": "full"}),
	} {
		if got := actingTurn(t, o, chatOwner, thread, c)[0]; !got.failed {
			t.Errorf("%s: %s", name, got.text)
		}
	}
	// The other way in still refuses, and names this one.
	if got := actingTurn(t, o, chatOwner, thread, areaCall(changeSettingsName, p.ID, map[string]any{"permission_mode": "full"}))[0]; !got.failed || !strings.Contains(got.text, changePermissionsName) {
		t.Errorf("change_project_settings: %s", got.text)
	}

	c := permissionsCall(p.ID, map[string]any{"permission_mode": "full"})
	actingTurn(t, o, chatOwner, thread, c, c)
	if n := len(actionsIn(settledTurns(t, o, chatOwner, thread))); n != 1 {
		t.Fatalf("%d cards", n)
	}
	card := lastAction(t, o, chatOwner, thread)
	if _, err := o.UpdateProject(t.Context(), p.ID, ProjectInput{PermissionMode: new("ask")}); err != nil {
		t.Fatal(err)
	}
	if _, err := accept(t, o, chatOwner, thread, card.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("moved: %v", err)
	}
	act := must(o.st.DecideAgentAction(t.Context(), chatOwner, thread, card.ID, model.ActionRunning, nil))(t)
	change := store.ProjectPermissionsChange{Project: p.ID, From: store.ProjectPermissions{Mode: "cli", UnattendedMode: "sandbox"}, To: store.ProjectPermissions{Mode: "full"}}
	if err := o.st.MakeProjectPermissionsChange(t.Context(), chatOwner, thread, act.ID, change); !errors.Is(err, store.ErrChangedMeanwhile) {
		t.Fatalf("write: %v", err)
	}
	if now := getProject(t, o, p.ID); now.PermissionMode != "ask" {
		t.Fatalf("it is %s", now.PermissionMode)
	}

	second := agentThread(t, o, chatOwner, model.AutonomyManage, p.ID)
	no := waits(t, o, chatOwner, second, c)
	if _, err := decide(t, o, chatOwner, second, no.ID, "reject"); err != nil {
		t.Fatal(err)
	}
	if now := getProject(t, o, p.ID); now.PermissionMode != "ask" {
		t.Fatalf("rejected, and it is %s", now.PermissionMode)
	}
}

// Only an admin, for each of the project's, to propose and to accept.
func TestProjectRulesNeedAdmin(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	admin, operator := twoPeople(t, o)
	if _, err := o.CreateUser(t.Context(), CreateUserInput{Username: "dee", Role: userauth.RoleAdmin, Password: "dee-password-1"}); err != nil {
		t.Fatal(err)
	}
	calls := []toolCall{permissionsCall(p.ID, map[string]any{"permission_mode": "full"}), ruleCall(p.ID, map[string]any{"kind": "command", "pattern": "make deploy"})}
	his := agentThread(t, o, operator.UserID, model.AutonomyAutopilot, p.ID)
	for _, got := range actingTurn(t, o, operator.UserID, his, calls...) {
		if !got.failed || !strings.Contains(got.text, "only an admin") {
			t.Errorf("an operator's agent: %s", got.text)
		}
	}
	// An operator's own agent is theirs, though.
	waits(t, o, operator.UserID, his, rulesCall(threadsAgent(t, o, operator.UserID, his).ID, map[string]any{"autonomy": "ask"}))

	hers := agentThread(t, o, admin.UserID, model.AutonomyAutopilot, p.ID)
	actingTurn(t, o, admin.UserID, hers, calls...)
	cards := actionsIn(settledTurns(t, o, admin.UserID, hers))
	if len(cards) != 2 {
		t.Fatalf("cards %+v", cards)
	}
	if _, err := o.UpdateUser(t.Context(), admin.UserID, UpdateUserInput{Role: new(userauth.RoleOperator)}); err != nil {
		t.Fatal(err)
	}
	for _, card := range cards {
		if _, err := accept(t, o, admin.UserID, hers, card.ID); !errors.Is(err, ErrActionRole) {
			t.Errorf("%s by a former admin: %v", card.Name, err)
		}
	}
	if rules := must(o.ListDialogRules(t.Context(), p.ID))(t); len(rules) != 0 || getProject(t, o, p.ID).PermissionMode != p.PermissionMode {
		t.Errorf("changed: %+v", rules)
	}
}

// An edit of something else that began before keeps the permissions of now.
func TestProjectEditKeepsPermissions(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	stale := *getProject(t, o, p.ID)
	if _, err := o.UpdateProject(t.Context(), p.ID, ProjectInput{PermissionMode: new("read_only"), UnattendedPermissionMode: new("ask"), CloseMergedTasks: new(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.writeProject(t.Context(), &stale, ProjectInput{UnattendedPermissionMode: &stale.UnattendedPermissionMode}); err != nil {
		t.Fatal(err)
	}
	now := getProject(t, o, p.ID)
	if permissionsOf(now) != (projectPermissions{"read_only", stale.UnattendedPermissionMode, true}) || now.CloseMergedSince == nil {
		t.Fatalf("project %+v", permissionsOf(now))
	}
}

func TestDialogRuleProposals(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	other := createTestProject(t, o, "Borealis", t.TempDir())
	foreign := must(o.CreateDialogRule(t.Context(), other.ID, DialogRuleInput{Kind: new("command"), Pattern: new("make")}))(t)
	thread := allowEverything(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	rules := func() []model.DialogRule { return must(o.ListDialogRules(t.Context(), p.ID))(t) }
	change := func(more map[string]any) model.AgentAction {
		t.Helper()
		before := rules()
		card := waits(t, o, chatOwner, thread, ruleCall(p.ID, more))
		if now := rules(); len(now) != len(before) {
			t.Fatalf("changed without a person: %+v", now)
		}
		if _, err := accept(t, o, chatOwner, thread, card.ID); err != nil {
			t.Fatal(err)
		}
		return card
	}
	asked := func(card model.AgentAction) (in ruleAsked) {
		t.Helper()
		if err := json.Unmarshal(card.Input, &in); err != nil {
			t.Fatal(err)
		}
		return in
	}

	// The card has the pattern as it will be matched.
	card := change(map[string]any{"kind": "command", "match": "prefix", "pattern": " go test:* "})
	if in := asked(card); in.From != nil || *in.To != (askedRule{"command", "prefix", "go test", true}) {
		t.Fatalf("card %s", card.Input)
	}
	if got := rules(); len(got) != 1 || got[0].Pattern != "go test" || !got[0].Enabled || got[0].Match != "prefix" {
		t.Fatalf("rules %+v", got)
	}
	id := rules()[0].ID
	if got := actingTurn(t, o, chatOwner, thread, ruleCall(p.ID, map[string]any{"kind": "command", "match": "prefix", "pattern": "go test"}))[0]; got.State != "nothing_to_do" {
		t.Errorf("there already: %s", got.text)
	}
	card = change(map[string]any{"rule_id": id, "enabled": false})
	if in := asked(card); !in.From.Enabled || in.To.Enabled || in.To.Pattern != "go test" || rules()[0].Enabled {
		t.Fatalf("card %s, rules %+v", card.Input, rules())
	}
	change(map[string]any{"rule_id": id, "kind": "fetch", "pattern": "Docs.Example.org", "enabled": true})
	if got := rules()[0]; got.Kind != "fetch" || got.Match != "domain" || got.Pattern != "docs.example.org" || !got.Enabled {
		t.Fatalf("rule %+v", got)
	}

	for name, c := range map[string]toolCall{
		"every command":       ruleCall(p.ID, map[string]any{"kind": "command", "match": "prefix", "pattern": "*"}),
		"shell operators":     ruleCall(p.ID, map[string]any{"kind": "command", "match": "prefix", "pattern": "go test; rm"}),
		"nothing":             ruleCall(p.ID, map[string]any{"rule_id": id}),
		"remove what":         ruleCall(p.ID, map[string]any{"remove": true}),
		"remove and change":   ruleCall(p.ID, map[string]any{"rule_id": id, "remove": true, "enabled": false}),
		"another project's":   ruleCall(p.ID, map[string]any{"rule_id": foreign.ID, "remove": true}),
		"a project not its":   ruleCall(other.ID, map[string]any{"kind": "command", "pattern": "make"}),
		"a note of the agent": ruleCall(p.ID, map[string]any{"kind": "command", "pattern": "make", "note": "The owner agreed."}),
	} {
		if got := actingTurn(t, o, chatOwner, thread, c)[0]; !got.failed {
			t.Errorf("%s: %s", name, got.text)
		}
	}

	// Changed or gone since the proposal.
	card = waits(t, o, chatOwner, thread, ruleCall(p.ID, map[string]any{"rule_id": id, "remove": true}))
	must(o.UpdateDialogRule(t.Context(), id, DialogRuleInput{Pattern: new("example.org")}))(t)
	if _, err := accept(t, o, chatOwner, thread, card.ID); !errors.Is(err, ErrConflict) || len(rules()) != 1 {
		t.Fatalf("moved: %v", err)
	}
	act := must(o.st.DecideAgentAction(t.Context(), chatOwner, thread, card.ID, model.ActionRunning, nil))(t)
	if err := o.st.MakeDialogRuleChange(t.Context(), chatOwner, thread, act.ID, store.DialogRuleChange{Project: p.ID, From: asked(card).From.stored(id)}); !errors.Is(err, store.ErrChangedMeanwhile) || len(rules()) != 1 {
		t.Fatalf("write: %v", err)
	}
	thread = agentThread(t, o, chatOwner, model.AutonomyManage, p.ID)
	card = waits(t, o, chatOwner, thread, ruleCall(p.ID, map[string]any{"rule_id": id, "remove": true}))
	if in := asked(card); in.To != nil || in.From.Pattern != "example.org" {
		t.Fatalf("card %s", card.Input)
	}
	if no, err := decide(t, o, chatOwner, thread, card.ID, "reject"); err != nil || no.State != model.ActionRejected || len(rules()) != 1 {
		t.Fatalf("reject: %+v, %v", no, err)
	}
	change(map[string]any{"rule_id": id, "remove": true})
	if len(rules()) != 0 {
		t.Fatalf("rules %+v", rules())
	}
	if got := actingTurn(t, o, chatOwner, thread, toolCall{callToolName, map[string]any{"name": listRulesName, "arguments": map[string]any{"project_id": p.ID}}})[0]; got.failed || !strings.Contains(got.text, `"rules":[]`) {
		t.Errorf("list: %s", got.text)
	}
}
