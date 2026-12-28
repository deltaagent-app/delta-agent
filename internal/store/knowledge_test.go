package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestProfileCRUDAndSkills(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	alpha, err := st.CreateSkill(ctx, model.Skill{
		Name: "Alpha", Description: "first", WhenToUse: "always",
		Instructions: "do alpha", Tags: []string{"go", "test"},
	})
	if err != nil {
		t.Fatalf("CreateSkill Alpha: %v", err)
	}
	beta, err := st.CreateSkill(ctx, model.Skill{Name: "Beta", Instructions: "do beta"})
	if err != nil {
		t.Fatalf("CreateSkill Beta: %v", err)
	}
	if alpha.ID == "" || !strings.HasPrefix(alpha.ID, "skl_") {
		t.Fatalf("skill id = %q", alpha.ID)
	}

	profile, err := st.CreateProfile(ctx, model.AgentProfile{
		Name: "Ops", Role: "Backend engineer", Instructions: "Keep it simple",
		Emoji: "🛠", Accent: "blue", AgentKind: "claude",
		RepoPath: "/repo/ops", Worktree: true,
	})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	if !strings.HasPrefix(profile.ID, "prf_") || profile.Name != "Ops" || !profile.Worktree {
		t.Fatalf("profile = %+v", profile)
	}
	if profile.SkillIDs == nil || len(profile.SkillIDs) != 0 {
		t.Fatalf("fresh profile skills = %#v", profile.SkillIDs)
	}

	if err := st.SetProfileSkills(ctx, profile.ID, []string{beta.ID, alpha.ID, beta.ID}); err != nil {
		t.Fatalf("SetProfileSkills: %v", err)
	}
	got, err := st.GetProfile(ctx, profile.ID)
	if err != nil {
		t.Fatalf("GetProfile: %v", err)
	}
	// Attachments load in (name, id) order, not insertion order.
	if len(got.SkillIDs) != 2 || got.SkillIDs[0] != alpha.ID || got.SkillIDs[1] != beta.ID {
		t.Fatalf("skill_ids = %v", got.SkillIDs)
	}
	skills, err := st.ListProfileSkills(ctx, profile.ID)
	if err != nil {
		t.Fatalf("ListProfileSkills: %v", err)
	}
	if len(skills) != 2 || skills[0].Name != "Alpha" || skills[1].Name != "Beta" {
		t.Fatalf("attached skills = %+v", skills)
	}
	if len(skills[0].Tags) != 2 || skills[0].Tags[0] != "go" {
		t.Fatalf("skill tags = %+v", skills[0].Tags)
	}

	// SetProfileSkills replaces the whole attachment set in one transaction.
	if err := st.SetProfileSkills(ctx, profile.ID, []string{alpha.ID}); err != nil {
		t.Fatalf("replace profile skills: %v", err)
	}
	replaced, err := st.GetProfile(ctx, profile.ID)
	if err != nil {
		t.Fatalf("GetProfile after replace: %v", err)
	}
	if len(replaced.SkillIDs) != 1 || replaced.SkillIDs[0] != alpha.ID {
		t.Fatalf("replaced skill_ids = %v", replaced.SkillIDs)
	}
	if err := st.SetProfileSkills(ctx, profile.ID, []string{beta.ID, alpha.ID}); err != nil {
		t.Fatalf("restore profile skills: %v", err)
	}

	if err := st.SetProfileSkills(ctx, profile.ID, []string{"skl_missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetProfileSkills unknown = %v, want ErrNotFound", err)
	}

	got.Role = "Delta Agent engineer"
	got.Archived = true
	updated, err := st.UpdateProfile(ctx, *got)
	if err != nil {
		t.Fatalf("UpdateProfile: %v", err)
	}
	if updated.Role != "Delta Agent engineer" || !updated.Archived {
		t.Fatalf("updated = %+v", updated)
	}

	active, err := st.ListProfiles(ctx, ProfileFilter{})
	if err != nil {
		t.Fatalf("ListProfiles active: %v", err)
	}
	if len(active) != 0 {
		t.Fatalf("archived profile leaked into active list: %+v", active)
	}
	all, err := st.ListProfiles(ctx, ProfileFilter{IncludeArchived: true})
	if err != nil {
		t.Fatalf("ListProfiles all: %v", err)
	}
	if len(all) != 1 || all[0].ID != profile.ID || len(all[0].SkillIDs) != 2 {
		t.Fatalf("all profiles = %+v", all)
	}
	filtered, err := st.ListProfiles(ctx, ProfileFilter{IncludeArchived: true, Query: "delta agent"})
	if err != nil || len(filtered) != 1 {
		t.Fatalf("profile query = %+v, %v", filtered, err)
	}

	if err := st.DeleteSkill(ctx, alpha.ID); err != nil {
		t.Fatalf("DeleteSkill: %v", err)
	}
	after, err := st.GetProfile(ctx, profile.ID)
	if err != nil {
		t.Fatalf("GetProfile after skill delete: %v", err)
	}
	if len(after.SkillIDs) != 1 || after.SkillIDs[0] != beta.ID {
		t.Fatalf("skill ids after delete = %v", after.SkillIDs)
	}
	var links int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM profile_skill WHERE skill_id = ?`, alpha.ID).Scan(&links); err != nil {
		t.Fatal(err)
	}
	if links != 0 {
		t.Fatalf("skill delete left %d profile links", links)
	}

	if err := st.DeleteProfile(ctx, profile.ID); err != nil {
		t.Fatalf("DeleteProfile: %v", err)
	}
	if _, err := st.GetProfile(ctx, profile.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetProfile after delete = %v, want ErrNotFound", err)
	}
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM profile_skill WHERE profile_id = ?`, profile.ID).Scan(&links); err != nil {
		t.Fatal(err)
	}
	if links != 0 {
		t.Fatalf("profile delete left %d skill links", links)
	}
	if err := st.DeleteProfile(ctx, profile.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second profile delete = %v, want ErrNotFound", err)
	}
}

