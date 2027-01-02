package api

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

func TestSkillMemoryCRUD(t *testing.T) {
	srv, _, st := testServerWithHerdr(t)

	var skill model.Skill
	code := doJSON(t, "POST", srv.URL+"/api/skills", map[string]any{
		"name": "Deploy checklist", "description": "ship safely",
		"when_to_use": "before a release", "instructions": "run the checks",
		"tags": []string{"ops", "release"},
	}, &skill)
	if code != http.StatusCreated {
		t.Fatalf("create skill status = %d (%+v)", code, skill)
	}
	if skill.ID == "" || skill.Name != "Deploy checklist" || len(skill.Tags) != 2 {
		t.Fatalf("created skill = %+v", skill)
	}

	var memory model.Memory
	if code := doJSON(t, "POST", srv.URL+"/api/memories", map[string]any{
		"content": "Always run the race detector", "category": "convention",
		"importance": 5, "pinned": true, "tags": []string{"go"},
		"scope": "global",
	}, &memory); code != http.StatusCreated {
		t.Fatalf("create memory status = %d (%+v)", code, memory)
	}
	if memory.ID == "" || !memory.Pinned || memory.Importance != 5 || memory.Scope != "global" {
		t.Fatalf("created memory = %+v", memory)
	}

	// An archived agent's memory: read with the agent, and still deletable.
	profile := storedAgent(t, st, "", model.AgentProfile{Name: "Ops", AgentKind: "claude"}, skill.ID)
	scoped, err := st.CreateMemory(t.Context(), model.Memory{
		Content: "This agent prefers small diffs", Scope: model.MemoryScopeProfile,
		ProfileID: profile.ID, Category: "convention", Importance: 3,
	})
	if err != nil {
		t.Fatalf("store agent memory: %v", err)
	}
	var detail struct {
		model.AgentProfile
		Skills   []model.Skill  `json:"skills"`
		Memories []model.Memory `json:"memories"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/profiles/"+profile.ID, nil, &detail); code != http.StatusOK {
		t.Fatalf("get profile detail status = %d", code)
	}
	if len(detail.Memories) != 1 || detail.Memories[0].ID != scoped.ID {
		t.Fatalf("profile memories = %+v", detail.Memories)
	}
	if len(detail.MemoryIDs) != 1 || detail.MemoryIDs[0] != scoped.ID {
		t.Fatalf("profile memory ids = %+v", detail.MemoryIDs)
	}

	var skills struct {
		Skills []model.Skill `json:"skills"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/skills?q=Deploy", nil, &skills); code != http.StatusOK || len(skills.Skills) != 1 {
		t.Fatalf("skill search = %d %+v", code, skills.Skills)
	}
	var archivedSkill model.Skill
	if code := doJSON(t, "PATCH", srv.URL+"/api/skills/"+skill.ID,
		map[string]any{"archived": true}, &archivedSkill); code != http.StatusOK {
		t.Fatalf("archive skill status = %d", code)
	}
	if !archivedSkill.Archived {
		t.Fatalf("skill archive = %+v", archivedSkill)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/skills", nil, &skills); code != http.StatusOK || len(skills.Skills) != 0 {
		t.Fatalf("active skills after archive = %d %+v", code, skills.Skills)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/skills?include_archived=true", nil, &skills); code != http.StatusOK || len(skills.Skills) != 1 {
		t.Fatalf("archived skills = %d %+v", code, skills.Skills)
	}

	// Archived rows disappear from the profile's active attachments.
	detail = struct {
		model.AgentProfile
		Skills   []model.Skill  `json:"skills"`
		Memories []model.Memory `json:"memories"`
	}{}
	if code := doJSON(t, "GET", srv.URL+"/api/profiles/"+profile.ID, nil, &detail); code != http.StatusOK {
		t.Fatalf("get profile after archive = %d", code)
	}
	if len(detail.SkillIDs) != 0 || len(detail.Skills) != 0 {
		t.Fatalf("archived skill still attached = %+v", detail.SkillIDs)
	}

	var body errBody
	if code := doJSON(t, "POST", srv.URL+"/api/memories",
		map[string]any{"content": "x", "importance": 9}, &body); code != http.StatusBadRequest {
		t.Fatalf("bad importance status = %d", code)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/memories",
		map[string]any{"content": "x", "scope": "workspace"}, &body); code != http.StatusBadRequest {
		t.Fatalf("bad scope status = %d", code)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/memories",
		map[string]any{"content": "x", "scope": "profile", "profile_id": "prf_missing"}, &body); code != http.StatusBadRequest {
		t.Fatalf("missing profile scope status = %d", code)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/memories",
		map[string]any{"content": ""}, &body); code != http.StatusBadRequest {
		t.Fatalf("empty memory status = %d", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/profiles/prf_missing", nil, &body); code != http.StatusNotFound {
		t.Fatalf("missing profile status = %d", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/skills/skl_missing", nil, &body); code != http.StatusNotFound {
		t.Fatalf("missing skill status = %d", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/memories/mem_missing", nil, &body); code != http.StatusNotFound {
		t.Fatalf("missing memory status = %d", code)
	}

	if code := doJSON(t, "DELETE", srv.URL+"/api/memories/"+scoped.ID, nil, &body); code != http.StatusOK {
		t.Fatalf("delete memory status = %d", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/memories/"+scoped.ID, nil, &body); code != http.StatusNotFound {
		t.Fatalf("get deleted memory status = %d", code)
	}
}

func TestMemoryFiltersEndpoint(t *testing.T) {
	srv, _, st := testServerWithHerdr(t)
	repo := t.TempDir()

	profile := storedAgent(t, st, "", model.AgentProfile{Name: "Filter profile"})
	create := func(body map[string]any) model.Memory {
		t.Helper()
		var m model.Memory
		if code := doJSON(t, "POST", srv.URL+"/api/memories", body, &m); code != http.StatusCreated {
			t.Fatalf("create memory status = %d (%+v)", code, m)
		}
		return m
	}
	pinned := create(map[string]any{
		"content": "Pinned needle", "importance": 2, "pinned": true, "scope": "global",
	})
	high := create(map[string]any{
		"content": "High fact", "importance": 4, "scope": "global", "category": "architecture",
	})
	create(map[string]any{
		"content": "Low note", "importance": 1, "scope": "global",
	})
	if _, err := st.CreateMemory(t.Context(), model.Memory{
		Content: "Profile memory", Scope: model.MemoryScopeProfile, ProfileID: profile.ID,
		Category: "project", Importance: 3,
	}); err != nil {
		t.Fatalf("store agent memory: %v", err)
	}
	create(map[string]any{
		"content": "Repo memory", "scope": "repo", "repo_path": repo,
	})
	archived := create(map[string]any{
		"content": "Archived fact", "importance": 5, "scope": "global",
	})
	if code := doJSON(t, "PATCH", srv.URL+"/api/memories/"+archived.ID,
		map[string]any{"archived": true}, &archived); code != http.StatusOK {
		t.Fatalf("archive memory status = %d", code)
	}

	list := func(query string) []model.Memory {
		t.Helper()
		var out struct {
			Memories []model.Memory `json:"memories"`
		}
		if code := doJSON(t, "GET", srv.URL+"/api/memories"+query, nil, &out); code != http.StatusOK {
			t.Fatalf("list memories%s status = %d", query, code)
		}
		return out.Memories
	}
	if got := list(""); len(got) != 5 {
		t.Fatalf("all memories = %d, want 5", len(got))
	}
	if got := list("?scope=global"); len(got) != 3 {
		t.Fatalf("global memories = %d, want 3", len(got))
	}
	if got := list("?profile_id=" + profile.ID); len(got) != 1 {
		t.Fatalf("profile memories = %d, want 1", len(got))
	}
	if got := list("?repo=" + repo); len(got) != 1 {
		t.Fatalf("repo memories = %d, want 1", len(got))
	}
	if got := list("?pinned=true"); len(got) != 1 || got[0].ID != pinned.ID {
		t.Fatalf("pinned memories = %+v", got)
	}
	if got := list("?pinned=false"); len(got) != 4 {
		t.Fatalf("unpinned memories = %d, want 4", len(got))
	}
	if got := list("?q=needle"); len(got) != 1 || got[0].ID != pinned.ID {
		t.Fatalf("memory search = %+v", got)
	}
	if got := list("?category=architecture"); len(got) != 1 || got[0].ID != high.ID {
		t.Fatalf("memory category = %+v", got)
	}
	if got := list("?include_archived=true"); len(got) != 6 {
		t.Fatalf("all memories including archived = %d, want 6", len(got))
	}

	var body errBody
	if code := doJSON(t, "PATCH", srv.URL+"/api/memories/"+high.ID,
		map[string]any{"importance": 6}, &body); code != http.StatusBadRequest {
		t.Fatalf("bad importance patch status = %d", code)
	}
	if code := doJSON(t, "PATCH", srv.URL+"/api/memories/"+high.ID,
		map[string]any{"scope": "galaxy"}, &body); code != http.StatusBadRequest {
		t.Fatalf("bad scope patch status = %d", code)
	}
}

func TestCreateTaskRefusesUnknownPicks(t *testing.T) {
	srv, _ := testServer(t)
	repo := t.TempDir()
	for _, pick := range []map[string]any{
		{"profile_id": "prf_missing"},
		{"skill_ids": []string{"skl_missing"}},
		{"memory_ids": []string{"mem_missing"}},
	} {
		req := map[string]any{"prompt": "x", "repo_path": repo, "agent_kind": "claude", "autostart": false}
		for k, v := range pick {
			req[k] = v
		}
		var body errBody
		if code := doJSON(t, "POST", srv.URL+"/api/tasks", req, &body); code != http.StatusBadRequest {
			t.Fatalf("task with %v status = %d", pick, code)
		}
	}
}

func TestTaskSkillsEndpoint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	installAPIFakeAgent(t, "codex")
	srv, orch := testServer(t)
	repo := t.TempDir()
	skillFile := filepath.Join(repo, ".agents", "skills", "lint", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillFile, []byte("---\nname: lint\ndescription: Run the linters\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	project, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Atlas"), Path: strPtr(repo),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := orch.CreateSkill(t.Context(), project.ID, orchestrator.SkillInput{
		Name: strPtr("Deploy checklist"), Instructions: strPtr("check"),
	}); err != nil {
		t.Fatal(err)
	}
	autostart := false
	task, err := orch.CreateTask(t.Context(), orchestrator.CreateTaskInput{
		ProjectID: project.ID, Prompt: "x", AgentKind: "codex", Autostart: &autostart,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	var list struct {
		Skills []orchestrator.SlashSkill `json:"skills"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+task.ID+"/skills", nil, &list); code != http.StatusOK {
		t.Fatalf("task skills status = %d", code)
	}
	got := map[string]orchestrator.SlashSkill{}
	for _, s := range list.Skills {
		got[s.Name] = s
	}
	if s := got["lint"]; !s.Native || s.Source != "codex" || s.Path != skillFile {
		t.Fatalf("lint = %+v", s)
	}
	if s := got["deploy-checklist"]; s.Source != "library" || s.Native {
		t.Fatalf("deploy-checklist = %+v", s)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/tsk_missing/skills", nil, nil); code != http.StatusNotFound {
		t.Fatalf("missing task status = %d", code)
	}
}
