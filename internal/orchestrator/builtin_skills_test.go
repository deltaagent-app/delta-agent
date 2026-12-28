package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/model"
)

func builtinSkills(t *testing.T, o *Orchestrator, projectID string) []model.Skill {
	t.Helper()
	skills, err := o.ListSkills(context.Background(), projectID, true, "")
	if err != nil {
		t.Fatalf("ListSkills: %v", err)
	}
	out := make([]model.Skill, 0)
	for _, skill := range skills {
		if skill.BuiltinKey != "" {
			out = append(out, skill)
		}
	}
	return out
}

func TestNewProjectGetsBuiltinSkills(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	project := createTestProject(t, o, "Atlas", t.TempDir())

	skills := builtinSkills(t, o, project.ID)
	if len(skills) != len(builtinSkillKeys) {
		t.Fatalf("builtin skills = %d, want %d: %+v", len(skills), len(builtinSkillKeys), skills)
	}
	seen := make(map[string]bool, len(skills))
	for _, skill := range skills {
		seen[skill.BuiltinKey] = true
		if skill.BuiltinVersion != builtinSkillVersion {
			t.Errorf("%s version = %d", skill.BuiltinKey, skill.BuiltinVersion)
		}
		if skill.Instructions == "" || skill.WhenToUse == "" || skill.Description == "" {
			t.Errorf("%s has empty documentation", skill.BuiltinKey)
		}
		wantGroup := platformSkillGroup
		if skill.BuiltinKey == artifactsSkillKey || strings.HasPrefix(skill.BuiltinKey, "artifact-") {
			wantGroup = artifactsSkillGroup
		}
		if skill.Group != wantGroup {
			t.Errorf("%s group = %q, want %q", skill.BuiltinKey, skill.Group, wantGroup)
		}
	}
	for _, key := range builtinSkillKeys {
		if !seen[key] {
			t.Errorf("missing builtin skill %s", key)
		}
	}
}

func TestEnsureBuiltinSkillsIsIdempotentAndPreservesEdits(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	project := createTestProject(t, o, "Atlas", t.TempDir())

	created, err := o.EnsureBuiltinSkills(context.Background())
	if err != nil {
		t.Fatalf("EnsureBuiltinSkills: %v", err)
	}
	if created != 0 {
		t.Fatalf("second seed created %d rows, want 0", created)
	}

	skills := builtinSkills(t, o, project.ID)
	if len(skills) == 0 {
		t.Fatal("no builtin skills")
	}
	edited := skills[0]
	instructions := edited.Instructions + "\n\nA local edit."
	if _, err := o.UpdateSkill(context.Background(), edited.ID, SkillInput{
		Instructions: &instructions, Archived: boolp(true),
	}); err != nil {
		t.Fatalf("UpdateSkill: %v", err)
	}

	if _, err := o.EnsureBuiltinSkills(context.Background()); err != nil {
		t.Fatalf("EnsureBuiltinSkills after edit: %v", err)
	}
	got, err := o.GetSkill(context.Background(), edited.ID)
	if err != nil {
		t.Fatalf("GetSkill: %v", err)
	}
	if got.Instructions != instructions {
		t.Fatal("re-seeding overwrote an edited builtin skill")
	}
	if !got.Archived {
		t.Fatal("re-seeding unarchived a builtin skill")
	}
	if len(builtinSkills(t, o, project.ID)) != len(builtinSkillKeys) {
		t.Fatal("re-seeding duplicated a builtin skill")
	}
}

