package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentsetup"
	"deltaagent.app/delta-agent/internal/model"
)

const setupReply = "This is a Go control plane with a React UI.\n\n" + agentsetup.Fence + "\n" +
	`{"summary":"Local control plane for coding agents.","agents":[` +
	`{"name":"Schema keeper","role":"Owns SQLite migrations","emoji":"🧱","accent":"green","why":"Nine migrations so far.","instructions":"You own internal/store/migrations. Keep every migration additive.","skills":["Delta Agent task protocol","Made-up skill"]},` +
	`{"name":"UI steward","role":"React UI","instructions":"You own web/src and keep the existing design language."}` +
	"]}\n```"

// oldSetup stores a project setup session as an install had one from before
// named agents were archived: a task, and what its agent proposed.
func oldSetup(t *testing.T, o *Orchestrator, project *model.Project) *model.AgentSetup {
	t.Helper()
	ctx := context.Background()
	task, err := o.CreateTask(ctx, CreateTaskInput{ProjectID: project.ID, Prompt: "Read the project.", Autostart: boolp(false)})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	setup, err := o.st.CreateAgentSetup(ctx, model.AgentSetup{
		ID: newID("set_"), ProjectID: project.ID, TaskID: task.ID, Status: model.AgentSetupProposed, Revision: 1,
		Summary: "Local control plane for coding agents.",
		Proposals: []model.AgentProposal{{
			Key: "schema-keeper", Name: "Schema keeper", Role: "Owns SQLite migrations",
			Skills: []string{"Delta Agent task protocol", "Made-up skill"},
		}},
	})
	if err != nil {
		t.Fatalf("CreateAgentSetup: %v", err)
	}
	return setup
}

// TestOldProjectSetupStaysReadable: a session from before named agents were
// archived can be read and discarded, and makes no agent any more.
func TestOldProjectSetupStaysReadable(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	if current, err := o.CurrentAgentSetup(ctx, project.ID); err != nil || current != nil {
		t.Fatalf("CurrentAgentSetup without a session = %+v, %v", current, err)
	}
	setup := oldSetup(t, o, project)

	got, err := o.CurrentAgentSetup(ctx, project.ID)
	if err != nil || got == nil || got.ID != setup.ID || got.Task == nil {
		t.Fatalf("CurrentAgentSetup = %+v, %v", got, err)
	}
	if len(got.Proposals) != 1 || len(got.Proposals[0].SkillIDs) != 1 ||
		len(got.Proposals[0].MissingSkills) != 1 || got.Proposals[0].MissingSkills[0] != "Made-up skill" {
		t.Fatalf("proposals = %+v; want one resolved and one missing skill", got.Proposals)
	}

	if err := o.RefuseAgentSetup(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "Agent mode proposes agents") {
		t.Fatalf("RefuseAgentSetup = %v", err)
	}
	discarded, err := o.DiscardAgentSetup(ctx, setup.ID)
	if err != nil || discarded.Status != model.AgentSetupDiscarded {
		t.Fatalf("discard = %+v, %v", discarded, err)
	}
	if discarded.Task == nil || discarded.Task.Status != model.TaskStopped {
		t.Fatalf("discarded task = %+v", discarded.Task)
	}
	if _, err := o.GetAgentSetup(ctx, "set_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing setup = %v, want not found", err)
	}
	if _, err := o.CurrentAgentSetup(ctx, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("setup without a project = %v, want invalid", err)
	}
}

// TestOldProjectSetupAnswersAProposal: the task of such a session may still
// run and propose agents. The conversation then says, once per message, that
// nothing was made.
func TestOldProjectSetupAnswersAProposal(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	setup := oldSetup(t, o, project)
	if !o.isAgentSetupTask(ctx, setup.TaskID) || o.isAgentSetupTask(ctx, "tsk_other") {
		t.Fatal("isAgentSetupTask does not tell setup tasks apart")
	}
	now := time.Now().UTC()
	if err := o.st.CreateRun(ctx, model.Run{
		ID: "run_1", TaskID: setup.TaskID, Attempt: 1, HerdrSession: "test", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	o.captureAgentSetup(ctx, setup.TaskID, "run_1", "uuid-1", setupReply)
	o.captureAgentSetup(ctx, setup.TaskID, "run_1", "uuid-1", setupReply) // transcript re-read
	lines := statusLines(t, o, setup.TaskID)
	if len(lines) != 1 || !strings.Contains(lines[0], "named agents were archived") {
		t.Fatalf("status lines = %q, want one that says nothing was made", lines)
	}
	got, err := o.GetAgentSetup(ctx, setup.ID)
	if err != nil || got.Revision != 1 || got.Status != model.AgentSetupProposed || len(got.Proposals) != 1 {
		t.Fatalf("the proposal changed: %+v, %v", got, err)
	}
	if agents, err := o.ListProfiles(ctx, project.ID, true, ""); err != nil || len(agents) != 0 {
		t.Fatalf("agents = %+v, %v, want none", agents, err)
	}
}
