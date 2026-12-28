package orchestrator

import (
	"encoding/json"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// A card whose acceptance was refused keeps waiting, so the person can try
// it again. A new proposal for the same issue replaces it: before, it was
// answered with the refused card and recorded nowhere.
func TestANewStartReplacesARefusedCard(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	iss := createTestIssue(t, o, w.project.ID, "Fix the export", IssueInput{})
	ask := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	opus := map[string]any{"named": map[string]any{"model": "claude-opus"}}
	if a := actingTurn(t, o, chatOwner, ask, startIssueCall(iss, opus))[0]; a.failed || a.State != model.ActionWaiting {
		t.Fatalf("the first proposal: %s", a.text)
	}
	refused := lastAction(t, o, chatOwner, ask)
	// The person blocks Opus before they accept: the start is refused, and
	// the card waits on.
	setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{BlockedFamilies: []string{"claude-opus"}})
	if _, err := decide(t, o, chatOwner, ask, refused.ID, "accept"); err == nil {
		t.Fatal("accepted a start of a blocked family")
	}
	if now := lastAction(t, o, chatOwner, ask); now.State != model.ActionWaiting || !strings.Contains(now.Error, "Opus 5.6 is blocked") && !strings.Contains(now.Error, "Opus is blocked") ||
		!strings.Contains(now.Error, "Ask in the chat for another model") {
		t.Fatalf("the refused card: %+v", now)
	}

	a := actingTurn(t, o, chatOwner, ask, startIssueCall(iss, map[string]any{"named": map[string]any{"model": "sonnet"}}))[0]
	if a.failed || a.State != model.ActionWaiting {
		t.Fatalf("the new proposal: %s", a.text)
	}
	acts := actionsIn(settledTurns(t, o, chatOwner, ask))
	if len(acts) != 2 || acts[1].ID == refused.ID || acts[1].State != model.ActionWaiting {
		t.Fatalf("the new proposal was not recorded: %+v", acts)
	}
	if acts[0].ID != refused.ID || acts[0].State == model.ActionWaiting {
		t.Fatalf("the refused card still waits beside it: %+v", acts[0])
	}
	if got, err := decide(t, o, chatOwner, ask, acts[1].ID, "accept"); err != nil || len(got.Tasks) != 1 {
		t.Fatalf("accept the new card: %+v, %v", got, err)
	}
	if task := tasksIn(t, o, w.project.ID); len(task) != 1 || task[0].AgentModel != "claude-sonnet-5-6" {
		t.Fatalf("tasks %+v", task)
	}
}

func named(name string) map[string]any {
	return map[string]any{"named": map[string]any{"model": name}}
}

// Every tool that starts work takes the names people use: its card shows the
// exact version, and the task runs and records that one.
func TestANamedModelOnTheCard(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	ask := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	calls := map[string]func(name string) toolCall{
		startIssueName: func(name string) toolCall {
			return startIssueCall(createTestIssue(t, o, w.project.ID, "Fix "+name, IssueInput{}), named(name))
		},
		startTaskName: func(name string) toolCall { return startTaskCall(w.project.ID, "Task "+name, named(name)) },
		askCodeName:   func(name string) toolCall { return askCall(w.project.ID, "Where is "+name+"?", named(name)) },
	}
	for tool, call := range calls {
		for name, want := range map[string]string{"Claude Opus": "Opus 5.6", "sonnet": "Sonnet 5.6", "claude-opus-5-5": "Opus 5.5"} {
			if a := actingTurn(t, o, chatOwner, ask, call(name))[0]; a.failed || a.State != model.ActionWaiting {
				t.Fatalf("%s %q: %s", tool, name, a.text)
			}
			act := lastAction(t, o, chatOwner, ask)
			var in struct{ Named startNaming }
			if err := json.Unmarshal(act.Input, &in); err != nil || in.Named.Model != want {
				t.Fatalf("%s %q: the card shows %q, %v", tool, name, in.Named.Model, err)
			}
			done, err := decide(t, o, chatOwner, ask, act.ID, "accept")
			if err != nil || len(done.Tasks) != 1 {
				t.Fatalf("%s %q: %+v, %v", tool, name, done, err)
			}
			id := "claude-" + strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(want), " ", "-"), ".", "-")
			if task := taskNow(t, o, done.Tasks[0].ID); task.AgentModel != id || task.Choice == nil || task.Choice.ModelLabel != want {
				t.Fatalf("%s %q: the task runs %q, %+v", tool, name, task.AgentModel, task.Choice)
			}
		}
		before := len(actionsIn(settledTurns(t, o, chatOwner, ask)))
		for name, want := range map[string]string{"Claude": "several models", "Llama": "Possible names"} {
			if a := actingTurn(t, o, chatOwner, ask, call(name))[0]; !a.failed || !strings.Contains(a.text, want) || !strings.Contains(a.text, "Opus 5.6") {
				t.Fatalf("%s %q: %s", tool, name, a.text)
			}
		}
		if now := len(actionsIn(settledTurns(t, o, chatOwner, ask))); now != before {
			t.Fatalf("%s: a refused name made a card", tool)
		}
	}

	setPreferences(t, o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{BlockedFamilies: []string{"claude-opus"}})
	before := len(actionsIn(settledTurns(t, o, chatOwner, ask)))
	if a := actingTurn(t, o, chatOwner, ask, calls[startTaskName]("Opus"))[0]; !a.failed || !strings.Contains(a.text, "Opus is blocked") {
		t.Fatalf("a blocked model: %s", a.text)
	}
	if now := len(actionsIn(settledTurns(t, o, chatOwner, ask))); now != before {
		t.Fatal("a blocked model made a card")
	}
}