func TestMemoryCRUDAndFilters(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	profile, err := st.CreateProfile(ctx, model.AgentProfile{Name: "Memory owner"})
	if err != nil {
		t.Fatal(err)
	}

	mk := func(m model.Memory) *model.Memory {
		t.Helper()
		created, err := st.CreateMemory(ctx, m)
		if err != nil {
			t.Fatalf("CreateMemory %q: %v", m.Content, err)
		}
		return created
	}
	pinned := mk(model.Memory{
		Content: "Pinned global fact", Category: "project", Importance: 1,
		Pinned: true, Tags: []string{"deploy"}, Scope: model.MemoryScopeGlobal,
	})
	high := mk(model.Memory{
		Content: "Architecture decision", Category: "architecture", Importance: 5,
		Tags: []string{"deploy", "db"}, Scope: model.MemoryScopeGlobal,
	})
	low := mk(model.Memory{
		Content: "Low importance note", Importance: 2, Scope: model.MemoryScopeGlobal,
	})
	scoped := mk(model.Memory{
		Content: "Profile preference", Category: "preference", Importance: 3,
		Scope: model.MemoryScopeProfile, ProfileID: profile.ID,
	})
	repo := mk(model.Memory{
		Content: "Repo convention", Category: "convention", Importance: 3,
		Scope: model.MemoryScopeRepo, RepoPath: "/repo/one",
	})
	archived := mk(model.Memory{
		Content: "Retired fact", Importance: 5, Scope: model.MemoryScopeGlobal,
	})
	archived.Archived = true
	if _, err := st.UpdateMemory(ctx, *archived); err != nil {
		t.Fatalf("archive memory: %v", err)
	}

	all, err := st.ListMemories(ctx, MemoryFilter{})
	if err != nil {
		t.Fatalf("ListMemories: %v", err)
	}
	if len(all) != 5 {
		t.Fatalf("all memories = %d, want 5 (archived excluded)", len(all))
	}
	if all[0].ID != pinned.ID || all[1].ID != high.ID {
		t.Fatalf("memory order = %s, %s; want pinned then high", all[0].ID, all[1].ID)
	}

	check := func(label string, f MemoryFilter, want int) {
		t.Helper()
		got, err := st.ListMemories(ctx, f)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if len(got) != want {
			t.Fatalf("%s = %d rows, want %d: %+v", label, len(got), want, got)
		}
	}
	check("scope global", MemoryFilter{Scope: model.MemoryScopeGlobal}, 3)
	check("scope profile", MemoryFilter{Scope: model.MemoryScopeProfile, ProfileID: profile.ID}, 1)
	check("scope repo", MemoryFilter{Scope: model.MemoryScopeRepo, RepoPath: "/repo/one"}, 1)
	check("category", MemoryFilter{Category: "architecture"}, 1)
	check("query", MemoryFilter{Query: "deploy"}, 2)
	yes := true
	check("pinned", MemoryFilter{Pinned: &yes}, 1)
	no := false
	check("unpinned", MemoryFilter{Pinned: &no}, 4)
	check("archived", MemoryFilter{IncludeArchived: true}, 6)
	check("archived scope", MemoryFilter{Scope: model.MemoryScopeGlobal, IncludeArchived: true}, 4)
	check("no match", MemoryFilter{Query: "zzzz"}, 0)

	if got, err := st.GetMemory(ctx, scoped.ID); err != nil || got.ProfileID != profile.ID {
		t.Fatalf("GetMemory = %+v, %v", got, err)
	}
	scoped.Content = "Updated preference"
	scoped.Importance = 4
	updated, err := st.UpdateMemory(ctx, *scoped)
	if err != nil {
		t.Fatalf("UpdateMemory: %v", err)
	}
	if updated.Content != "Updated preference" || updated.Importance != 4 {
		t.Fatalf("updated memory = %+v", updated)
	}
	scoped.Importance = 9
	if _, err := st.UpdateMemory(ctx, *scoped); err == nil {
		t.Fatal("invalid importance was accepted")
	}
	low.Scope = "workspace"
	if _, err := st.UpdateMemory(ctx, *low); err == nil {
		t.Fatal("invalid scope was accepted")
	}

	if err := st.DeleteMemory(ctx, repo.ID); err != nil {
		t.Fatalf("DeleteMemory: %v", err)
	}
	if _, err := st.GetMemory(ctx, repo.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetMemory after delete = %v, want ErrNotFound", err)
	}
	if err := st.DeleteMemory(ctx, repo.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}
}

func TestTaskProfileContextRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	profile, err := st.CreateProfile(ctx, model.AgentProfile{Name: "Task owner"})
	if err != nil {
		t.Fatal(err)
	}

	task := model.Task{
		ID: "tsk_profiled", Title: "Profiled task", Prompt: "do the brief",
		RepoPath: "/repo", AgentKind: "claude", Status: model.TaskQueued,
		ProfileID: profile.ID, Context: "## Agent role\nYou are Task owner.",
		ScheduleID: "sch_nightly", CreatedAt: testBase, UpdatedAt: testBase,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	got, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.ProfileID != profile.ID || got.Context != task.Context || got.ScheduleID != "sch_nightly" {
		t.Fatalf("task context fields = %+v", got)
	}
	if got.Prompt != task.Prompt {
		t.Fatalf("task prompt = %q, want the user brief", got.Prompt)
	}

	list, err := st.ListTasks(ctx, TaskFilter{ProfileID: profile.ID})
	if err != nil {
		t.Fatalf("ListTasks profile: %v", err)
	}
	if len(list) != 1 || list[0].Context != task.Context || list[0].ProfileID != profile.ID {
		t.Fatalf("profile filter = %+v", list)
	}
	if other, err := st.ListTasks(ctx, TaskFilter{ProfileID: "prf_other"}); err != nil || len(other) != 0 {
		t.Fatalf("other profile filter = %+v, %v", other, err)
	}

	if err := st.SetTaskSchedule(ctx, task.ID, "sch_morning"); err != nil {
		t.Fatalf("SetTaskSchedule: %v", err)
	}
	got, err = st.GetTask(ctx, task.ID)
	if err != nil || got.ScheduleID != "sch_morning" {
		t.Fatalf("schedule after narrow set = %+v, %v", got, err)
	}
	if err := st.SetTaskSchedule(ctx, "tsk_missing", "sch_x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetTaskSchedule missing = %v, want ErrNotFound", err)
	}

	got.Context = "## Agent role\nUpdated context."
	got.ScheduleID = ""
	got.Title = "Profiled task renamed"
	got.UpdatedAt = testBase.Add(time.Minute)
	if err := st.UpdateTask(ctx, *got); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	again, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.Context != got.Context || again.ScheduleID != "" {
		t.Fatalf("updated context fields = %+v", again)
	}

	plain := model.Task{
		ID: "tsk_plain", Title: "Plain", Prompt: "plain", RepoPath: "/repo",
		AgentKind: "claude", Status: model.TaskQueued,
		CreatedAt: testBase.Add(time.Minute), UpdatedAt: testBase.Add(time.Minute),
	}
	if err := st.CreateTask(ctx, plain); err != nil {
		t.Fatal(err)
	}
	gotPlain, err := st.GetTask(ctx, plain.ID)
	if err != nil || gotPlain.ProfileID != "" || gotPlain.Context != "" {
		t.Fatalf("plain task = %+v, %v", gotPlain, err)
	}

	// Deleting a profile never orphans or deletes durable task history.
	if err := st.DeleteProfile(ctx, profile.ID); err != nil {
		t.Fatalf("DeleteProfile with task history: %v", err)
	}
	survivor, err := st.GetTask(ctx, task.ID)
	if err != nil || survivor.ProfileID != profile.ID {
		t.Fatalf("task after profile delete = %+v, %v", survivor, err)
	}
}

