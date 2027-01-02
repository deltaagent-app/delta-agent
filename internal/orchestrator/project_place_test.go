//go:build unix

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/model"
)

// noChoice fails unless err asks for the choice and names both values.
func noChoice(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), `"sandbox"`) || !strings.Contains(err.Error(), `"host"`) {
		t.Errorf("%s: %v", what, err)
	}
}

// Every way to create a project asks for sandbox or host, and makes nothing
// without it.
func TestEveryNewProjectNeedsTheChoice(t *testing.T) {
	o, root := projectWorld(t)
	cfg := *o.conf()
	cfg.Storage.DataDir = t.TempDir()
	o.cfg.Store(&cfg)
	fake := newFakeClone(o)
	ctx := t.Context()
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot)
	reader, _, err := o.ownerReader(ctx, chatOwner, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	actingTurn(t, o, chatOwner, thread, createProjectCall(map[string]any{"start": "new_folder", "name": "Atlas"}))
	folder := lastAction(t, o, chatOwner, thread).ID
	actingTurn(t, o, chatOwner, thread, cloneCall("folder", "pulse"))
	clone := lastAction(t, o, chatOwner, thread).ID
	planThread := agentThread(t, o, chatOwner, model.AutonomyAutopilot)
	plan := drafted(t, o, chatOwner, planThread, draftWithProject(map[string]any{"start": "new_folder", "name": "Orbit"}, threeSteps()...))

	for _, choice := range []string{"", " ", "outside", "Sandbox", "vm"} {
		_, err := o.CreateProject(ctx, ProjectInput{RunsIn: choice, Name: strp("Atlas"), Path: strp("atlas"), NewFolder: true})
		noChoice(t, "a new folder with "+choice, err)
		_, err = o.CreateProject(ctx, ProjectInput{RunsIn: choice, Name: strp("Atlas"), Path: strp(t.TempDir())})
		noChoice(t, "a folder with "+choice, err)
		_, err = o.CreateSampleProject(ctx, SampleInput{RunsIn: choice})
		noChoice(t, "the sample with "+choice, err)
		_, err = o.StartClone(ctx, CloneInput{RunsIn: choice, URL: atlasURL})
		noChoice(t, "a clone with "+choice, err)
		for _, id := range []string{folder, clone} {
			_, err = o.AnswerAgentAction(ctx, chatOwner, thread, id, AgentDecision{Decision: "accept", RunsIn: choice}, reader)
			noChoice(t, "a card with "+choice, err)
		}
		_, err = o.ApproveThreadPlan(ctx, chatOwner, planThread, plan.ID, PlanApproval{Revision: plan.Revision, RunsIn: choice}, reader)
		noChoice(t, "a plan with "+choice, err)
	}
	noProjectMade(t, o, thread, root)
	if left := entries(t, filepath.Join(cfg.Storage.DataDir, "samples")); len(left) != 0 {
		t.Errorf("the sample left %v", left)
	}
	select {
	case <-fake.started:
		t.Error("a clone started")
	default:
	}
	// The card still waits, for an answer with the choice.
	act, err := o.AnswerAgentAction(ctx, chatOwner, thread, folder, AgentDecision{Decision: "accept", RunsIn: "host"}, reader)
	if err != nil || act.State != model.ActionDone || act.Project == nil {
		t.Fatalf("accepted = %+v, %v", act, err)
	}
}

// A project is made in the sandbox only where that can start, and on the host
// anyway. No way to create one falls back to the other.
func TestANewProjectInTheSandboxNeedsAnEngine(t *testing.T) {
	o, root := projectWorld(t)
	cfg := *o.conf()
	cfg.Storage.DataDir = t.TempDir()
	cfg.Container.Enabled = false
	o.cfg.Store(&cfg)
	old := sandboxBwrap
	sandboxBwrap = filepath.Join(t.TempDir(), "no-bwrap")
	t.Cleanup(func() { sandboxBwrap = old })
	ctx := t.Context()
	thread := agentThread(t, o, chatOwner, model.AutonomyManage)
	reader, _, err := o.ownerReader(ctx, chatOwner, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	actingTurn(t, o, chatOwner, thread, createProjectCall(map[string]any{"start": "new_folder", "name": "Atlas"}))
	card := lastAction(t, o, chatOwner, thread).ID
	planThread := agentThread(t, o, chatOwner, model.AutonomyManage)
	plan := drafted(t, o, chatOwner, planThread, draftWithProject(map[string]any{"start": "new_folder", "name": "Orbit"}, threeSteps()...))
	refused := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "the sandbox cannot start there") {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err = o.CreateProject(ctx, ProjectInput{RunsIn: "sandbox", Name: strp("Atlas"), Path: strp("atlas"), NewFolder: true})
	refused("a new folder", err)
	_, err = o.CreateSampleProject(ctx, SampleInput{RunsIn: "sandbox"})
	refused("the sample", err)
	_, err = o.StartClone(ctx, CloneInput{RunsIn: "sandbox", URL: atlasURL})
	refused("a clone", err)
	_, err = o.AnswerAgentAction(ctx, chatOwner, thread, card, AgentDecision{Decision: "accept", RunsIn: "sandbox"}, reader)
	refused("a card", err)
	_, err = o.ApproveThreadPlan(ctx, chatOwner, planThread, plan.ID, PlanApproval{Revision: plan.Revision, RunsIn: "sandbox"}, reader)
	refused("a plan", err)
	noProjectMade(t, o, thread, root)
	if left := entries(t, filepath.Join(cfg.Storage.DataDir, "samples")); len(left) != 0 {
		t.Errorf("the sample left %v", left)
	}
	places, err := o.ProjectPlaces(ctx, Human, PlaceInput{})
	if err != nil || !places.Blocked || places.Engine.Status != health.Fail || places.Engine.Fix == nil {
		t.Errorf("places = %+v, %v", places, err)
	}
	if p, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Atlas"), Path: strp(t.TempDir())}); err != nil || p.Sandbox {
		t.Errorf("on the host = %+v, %v", p, err)
	}
}

