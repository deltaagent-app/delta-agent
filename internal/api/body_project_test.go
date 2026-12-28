package api

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// bodyRequester is a person or an agent client for the body-scope tests.
type bodyRequester interface {
	do(method, path string, body, out any) (int, []byte)
}

type bodyLibrary struct {
	template model.Template
	// profile is a named agent from before they were archived. Nothing takes
	// one, whoever names it and whichever project it is of.
	profile  *model.AgentProfile
	skill    model.Skill
	memory   model.Memory
	rubric   model.Rubric
	schedule model.Schedule
	trigger  model.Trigger
}

func seedBodyLibrary(t *testing.T, w *membershipWorld, project model.Project, label string) bodyLibrary {
	t.Helper()
	var lib bodyLibrary
	create := func(what, path string, body map[string]any, out any) {
		t.Helper()
		if code, raw := w.ada.do(http.MethodPost, path+"?project_id="+project.ID, body, out); code != http.StatusCreated {
			t.Fatalf("create %s in %s = %d %s", what, label, code, raw)
		}
	}
	create("template", "/api/templates", map[string]any{
		"name": "Template " + label, "prompt": "Template prompt " + label,
		"repo_path": project.Path, "agent_kind": "claude", "worktree": false,
	}, &lib.template)
	lib.profile = storedAgent(t, w.st, project.ID, model.AgentProfile{
		Name: "Profile " + label, Role: "Role " + label,
		Instructions: "Profile text " + label, AgentKind: "claude",
	})
	create("skill", "/api/skills", map[string]any{
		"name": "Skill " + label, "instructions": "Skill text " + label,
	}, &lib.skill)
	create("memory", "/api/memories", map[string]any{
		"content": "Memory text " + label, "importance": 5, "pinned": true,
	}, &lib.memory)
	create("rubric", "/api/rubrics", map[string]any{
		"name": "Rubric " + label, "criteria": []string{"Criterion " + label},
	}, &lib.rubric)
	create("schedule", "/api/schedules", map[string]any{
		"name": "Schedule " + label, "prompt": "Schedule prompt " + label,
		"repo_path": project.Path, "interval_minutes": 60, "enabled": false,
		"template_id": lib.template.ID,
	}, &lib.schedule)
	create("trigger", "/api/triggers", map[string]any{
		"name": "Trigger " + label, "prompt": "Trigger prompt " + label,
		"repo_path": project.Path, "template_id": lib.template.ID,
	}, &lib.trigger)
	return lib
}

func refuseBodyRequest(t *testing.T, who string, c bodyRequester, method, path string, body any) {
	t.Helper()
	code, raw := c.do(method, path, body, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("%s %s %s = %d %s, want 400 invalid_input", who, method, path, code, raw)
	}
	if e := decodeErr(t, raw); e.Error.Code != "invalid_input" {
		t.Fatalf("%s %s %s code = %q (%s), want invalid_input", who, method, path, e.Error.Code, e.Error.Message)
	}
}

