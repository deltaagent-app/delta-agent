package orchestrator

import (
	"context"
	"database/sql"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func strPtr(s string) *string { return &s }

func boolPtr(v bool) *bool { return &v }

// testAgent stores a named agent as an install had it before they were
// archived. Nothing outside the store makes one any more.
func testAgent(t *testing.T, o *Orchestrator, projectID string, p model.AgentProfile, skillIDs ...string) *model.AgentProfile {
	t.Helper()
	ctx := context.Background()
	if p.ID == "" {
		p.ID = newID("prf_")
	}
	p.ProjectID = projectID
	if _, err := o.st.CreateProfile(ctx, p); err != nil {
		t.Fatalf("store agent %s: %v", p.Name, err)
	}
	if len(skillIDs) > 0 {
		if err := o.st.SetProfileSkills(ctx, p.ID, skillIDs); err != nil {
			t.Fatalf("attach skills to %s: %v", p.Name, err)
		}
	}
	return storedAgent(t, o, p.ID)
}

func storedAgent(t *testing.T, o *Orchestrator, id string) *model.AgentProfile {
	t.Helper()
	p, err := o.st.GetProfile(context.Background(), id)
	if err != nil {
		t.Fatalf("agent %s: %v", id, err)
	}
	return p
}

// setAgent changes a stored named agent.
func setAgent(t *testing.T, o *Orchestrator, id string, change func(p *model.AgentProfile)) *model.AgentProfile {
	t.Helper()
	p := storedAgent(t, o, id)
	change(p)
	if _, err := o.st.UpdateProfile(context.Background(), *p); err != nil {
		t.Fatalf("change agent %s: %v", p.Name, err)
	}
	return storedAgent(t, o, id)
}

// keptOf is what a schedule, trigger or follow-up keeps of a named agent.
func keptOf(t *testing.T, o *Orchestrator, id string) *model.KeptSettings {
	t.Helper()
	return model.KeptFrom(*storedAgent(t, o, id))
}

// keepOnSchedule makes a schedule that keeps the settings of agent, as the
// upgrade leaves one that ran with it.
func keepOnSchedule(t *testing.T, o *Orchestrator, in ScheduleInput, projectID string, agent *model.AgentProfile) *model.Schedule {
	t.Helper()
	ctx := context.Background()
	sched, err := o.CreateSchedule(ctx, projectID, in)
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	sched.KeptSettings = model.KeptFrom(*agent)
	if _, err := o.st.UpdateSchedule(ctx, *sched); err != nil {
		t.Fatalf("keep settings on schedule: %v", err)
	}
	return sched
}

// agentMemory stores a memory of a named agent, which only the store still
// takes.
func agentMemory(t *testing.T, o *Orchestrator, agent *model.AgentProfile, m model.Memory) *model.Memory {
	t.Helper()
	m.ID, m.Scope, m.ProfileID, m.ProjectID = newID("mem_"), model.MemoryScopeProfile, agent.ID, agent.ProjectID
	if m.Category == "" {
		m.Category = "project"
	}
	if m.Importance == 0 {
		m.Importance = 3
	}
	created, err := o.st.CreateMemory(context.Background(), m)
	if err != nil {
		t.Fatalf("store memory of %s: %v", agent.Name, err)
	}
	return created
}

// asAgentTask turns a task made with kept settings into one from before the
// upgrade: it names its agent and keeps nothing else of it.
func asAgentTask(t *testing.T, o *Orchestrator, taskID, agentID string) *model.Task {
	t.Helper()
	db, err := sql.Open("sqlite", o.st.Path()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		UPDATE task SET profile_id = ?, context_inputs = json_remove(context_inputs, '$.kept')
		WHERE id = ?`, agentID, taskID); err != nil {
		t.Fatalf("name agent on task: %v", err)
	}
	task, err := o.st.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatalf("task %s: %v", taskID, err)
	}
	return task
}
