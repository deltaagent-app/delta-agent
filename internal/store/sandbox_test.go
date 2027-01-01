package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// The project's switch is off for a new project and changes only through its
// own method; a run's recipe is stored with the run, and one that cannot be
// read stays a recipe, which no engine accepts.
func TestSandboxSwitchAndRecipe(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	p, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir(), Sandbox: true})
	if err != nil {
		t.Fatal(err)
	}
	read := func() *model.Project {
		t.Helper()
		got, err := st.GetProject(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if read().Sandbox {
		t.Error("a new project has the switch on")
	}
	if err := st.SetProjectSandbox(ctx, p.ID, true); err != nil || !read().Sandbox {
		t.Fatalf("switch on: %v", err)
	}
	edited := *read()
	edited.Name, edited.Sandbox = "Borealis", false
	if _, err := st.UpdateProject(ctx, edited); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Name != "Borealis" || !got.Sandbox {
		t.Errorf("an edit changed the switch: %+v", got)
	}
	if err := st.SetProjectSandbox(ctx, "prj_gone", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: %v", err)
	}

	if err := st.CreateTask(ctx, model.Task{ID: "tsk_1", Title: "t", Prompt: "p", RepoPath: p.Path, AgentKind: "claude", Status: model.TaskQueued}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, model.Run{ID: "run_1", TaskID: "tsk_1", Attempt: 1, AgentKind: "claude", Status: model.RunStarting, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	run, err := st.GetRun(ctx, "run_1")
	if err != nil || run.Sandbox != nil {
		t.Fatalf("a plain run = %+v, %v", run, err)
	}
	if err := st.SetRunSandbox(ctx, "run_1", &model.SandboxRecipe{Version: 1, Mode: model.PermissionAsk}); err != nil {
		t.Fatal(err)
	}
	if run, err = st.GetRun(ctx, "run_1"); err != nil || run.Sandbox == nil || run.Sandbox.Mode != model.PermissionAsk {
		t.Fatalf("stored recipe = %+v, %v", run, err)
	}
	if _, err := st.db.Exec(`UPDATE run SET sandbox = '{oops' WHERE id = 'run_1'`); err != nil {
		t.Fatal(err)
	}
	if run, err = st.GetRun(ctx, "run_1"); err != nil || run.Sandbox == nil || run.Sandbox.Version != 0 || !run.Sandbox.ReadsAPI() {
		t.Fatalf("unreadable recipe = %+v, %v", run, err)
	}
}
