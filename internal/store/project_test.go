package store

import (
	"context"
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestCreateProjectAdoptsUnfiledRows(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	// A row written before projects existed carries no project id.
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_legacy", Title: "Legacy", Prompt: "p", RepoPath: "/tmp/repo",
		AgentKind: "claude", Status: model.TaskDone,
	}); err != nil {
		t.Fatal(err)
	}

	project, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: "/tmp/atlas"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	task, err := st.GetTask(ctx, "tsk_legacy")
	if err != nil {
		t.Fatal(err)
	}
	if task.ProjectID != project.ID {
		t.Fatalf("legacy task project = %q, want %q", task.ProjectID, project.ID)
	}

	// A second project must not steal rows that already belong to the first.
	other, err := st.CreateProject(ctx, model.Project{Name: "Pulse", Path: "/tmp/pulse"})
	if err != nil {
		t.Fatal(err)
	}
	task, err = st.GetTask(ctx, "tsk_legacy")
	if err != nil {
		t.Fatal(err)
	}
	if task.ProjectID != project.ID {
		t.Fatalf("legacy task moved to %q, want %q", task.ProjectID, other.ID)
	}
	if other.Stats == nil || other.Stats.Tasks != 0 {
		t.Fatalf("second project stats = %+v, want no tasks", other.Stats)
	}
}

