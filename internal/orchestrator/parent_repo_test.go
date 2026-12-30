package orchestrator

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// A task keeps its folder when a person gives the project another one, and its
// agent can still start subtasks and follow-ups there, and nowhere else.
func TestChildTasksKeepTheParentFolderAfterTheProjectMoved(t *testing.T) {
	o, project, _, _ := newSubtaskTest(t)
	ctx := t.Context()
	oldDir := project.Path
	below := filepath.Join(oldDir, "below")
	if err := os.Mkdir(below, 0o755); err != nil {
		t.Fatal(err)
	}
	parent := startedTask(t, o, CreateTaskInput{Prompt: "lead the work", ProjectID: project.ID, AgentKind: "claude"})
	newDir := t.TempDir()
	if _, err := o.UpdateProject(ctx, project.ID, ProjectInput{Path: &newDir}); err != nil {
		t.Fatalf("UpdateProject: %v", err)
	}
	agent := AgentCaller(parent.ID)

	runID := "run_" + parent.ID
	o.captureSubtasks(ctx, parent.ID, runID, subtaskBlock("agent: claude\nkey: part", "Do a part."))
	subs, err := o.st.ListSubtasks(ctx, parent.ID)
	if err != nil || len(subs) != 1 || subs[0].RepoPath != oldDir {
		t.Fatalf("subtasks = %+v, %v; conversation:\n%s", subs, err, runMessages(t, o, runID))
	}
	next, err := o.FollowUpAs(ctx, agent, parent.ID, FollowupInput{Prompt: "Go on."})
	if err != nil || next.RepoPath != oldDir {
		t.Fatalf("agent follow-up = %+v, %v", next, err)
	}
	limited := AccountCaller(model.User{Projects: []model.ProjectGrant{{ProjectID: project.ID}}})
	if !limited.limited() {
		t.Fatal("the person is not limited to the project")
	}
	if next, err = o.FollowUpAs(ctx, limited, parent.ID, FollowupInput{Prompt: "Go on."}); err != nil || next.RepoPath != oldDir {
		t.Fatalf("limited person's follow-up = %+v, %v", next, err)
	}

	runner, err := o.st.CreateRunner(ctx, store.RunnerRecord{Name: "box", TokenSHA256: "h"})
	if err != nil {
		t.Fatal(err)
	}
	// A task a person started in the project's new folder.
	moved := startedTask(t, o, CreateTaskInput{Prompt: "new work", ProjectID: project.ID, AgentKind: "claude"})
	other := createTestProject(t, o, "Borealis", t.TempDir())
	link := filepath.Join(newDir, "link")
	if err := os.Symlink(other.Path, link); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(newDir, "dangling")
	if err := os.Symlink(filepath.Join(other.Path, "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		parent, repo string
		runner       *string
		pool         *bool
	}{
		"unrelated folder":         {parent: parent.ID, repo: t.TempDir()},
		"another project's folder": {parent: parent.ID, repo: other.Path},
		"folder that is not there": {parent: parent.ID, repo: filepath.Join(t.TempDir(), "missing")},
		"link out of the project":  {parent: moved.ID, repo: link},
		"missing, through a link":  {parent: moved.ID, repo: filepath.Join(link, "missing")},
		"link to nothing":          {parent: moved.ID, repo: dangling},
		"below the old folder":     {parent: parent.ID, repo: below},
		"above the old folder":     {parent: parent.ID, repo: filepath.Dir(oldDir)},
		"old folder, no parent":    {repo: oldDir},
		"old folder, other parent": {parent: moved.ID, repo: oldDir},
		"old path on a runner":     {parent: parent.ID, repo: oldDir, runner: &runner.ID},
		"old path on a pool":       {parent: parent.ID, repo: oldDir, pool: boolp(true)},
	} {
		_, err := o.CreateTaskAs(ctx, agent, CreateTaskInput{
			Prompt: "Do it.", ProjectID: project.ID, AgentKind: "claude", ParentID: tc.parent,
			RepoPath: tc.repo, RunnerID: tc.runner, RunnerPool: tc.pool, Autostart: boolp(false),
		})
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "folder or its worktrees") {
			t.Errorf("%s: err = %v, want a refused repo_path", name, err)
		}
	}
}

// A project reached through a link, and a runner's folder that is not on this
// machine, still count as the project's own.
func TestLimitedCallerKeepsAProjectBehindALink(t *testing.T) {
	o, project, _, _ := newSubtaskTest(t)
	base := t.TempDir()
	link := filepath.Join(base, "link")
	if err := os.Symlink(project.Path, link); err != nil {
		t.Fatal(err)
	}
	below := filepath.Join(project.Path, "below")
	if err := os.Mkdir(below, 0o755); err != nil {
		t.Fatal(err)
	}
	limited := AccountCaller(model.User{Projects: []model.ProjectGrant{{ProjectID: project.ID}}})
	for root, paths := range map[string][]string{
		link:           {link, below, filepath.Join(link, "below"), filepath.Join(link, "missing")},
		"/runner/work": {"/runner/work", "/runner/work/api"},
	} {
		p := *project
		p.Path = root
		for _, path := range paths {
			if err := o.checkCallerRepoPath(t.Context(), limited, &p, path); err != nil {
				t.Errorf("%s in a project at %s: %v", path, root, err)
			}
		}
		if err := o.checkCallerRepoPath(t.Context(), limited, &p, base); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s in a project at %s = %v, want ErrInvalid", base, root, err)
		}
	}
}