// Without a card the exact version is recorded all the same.
func TestANamedModelWithoutACard(t *testing.T) {
	w := newStartWorld(t)
	thread := agentThread(t, w.o, chatOwner, model.AutonomyManage, w.project.ID)
	a := actingTurn(t, w.o, chatOwner, thread, startTaskCall(w.project.ID, "Fix the footer", named("Claude Opus")))[0]
	if task := taskNow(t, w.o, startedID(t, a)); task.AgentModel != "claude-opus-5-6" {
		t.Fatalf("the task runs %q", task.AgentModel)
	}
}

// A start refused before it began, here for a rubric that is gone, makes way
// for a new proposal too. A card nobody refused stands.
func TestAWaitingStartStands(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	iss := createTestIssue(t, o, w.project.ID, "Fix the export", IssueInput{})
	ask := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	rubric := must(o.CreateRubric(t.Context(), w.project.ID, RubricInput{Name: new("Done"), Criteria: &[]string{"It works"}}))(t)
	actingTurn(t, o, chatOwner, ask, startIssueCall(iss, map[string]any{"options": map[string]any{"rubric": rubric.ID}}))
	first := lastAction(t, o, chatOwner, ask)
	actingTurn(t, o, chatOwner, ask, startIssueCall(iss, nil))
	if acts := actionsIn(settledTurns(t, o, chatOwner, ask)); len(acts) != 1 || acts[0].State != model.ActionWaiting {
		t.Fatalf("a card nobody refused: %+v", acts)
	}
	if err := o.DeleteRubric(t.Context(), rubric.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := decide(t, o, chatOwner, ask, first.ID, "accept"); err == nil {
		t.Fatal("accepted a start with a rubric that is gone")
	}
	if now := lastAction(t, o, chatOwner, ask); now.State != model.ActionWaiting || now.Error == "" {
		t.Fatalf("the refused card: %+v", now)
	}
	actingTurn(t, o, chatOwner, ask, startIssueCall(iss, nil))
	acts := actionsIn(settledTurns(t, o, chatOwner, ask))
	if len(acts) != 2 || acts[0].State != model.ActionFailed || acts[1].State != model.ActionWaiting {
		t.Fatalf("after the new proposal: %+v", acts)
	}
}

// A template keeps a family as a family, so its tasks follow the newest version.
func TestANamedModelInATemplate(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	ask := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	save := func(name string) toolCall {
		return libraryCall(saveTemplateName, map[string]any{
			"project_id": w.project.ID, "name": "T " + name, "prompt": "Do it.", "agent_kind": "claude", "agent_model": name})
	}
	for name, want := range map[string]string{"Claude Opus": "claude-opus,newest", "Opus 5.5": "claude-opus-5-5"} {
		if a := libraryTurn(t, o, chatOwner, ask, save(name))[0]; a.failed {
			t.Fatalf("%q: %s", name, a.text)
		}
		var in saveTemplateInput
		if err := json.Unmarshal(lastAction(t, o, chatOwner, ask).Input, &in); err != nil || in.AgentModel == nil || *in.AgentModel != want {
			t.Fatalf("%q: the card has %+v, %v", name, in, err)
		}
	}
	if a := libraryTurn(t, o, chatOwner, ask, save("Claude"))[0]; !a.failed || !strings.Contains(a.text, "several models") {
		t.Fatalf("an unclear name: %s", a.text)
	}
}
