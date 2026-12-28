package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

func protectCall(project string, add, remove []string) toolCall {
	return toolCall{changeProtectedName, map[string]any{"project_id": project, "add": add, "remove": remove, "reason": "Releases come from here."}}
}

// answerAs is a person's answer from a signed-in session of theirs, or from
// something else.
func answerAs(t *testing.T, o *Orchestrator, owner, thread, id string, in AgentDecision, signedIn bool) (*model.AgentAction, error) {
	t.Helper()
	reader, _, err := o.ownerReader(t.Context(), owner, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	reader.SignedIn = signedIn
	return o.AnswerAgentAction(t.Context(), owner, thread, id, in, reader)
}

func accept(t *testing.T, o *Orchestrator, owner, thread, id string) (*model.AgentAction, error) {
	t.Helper()
	return answerAs(t, o, owner, thread, id, AgentDecision{Decision: "accept"}, true)
}

func protect(t *testing.T, o *Orchestrator, project string, names ...string) {
	t.Helper()
	names = append([]string{}, names...)
	if _, err := o.UpdateProject(t.Context(), project, ProjectInput{ProtectedBranches: &names}); err != nil {
		t.Fatal(err)
	}
}

func wantProtected(t *testing.T, o *Orchestrator, project string, want ...string) {
	t.Helper()
	if got := getProject(t, o, project).ProtectedBranches; !slices.Equal(got, want) {
		t.Errorf("protected branches %q, want %q", got, want)
	}
}

// sensitiveSteps are the durable events of sensitive actions, oldest first.
func sensitiveSteps(t *testing.T, o *Orchestrator) (types []string, events []model.TimelineEvent) {
	t.Helper()
	all, err := o.st.ListSettingsEvents(t.Context(), 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range slices.Backward(all) {
		if step, ok := strings.CutPrefix(e.Type, "agent_action."); ok {
			types, events = append(types, step), append(events, e)
		}
	}
	return types, events
}

// allowEverything switches on what lets an agent act without a card.
func allowEverything(t *testing.T, o *Orchestrator, owner string, level model.Autonomy, projects ...string) string {
	t.Helper()
	reader, _, err := o.ownerReader(t.Context(), owner, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	a, err := o.CreateThreadAgent(t.Context(), owner, ThreadAgentInput{Name: "Free " + string(level), ProjectIDs: projects, Autonomy: &level,
		CloseTasks: true, CloseIssues: true, PushBranches: true, PullBranches: true}, reader)
	if err != nil {
		t.Fatal(err)
	}
	th, err := o.CreateThreadFor(t.Context(), owner, "T", a.ID, reader)
	if err != nil {
		t.Fatal(err)
	}
	return th.ID
}

// No level and none of the permissions that skip cards make the change; a
// signed-in admin does.
func TestProtectedBranchesAlwaysWait(t *testing.T) {
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
		for _, free := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, everything allowed %v", level, free), func(t *testing.T) {
				o, _ := projectWorld(t)
				p := createTestProject(t, o, "Atlas", t.TempDir())
				protect(t, o, p.ID, "main", "release/*", "release/1")
				start := agentThread
				if free {
					start = allowEverything
				}
				thread := start(t, o, chatOwner, level, p.ID)
				got := actingTurn(t, o, chatOwner, thread, protectCall(p.ID, []string{"stable"}, []string{"MAIN", "release/1"}))[0]
				if got.failed || got.State != model.ActionWaiting || !strings.Contains(got.Note, "sensitive") {
					t.Fatalf("answer %+v", got)
				}
				wantProtected(t, o, p.ID, "main", "release/*", "release/1")
				card := lastAction(t, o, chatOwner, thread)
				var asked protectedAsked
				if err := json.Unmarshal(card.Input, &asked); err != nil {
					t.Fatal(err)
				}
				// The turn was sent the project's Work as its sources.
				if !card.Sensitive || card.Approval != model.ApprovalWorkText || card.Confirm != "" || card.Title != "Atlas" || card.DecidedAt != nil ||
					!slices.Equal(asked.From, []string{"main", "release/*", "release/1"}) || !slices.Equal(asked.To, []string{"release/*", "stable"}) ||
					!slices.Equal(asked.Added, []string{"stable"}) || !slices.Equal(asked.Removed, []string{"main", "release/1"}) ||
					!slices.Equal(asked.Covered, []string{"release/1"}) || asked.Reason != "Releases come from here." {
					t.Fatalf("card %+v %s", card, card.Input)
				}
				done, err := accept(t, o, chatOwner, thread, card.ID)
				if err != nil || done.State != model.ActionDone || done.DecidedAt == nil || done.CanUndo {
					t.Fatalf("accept: %+v, %v", done, err)
				}
				wantProtected(t, o, p.ID, "release/*", "stable")
				// The same answer again changes nothing.
				if again, err := accept(t, o, chatOwner, thread, card.ID); err != nil || again.State != model.ActionDone {
					t.Fatalf("again: %+v, %v", again, err)
				}
				if _, err := o.UndoAgentAction(t.Context(), chatOwner, thread, card.ID, SourceReader{}); !errors.Is(err, ErrConflict) {
					t.Errorf("undo: %v", err)
				}
				if steps, _ := sensitiveSteps(t, o); !slices.Equal(steps, []string{"proposed", "accepted"}) {
					t.Errorf("recorded %v", steps)
				}
			})
		}
	}
}

