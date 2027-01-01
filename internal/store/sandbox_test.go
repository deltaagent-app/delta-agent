package store

import (
	"context"
	"errors"
	"reflect"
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

// A project's own hosts and limits change only through their own method, and
// what a task changes is stored with it. A value of a task that cannot be read
// leaves it no listed host, because it could have held the task down.
func TestSandboxSettingsAreStored(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	p, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir(),
		SandboxSettings: model.SandboxSettings{Hosts: []string{"made.example"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetProject(ctx, p.ID); err != nil || len(got.SandboxSettings.Hosts) != 0 || got.SandboxSettings.Hosts == nil {
		t.Fatalf("a new project = %+v, %v", got, err)
	}
	want := model.SandboxSettings{Hosts: []string{"db.internal:5432"}, CPUs: "2", Memory: "4G", Network: model.SandboxDirect}
	if err := st.SetProjectSandboxSettings(ctx, p.ID, want); err != nil {
		t.Fatal(err)
	}
	edited, err := st.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	edited.SandboxSettings = model.SandboxSettings{}
	if _, err := st.UpdateProject(ctx, *edited); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetProject(ctx, p.ID); err != nil || !reflect.DeepEqual(got.SandboxSettings, want) {
		t.Errorf("settings after an edit = %+v, %v; want %+v", got.SandboxSettings, err, want)
	}
	if err := st.SetProjectSandboxSettings(ctx, "prj_gone", want); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: %v", err)
	}

	own := &model.TaskSandbox{Hosts: []string{"staging.example"}, Memory: "1G", OnlyHosts: &[]string{"db.internal:5432"}, MaxCPUs: "1"}
	for id, sandbox := range map[string]*model.TaskSandbox{"tsk_own": own, "tsk_plain": nil} {
		if err := st.CreateTask(ctx, model.Task{ID: id, Title: "t", Prompt: "p", RepoPath: p.Path, AgentKind: "claude",
			Status: model.TaskQueued, Sandbox: sandbox}); err != nil {
			t.Fatal(err)
		}
		if got, err := st.GetTask(ctx, id); err != nil || !reflect.DeepEqual(got.Sandbox, sandbox) {
			t.Errorf("%s = %+v, %v; want %+v", id, got.Sandbox, err, sandbox)
		}
	}
	if _, err := st.db.Exec(`UPDATE task SET sandbox_settings = '{oops' WHERE id = 'tsk_own'`); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetTask(ctx, "tsk_own"); err != nil || got.Sandbox == nil || got.Sandbox.OnlyHosts == nil || len(*got.Sandbox.OnlyHosts) != 0 {
		t.Errorf("unreadable = %+v, %v", got.Sandbox, err)
	}
}