func TestListTasksScopedByProject(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	atlas, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: "/tmp/atlas"})
	if err != nil {
		t.Fatal(err)
	}
	pulse, err := st.CreateProject(ctx, model.Project{Name: "Pulse", Path: "/tmp/pulse"})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []model.Task{
		{ID: "tsk_a", Title: "Atlas one", Prompt: "p", RepoPath: "/tmp/atlas", AgentKind: "claude", ProjectID: atlas.ID},
		{ID: "tsk_b", Title: "Pulse one", Prompt: "p", RepoPath: "/tmp/pulse", AgentKind: "claude", ProjectID: pulse.ID},
	} {
		if err := st.CreateTask(ctx, row); err != nil {
			t.Fatal(err)
		}
	}

	got, err := st.ListTasks(ctx, TaskFilter{ProjectID: atlas.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "tsk_a" {
		t.Fatalf("atlas tasks = %+v", got)
	}

	counts, err := st.CountTasksByStatusFor(ctx, atlas.ID)
	if err != nil {
		t.Fatal(err)
	}
	if counts[string(model.TaskQueued)] != 1 {
		t.Fatalf("atlas queued = %d, want 1", counts[string(model.TaskQueued)])
	}

	all, err := st.ListTasks(ctx, TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("unscoped tasks = %d, want 2", len(all))
	}
}

func TestProjectScratchpadCleanupDefaultsAndOptOut(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	project, err := st.CreateProject(ctx, model.Project{
		Name: "Atlas", Path: "/tmp/atlas", CleanupClaudeScratchpads: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !project.CleanupClaudeScratchpads {
		t.Fatal("cleanup should default to enabled")
	}
	project.CleanupClaudeScratchpads = false
	project, err = st.UpdateProject(ctx, *project)
	if err != nil {
		t.Fatal(err)
	}
	if project.CleanupClaudeScratchpads {
		t.Fatal("explicit project opt-out was not persisted")
	}
	reloaded, err := st.GetProject(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.CleanupClaudeScratchpads {
		t.Fatal("opt-out was lost on reload")
	}
}

func TestDeleteProjectRefusesTasksAndCascadesRows(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	project, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: "/tmp/atlas"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateProfile(ctx, model.AgentProfile{
		Name: "Mara", ProjectID: project.ID,
	}); err != nil {
		t.Fatal(err)
	}
	skill, err := st.CreateSkill(ctx, model.Skill{Name: "Audit", ProjectID: project.ID})
	if err != nil {
		t.Fatal(err)
	}

	if err := st.DeleteProject(ctx, project.ID); err != nil {
		t.Fatalf("delete without tasks: %v", err)
	}
	if _, err := st.GetSkill(ctx, skill.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("skill survived project delete: %v", err)
	}

	// A project with tasks is refused.
	second, err := st.CreateProject(ctx, model.Project{Name: "Pulse", Path: "/tmp/pulse"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_keep", Title: "Keep", Prompt: "p", RepoPath: "/tmp/pulse",
		AgentKind: "claude", ProjectID: second.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteProject(ctx, second.ID); !errors.Is(err, ErrProjectNotEmpty) {
		t.Fatalf("delete with tasks = %v, want ErrProjectNotEmpty", err)
	}
}

// DeleteProjectAndTasks takes a project with its finished tasks in one
// transaction, and refuses, writing nothing, while one of them is open or a
// task elsewhere still waits for or reports to one of them.
func TestDeleteProjectAndTasks(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	sample, err := st.CreateProject(ctx, model.Project{Name: "sample-shop", Path: "/tmp/samples/sample-shop"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateProject(ctx, model.Project{Name: "Own", Path: "/tmp/own"})
	if err != nil {
		t.Fatal(err)
	}
	task := func(id, project string, status model.TaskStatus, edit func(*model.Task)) {
		t.Helper()
		row := model.Task{
			ID: id, Title: id, Prompt: "p", RepoPath: "/tmp/repo",
			AgentKind: "claude", ProjectID: project, Status: status,
		}
		if edit != nil {
			edit(&row)
		}
		if err := st.CreateTask(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	task("tsk_fixed", sample.ID, model.TaskDone, nil)
	task("tsk_review", sample.ID, model.TaskReview, nil)
	task("tsk_mine", other.ID, model.TaskDone, nil)
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_fixed", TaskID: "tsk_fixed", Attempt: 1, HerdrSession: "s",
		AgentKind: "claude", Status: model.RunEnded,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendEvent(ctx, model.TimelineEvent{TaskID: "tsk_fixed", RunID: "run_fixed", Type: "run.started"}); err != nil {
		t.Fatal(err)
	}
	skill, err := st.CreateSkill(ctx, model.Skill{Name: "Audit", ProjectID: sample.ID})
	if err != nil {
		t.Fatal(err)
	}
	rubric, err := st.CreateRubric(ctx, model.Rubric{Name: "Shop checks", ProjectID: sample.ID, Criteria: []string{"tests pass"}})
	if err != nil {
		t.Fatal(err)
	}

	refused := func(want string, ids ...string) {
		t.Helper()
		_, err := st.DeleteProjectAndTasks(ctx, sample.ID)
		var r *DeleteRefusedError
		if !errors.As(err, &r) || r.Reason != want || len(r.TaskIDs) != len(ids) || (len(ids) > 0 && r.TaskIDs[0] != ids[0]) {
			t.Fatalf("DeleteProjectAndTasks = %v, want refused %s %v", err, want, ids)
		}
		if _, err := st.GetProject(ctx, sample.ID); err != nil {
			t.Fatalf("a refused delete removed the project: %v", err)
		}
		if _, err := st.GetTask(ctx, "tsk_fixed"); err != nil {
			t.Fatalf("a refused delete removed a task: %v", err)
		}
	}
	refused(DeleteRefusedOpen, "tsk_review")
	if err := st.SetTaskStatus(ctx, "tsk_review", model.TaskStopped, ""); err != nil {
		t.Fatal(err)
	}

	// A queued task of another project waiting for one of the sample's.
	task("tsk_waits", other.ID, model.TaskQueued, func(row *model.Task) { row.DependsOn = "tsk_fixed" })
	refused(DeleteRefusedDependants, "tsk_waits")
	if err := st.SetTaskStatus(ctx, "tsk_waits", model.TaskStopped, ""); err != nil {
		t.Fatal(err)
	}
	// An unfinished subtask elsewhere reporting to one of them.
	task("tsk_child", other.ID, model.TaskRunning, func(row *model.Task) { row.ParentID = "tsk_fixed" })
	refused(DeleteRefusedChildren, "tsk_child")
	if err := st.SetTaskStatus(ctx, "tsk_child", model.TaskFailed, ""); err != nil {
		t.Fatal(err)
	}

	deleted, err := st.DeleteProjectAndTasks(ctx, sample.ID)
	if err != nil {
		t.Fatalf("DeleteProjectAndTasks: %v", err)
	}
	if len(deleted) != 2 {
		t.Fatalf("deleted %d tasks, want 2: %+v", len(deleted), deleted)
	}
	if _, err := st.GetProject(ctx, sample.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("project after delete = %v, want ErrNotFound", err)
	}
	for _, id := range []string{"tsk_fixed", "tsk_review"} {
		if got, err := st.GetTask(ctx, id); err == nil && got != nil {
			t.Fatalf("task %s survived the delete", id)
		}
	}
	if _, err := st.GetRun(ctx, "run_fixed"); err == nil {
		t.Fatal("the run survived the delete")
	}
	if evs, err := st.ListEvents(ctx, "tsk_fixed", 0); err != nil || len(evs) != 0 {
		t.Fatalf("events after delete = %v, %v", evs, err)
	}
	if _, err := st.GetSkill(ctx, skill.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("skill survived the delete: %v", err)
	}
	if got, err := st.GetRubric(ctx, rubric.ID); err == nil && got != nil {
		t.Fatal("the project's rubric survived the delete")
	}
	// The other project and its tasks are untouched.
	if _, err := st.GetTask(ctx, "tsk_mine"); err != nil {
		t.Fatalf("another project's task: %v", err)
	}
	if _, err := st.DeleteProjectAndTasks(ctx, sample.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}
}