func TestProfileStatsAndWork(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	profile, err := st.CreateProfile(ctx, model.AgentProfile{Name: "Stats"})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := st.CreateProfile(ctx, model.AgentProfile{Name: "No work"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateProfile(ctx, model.AgentProfile{Name: "Other"})
	if err != nil {
		t.Fatal(err)
	}

	mkTask := func(id string, status model.TaskStatus, profileID string, updatedAt time.Time) {
		t.Helper()
		if err := st.CreateTask(ctx, model.Task{
			ID: id, Title: id, Prompt: "p", RepoPath: "/repo", AgentKind: "claude",
			Status: status, ProfileID: profileID,
			CreatedAt: updatedAt.Add(-time.Hour), UpdatedAt: updatedAt,
		}); err != nil {
			t.Fatalf("CreateTask %s: %v", id, err)
		}
	}
	mkRun := func(id, taskID string, cost float64, lastActivity time.Time) {
		t.Helper()
		if err := st.CreateRun(ctx, model.Run{
			ID: id, TaskID: taskID, Attempt: 1, HerdrSession: "s",
			AgentKind: "claude", Status: model.RunEnded,
			StartedAt: lastActivity.Add(-time.Minute), LastActivityAt: lastActivity,
			Usage: &model.Usage{CostUSD: cost},
		}); err != nil {
			t.Fatalf("CreateRun %s: %v", id, err)
		}
	}

	mkTask("tsk_run", model.TaskRunning, profile.ID, testBase.Add(10*time.Minute))
	mkTask("tsk_blocked", model.TaskNeedsInput, profile.ID, testBase.Add(5*time.Minute))
	mkTask("tsk_done", model.TaskDone, profile.ID, testBase.Add(30*time.Minute))
	mkTask("tsk_failed", model.TaskFailed, profile.ID, testBase.Add(50*time.Minute))
	mkTask("tsk_review", model.TaskReview, profile.ID, testBase.Add(15*time.Minute))
	mkTask("tsk_other", model.TaskDone, other.ID, testBase.Add(90*time.Minute))
	mkRun("run_cost_a", "tsk_run", 0.50, testBase.Add(20*time.Minute))
	mkRun("run_cost_b", "tsk_blocked", 0.25, testBase.Add(6*time.Minute))
	mkRun("run_cost_c", "tsk_failed", 0, testBase.Add(40*time.Minute))
	mkRun("run_cost_other", "tsk_other", 1.00, testBase.Add(95*time.Minute))

	stats, err := st.CountProfileStats(ctx, profile.ID)
	if err != nil {
		t.Fatalf("CountProfileStats: %v", err)
	}
	if stats.Total != 5 || stats.Active != 1 || stats.NeedsInput != 2 ||
		stats.Done != 1 || stats.Failed != 1 {
		t.Fatalf("stats counts = %+v", stats)
	}
	if stats.CostUSD != 0.75 {
		t.Fatalf("stats cost = %v, want 0.75", stats.CostUSD)
	}
	if stats.LastActivityAt == nil || !stats.LastActivityAt.Equal(testBase.Add(50*time.Minute)) {
		t.Fatalf("stats last activity = %v", stats.LastActivityAt)
	}

	emptyStats, err := st.CountProfileStats(ctx, empty.ID)
	if err != nil {
		t.Fatalf("empty stats: %v", err)
	}
	if emptyStats.Total != 0 || emptyStats.CostUSD != 0 || emptyStats.LastActivityAt != nil {
		t.Fatalf("empty stats = %+v", emptyStats)
	}

	work, err := st.ListProfileWork(ctx, profile.ID, 50)
	if err != nil {
		t.Fatalf("ListProfileWork: %v", err)
	}
	wantOrder := []string{"tsk_failed", "tsk_done", "tsk_review", "tsk_run", "tsk_blocked"}
	if len(work) != len(wantOrder) {
		t.Fatalf("work = %d tasks, want %d", len(work), len(wantOrder))
	}
	for i, id := range wantOrder {
		if work[i].ID != id {
			t.Fatalf("work[%d] = %s, want %s", i, work[i].ID, id)
		}
	}
	limited, err := st.ListProfileWork(ctx, profile.ID, 2)
	if err != nil || len(limited) != 2 || limited[0].ID != "tsk_failed" {
		t.Fatalf("limited work = %+v, %v", limited, err)
	}
	if work, err := st.ListProfileWork(ctx, other.ID, 50); err != nil || len(work) != 1 {
		t.Fatalf("other work = %+v, %v", work, err)
	}
	if _, err := st.CountProfileStats(ctx, ""); err == nil {
		t.Fatal("CountProfileStats accepted an empty profile id")
	}
}