// A limited person and an agent's run token may not name another project's
// rows or checkout inside a task create or edit body.
func TestTaskBodyReferencesStayInProject(t *testing.T) {
	w := newMembershipWorld(t)
	atlasLib := seedBodyLibrary(t, w, w.atlas, "Atlas")
	other := seedBodyLibrary(t, w, w.borealis, "Borealis")
	agent := w.atlasAgent(t)

	atlasQ := "?project_id=" + w.atlas.ID
	baseBody := func(extra map[string]any) map[string]any {
		body := map[string]any{
			"prompt": "work", "agent_kind": "claude", "autostart": false,
			"project_id": w.atlas.ID, "repo_path": w.atlas.Path,
		}
		for k, v := range extra {
			body[k] = v
		}
		return body
	}
	createCases := []struct {
		name  string
		extra map[string]any
	}{
		{"profile", map[string]any{"profile_id": other.profile.ID}},
		{"skill", map[string]any{"skill_ids": []string{other.skill.ID}}},
		{"memory", map[string]any{"memory_ids": []string{other.memory.ID}}},
		{"rubric", map[string]any{"rubric_id": other.rubric.ID}},
		{"template", map[string]any{"template_id": other.template.ID}},
		{"repo_path", map[string]any{"repo_path": w.borealis.Path}},
		{"depends_on", map[string]any{"depends_on": w.borealisTask}},
		{"parent", map[string]any{"parent_id": w.borealisTask}},
		{"schedule", map[string]any{"schedule_id": other.schedule.ID}},
	}
	editCases := []struct {
		name string
		body map[string]any
	}{
		{"profile", map[string]any{"profile_id": other.profile.ID}},
		{"skill", map[string]any{"skill_ids": []string{other.skill.ID}}},
		{"memory", map[string]any{"memory_ids": []string{other.memory.ID}}},
		{"rubric", map[string]any{"rubric_id": other.rubric.ID}},
		{"depends_on", map[string]any{"depends_on": w.borealisTask}},
	}
	for _, c := range []struct {
		who    string
		client bodyRequester
	}{{"limited operator", w.bob}, {"run token", agent}} {
		for _, tc := range createCases {
			body := baseBody(tc.extra)
			if tc.name == "template" {
				// Without a prompt, only the template could fill it: proving
				// another project's prompt is not copied into the new task.
				delete(body, "prompt")
			}
			refuseBodyRequest(t, c.who, c.client, http.MethodPost, "/api/tasks"+atlasQ, body)
		}
		for _, tc := range editCases {
			refuseBodyRequest(t, c.who, c.client, http.MethodPatch, "/api/tasks/"+w.atlasTask, tc.body)
		}
	}

	// The refused creates and edits changed nothing: the Atlas task is still
	// plain, and Atlas still has only its own tasks.
	var task model.TaskView
	if code, raw := w.ada.do(http.MethodGet, "/api/tasks/"+w.atlasTask, nil, &task); code != http.StatusOK {
		t.Fatalf("read Atlas task = %d %s", code, raw)
	}
	if task.ProfileID != "" || task.RubricID != "" || task.DependsOn != "" ||
		task.ContextInputs != nil && (len(task.ContextInputs.SkillIDs) > 0 || len(task.ContextInputs.MemoryIDs) > 0) {
		t.Fatalf("refused edits changed the Atlas task: %+v", task.Task)
	}

	// References within Atlas still work, including the project's folder
	// below its root. Create one task per caller with every kind of pick.
	sub := filepath.Join(w.atlas.Path, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	positiveCreate := func(who string, c bodyRequester, title string) model.TaskView {
		t.Helper()
		body := map[string]any{
			"title": title, "prompt": "work in atlas", "agent_kind": "claude",
			"autostart": false, "project_id": w.atlas.ID, "repo_path": sub,
			"template_id": atlasLib.template.ID,
			"skill_ids":   []string{atlasLib.skill.ID}, "memory_ids": []string{atlasLib.memory.ID},
			"rubric_id": atlasLib.rubric.ID, "depends_on": w.atlasTask, "parent_id": w.atlasTask,
		}
		var view model.TaskView
		if code, raw := c.do(http.MethodPost, "/api/tasks"+atlasQ, body, &view); code != http.StatusCreated {
			t.Fatalf("%s creates an Atlas task = %d %s", who, code, raw)
		}
		if view.ProjectID != w.atlas.ID || view.RepoPath != sub ||
			view.RubricID != atlasLib.rubric.ID ||
			view.DependsOn != w.atlasTask || view.ParentID != w.atlasTask {
			t.Fatalf("%s created task = %+v", who, view.Task)
		}
		for _, want := range []string{"Skill text Atlas", "Memory text Atlas", "Criterion Atlas"} {
			if !strings.Contains(view.Context, want) {
				t.Fatalf("%s task context lacks %q:\n%s", who, want, view.Context)
			}
		}
		if strings.Contains(view.Context, "Borealis") {
			t.Fatalf("%s task context leaked Borealis: %s", who, view.Context)
		}
		return view
	}
	positiveCreate("limited operator", w.bob, "Bob's Atlas task")
	positiveCreate("run token", agent, "Agent's Atlas task")

	// Edits within Atlas work too: replace picks and dependency with Atlas rows.
	// A plain Atlas task is the dependency; the positive creates already wait
	// for the edit target, so depending on one of those would deadlock.
	var flat model.TaskView
	if code, raw := w.ada.do(http.MethodPost, "/api/tasks", map[string]any{
		"title": "Flat Atlas task", "prompt": "p", "project_id": w.atlas.ID,
		"repo_path": w.atlas.Path, "agent_kind": "claude", "autostart": false,
	}, &flat); code != http.StatusCreated {
		t.Fatalf("create the flat Atlas task = %d %s", code, raw)
	}
	for _, c := range []struct {
		who    string
		client bodyRequester
		task   string
	}{
		{"limited operator", w.bob, w.atlasTask},
		{"run token", agent, w.atlasTask},
	} {
		body := map[string]any{
			"skill_ids":  []string{atlasLib.skill.ID},
			"memory_ids": []string{atlasLib.memory.ID}, "rubric_id": atlasLib.rubric.ID,
			"depends_on": flat.ID,
		}
		var view model.TaskView
		if code, raw := c.client.do(http.MethodPatch, "/api/tasks/"+c.task, body, &view); code != http.StatusOK {
			t.Fatalf("%s edits the Atlas task = %d %s", c.who, code, raw)
		}
		if view.RubricID != atlasLib.rubric.ID ||
			view.DependsOn != flat.ID || !strings.Contains(view.Context, "Skill text Atlas") ||
			!strings.Contains(view.Context, "Memory text Atlas") {
			t.Fatalf("%s edited task = %+v context=%q", c.who, view.Task, view.Context)
		}
	}

	// A project's worktree is allowed as repo_path too.
	wt := t.TempDir()
	now := time.Now().UTC()
	if err := w.st.CreateTask(context.Background(), model.Task{
		ID: "tsk_atlas_wt", ProjectID: w.atlas.ID, Title: "wt", Prompt: "p",
		RepoPath: w.atlas.Path, AgentKind: "claude", Status: model.TaskDone,
		Worktree: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create worktree task: %v", err)
	}
	if err := w.st.CreateRun(context.Background(), model.Run{
		ID: "run_atlas_wt", TaskID: "tsk_atlas_wt", Attempt: 1, HerdrSession: "test",
		AgentKind: "claude", Status: model.RunEnded, WorktreePath: wt,
	}); err != nil {
		t.Fatalf("create worktree run: %v", err)
	}
	var wtTask model.TaskView
	bobBody := baseBody(map[string]any{"repo_path": wt})
	if code, raw := w.bob.do(http.MethodPost, "/api/tasks"+atlasQ, bobBody, &wtTask); code != http.StatusCreated || wtTask.RepoPath != wt {
		t.Fatalf("limited operator creates a task in the project's worktree = %d %s", code, raw)
	}
}

// A project's own library rows stay in that project on schedules, triggers,
// memories, templates and bake-offs too.
func TestResourceBodyReferencesStayInProject(t *testing.T) {
	w := newMembershipWorld(t)
	atlasLib := seedBodyLibrary(t, w, w.atlas, "Atlas")
	other := seedBodyLibrary(t, w, w.borealis, "Borealis")
	agent := w.atlasAgent(t)
	atlasQ := "?project_id=" + w.atlas.ID

	refusals := []struct {
		name   string
		method string
		path   string
		body   map[string]any
	}{
		// Schedules and triggers: profile, template and folder.
		{"schedule profile", http.MethodPost, "/api/schedules" + atlasQ, map[string]any{
			"name": "S", "prompt": "p", "interval_minutes": 60, "enabled": false,
			"profile_id": other.profile.ID,
		}},
		{"schedule template", http.MethodPost, "/api/schedules" + atlasQ, map[string]any{
			"name": "S", "prompt": "p", "interval_minutes": 60, "enabled": false,
			"template_id": other.template.ID,
		}},
		{"schedule repo", http.MethodPost, "/api/schedules" + atlasQ, map[string]any{
			"name": "S", "prompt": "p", "interval_minutes": 60, "enabled": false,
			"repo_path": w.borealis.Path,
		}},
		{"trigger profile", http.MethodPost, "/api/triggers" + atlasQ, map[string]any{
			"name": "T", "prompt": "p", "profile_id": other.profile.ID,
		}},
		{"trigger template", http.MethodPost, "/api/triggers" + atlasQ, map[string]any{
			"name": "T", "prompt": "p", "template_id": other.template.ID,
		}},
		{"trigger repo", http.MethodPost, "/api/triggers" + atlasQ, map[string]any{
			"name": "T", "prompt": "p", "repo_path": w.borealis.Path,
		}},
		{"schedule edit profile", http.MethodPatch, "/api/schedules/" + atlasLib.schedule.ID, map[string]any{
			"profile_id": other.profile.ID,
		}},
		{"schedule edit template", http.MethodPatch, "/api/schedules/" + atlasLib.schedule.ID, map[string]any{
			"template_id": other.template.ID,
		}},
		{"schedule edit repo", http.MethodPatch, "/api/schedules/" + atlasLib.schedule.ID, map[string]any{
			"repo_path": w.borealis.Path,
		}},
		{"trigger edit profile", http.MethodPatch, "/api/triggers/" + atlasLib.trigger.ID, map[string]any{
			"profile_id": other.profile.ID,
		}},
		{"trigger edit template", http.MethodPatch, "/api/triggers/" + atlasLib.trigger.ID, map[string]any{
			"template_id": other.template.ID,
		}},
		{"trigger edit repo", http.MethodPatch, "/api/triggers/" + atlasLib.trigger.ID, map[string]any{
			"repo_path": w.borealis.Path,
		}},
		// Memories, templates: other-project rows and folders.
		{"memory profile", http.MethodPost, "/api/memories" + atlasQ, map[string]any{
			"content": "x", "scope": "profile", "profile_id": other.profile.ID,
		}},
		{"memory repo", http.MethodPost, "/api/memories" + atlasQ, map[string]any{
			"content": "x", "scope": "repo", "repo_path": w.borealis.Path,
		}},
		{"memory edit profile", http.MethodPatch, "/api/memories/" + atlasLib.memory.ID, map[string]any{
			"scope": "profile", "profile_id": other.profile.ID,
		}},
		{"memory edit repo", http.MethodPatch, "/api/memories/" + atlasLib.memory.ID, map[string]any{
			"scope": "repo", "repo_path": w.borealis.Path,
		}},
		{"template repo", http.MethodPost, "/api/templates" + atlasQ, map[string]any{
			"name": "T", "prompt": "p", "repo_path": w.borealis.Path,
		}},
		{"template edit repo", http.MethodPatch, "/api/templates/" + atlasLib.template.ID, map[string]any{
			"repo_path": w.borealis.Path,
		}},
	}
	for _, c := range []struct {
		who    string
		client bodyRequester
	}{{"limited operator", w.bob}, {"run token", agent}} {
		for _, tc := range refusals {
			refuseBodyRequest(t, c.who+" "+tc.name, c.client, tc.method, tc.path, tc.body)
		}
	}

	// References within Atlas still work on these resources.
	sub := filepath.Join(w.atlas.Path, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		who    string
		client bodyRequester
	}{{"limited operator", w.bob}, {"run token", agent}} {
		for name, spec := range map[string]struct {
			path string
			body map[string]any
		}{
			"schedule": {"/api/schedules" + atlasQ, map[string]any{
				"name": "Atlas schedule " + c.who, "prompt": "p", "interval_minutes": 60,
				"enabled": false, "repo_path": sub,
				"template_id": atlasLib.template.ID,
			}},
			"trigger": {"/api/triggers" + atlasQ, map[string]any{
				"name": "Atlas trigger " + c.who, "prompt": "p", "repo_path": sub,
				"template_id": atlasLib.template.ID,
			}},
			"memory": {"/api/memories" + atlasQ, map[string]any{
				"content": "Atlas memory " + c.who, "scope": "repo", "repo_path": sub,
			}},
			"template": {"/api/templates" + atlasQ, map[string]any{
				"name": "Atlas template " + c.who, "prompt": "p", "repo_path": sub,
			}},
		} {
			if code, raw := c.client.do(http.MethodPost, spec.path, spec.body, nil); code != http.StatusCreated {
				t.Fatalf("%s creates an Atlas %s = %d %s", c.who, name, code, raw)
			}
		}
	}
}

// Unfiled rows are legacy rows of no project, never shared: a project task
// cannot name one even for the admin.
func TestUnfiledRowsAreNotSharedWithProjects(t *testing.T) {
	w := newMembershipWorld(t)
	var skill model.Skill
	if code, raw := w.ada.do(http.MethodPost, "/api/skills", map[string]any{
		"name": "Unfiled skill", "instructions": "unfiled text",
	}, &skill); code != http.StatusCreated {
		t.Fatalf("create unfiled skill = %d %s", code, raw)
	}
	profile := storedAgent(t, w.st, "", model.AgentProfile{Name: "Unfiled profile"})
	for _, body := range []map[string]any{
		{
			"title": "unfiled skill", "prompt": "p", "project_id": w.atlas.ID,
			"repo_path": w.atlas.Path, "agent_kind": "claude", "autostart": false,
			"skill_ids": []string{skill.ID},
		},
		{
			"title": "unfiled profile", "prompt": "p", "project_id": w.atlas.ID,
			"repo_path": w.atlas.Path, "agent_kind": "claude", "autostart": false,
			"profile_id": profile.ID,
		},
	} {
		if code, raw := w.ada.do(http.MethodPost, "/api/tasks", body, nil); code != http.StatusBadRequest {
			t.Fatalf("admin task with an unfiled row = %d %s, want 400", code, raw)
		}
	}
}
