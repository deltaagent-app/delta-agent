package api

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// storedAgent writes a named agent as an install had it before they were
// archived: no route makes one any more.
func storedAgent(t *testing.T, st *store.Store, projectID string, p model.AgentProfile, skillIDs ...string) *model.AgentProfile {
	t.Helper()
	ctx := context.Background()
	p.ProjectID = projectID
	created, err := st.CreateProfile(ctx, p)
	if err != nil {
		t.Fatalf("store agent %s: %v", p.Name, err)
	}
	if len(skillIDs) > 0 {
		if err := st.SetProfileSkills(ctx, created.ID, skillIDs); err != nil {
			t.Fatalf("attach skills to %s: %v", p.Name, err)
		}
	}
	created, err = st.GetProfile(ctx, created.ID)
	if err != nil {
		t.Fatalf("agent %s: %v", p.Name, err)
	}
	return created
}

// archiveStoredAgent archives one, as the upgrade does.
func archiveStoredAgent(t *testing.T, st *store.Store, p *model.AgentProfile) {
	t.Helper()
	p.Archived = true
	if _, err := st.UpdateProfile(context.Background(), *p); err != nil {
		t.Fatalf("archive agent %s: %v", p.Name, err)
	}
}

// nameAgentOnTask makes a task one that ran with a named agent.
func nameAgentOnTask(t *testing.T, st *store.Store, taskID, agentID string) {
	t.Helper()
	db, err := sql.Open("sqlite", st.Path()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE task SET profile_id = ? WHERE id = ?`, agentID, taskID); err != nil {
		t.Fatalf("name agent on task: %v", err)
	}
}

// TestNamedAgentsAreReadOnly: an archived agent and its history can be read,
// and nothing makes, changes, deletes or starts work with one.
func TestNamedAgentsAreReadOnly(t *testing.T) {
	srv, _, st := testServerWithHerdr(t)
	repo := t.TempDir()

	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, &project); code != http.StatusCreated {
		t.Fatalf("create project status = %d", code)
	}
	var skill model.Skill
	if code := doJSONProject(t, "POST", srv.URL+"/api/skills", project.ID, map[string]any{
		"name": "Deploy checklist", "instructions": "run the checks",
	}, &skill); code != http.StatusCreated {
		t.Fatalf("create skill status = %d", code)
	}
	agent := storedAgent(t, st, project.ID, model.AgentProfile{
		Name: "Task agent", Role: "Backend engineer", Instructions: "Read the brief before editing.",
		AgentKind: "claude",
	}, skill.ID)
	memory, err := st.CreateMemory(context.Background(), model.Memory{
		ProjectID: project.ID, Content: "This agent prefers small diffs",
		Scope: model.MemoryScopeProfile, ProfileID: agent.ID, Category: "convention", Importance: 3,
	})
	if err != nil {
		t.Fatalf("store agent memory: %v", err)
	}
	var old model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"prompt": "the user brief", "project_id": project.ID, "agent_kind": "claude", "autostart": false,
	}, &old); code != http.StatusCreated {
		t.Fatalf("create task status = %d", code)
	}
	nameAgentOnTask(t, st, old.ID, agent.ID)
	archiveStoredAgent(t, st, agent)

	// Reading: the agent with its text, skills and memories, and its tasks.
	var detail struct {
		model.AgentProfile
		Skills   []model.Skill  `json:"skills"`
		Memories []model.Memory `json:"memories"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/profiles/"+agent.ID, nil, &detail); code != http.StatusOK {
		t.Fatalf("get agent status = %d", code)
	}
	if !detail.Archived || detail.Instructions != "Read the brief before editing." ||
		len(detail.Skills) != 1 || detail.Skills[0].ID != skill.ID ||
		len(detail.Memories) != 1 || detail.Memories[0].ID != memory.ID {
		t.Fatalf("agent detail = %+v", detail)
	}
	var list struct {
		Profiles []model.AgentProfile `json:"profiles"`
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/profiles", project.ID, nil, &list); code != http.StatusOK || len(list.Profiles) != 0 {
		t.Fatalf("active agents = %d %+v", code, list.Profiles)
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/profiles?include_archived=true", project.ID, nil, &list); code != http.StatusOK || len(list.Profiles) != 1 {
		t.Fatalf("archived agents = %d %+v", code, list.Profiles)
	}
	var tasks struct {
		Tasks []model.TaskView `json:"tasks"`
	}
	for _, path := range []string{"/api/tasks?profile_id=" + agent.ID, "/api/profiles/" + agent.ID + "/work?limit=10"} {
		if code := doJSON(t, "GET", srv.URL+path, nil, &tasks); code != http.StatusOK || len(tasks.Tasks) != 1 ||
			tasks.Tasks[0].ID != old.ID || tasks.Tasks[0].Profile == nil || tasks.Tasks[0].Profile.Name != "Task agent" {
			t.Fatalf("%s = %d %+v", path, code, tasks.Tasks)
		}
	}
	if code := doJSON(t, "GET", srv.URL+"/api/tasks?profile_id=prf_other", nil, &tasks); code != http.StatusOK || len(tasks.Tasks) != 0 {
		t.Fatalf("other agent task filter = %+v", tasks.Tasks)
	}
	var fetched model.TaskView
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+old.ID, nil, &fetched); code != http.StatusOK ||
		fetched.Profile == nil || fetched.Profile.Name != "Task agent" || fetched.Context != old.Context {
		t.Fatalf("old task = %d %+v", code, fetched)
	}
	var stats model.ProfileStats
	if code := doJSON(t, "GET", srv.URL+"/api/profiles/"+agent.ID+"/stats", nil, &stats); code != http.StatusOK || stats.Total != 1 {
		t.Fatalf("agent stats = %d %+v", code, stats)
	}

	// Starting work with one, or making or changing one, is refused with what
	// to do instead.
	var schedule model.Schedule
	if code := doJSONProject(t, "POST", srv.URL+"/api/schedules", project.ID, map[string]any{
		"name": "Nightly", "prompt": "p", "interval_minutes": 60, "enabled": false,
	}, &schedule); code != http.StatusCreated {
		t.Fatalf("create schedule status = %d", code)
	}
	for _, tc := range []struct {
		name, method, path string
		body               map[string]any
	}{
		{"create agent", "POST", "/api/profiles", map[string]any{"name": "New"}},
		{"change agent", "PATCH", "/api/profiles/" + agent.ID, map[string]any{"role": "x"}},
		{"unarchive agent", "PATCH", "/api/profiles/" + agent.ID, map[string]any{"archived": false}},
		{"delete agent", "DELETE", "/api/profiles/" + agent.ID, nil},
		{"create task", "POST", "/api/tasks", map[string]any{"prompt": "x", "profile_id": agent.ID, "autostart": false}},
		{"edit task", "PATCH", "/api/tasks/" + old.ID, map[string]any{"profile_id": "prf_other"}},
		{"create schedule", "POST", "/api/schedules", map[string]any{"name": "n", "prompt": "p", "interval_minutes": 60, "profile_id": agent.ID}},
		{"edit schedule", "PATCH", "/api/schedules/" + schedule.ID, map[string]any{"profile_id": agent.ID}},
		{"create trigger", "POST", "/api/triggers", map[string]any{"name": "n", "prompt": "p", "profile_id": agent.ID}},
		{"create issue", "POST", "/api/issues", map[string]any{"title": "n", "assignee": agent.ID}},
		{"old project setup", "POST", "/api/agent-setups", map[string]any{}},
	} {
		var refusal errBody
		path := tc.path
		if tc.method == "POST" {
			path += "?project_id=" + project.ID
		}
		if code := doJSON(t, tc.method, srv.URL+path, tc.body, &refusal); code != http.StatusBadRequest ||
			!strings.Contains(refusal.Error.Message, "named agent") || !strings.Contains(refusal.Error.Message, "archived") {
			t.Errorf("%s = %d %+v, want 400 that says named agents were archived", tc.name, code, refusal)
		}
	}
	if got, err := st.GetProfile(context.Background(), agent.ID); err != nil || got.Role != "Backend engineer" || !got.Archived {
		t.Fatalf("agent after the refusals = %+v, %v", got, err)
	}

	// A follow-up on an old task still works.
	var child model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+old.ID+"/followup",
		map[string]any{"prompt": "follow up brief", "autostart": false}, &child); code != http.StatusCreated {
		t.Fatalf("followup status = %d (%+v)", code, child)
	}
	if child.ProfileID != "" || child.Prompt != "follow up brief" ||
		!strings.Contains(child.Context, "You are Task agent, Backend engineer.") ||
		!strings.Contains(child.Context, "run the checks") || !strings.Contains(child.Context, "small diffs") {
		t.Fatalf("follow-up = %+v\n%s", child.Task, child.Context)
	}

	// Its memory can move to the project.
	var moved model.Memory
	if code := doJSON(t, "PATCH", srv.URL+"/api/memories/"+memory.ID,
		map[string]any{"scope": "global"}, &moved); code != http.StatusOK ||
		moved.Scope != model.MemoryScopeGlobal || moved.ProfileID != "" || moved.ProjectID != project.ID {
		t.Fatalf("move memory = %d %+v", code, moved)
	}
}

// TestArchivedAgentsNotice: the notice counts what the upgrade archived, per
// project, and an install that never had named agents gets none.
func TestArchivedAgentsNotice(t *testing.T) {
	srv, _, _ := testServerWithHerdr(t)
	var got model.ArchivedAgents
	if code := doJSON(t, "GET", srv.URL+"/api/archived-agents", nil, &got); code != http.StatusOK {
		t.Fatalf("archived agents status = %d", code)
	}
	if got.Count != 0 || got.ArchivedAt != nil || got.Kept != 0 || got.Paused != 0 {
		t.Fatalf("a fresh install has a notice: %+v", got)
	}
}