// Only a session accepts: not the credential a script or an agent has.
func TestSensitiveNeedsSession(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	actingTurn(t, o, chatOwner, thread, protectCall(p.ID, []string{"main"}, nil))
	card := lastAction(t, o, chatOwner, thread)
	if _, err := answerAs(t, o, chatOwner, thread, card.ID, AgentDecision{Decision: "accept"}, false); !errors.Is(err, ErrSignedInSession) {
		t.Fatalf("without a session: %v", err)
	}
	// The older ways in say nothing about a session, so they do not accept.
	if _, err := decide(t, o, chatOwner, thread, card.ID, "accept"); !errors.Is(err, ErrSignedInSession) {
		t.Fatalf("DecideAgentAction: %v", err)
	}
	for _, in := range []AgentDecision{{Decision: "accept", Options: json.RawMessage(`{}`)}, {Decision: "accept", Confirm: "Atlas"}} {
		if _, err := answerAs(t, o, chatOwner, thread, card.ID, in, true); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	wantProtected(t, o, p.ID)
	if a := lastAction(t, o, chatOwner, thread); a.State != model.ActionWaiting {
		t.Fatalf("the card is %s", a.State)
	}
	// Turning it down changes nothing, so that needs none.
	no, err := decide(t, o, chatOwner, thread, card.ID, "reject")
	if err != nil || no.State != model.ActionRejected || no.DecidedAt == nil {
		t.Fatalf("reject: %+v, %v", no, err)
	}
	if _, err := accept(t, o, chatOwner, thread, card.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("accept after reject: %v", err)
	}
	wantProtected(t, o, p.ID)
	if steps, _ := sensitiveSteps(t, o); !slices.Equal(steps, []string{"proposed", "rejected"}) {
		t.Errorf("recorded %v", steps)
	}
}

// The role is an admin's, for proposing and again for accepting, and the
// record names the person.
func TestProtectedBranchesNeedAdmin(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	admin, operator := twoPeople(t, o)
	ada, bob := admin.UserID, operator.UserID
	his := agentThread(t, o, bob, model.AutonomyAutopilot, p.ID)
	if got := actingTurn(t, o, bob, his, protectCall(p.ID, []string{"main"}, nil))[0]; !got.failed || !strings.Contains(got.text, "only an admin") {
		t.Fatalf("an operator's agent: %+v", got)
	}
	if v := settledTurns(t, o, bob, his); len(actionsIn(v)) != 0 {
		t.Fatalf("stored %+v", actionsIn(v))
	}

	if _, err := o.CreateUser(t.Context(), CreateUserInput{Username: "dee", Role: userauth.RoleAdmin, Password: "dee-password-1"}); err != nil {
		t.Fatal(err)
	}
	thread := agentThread(t, o, ada, model.AutonomyAutopilot, p.ID)
	actingTurn(t, o, ada, thread, protectCall(p.ID, []string{"main"}, nil))
	card := lastAction(t, o, ada, thread)
	setRole := func(role string) {
		t.Helper()
		if _, err := o.UpdateUser(t.Context(), ada, UpdateUserInput{Role: &role}); err != nil {
			t.Fatal(err)
		}
	}
	// The request still says admin; the account does not any more.
	reader, _, err := o.ownerReader(t.Context(), ada, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	reader.SignedIn = true
	setRole(userauth.RoleOperator)
	if _, err := o.AnswerAgentAction(t.Context(), ada, thread, card.ID, AgentDecision{Decision: "accept"}, reader); !errors.Is(err, ErrActionRole) {
		t.Fatalf("a former admin: %v", err)
	}
	wantProtected(t, o, p.ID)
	setRole(userauth.RoleAdmin)
	if done, err := accept(t, o, ada, thread, card.ID); err != nil || done.State != model.ActionDone || done.DecidedBy == "" || done.DecidedByID != ada {
		t.Fatalf("accept: %+v, %v", done, err)
	}
	steps, events := sensitiveSteps(t, o)
	if !slices.Equal(steps, []string{"proposed", "accepted"}) {
		t.Fatalf("recorded %v", steps)
	}
	for _, e := range events {
		raw := mustJSON(t, e.Payload)
		if e.ActorID != ada || e.Payload["project_name"] != "Atlas" || e.Payload["agent"] == "" || !strings.Contains(raw, `"to":["main"]`) || strings.Contains(raw, "Releases") {
			t.Errorf("event %+v", e)
		}
	}
	// It outlives the private thread.
	if err := o.DeleteThread(t.Context(), ada, thread, true); err != nil {
		t.Fatal(err)
	}
	if steps, _ := sensitiveSteps(t, o); len(steps) != 2 {
		t.Errorf("after deleting the thread: %v", steps)
	}
}

// A list that changed after the proposal is not overwritten, and the card does
// not quietly become another change.
func TestProtectedBranchesMoved(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	protect(t, o, p.ID, "main")
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, p.ID)
	actingTurn(t, o, chatOwner, thread, protectCall(p.ID, nil, []string{"main"}))
	card := lastAction(t, o, chatOwner, thread)
	protect(t, o, p.ID, "main", "stable")
	_, err := accept(t, o, chatOwner, thread, card.ID)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "main, stable") {
		t.Fatalf("accept: %v", err)
	}
	wantProtected(t, o, p.ID, "main", "stable")
	if now := lastAction(t, o, chatOwner, thread); now.State != model.ActionWaiting || string(now.Input) != string(card.Input) {
		t.Fatalf("the card is %+v", now)
	}

	// Changed after the check on acceptance: the write itself compares.
	act, err := o.st.DecideAgentAction(t.Context(), chatOwner, thread, card.ID, model.ActionRunning, nil)
	if err != nil {
		t.Fatal(err)
	}
	change := store.ProtectedBranchesChange{Project: p.ID, From: []string{"main"}, To: nil}
	if err := o.st.MakeProtectedBranchesChange(t.Context(), chatOwner, thread, act.ID, change); !errors.Is(err, store.ErrProtectedBranchesChanged) {
		t.Fatalf("write: %v", err)
	}
	wantProtected(t, o, p.ID, "main", "stable")
	if now, _ := o.st.GetAgentAction(t.Context(), chatOwner, thread, card.ID); now.State != model.ActionRunning {
		t.Fatalf("a refused write left it %s", now.State)
	}
	// A server that stops there puts it back on its card, undecided.
	o.recoverAgentActions(t.Context())
	if now := lastAction(t, o, chatOwner, thread); now.State != model.ActionWaiting || now.DecidedAt != nil {
		t.Fatalf("after a restart %+v", now)
	}
	wantProtected(t, o, p.ID, "main", "stable")
}