func TestBuiltinSkillsAreProjectLocalAndNotImportable(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	source := createTestProject(t, o, "Atlas", t.TempDir())
	target := createTestProject(t, o, "Pulse", t.TempDir())

	// A user skill is importable; the platform guides are not, because every
	// project already has its own copy.
	if _, err := o.CreateSkill(context.Background(), source.ID, SkillInput{
		Name: strp("Auth audit"), Instructions: strp("read the boundary"),
	}); err != nil {
		t.Fatalf("CreateSkill: %v", err)
	}
	importable, err := o.Importable(context.Background(), target.ID)
	if err != nil {
		t.Fatalf("Importable: %v", err)
	}
	if len(importable) != 1 {
		t.Fatalf("importable projects = %d, want 1", len(importable))
	}
	if len(importable[0].Skills) != 1 || importable[0].Skills[0].Name != "Auth audit" {
		t.Fatalf("importable skills = %+v", importable[0].Skills)
	}

	// Each project has its own rows, not shared pointers.
	sourceBuiltins := builtinSkills(t, o, source.ID)
	targetBuiltins := builtinSkills(t, o, target.ID)
	if len(sourceBuiltins) != len(builtinSkillKeys) || len(targetBuiltins) != len(builtinSkillKeys) {
		t.Fatalf("builtin count source=%d target=%d", len(sourceBuiltins), len(targetBuiltins))
	}
	if sourceBuiltins[0].ID == targetBuiltins[0].ID {
		t.Fatal("builtin skills were shared across projects")
	}
}

func TestBuiltinSkillComposesIntoTaskContext(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	project := createTestProject(t, o, "Atlas", t.TempDir())
	skills := builtinSkills(t, o, project.ID)
	var selected []string
	for _, skill := range skills {
		if skill.BuiltinKey == taskProtocolSkillKey || skill.BuiltinKey == workspaceProtocolSkillKey {
			selected = append(selected, skill.ID)
		}
	}
	if len(selected) != 2 {
		t.Fatal("protocol skills not seeded")
	}
	profile := testAgent(t, o, project.ID, model.AgentProfile{
		Name: "Operator", Role: "Coding agent", AgentKind: "claude",
	}, selected...)
	_, text, err := o.resolveTaskContext(context.Background(), CreateTaskInput{
		ProjectID: project.ID, kept: keptOf(t, o, profile.ID),
	}, t.TempDir(), "claude")
	if err != nil {
		t.Fatalf("resolveTaskContext: %v", err)
	}
	if !strings.Contains(text, "### Delta Agent task protocol") {
		t.Fatalf("builtin skill heading missing: %q", text)
	}
	for _, key := range []string{taskProtocolSkillKey, workspaceProtocolSkillKey} {
		if !strings.Contains(text, artifactspkg.GuidePath(key)) {
			t.Errorf("context lacks %s pointer: %q", key, text)
		}
	}
	if strings.Contains(text, "ready for review") || strings.Contains(text, "## Worktrees, diffs and merge") {
		t.Fatalf("protocol bodies should be in guides: %q", text)
	}
	cwd := t.TempDir()
	if err := o.writeArtifactGuides(context.Background(), project.ID, cwd); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{taskProtocolSkillKey: "Follow the replies guide", workspaceProtocolSkillKey: "## Worktrees, diffs and merge"} {
		body, err := os.ReadFile(filepath.Join(cwd, artifactspkg.GuidePath(key)))
		if err != nil || !strings.Contains(string(body), want) {
			t.Errorf("guide %s missing content %q: %v", key, want, err)
		}
	}
	// The files come from the project's current rows, including operator edits;
	// archiving a protocol removes its guide and excludes it from new contexts.
	taskSkill, err := o.st.GetSkillByBuiltinKey(context.Background(), project.ID, taskProtocolSkillKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.UpdateSkill(context.Background(), taskSkill.ID, SkillInput{Instructions: strp("Custom finish instructions")}); err != nil {
		t.Fatal(err)
	}
	if err := o.writeArtifactGuides(context.Background(), project.ID, cwd); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(cwd, artifactspkg.GuidePath(taskProtocolSkillKey)))
	if err != nil || !strings.Contains(string(body), "Custom finish instructions") {
		t.Fatalf("edited guide missing: %v", err)
	}
	if _, err := o.UpdateSkill(context.Background(), taskSkill.ID, SkillInput{Archived: boolp(true)}); err != nil {
		t.Fatal(err)
	}
	if err := o.writeArtifactGuides(context.Background(), project.ID, cwd); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cwd, artifactspkg.GuidePath(taskProtocolSkillKey))); !os.IsNotExist(err) {
		t.Fatalf("archived guide still exists: %v", err)
	}
	_, text, err = o.resolveTaskContext(context.Background(), CreateTaskInput{ProjectID: project.ID, kept: keptOf(t, o, profile.ID)}, t.TempDir(), "claude")
	if err != nil || strings.Contains(text, artifactspkg.GuidePath(taskProtocolSkillKey)) {
		t.Fatalf("archived protocol still in context: %v\n%s", err, text)
	}
	if reach := skillReach(model.Skill{BuiltinKey: taskProtocolSkillKey}, nil, nil); reach == "" {
		t.Fatal("task guide must be protected by the library gate")
	}
	if reach := skillReach(model.Skill{BuiltinKey: workspaceProtocolSkillKey}, nil, nil); reach == "" {
		t.Fatal("workspace guide must be protected by the library gate")
	}
}

