package orchestrator

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
)

// A project that may use a plan's extra usage starts its tasks at 100%; the
// same plan still holds other projects, and other plans still hold it.
func TestExtraUsageLetsProjectPastPlanLimit(t *testing.T) {
	o, st, usage := newUsageQueueTest(t)
	stopQueueLoop(o)
	ctx := context.Background()
	resets := time.Now().Add(3 * time.Hour)
	usage.set(opencodeUsage("", fullWindow(resets)), claudeUsage("default", fullWindow(resets)))
	allowed := createTestProject(t, o, "Allowed", t.TempDir())
	other := createTestProject(t, o, "Other", t.TempDir())
	add := func(id string, p *model.Project, kind, mdl string) {
		t.Helper()
		if err := st.CreateTask(ctx, model.Task{
			ID: id, ProjectID: p.ID, Title: id, Prompt: "do it", RepoPath: p.Path,
			AgentKind: kind, AgentModel: mdl, Status: model.TaskQueued, AutoStart: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add("tsk_go", allowed, "opencode", "opencode-go/glm-5.3")
	add("tsk_claude_on_go", allowed, "claude", "opencode-go/glm-5.3")
	add("tsk_claude", allowed, "claude", "")
	add("tsk_other", other, "opencode", "opencode-go/glm-5.3")
	pass := func() map[string]bool {
		t.Helper()
		queued, err := st.QueuedTasks(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return o.applyUsageHolds(ctx, queued, nil)
	}
	if held := pass(); len(held) != 4 {
		t.Fatalf("held = %v, want all four", held)
	}

	if err := o.SetProjectCostPolicy(ctx, allowed.ID, 1, model.ProjectCostPolicy{
		ExtraUsage: []model.UsagePlan{{Kind: "opencode"}, {Kind: " opencode "}},
	}); err != nil {
		t.Fatal(err)
	}
	policy, _, err := st.ProjectCostPolicy(ctx, allowed.ID)
	if err != nil || len(policy.ExtraUsage) != 1 || policy.ExtraUsage[0] != (model.UsagePlan{Kind: "opencode"}) {
		t.Fatalf("stored policy = %+v, %v", policy, err)
	}
	held := pass()
	if held["tsk_go"] || held["tsk_claude_on_go"] || !held["tsk_claude"] || !held["tsk_other"] {
		t.Fatalf("held = %v, want only tsk_claude and tsk_other", held)
	}
	if got := eventPayload(t, st, "tsk_go", eventQueueReleased)["reason"]; got != "extra_usage" {
		t.Fatalf("release reason = %v", got)
	}

	// Reading a task does not mark it again, and a manual start is let through.
	for _, id := range []string{"tsk_go", "tsk_other"} {
		view, err := o.GetTask(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if want := id == "tsk_other"; view.UsageLimited != want || (view.QueueHold != nil) != want {
			t.Fatalf("%s: limited = %v, hold = %+v", id, view.UsageLimited, view.QueueHold)
		}
		var refused *UsageExhaustedError
		if err := o.checkUsageHold(ctx, view.Task); errors.As(err, &refused) != (id == "tsk_other") {
			t.Fatalf("%s: manual start = %v", id, err)
		}
	}

	// Turning it off holds the task again.
	if err := o.SetProjectCostPolicy(ctx, allowed.ID, 2, model.ProjectCostPolicy{}); err != nil {
		t.Fatal(err)
	}
	if held := pass(); !held["tsk_go"] {
		t.Fatalf("held = %v after turning extra usage off", held)
	}
}

func TestExtraUsageRefusesUnknownPlan(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	project := createTestProject(t, o, "Plans", t.TempDir())
	for _, plan := range []model.UsagePlan{{Kind: "nope"}, {Kind: "opencode", Account: "nope"}, {Kind: "codex", Account: "x"}} {
		err := o.SetProjectCostPolicy(context.Background(), project.ID, 1, model.ProjectCostPolicy{ExtraUsage: []model.UsagePlan{plan}})
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v, want ErrInvalid", plan, err)
		}
	}
}

// A pooled task of such a project may be placed on a runner whose sign-in is
// out of plan usage.
func TestExtraUsagePlacesPooledTaskOnExhaustedRunner(t *testing.T) {
	o, st, _ := newUsageQueueTest(t)
	stopQueueLoop(o)
	ctx := context.Background()
	project := createTestProject(t, o, "Pool", t.TempDir())
	r := mustRunner(t, st, "a", 2, "gpu")
	api := &fakeRunnerAPI{folders: map[string]bool{"/srv/app": true}}
	connectFakeRunnerAPI(t, o, r.ID, "/home/a", api)
	setRunnerClaudeUsage(t, o, r.ID, claudeUsage("default", limits.Window{Key: "session", Percent: 100}))
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_pool", ProjectID: project.ID, Title: "pool", Prompt: "do it", RepoPath: "/srv/app",
		AgentKind: "claude", Status: model.TaskQueued, AutoStart: true, RunnerPool: true, RunnerLabels: []string{"gpu"},
	}); err != nil {
		t.Fatal(err)
	}
	queued, _ := st.QueuedTasks(ctx)
	if _, held := o.placePooled(ctx, queued, nil, nil); !held["tsk_pool"] {
		t.Fatal("not held without extra usage")
	}
	if err := o.SetProjectCostPolicy(ctx, project.ID, 1, model.ProjectCostPolicy{
		ExtraUsage: []model.UsagePlan{{Kind: "claude", Account: "default"}},
	}); err != nil {
		t.Fatal(err)
	}
	queued, _ = st.QueuedTasks(ctx)
	pass, held := o.placePooled(ctx, queued, nil, nil)
	if held["tsk_pool"] || len(pass["tsk_pool"]) != 1 || !pass["tsk_pool"][0].extra {
		t.Fatalf("choices = %+v held = %v, want the exhausted runner", pass["tsk_pool"], held)
	}
	if task, _ := st.GetTask(ctx, "tsk_pool"); task.QueueHold != nil {
		t.Fatalf("hold = %+v", task.QueueHold)
	}
}