// The choice is made once: an update of the project cannot carry it, and an
// agent neither reads what it needs nor makes it.
func TestTheChoiceIsNoSetting(t *testing.T) {
	o, _ := projectWorld(t)
	ctx := t.Context()
	p := createTestProject(t, o, "Atlas", t.TempDir())
	if _, err := o.UpdateProject(ctx, p.ID, ProjectInput{RunsIn: "sandbox"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an update: %v", err)
	}
	for name, c := range map[string]Caller{"a task's agent": AgentCaller("tsk_1"), "Agent mode": {Agent: true, thread: true}} {
		if _, err := o.ProjectPlaces(ctx, c, PlaceInput{}); !errors.Is(err, ErrHumanGate) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A card that makes no project has no such choice.
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, p.ID)
	actingTurn(t, o, chatOwner, thread, createIssueCall(p.ID, "Export"))
	reader, _, err := o.ownerReader(ctx, chatOwner, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	id := lastAction(t, o, chatOwner, thread).ID
	if _, err := o.AnswerAgentAction(ctx, chatOwner, thread, id, AgentDecision{Decision: "accept", RunsIn: "host"}, reader); !errors.Is(err, ErrInvalid) {
		t.Errorf("an issue: %v", err)
	}
}

func TestProjectPlacesOfARunner(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled = true })
	ctx := context.Background()
	for name, in := range map[string]PlaceInput{
		"both":              {RunnerID: "rnr_a", RunnerPool: true},
		"an unknown runner": {RunnerID: "rnr_gone"},
		"a bad label":       {RunnerPool: true, RunnerLabels: []string{"a b"}},
	} {
		if _, err := o.ProjectPlaces(ctx, Human, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Nobody in the pool answers: it may still be chosen.
	places, err := o.ProjectPlaces(ctx, Human, PlaceInput{RunnerPool: true})
	if err != nil || places.Blocked || places.Engine.Status != health.Warn || !places.Containers {
		t.Errorf("an empty pool = %+v, %v", places, err)
	}
	raw, err := json.Marshal(places)
	if err != nil || !strings.Contains(string(raw), `"blocked":false`) {
		t.Errorf("as JSON: %s, %v", raw, err)
	}
}

// What a database of an older build says about the host reads as the host, and
// the reason of an exception as the note.
func TestOldStatesOfTheHost(t *testing.T) {
	m := newMovingProject(t)
	ctx := context.Background()
	m.move(t, SandboxMoveInput{To: model.SandboxStateOn})
	m.move(t, SandboxMoveInput{To: model.SandboxStateHost, Note: strp("x")})
	writeDB(t, m.o, `UPDATE sandbox_move SET from_state = CASE from_state WHEN 'host' THEN 'off' ELSE from_state END, to_state = CASE to_state WHEN 'host' THEN 'outside' ELSE to_state END`)
	writeDB(t, m.o, `UPDATE project SET sandbox_exception = '{"reason":"the graphics card","by_id":"usr_1","by":"Robin","at":"2026-12-30T10:00:00Z"}' WHERE id = ?`, m.p.ID)
	p, err := m.o.GetProject(ctx, m.p.ID)
	if err != nil || p.SandboxState() != "host" || p.HostNote == nil || p.HostNote.Note != "the graphics card" || p.HostNote.By != "Robin" {
		t.Fatalf("project = %+v, %v", p, err)
	}
	h, err := m.o.SandboxMoves(ctx, Human, m.p.ID)
	if err != nil || len(h.Moves) != 2 || h.Moves[0].From != "sandbox" || h.Moves[0].To != "host" || h.Moves[1].From != "host" || h.Moves[1].To != "sandbox" {
		t.Fatalf("history = %+v, %v", h, err)
	}
	// It moves on from there, and the note comes back with it.
	m.move(t, SandboxMoveInput{To: model.SandboxStateOn})
	if p = m.move(t, SandboxMoveInput{To: model.SandboxStateHost}); p.HostNote == nil || p.HostNote.Note != "the graphics card" {
		t.Errorf("on the host again = %+v", p.HostNote)
	}
}