// The work-tracking guide makes an agent search the open issues before it
// files one, by both routes (the delta-agent:issue block and POST /api/issues).
func TestWorkTrackingSkillChecksForOpenDuplicates(t *testing.T) {
	var guide string
	for _, skill := range platformBuiltinSkills() {
		if skill.BuiltinKey == workTrackingSkillKey {
			guide = skill.Instructions
		}
	}
	if guide == "" {
		t.Fatal("work-tracking skill not defined")
	}
	check := strings.Index(guide, "### 1. Check for an open duplicate")
	block := strings.Index(guide, "### 2. Write the block")
	if check < 0 || block < 0 || check > block {
		t.Fatalf("duplicate check must come before the block (check=%d block=%d)", check, block)
	}
	for _, want := range []string{
		"status=triage,deferred,backlog,todo,in_progress,in_review",
		"contains every word, in any",
		"An open issue covers it: do not file a block.",
		"Regression of",
		"Run the duplicate check above before every create.",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("work-tracking guide lacks %q", want)
		}
	}
}

func TestSeedRestoresMissingBuiltinSkill(t *testing.T) {
	o, st := newTestOrchestrator(t)
	project := createTestProject(t, o, "Atlas", t.TempDir())
	skills := builtinSkills(t, o, project.ID)
	if len(skills) == 0 {
		t.Fatal("no builtin skills")
	}
	if err := st.DeleteSkill(context.Background(), skills[0].ID); err != nil {
		t.Fatalf("DeleteSkill: %v", err)
	}
	created, err := o.EnsureBuiltinSkills(context.Background())
	if err != nil {
		t.Fatalf("EnsureBuiltinSkills: %v", err)
	}
	if created != 1 {
		t.Fatalf("restored %d skills, want 1", created)
	}
	if len(builtinSkills(t, o, project.ID)) != len(builtinSkillKeys) {
		t.Fatal("missing builtin was not restored")
	}
}

func TestSkillGroupIsTrimmedKeptOnPartialUpdateAndCapped(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())

	skill, err := o.CreateSkill(ctx, project.ID, SkillInput{
		Name: strp("Review a diff"), Group: strp("  Code   review "),
	})
	if err != nil {
		t.Fatalf("CreateSkill: %v", err)
	}
	if skill.Group != "Code review" {
		t.Fatalf("group = %q, want %q", skill.Group, "Code review")
	}

	renamed, err := o.UpdateSkill(ctx, skill.ID, SkillInput{Name: strp("Review a change")})
	if err != nil {
		t.Fatalf("UpdateSkill: %v", err)
	}
	if renamed.Group != "Code review" {
		t.Fatalf("partial update dropped the group: %q", renamed.Group)
	}

	if _, err := o.UpdateSkill(ctx, skill.ID, SkillInput{
		Group: strp(strings.Repeat("g", maxSkillGroupLen+1)),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("long group err = %v, want ErrInvalid", err)
	}

	cleared, err := o.UpdateSkill(ctx, skill.ID, SkillInput{Group: strp("")})
	if err != nil {
		t.Fatalf("clear group: %v", err)
	}
	if cleared.Group != "" {
		t.Fatalf("cleared group = %q", cleared.Group)
	}
}
