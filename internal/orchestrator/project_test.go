package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func createTestProject(t *testing.T, o *Orchestrator, name, path string) *model.Project {
	t.Helper()
	project, err := o.CreateProject(context.Background(), ProjectInput{RunsIn: "host",
		Name: strp(name), Path: strp(path),
	})
	if err != nil {
		t.Fatalf("CreateProject %s: %v", name, err)
	}
	return project
}

func TestCreateProjectResolvesWorkingDirectory(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	dir := t.TempDir()

	project := createTestProject(t, o, "Atlas", dir)
	if project.Path != filepath.Clean(dir) {
		t.Fatalf("path = %q, want %q", project.Path, filepath.Clean(dir))
	}
	if !project.CleanupClaudeScratchpads {
		t.Fatal("new projects should clean Claude scratchpads by default")
	}
	cleanup := false
	project, err := o.UpdateProject(context.Background(), project.ID, ProjectInput{
		CleanupClaudeScratchpads: &cleanup,
	})
	if err != nil {
		t.Fatal(err)
	}
	if project.CleanupClaudeScratchpads {
		t.Fatal("project scratchpad opt-out was not persisted")
	}

	if _, err := o.CreateProject(context.Background(), ProjectInput{RunsIn: "host",
		Name: strp("Missing"), Path: strp(filepath.Join(dir, "nope")),
	}); err == nil {
		t.Fatal("expected an error for a missing directory")
	}

	// A second project may not claim the same working directory.
	if _, err := o.CreateProject(context.Background(), ProjectInput{RunsIn: "host",
		Name: strp("Duplicate"), Path: strp(dir),
	}); err == nil {
		t.Fatal("expected an error for a duplicate working directory")
	}
}

