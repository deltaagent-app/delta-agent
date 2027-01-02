package orchestrator

import (
	"context"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
)

// newWorktreeDefaultTest is an orchestrator with a worktree root, so the
// [git] worktrees switch alone decides whether worktrees are on.
func newWorktreeDefaultTest(t *testing.T, enabled bool) *Orchestrator {
	t.Helper()
	installFakeAgent(t, "claude")
	st := newTestStore(t)
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	cfg.Git.Worktrees = enabled
	cfg.Git.WorktreeRoot = filepath.Join(t.TempDir(), "worktrees")
	o := New(Deps{Config: cfg, Store: st, Bus: events.New()})
	stubScratchpadCleanup(o)
	t.Cleanup(o.Close)
	return o
}

// A new task in a git checkout runs in its own worktree unless something asks
// otherwise; a folder that cannot branch one runs the task in place, whatever
// was asked.
func TestNewTaskDefaultsToWorktreeInGitCheckout(t *testing.T) {
	ctx := context.Background()
	repo := newGitRepo(t)
	plain := t.TempDir()
	empty := t.TempDir()
	gitRun(t, empty, "init", "-b", "main")

	o := newWorktreeDefaultTest(t, true)
	create := func(name string, in CreateTaskInput) bool {
		t.Helper()
		in.Prompt, in.Autostart = "brief for "+name, boolp(false)
		view, err := o.CreateTask(ctx, in)
		if err != nil {
			t.Fatalf("%s: CreateTask: %v", name, err)
		}
		return view.Worktree
	}

	for _, tc := range []struct {
		name string
		in   CreateTaskInput
		want bool
	}{
		{"git checkout, nothing asked", CreateTaskInput{RepoPath: repo}, true},
		{"subfolder of a git checkout", CreateTaskInput{RepoPath: filepath.Join(repo, ".git", "..")}, true},
		{"git checkout, declined", CreateTaskInput{RepoPath: repo, Worktree: boolp(false)}, false},
		{"git checkout, asked", CreateTaskInput{RepoPath: repo, Worktree: boolp(true)}, true},
		{"plain folder, nothing asked", CreateTaskInput{RepoPath: plain}, false},
		{"plain folder, asked", CreateTaskInput{RepoPath: plain, Worktree: boolp(true)}, false},
		{"repository without a commit", CreateTaskInput{RepoPath: empty}, false},
	} {
		if got := create(tc.name, tc.in); got != tc.want {
			t.Errorf("%s: worktree = %v, want %v", tc.name, got, tc.want)
		}
	}

	// A new template defaults to a worktree. Kept settings hold whichever the
	// agent had: one that declined it keeps its tasks in the checkout.
	profile := testAgent(t, o, "", model.AgentProfile{Name: "Builder", Worktree: true})
	reviewer := testAgent(t, o, "", model.AgentProfile{Name: "Reviewer"})
	tpl, err := o.CreateTemplate(ctx, "", TemplateInput{Name: strp("Preset"), Prompt: strp("preset brief"), RepoPath: strp(repo)})
	if err != nil || !tpl.Worktree {
		t.Fatalf("new template = %+v, %v; want worktree on", tpl, err)
	}
	if !create("kept worktree", CreateTaskInput{RepoPath: repo, kept: keptOf(t, o, profile.ID)}) {
		t.Error("a task that keeps a worktree should run in one")
	}
	if create("kept checkout", CreateTaskInput{RepoPath: repo, kept: keptOf(t, o, reviewer.ID)}) {
		t.Error("a task that keeps the checkout should run in it")
	}
	if !create("template default", CreateTaskInput{TemplateID: tpl.ID}) {
		t.Error("a task from a new template should run in its own worktree")
	}
	if !create("explicit over kept", CreateTaskInput{RepoPath: repo, kept: keptOf(t, o, reviewer.ID), Worktree: boolp(true)}) {
		t.Error("an explicit request should win over the kept settings")
	}

	// An edit of a queued task cannot switch a worktree on in a plain folder.
	queued, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "edit me", RepoPath: plain, Autostart: boolp(false)})
	if err != nil {
		t.Fatal(err)
	}
	edited, err := o.EditTask(ctx, queued.ID, EditTaskInput{Worktree: boolp(true)})
	if err != nil || edited.Worktree {
		t.Fatalf("edit in a plain folder = %+v, %v; want no worktree", edited, err)
	}
}

// With [git] worktrees off, no new task gets a worktree, even in a git
// checkout or when asked.
func TestNewTaskWorktreeNeedsTheSwitch(t *testing.T) {
	ctx := context.Background()
	repo := newGitRepo(t)
	o := newWorktreeDefaultTest(t, false)
	for _, in := range []CreateTaskInput{
		{Prompt: "nothing asked", RepoPath: repo, Autostart: boolp(false)},
		{Prompt: "asked", RepoPath: repo, Autostart: boolp(false), Worktree: boolp(true)},
	} {
		view, err := o.CreateTask(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if view.Worktree {
			t.Errorf("%s: worktree on while [git] worktrees is off", in.Prompt)
		}
	}
}

// Project responses report whether the folder is a git checkout, which the
// new task form uses for its worktree default.
func TestProjectReportsGitCheckout(t *testing.T) {
	ctx := context.Background()
	repo := newGitRepo(t)
	plain := t.TempDir()
	o := newWorktreeDefaultTest(t, true)

	gitProject, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Repo"), Path: strp(repo)})
	if err != nil || !gitProject.Git {
		t.Fatalf("create git project = %+v, %v; want git", gitProject, err)
	}
	plainProject, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Notes"), Path: strp(plain)})
	if err != nil || plainProject.Git {
		t.Fatalf("create plain project = %+v, %v; want no git", plainProject, err)
	}
	got, err := o.GetProject(ctx, gitProject.ID)
	if err != nil || !got.Git {
		t.Fatalf("get git project = %+v, %v", got, err)
	}
	updated, err := o.UpdateProject(ctx, plainProject.ID, ProjectInput{Description: strp("plain notes")})
	if err != nil || updated.Git {
		t.Fatalf("update plain project = %+v, %v", updated, err)
	}
	list, err := o.ListProjects(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, p := range list {
		seen[p.ID] = p.Git
	}
	if !seen[gitProject.ID] || seen[plainProject.ID] {
		t.Fatalf("list git flags = %v", seen)
	}
}