// An edit of something else that began before keeps the list as it is by now.
func TestProjectEditKeepsProtectedBranches(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	stale := *getProject(t, o, p.ID)
	protect(t, o, p.ID, "main")
	stale.Description = "New"
	if _, err := o.writeProject(t.Context(), &stale, ProjectInput{Description: &stale.Description}); err != nil {
		t.Fatal(err)
	}
	wantProtected(t, o, p.ID, "main")
}

// The same proposal again, in this reply or a later one, is the same card.
func TestProtectedBranchesRepeated(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	c := protectCall(p.ID, []string{"main"}, nil)
	again := protectCall(p.ID, []string{"main"}, nil)
	again.input["reason"] = "In other words."
	actingTurn(t, o, chatOwner, thread, c, c, again)
	actingTurn(t, o, chatOwner, thread, c, toolCall{callToolName, map[string]any{"name": changeProtectedName, "arguments": c.input}})
	acts := actionsIn(settledTurns(t, o, chatOwner, thread))
	if len(acts) != 1 || acts[0].State != model.ActionWaiting {
		t.Fatalf("actions %+v", acts)
	}
	if _, err := accept(t, o, chatOwner, thread, acts[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := actingTurn(t, o, chatOwner, thread, c)[0]; got.State != "nothing_to_do" {
		t.Fatalf("protected already: %+v", got)
	}
}

func TestProtectedBranchesRefusals(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	other := createTestProject(t, o, "Borealis", t.TempDir())
	protect(t, o, p.ID, "main")
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	noReason := protectCall(p.ID, []string{"a"}, nil)
	noReason.input["reason"] = " "
	for name, c := range map[string]toolCall{
		"nothing named":  protectCall(p.ID, nil, nil),
		"no such name":   protectCall(p.ID, nil, []string{"stable"}),
		"both":           protectCall(p.ID, []string{"main"}, []string{"main"}),
		"no branch name": protectCall(p.ID, []string{"two words"}, nil),
		"no reason":      noReason,
		"out of reach":   protectCall(other.ID, []string{"main"}, nil),
	} {
		if got := actingTurn(t, o, chatOwner, thread, c)[0]; !got.failed {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if acts := actionsIn(settledTurns(t, o, chatOwner, thread)); len(acts) != 0 {
		t.Fatalf("stored %+v", acts)
	}
}

// --- the mechanism, with an action only tests have --------------------------------

// testSensitive adds a sensitive action whose plan does all it can to run
// without a card. Its confirmation is the project's name.
func testSensitive(t *testing.T, change func(*agentAction, *actionPlan)) (runs *int) {
	t.Helper()
	runs = new(int)
	a := agentAction{
		name: "erase_everything", area: areaProjects, input: toolInput([]string{"project_id"}, map[string]any{"project_id": projectField}),
		repeats: true,
		made:    func(context.Context, *Orchestrator, string, string, string) (string, error) { return "", nil },
		sensitive: &sensitiveAction{
			allowed: func(r SourceReader) bool { return r.ChangesProjects },
			confirm: func(ctx context.Context, o *Orchestrator, act model.AgentAction) (string, error) {
				p, err := o.getProject(ctx, act.ProjectID)
				if err != nil {
					return "", err
				}
				return p.Name, nil
			},
		},
	}
	a.plan = func(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
		var in struct {
			ProjectID string `json:"project_id"`
		}
		if err := decodeAction(input, &in); err != nil {
			return actionPlan{}, err
		}
		project, err := p.project(ctx, o, in.ProjectID)
		if err != nil {
			return actionPlan{}, err
		}
		plan := actionPlan{project: project.ID, title: project.Name, input: in, run: func(context.Context, string) (string, error) {
			*runs++
			return "", nil
		}}
		if change != nil {
			change(findAgentAction("erase_everything"), &plan)
		}
		return plan, nil
	}
	before := agentActions
	agentActions = append(slices.Clip(slices.Clone(before)), a)
	t.Cleanup(func() { agentActions = before })
	return runs
}

func eraseCall(project string) toolCall {
	return toolCall{"erase_everything", map[string]any{"project_id": project}}
}

// Whatever its plan answers, it waits or it is refused; it never runs.
func TestSensitiveCannotSkipItsCard(t *testing.T) {
	for name, c := range map[string]struct {
		change  func(*agentAction, *actionPlan)
		refused bool
	}{
		"no reason to wait":     {},
		"allowed by the owner":  {change: func(_ *agentAction, p *actionPlan) { p.asks = allowedByOwner }},
		"at a limit":            {change: func(_ *agentAction, p *actionPlan) { p.limit = model.ApprovalKeptFree }},
		"a check that refuses":  {change: func(_ *agentAction, p *actionPlan) { p.check = func(context.Context) error { return conflict("no") } }, refused: true},
		"an Autopilot-only one": {change: func(a *agentAction, _ *actionPlan) { a.autopilot = true }, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			o, _ := projectWorld(t)
			p := createTestProject(t, o, "Atlas", t.TempDir())
			runs := testSensitive(t, c.change)
			thread := allowEverything(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
			got := actingTurn(t, o, chatOwner, thread, eraseCall(p.ID))[0]
			if got.failed != c.refused || !c.refused && got.State != model.ActionWaiting {
				t.Errorf("answer %+v", got)
			}
			if *runs != 0 {
				t.Fatal("it ran without a person")
			}
			if acts := actionsIn(settledTurns(t, o, chatOwner, thread)); c.refused == (len(acts) == 1) {
				t.Errorf("stored %+v", acts)
			}
		})
	}
}

// carryOut is the last door: without a decision on record nothing runs.
func TestSensitiveRunsOnlyDecided(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	runs := testSensitive(t, nil)
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	actingTurn(t, o, chatOwner, thread, eraseCall(p.ID))
	card := lastAction(t, o, chatOwner, thread)
	person, err := o.actionPerson(t.Context(), chatOwner, thread)
	if err != nil {
		t.Fatal(err)
	}
	// Moved to running by something that did not ask the person.
	act, err := o.st.MoveAgentAction(t.Context(), chatOwner, thread, card.ID, model.ActionWaiting, model.ActionRunning, "", "")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := findAgentAction(act.Name).plan(t.Context(), o, person, act.Input)
	if err != nil {
		t.Fatal(err)
	}
	act, err = o.carryOut(t.Context(), person, act, plan, model.ActionFailed)
	if !errors.Is(err, ErrHumanGate) || act.State != model.ActionFailed || *runs != 0 {
		t.Fatalf("%+v, %v, %d runs", act, err, *runs)
	}
}

// The typed confirmation: the server compares it with the text of now.
func TestSensitiveConfirmation(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	runs := testSensitive(t, nil)
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, p.ID)
	actingTurn(t, o, chatOwner, thread, eraseCall(p.ID))
	card := lastAction(t, o, chatOwner, thread)
	if card.Confirm != "Atlas" {
		t.Fatalf("card %+v", card)
	}
	for _, typed := range []string{"", " ", "atlas", "Atla", "Atlas!"} {
		if _, err := answerAs(t, o, chatOwner, thread, card.ID, AgentDecision{Decision: "accept", Confirm: typed}, true); !errors.Is(err, ErrConfirmation) {
			t.Errorf("%q: %v", typed, err)
		}
	}
	if _, err := answerAs(t, o, chatOwner, thread, card.ID, AgentDecision{Decision: "accept", Confirm: "Atlas"}, false); !errors.Is(err, ErrSignedInSession) {
		t.Errorf("typed, without a session: %v", err)
	}
	if a := lastAction(t, o, chatOwner, thread); a.State != model.ActionWaiting || *runs != 0 {
		t.Fatalf("%+v, %d runs", a, *runs)
	}
	// Renamed since: the old name is not it any more.
	name := "Atlas Shop"
	if _, err := o.UpdateProject(t.Context(), p.ID, ProjectInput{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if _, err := answerAs(t, o, chatOwner, thread, card.ID, AgentDecision{Decision: "accept", Confirm: "Atlas"}, true); !errors.Is(err, ErrConfirmation) {
		t.Errorf("the old name: %v", err)
	}
	done, err := answerAs(t, o, chatOwner, thread, card.ID, AgentDecision{Decision: "accept", Confirm: name}, true)
	if err != nil || done.State != model.ActionDone || done.Confirm != "" || *runs != 1 {
		t.Fatalf("%+v, %v, %d runs", done, err, *runs)
	}
}

// A plan that is another change on acceptance than on the card is refused.
func TestSensitivePlanChangedSinceCard(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	calls := 0
	runs := testSensitive(t, func(_ *agentAction, plan *actionPlan) {
		calls++
		plan.input = map[string]any{"project_id": p.ID}
		if calls > 1 {
			plan.input = map[string]any{"project_id": p.ID, "more": true}
		}
	})
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, p.ID)
	actingTurn(t, o, chatOwner, thread, eraseCall(p.ID))
	card := lastAction(t, o, chatOwner, thread)
	if _, err := answerAs(t, o, chatOwner, thread, card.ID, AgentDecision{Decision: "accept", Confirm: "Atlas"}, true); !errors.Is(err, ErrConflict) || *runs != 0 {
		t.Fatalf("%v, %d runs", err, *runs)
	}
}

// Every declared sensitive action names a role, and none brings its own undo.
func TestSensitiveDeclarations(t *testing.T) {
	found := 0
	for _, a := range agentActions {
		if a.sensitive == nil {
			continue
		}
		found++
		if a.sensitive.permits(SourceReader{}) == nil {
			t.Errorf("%s: anyone may accept it", a.name)
		}
		if a.sensitive.allowed == nil || a.plan == nil || a.made == nil || a.undo || a.autopilot {
			t.Errorf("%s is declared wrongly", a.name)
		}
	}
	if found == 0 {
		t.Error("there is no sensitive action")
	}
}