func TestCreateTaskUsesProjectWorkingDirectory(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	dir := t.TempDir()
	project := createTestProject(t, o, "Atlas", dir)

	autostart := false
	view, err := o.CreateTask(context.Background(), CreateTaskInput{
		ProjectID: project.ID,
		Prompt:    "do the thing",
		Autostart: &autostart,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if view.ProjectID != project.ID {
		t.Fatalf("task project = %q, want %q", view.ProjectID, project.ID)
	}
	if view.RepoPath != project.Path {
		t.Fatalf("task repo = %q, want the project path %q", view.RepoPath, project.Path)
	}

	// The dashboard only counts the project that owns the task.
	other := createTestProject(t, o, "Pulse", t.TempDir())
	dashboard, err := o.Dashboard(context.Background(), other.ID)
	if err != nil {
		t.Fatalf("Dashboard: %v", err)
	}
	if dashboard.Counts["total"] != 0 {
		t.Fatalf("other project total = %d, want 0", dashboard.Counts["total"])
	}
	dashboard, err = o.Dashboard(context.Background(), project.ID)
	if err != nil {
		t.Fatalf("Dashboard: %v", err)
	}
	if dashboard.Counts["total"] != 1 {
		t.Fatalf("project total = %d, want 1", dashboard.Counts["total"])
	}
}

func TestImportCopiesSkillsBetweenProjects(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	source := createTestProject(t, o, "Atlas", t.TempDir())
	target := createTestProject(t, o, "Pulse", t.TempDir())

	skill, err := o.CreateSkill(ctx, source.ID, SkillInput{
		Name: strp("Auth audit"), WhenToUse: strp("when auth changes"),
		Instructions: strp("read the boundary"), Tags: &[]string{"security"},
		Group: strp("Security"),
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := o.ImportInto(ctx, target.ID, ImportRequest{SkillIDs: []string{skill.ID}})
	if err != nil {
		t.Fatalf("ImportInto: %v", err)
	}
	if len(result.Skills) != 1 {
		t.Fatalf("imported skills = %d, want 1", len(result.Skills))
	}
	// The skill was copied into the target, not shared across projects.
	copied, err := st.GetSkill(ctx, result.Skills[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if copied.ProjectID != target.ID || copied.ID == skill.ID || copied.Group != "Security" {
		t.Fatalf("copied skill = %+v", copied)
	}

	// Importing again reuses the same-named row instead of duplicating it.
	again, err := o.ImportInto(ctx, target.ID, ImportRequest{SkillIDs: []string{skill.ID}})
	if err != nil {
		t.Fatalf("second ImportInto: %v", err)
	}
	if len(again.Skills) != 1 || again.Skills[0].ID != copied.ID {
		t.Fatalf("second import = %+v, want %s", again.Skills, copied.ID)
	}

	// A named agent is not copied, and the result says which was left out.
	mara := testAgent(t, o, source.ID, model.AgentProfile{Name: "Mara"})
	mixed, err := o.ImportInto(ctx, target.ID, ImportRequest{ProfileIDs: []string{mara.ID}, SkillIDs: []string{skill.ID}})
	if err != nil || len(mixed.Skills) != 1 || len(mixed.Skipped) != 1 || mixed.Skipped[0] != mara.ID {
		t.Fatalf("import with an agent = %+v, %v", mixed, err)
	}
	if left, err := o.ListProfiles(ctx, target.ID, true, ""); err != nil || len(left) != 0 {
		t.Fatalf("target agents = %+v, %v, want none", left, err)
	}
}

func TestDeleteProjectKeepsWorkHistory(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	dir := t.TempDir()
	project := createTestProject(t, o, "Atlas", dir)

	autostart := false
	if _, err := o.CreateTask(context.Background(), CreateTaskInput{
		ProjectID: project.ID, Prompt: "keep me", Autostart: &autostart,
	}); err != nil {
		t.Fatal(err)
	}
	if err := o.DeleteProject(context.Background(), project.ID); err == nil {
		t.Fatal("expected the project delete to be refused while it owns tasks")
	}
	if _, err := o.GetProject(context.Background(), project.ID); err != nil {
		t.Fatalf("project disappeared after a refused delete: %v", err)
	}
}

func TestProjectPathAcceptsHomeRelative(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	project, err := o.CreateProject(context.Background(), ProjectInput{RunsIn: "host",
		Name: strp("Home"), Path: strp("~"),
	})
	if err != nil {
		t.Fatalf("CreateProject ~: %v", err)
	}
	if project.Path != filepath.Clean(home) {
		t.Fatalf("path = %q, want %q", project.Path, filepath.Clean(home))
	}
}

// A new folder with a repository, as New project makes it: a bare name goes
// in the projects root, and what cannot be created leaves nothing.
func TestCreateProjectInANewFolder(t *testing.T) {
	o, root := projectWorld(t)
	p, err := o.CreateProject(t.Context(), ProjectInput{RunsIn: "host", Name: strp("Atlas"), Path: strp("atlas"), NewFolder: true})
	if err != nil || p.Path != filepath.Join(root, "atlas") || !isGitCheckout(t.Context(), p.Path) {
		t.Fatalf("project %+v, %v", p, err)
	}
	base := t.TempDir()
	for name, c := range map[string]struct {
		in   ProjectInput
		want error
	}{
		"a folder that is there": {ProjectInput{RunsIn: "host", Name: strp("B"), Path: strp("atlas"), NewFolder: true}, ErrConflict},
		"no path":                {ProjectInput{RunsIn: "host", Name: strp("B"), NewFolder: true}, ErrInvalid},
		"a missing parent":       {ProjectInput{RunsIn: "host", Name: strp("B"), Path: strp(filepath.Join(base, "no", "b")), NewFolder: true}, ErrInvalid},
		"on a runner":            {ProjectInput{RunsIn: "host", Name: strp("B"), Path: strp("/srv/b"), RunnerPool: boolp(true), NewFolder: true}, ErrInvalid},
		"an unknown mode":        {ProjectInput{RunsIn: "host", Path: strp(filepath.Join(base, "b")), PermissionMode: strp("yolo"), NewFolder: true}, ErrInvalid},
	} {
		if _, err := o.CreateProject(t.Context(), c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := o.UpdateProject(t.Context(), p.ID, ProjectInput{NewFolder: true}); !errors.Is(err, ErrInvalid) {
		t.Errorf("on an existing project: %v", err)
	}
	if names := entries(t, base); len(names) != 0 || len(allProjects(t, o)) != 1 {
		t.Errorf("left: %v", names)
	}
}
