package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// setFakeAgentsOnPath replaces PATH with fake executables for exactly kinds,
// so installed-agent checks do not depend on the machine running the test. Of
// the machine's own programs only git stays, linked on its own: its folder can
// hold real agents too.
func setFakeAgentsOnPath(t *testing.T, kinds ...string) {
	t.Helper()
	bin := t.TempDir()
	if git, err := exec.LookPath("git"); err == nil {
		if err := os.Symlink(git, filepath.Join(bin, filepath.Base(git))); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	for _, kind := range kinds {
		installFakeAgent(t, kind)
	}
}

// Git is there for the tests that need a repository; an agent that is
// installed on this machine is not.
func TestFakeAgentsOnPath(t *testing.T) {
	requireGitBinary(t)
	real := t.TempDir()
	for _, kind := range []string{"claude", "codex", "opencode", "agy"} {
		if err := os.WriteFile(filepath.Join(real, kind), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git := must(exec.LookPath("git"))(t)
	if err := os.Symlink(git, filepath.Join(real, filepath.Base(git))); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", real) // git and the agents in one folder
	setFakeAgentsOnPath(t, "claude")
	requireOnPath := func(name string, want bool) {
		t.Helper()
		path, err := exec.LookPath(name)
		if (err == nil) != want || filepath.Dir(path) == real {
			t.Errorf("%s: %q, %v", name, path, err)
		}
	}
	requireOnPath("git", true)
	requireOnPath("claude", true)
	for _, kind := range []string{"codex", "opencode", "agy"} {
		requireOnPath(kind, false)
	}
	gitRun(t, newGitRepo(t), "status")
}

func createSwitchRow(t *testing.T, st *store.Store, id string, edit func(*model.Task)) *model.Task {
	t.Helper()
	now := time.Now().UTC()
	task := model.Task{
		ID: id, Title: id, Prompt: "do the thing", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskReview, CreatedAt: now, UpdatedAt: now,
	}
	if edit != nil {
		edit(&task)
	}
	if err := st.CreateTask(context.Background(), task); err != nil {
		t.Fatalf("CreateTask %s: %v", id, err)
	}
	return &task
}

func findSwitchSub(t *testing.T, opts *SwitchOptions, kind, account string) SwitchSubscription {
	t.Helper()
	for _, sub := range opts.Subscriptions {
		if sub.Kind == kind && sub.Account == account {
			return sub
		}
	}
	t.Fatalf("no subscription %s/%s in %+v", kind, account, opts.Subscriptions)
	return SwitchSubscription{}
}

func TestTaskSwitchOptionsListsSubscriptionsAndUsage(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Agents.Allowed = []string{"claude", "codex", "opencode"}
	})
	setFakeAgentsOnPath(t, "claude", "codex", "opencode")
	ctx := context.Background()
	work := addTestClaudeAccount(t, o, "Work")
	now := time.Now().UTC()
	resets := now.Add(time.Hour)
	stale := now.Add(-time.Hour)

	defaultProvider := claudeUsage("default", limits.Window{Key: "session", Label: "Session", Percent: 30, ResetsAt: &resets})
	defaultProvider.Plan = "Pro"
	workProvider := claudeUsage(work.ID, fullWindow(resets))
	workProvider.Plan = "Max"
	codexProvider := limits.Provider{
		Kind: limits.KindCodex, Label: "Codex", Plan: "Plus", Status: limits.StatusOK,
		UpdatedAt: &stale, Windows: []limits.Window{fullWindow(resets)},
	}
	opencodeProvider := limits.Provider{
		Kind: limits.KindOpenCode, Label: "OpenCode", Plan: "Go", Status: limits.StatusUnavailable,
		UpdatedAt: &now, Windows: []limits.Window{fullWindow(resets)},
	}
	usage := &fakeUsage{}
	usage.set(defaultProvider, workProvider, codexProvider, opencodeProvider)
	o.SetUsageSource(usage)

	createSwitchRow(t, st, "tsk_opts", func(task *model.Task) {
		task.Title = "switch options"
		task.AgentKind = "claude"
		task.AgentAccount = work.ID
		task.AgentConfigDir = work.ConfigDir
		task.AgentModel = "claude-sonnet-5"
	})
	opts, err := o.TaskSwitchOptions(ctx, "tsk_opts")
	if err != nil {
		t.Fatalf("TaskSwitchOptions: %v", err)
	}
	if len(opts.Subscriptions) != 4 {
		t.Fatalf("subscriptions = %+v, want default/work Claude, Codex and OpenCode", opts.Subscriptions)
	}
	def := findSwitchSub(t, opts, "claude", DefaultClaudeAccountID)
	if def.KindLabel != "Claude Code" || def.Label != "Default" || def.Current ||
		def.Usage != "ok" || def.Plan != "Pro" || def.ResetsAt != nil || len(def.Windows) != 1 {
		t.Fatalf("default subscription = %+v", def)
	}
	workSub := findSwitchSub(t, opts, "claude", work.ID)
	if workSub.KindLabel != "Claude Code" || workSub.Label != "Work" || !workSub.Current ||
		workSub.Usage != "limited" || workSub.Plan != "Max" ||
		workSub.ResetsAt == nil || !workSub.ResetsAt.Equal(resets) || len(workSub.Windows) != 1 {
		t.Fatalf("work subscription = %+v", workSub)
	}
	codex := findSwitchSub(t, opts, "codex", "")
	if codex.KindLabel != "Codex" || codex.Label != "Codex" || codex.Current ||
		codex.Usage != "unknown" || codex.Plan != "Plus" || codex.ResetsAt != nil || len(codex.Windows) != 1 {
		t.Fatalf("stale codex subscription = %+v", codex)
	}
	oc := findSwitchSub(t, opts, "opencode", "")
	if oc.KindLabel != "OpenCode" || oc.Label != "OpenCode" || oc.Current ||
		oc.Usage != "unknown" || oc.Plan != "Go" || oc.ResetsAt != nil || len(oc.Windows) != 1 {
		t.Fatalf("unavailable opencode subscription = %+v", oc)
	}

	// The current flag names the task's agent account, even when the task
	// runs a provider's model: its brief still belongs to the Claude account.
	createSwitchRow(t, st, "tsk_opts_provider_model", func(task *model.Task) {
		task.AgentKind = "claude"
		task.AgentModel = "opencode-go/deepseek-v4-pro"
	})
	opts, err = o.TaskSwitchOptions(ctx, "tsk_opts_provider_model")
	if err != nil {
		t.Fatalf("TaskSwitchOptions provider model: %v", err)
	}
	for _, sub := range opts.Subscriptions {
		wantCurrent := sub.Kind == "claude" && sub.Account == DefaultClaudeAccountID
		if sub.Current != wantCurrent {
			t.Errorf("provider-model task current for %s/%s = %v, want %v", sub.Kind, sub.Account, sub.Current, wantCurrent)
		}
	}

	if _, err := o.TaskSwitchOptions(ctx, "tsk_missing_options"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing task options error = %v, want ErrNotFound", err)
	}
}

func TestTaskSwitchOptionsFiltersConfigInstallationAndProjectPolicy(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	setFakeAgentsOnPath(t, "claude")
	createSwitchRow(t, st, "tsk_filter", nil)

	opts, err := o.TaskSwitchOptions(ctx, "tsk_filter")
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Subscriptions) != 1 || opts.Subscriptions[0].Kind != "claude" ||
		opts.Subscriptions[0].Account != DefaultClaudeAccountID {
		t.Fatalf("with only claude installed = %+v", opts.Subscriptions)
	}
	// Installing Codex makes it selectable; OpenCode stays absent.
	installFakeAgent(t, "codex")
	opts, err = o.TaskSwitchOptions(ctx, "tsk_filter")
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Subscriptions) != 2 {
		t.Fatalf("with claude and codex installed = %+v", opts.Subscriptions)
	}
	findSwitchSub(t, opts, "codex", "")

	// Config can disable an installed kind.
	setConfig(o, func(c *config.Config) { c.Agents.Allowed = []string{"claude"} })
	opts, err = o.TaskSwitchOptions(ctx, "tsk_filter")
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Subscriptions) != 1 || opts.Subscriptions[0].Kind != "claude" {
		t.Fatalf("config disabled codex = %+v", opts.Subscriptions)
	}
	setConfig(o, func(c *config.Config) { c.Agents.Allowed = []string{"claude", "codex", "opencode"} })

	// Project policy filters kinds and Claude accounts.
	work := addTestClaudeAccount(t, o, "Work")
	project, err := st.CreateProject(ctx, model.Project{Name: "policy", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	createSwitchRow(t, st, "tsk_filter_project", func(task *model.Task) {
		task.ProjectID = project.ID
	})
	if err := o.SetProjectCostPolicy(ctx, project.ID, 1, model.ProjectCostPolicy{
		AllowedAgentKinds:     []string{"claude"},
		AllowedClaudeAccounts: []string{DefaultClaudeAccountID},
	}); err != nil {
		t.Fatalf("SetProjectCostPolicy: %v", err)
	}
	opts, err = o.TaskSwitchOptions(ctx, "tsk_filter_project")
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Subscriptions) != 1 {
		t.Fatalf("policy-filtered subscriptions = %+v, want only the default Claude account", opts.Subscriptions)
	}
	only := opts.Subscriptions[0]
	if only.Kind != "claude" || only.Account != DefaultClaudeAccountID || !only.Current {
		t.Fatalf("policy allowed = %+v", only)
	}
	if err := o.SetProjectCostPolicy(ctx, project.ID, 2, model.ProjectCostPolicy{
		AllowedAgentKinds:     []string{"codex"},
		AllowedClaudeAccounts: []string{work.ID},
	}); err != nil {
		t.Fatalf("SetProjectCostPolicy 2: %v", err)
	}
	opts, err = o.TaskSwitchOptions(ctx, "tsk_filter_project")
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Subscriptions) != 1 || opts.Subscriptions[0].Kind != "codex" {
		t.Fatalf("policy allowing only codex = %+v", opts.Subscriptions)
	}
}

func TestTaskSwitchOptionsOnRunner(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	setFakeAgentsOnPath(t)
	ctx := context.Background()
	now := time.Now().UTC()
	resets := now.Add(time.Hour)
	api := &fakeRunnerAPI{}
	claudeP := claudeUsage("default", limits.Window{Key: "session", Percent: 20, ResetsAt: &resets})
	claudeP.Plan = "Pro"
	codexP := limits.Provider{
		Kind: limits.KindCodex, Label: "Codex", Plan: "Plus", Status: limits.StatusOK,
		UpdatedAt: &now, Windows: []limits.Window{fullWindow(resets)},
	}
	api.setUsage(claudeP, codexP)
	o.SetUsageSource(&fakeUsage{})
	connectFakeRunnerAPI(t, o, "rnr_switch", t.TempDir(), api)

	createSwitchRow(t, st, "tsk_runner_opts", func(task *model.Task) {
		task.RunnerID = "rnr_switch"
	})
	opts, err := o.TaskSwitchOptions(ctx, "tsk_runner_opts")
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Subscriptions) != 2 {
		t.Fatalf("runner subscriptions = %+v, want the runner's claude and codex", opts.Subscriptions)
	}
	def := findSwitchSub(t, opts, "claude", DefaultClaudeAccountID)
	if !def.Current || def.Usage != "ok" || def.Plan != "Pro" {
		t.Fatalf("runner claude = %+v", def)
	}
	codex := findSwitchSub(t, opts, "codex", "")
	if codex.Usage != "limited" || codex.Plan != "Plus" || codex.ResetsAt == nil || !codex.ResetsAt.Equal(resets) {
		t.Fatalf("runner codex = %+v", codex)
	}

	// A runner that is not connected yet fails open on availability: all
	// built-ins are listed and usage is unknown.
	createSwitchRow(t, st, "tsk_runner_unknown", func(task *model.Task) {
		task.RunnerID = "rnr_not_connected"
	})
	opts, err = o.TaskSwitchOptions(ctx, "tsk_runner_unknown")
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Subscriptions) != 3 {
		t.Fatalf("offline runner subscriptions = %+v, want all built-ins", opts.Subscriptions)
	}
	for _, sub := range opts.Subscriptions {
		if sub.Usage != "unknown" || sub.Plan != "" || sub.ResetsAt != nil {
			t.Errorf("offline runner subscription %s = %+v, want unknown usage", sub.Kind, sub)
		}
	}
}

func TestSwitchTaskValidation(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	setFakeAgentsOnPath(t, "claude", "codex", "opencode")
	work := addTestClaudeAccount(t, o, "Work")

	eligible := createSwitchRow(t, st, "tsk_validate", func(task *model.Task) {
		task.Status = model.TaskReview
		task.UsageLimited = true
	})
	validInput := SwitchTaskInput{AgentKind: "codex", AgentModel: "gpt-5", AgentEffort: "high"}
	expectErr := func(name string, err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("%s: err = %v, want %v", name, err, want)
		}
	}
	expectInvalid := func(name string, in SwitchTaskInput) {
		t.Helper()
		_, err := o.SwitchTask(ctx, eligible.ID, in)
		expectErr(name, err, ErrInvalid)
	}

	if _, err := o.SwitchTask(ctx, "tsk_missing_switch", validInput); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing task: err = %v, want ErrNotFound", err)
	}
	notEligible := createSwitchRow(t, st, "tsk_not_eligible", nil)
	if _, err := o.SwitchTask(ctx, notEligible.ID, validInput); !errors.Is(err, ErrConflict) {
		t.Fatalf("not eligible: err = %v, want ErrConflict", err)
	}
	doneTask := createSwitchRow(t, st, "tsk_done_switch", func(task *model.Task) {
		task.Status = model.TaskDone
		task.UsageLimited = true
	})
	if _, err := o.SwitchTask(ctx, doneTask.ID, validInput); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "done") {
		t.Fatalf("done task: err = %v, want done conflict", err)
	}
	startingTask := createSwitchRow(t, st, "tsk_starting_switch", func(task *model.Task) {
		task.Status = model.TaskStarting
		task.UsageLimited = true
	})
	if _, err := o.SwitchTask(ctx, startingTask.ID, validInput); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "starting") {
		t.Fatalf("starting task: err = %v, want starting conflict", err)
	}

	expectInvalid("empty kind", SwitchTaskInput{AgentKind: ""})
	expectInvalid("unknown kind", SwitchTaskInput{AgentKind: "bogus"})
	expectInvalid("non-claude account", SwitchTaskInput{AgentKind: "codex", AgentAccount: "cacct_x"})
	expectInvalid("unknown claude account", SwitchTaskInput{AgentKind: "claude", AgentAccount: "cacct_missing"})
	expectInvalid("bad claude model", SwitchTaskInput{AgentKind: "claude", AgentModel: "bad model!"})
	expectInvalid("bad claude effort", SwitchTaskInput{AgentKind: "claude", AgentModel: "claude-sonnet-5", AgentEffort: "turbo"})
	expectInvalid("bad codex effort", SwitchTaskInput{AgentKind: "codex", AgentModel: "gpt-5", AgentEffort: "high!"})
	expectInvalid("opencode model without provider", SwitchTaskInput{AgentKind: "opencode", AgentModel: "glm-5"})
	expectInvalid("opencode unsupported provider", SwitchTaskInput{AgentKind: "opencode", AgentModel: "anthropic/claude-sonnet-5"})

	setConfig(o, func(c *config.Config) { c.Agents.Allowed = []string{"claude"} })
	_, err := o.SwitchTask(ctx, eligible.ID, validInput)
	expectErr("disabled kind", err, ErrInvalid)
	if !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("disabled kind error = %v", err)
	}
	setConfig(o, func(c *config.Config) { c.Agents.Allowed = []string{"claude", "codex", "opencode"} })

	// A paused instance refuses a switch before changing anything.
	if _, err := o.Pause(ctx, PauseInput{Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	_, err = o.SwitchTask(ctx, eligible.ID, validInput)
	var paused *PausedError
	if !errors.As(err, &paused) || !errors.Is(err, ErrConflict) {
		t.Fatalf("paused switch: err = %v, want PausedError", err)
	}
	if _, err := o.Resume(ctx, PauseInput{}); err != nil {
		t.Fatal(err)
	}

	// Project policy refusal.
	project, err := st.CreateProject(ctx, model.Project{Name: "switch policy", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	policyTask := createSwitchRow(t, st, "tsk_policy_switch", func(task *model.Task) {
		task.ProjectID = project.ID
		task.UsageLimited = true
	})
	if err := o.SetProjectCostPolicy(ctx, project.ID, 1, model.ProjectCostPolicy{
		AllowedAgentKinds:     []string{"claude"},
		AllowedClaudeAccounts: []string{DefaultClaudeAccountID},
	}); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]SwitchTaskInput{
		"policy kind":    {AgentKind: "codex"},
		"policy account": {AgentKind: "claude", AgentAccount: work.ID},
	} {
		_, err := o.SwitchTask(ctx, policyTask.ID, in)
		var pc *ProjectCostError
		if !errors.As(err, &pc) || pc.Hold.Reason != model.QueueHoldProjectAgentRestricted {
			t.Fatalf("%s: err = %v, want ProjectCostError project_agent_restricted", name, err)
		}
	}
	if got, _ := st.GetTask(ctx, policyTask.ID); got.AgentKind != "claude" || !got.UsageLimited {
		t.Fatalf("policy refusal changed the task: %+v", got)
	}

	// Only humans may switch.
	if _, err := o.SwitchTaskAs(ctx, AgentCaller(eligible.ID), eligible.ID, validInput); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("agent switch: err = %v, want ErrHumanGate", err)
	}

	// An uninstalled kind is refused too.
	setFakeAgentsOnPath(t)
	_, err = o.SwitchTask(ctx, eligible.ID, SwitchTaskInput{AgentKind: "claude"})
	expectErr("uninstalled claude", err, ErrInvalid)
	if got, _ := st.GetTask(ctx, eligible.ID); got.AgentKind != "claude" || !got.UsageLimited {
		t.Fatalf("validation left task changed: %+v", got)
	}
}

func TestSwitchTaskGuardConflicts(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	setFakeAgentsOnPath(t, "claude", "codex")
	createSwitchRow(t, st, "tsk_guards", func(task *model.Task) {
		task.UsageLimited = true
	})
	in := SwitchTaskInput{AgentKind: "codex", AgentModel: "gpt-5", AgentEffort: "high"}

	guards := []struct {
		name  string
		set   func()
		clear func()
	}{
		{"switching", func() { o.switching["tsk_guards"] = "run_other" }, func() { delete(o.switching, "tsk_guards") }},
		{"admitted", func() { o.admitted["tsk_guards"] = "/repo" }, func() { delete(o.admitted, "tsk_guards") }},
		{"starting", func() { o.starting["tsk_guards"] = &startAttempt{repo: "/repo"} }, func() { delete(o.starting, "tsk_guards") }},
		{"moving", func() { o.moving["tsk_guards"] = true }, func() { delete(o.moving, "tsk_guards") }},
		{"scratchpadCleaning", func() { o.scratchpadCleaning["tsk_guards"] = true }, func() { delete(o.scratchpadCleaning, "tsk_guards") }},
	}
	for _, g := range guards {
		o.mu.Lock()
		g.set()
		o.mu.Unlock()
		_, err := o.SwitchTask(ctx, "tsk_guards", in)
		o.mu.Lock()
		g.clear()
		o.mu.Unlock()
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("%s guard: err = %v, want ErrConflict", g.name, err)
		}
		task, _ := st.GetTask(ctx, "tsk_guards")
		if task.Status != model.TaskReview || task.AgentKind != "claude" || !task.UsageLimited {
			t.Fatalf("%s guard changed the task: %+v", g.name, task)
		}
		if runs, _ := st.ListRuns(ctx, "tsk_guards"); len(runs) != 0 {
			t.Fatalf("%s guard started a run: %+v", g.name, runs)
		}
	}
	o.mu.Lock()
	_, stillSwitching := o.switching["tsk_guards"]
	o.mu.Unlock()
	if stillSwitching {
		t.Fatal("a refused switch left its switching guard behind")
	}
}

func TestSwitchTaskStopsActiveRunAndStartsWithHandoff(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	setFakeAgentsOnPath(t, "claude", "codex")
	work := addTestClaudeAccount(t, o, "Work")
	createSwitchRow(t, st, "tsk_active_switch", func(task *model.Task) {
		task.Status = model.TaskQueued
		task.AgentKind = "claude"
		task.AgentAccount = work.ID
		task.AgentConfigDir = work.ConfigDir
		task.AgentModel = "claude-sonnet-5"
		task.AgentEffort = "medium"
	})
	if _, err := o.StartTask(ctx, "tsk_active_switch"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	waitTaskStatus(t, st, "tsk_active_switch", model.TaskReview)
	o.mu.Lock()
	_, active := o.active["tsk_active_switch"]
	o.mu.Unlock()
	if !active {
		t.Fatal("task has no active run to switch")
	}
	runs, err := st.ListRuns(ctx, "tsk_active_switch")
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs before switch = %+v, %v", runs, err)
	}
	oldRun := runs[0]
	now := time.Now().UTC()
	for _, m := range []model.Message{
		{Role: model.RoleUser, Kind: model.KindText, Content: "Please continue with the next file", CreatedAt: now},
		{Role: model.RoleAssistant, Kind: model.KindText, Content: "I refactored the parser.", CreatedAt: now},
	} {
		m.RunID = oldRun.ID
		if _, err := st.AppendMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if !o.markUsageLimited(ctx, "tsk_active_switch", "screen", "You've hit your limit") {
		t.Fatal("could not mark the task usage limited")
	}

	view, err := o.SwitchTask(ctx, "tsk_active_switch", SwitchTaskInput{
		AgentKind: "codex", AgentModel: "gpt-5", AgentEffort: "high",
	})
	if err != nil {
		t.Fatalf("SwitchTask: %v", err)
	}
	if view == nil {
		t.Fatal("nil view")
	}
	waitTaskStatus(t, st, "tsk_active_switch", model.TaskReview)
	task, err := st.GetTask(ctx, "tsk_active_switch")
	if err != nil {
		t.Fatal(err)
	}
	if task.AgentKind != "codex" || task.AgentAccount != "" || task.AgentConfigDir != "" ||
		task.AgentModel != "gpt-5" || task.AgentEffort != "high" {
		t.Fatalf("switched task fields = %+v", task)
	}
	if task.UsageLimited || task.QueueHold != nil {
		t.Fatalf("switched task kept marker/hold: limited=%v hold=%+v", task.UsageLimited, task.QueueHold)
	}
	runs, err = st.ListRuns(ctx, "tsk_active_switch")
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs after switch = %+v, %v", runs, err)
	}
	if runs[0].ID != oldRun.ID || runs[0].Status != model.RunEnded || runs[0].ExitReason != "switched" {
		t.Fatalf("old run = %+v, want ended switched", runs[0])
	}
	next := runs[1]
	if next.AgentKind != "codex" || next.Resumed || next.Attempt != 2 || next.PromptDeliveryID == "" {
		t.Fatalf("new run = %+v", next)
	}
	wantFrom := "Claude Code (Work) · claude-sonnet-5"
	wantTo := "Codex · gpt-5"
	for _, want := range []string{
		"This task was switched from " + wantFrom + " to " + wantTo + " after hitting a usage limit",
		"I refactored the parser.",
		"Please continue with the next file",
	} {
		if !strings.Contains(next.Handoff, want) {
			t.Fatalf("handoff lacks %q:\n%s", want, next.Handoff)
		}
	}
	if strings.Contains(next.Handoff, "do the thing") {
		t.Fatalf("handoff repeats the brief:\n%s", next.Handoff)
	}
	if oldRun.WorkspaceID != "" {
		closed := fake.closedWorkspaces()
		found := false
		for _, id := range closed {
			if id == oldRun.WorkspaceID {
				found = true
			}
		}
		if !found {
			t.Fatalf("old workspace %q was not closed; closed = %v", oldRun.WorkspaceID, closed)
		}
	}

	types := eventTypes(t, st, "tsk_active_switch")
	if types["run.stopped"] != 1 || types["task.switched"] != 1 || types[eventTaskUsageLimited] != 2 {
		t.Fatalf("events = %v, want run.stopped, task.switched and two marker changes", types)
	}
	if reason := eventPayload(t, st, "tsk_active_switch", "run.stopped")["reason"]; reason != "switched" {
		t.Fatalf("run.stopped reason = %v", reason)
	}
	sw := eventPayload(t, st, "tsk_active_switch", "task.switched")
	wantPayload := map[string]any{
		"from_kind": "claude", "from_kind_label": "Claude Code",
		"from_account": work.ID, "from_account_label": "Work",
		"from_model": "claude-sonnet-5", "from_effort": "medium",
		"from":    wantFrom,
		"to_kind": "codex", "to_kind_label": "Codex",
		"to_account": "", "to_account_label": "",
		"to_model": "gpt-5", "to_effort": "high",
		"to": wantTo,
	}
	for key, want := range wantPayload {
		if sw[key] != want {
			t.Errorf("task.switched[%s] = %v, want %v", key, sw[key], want)
		}
	}
	marker := eventPayload(t, st, "tsk_active_switch", eventTaskUsageLimited)
	if marker["limited"] != false || marker["source"] != "switched" {
		t.Fatalf("clear marker event = %v", marker)
	}
	starting := eventPayload(t, st, "tsk_active_switch", "run.starting")
	if starting["switched"] != true || starting["from"] != wantFrom || starting["to"] != wantTo ||
		starting["handoff"] != true || starting["agent"] != "codex" || starting["model"] != "gpt-5" ||
		starting["effort"] != "high" {
		t.Fatalf("run.starting = %v", starting)
	}

	msgs, _, err := st.ListMessages(ctx, next.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	foundStatus := false
	for _, m := range msgs {
		if m.Role == model.RoleSystem && m.Kind == model.KindStatus &&
			strings.Contains(m.Content, "Switched from "+wantFrom+" to "+wantTo) {
			foundStatus = true
			if m.ContentMsg == nil || m.ContentMsg.Code != "server.status.switchedStart" {
				t.Fatalf("switched start status content_msg = %+v", m.ContentMsg)
			}
		}
	}
	if !foundStatus {
		t.Fatalf("new run lacks the switched start status line: %+v", msgs)
	}
	if fake.promptCount() < 1 {
		t.Fatal("new run got no prompt")
	}
	lastPrompt := fake.lastPrompt()
	if !strings.Contains(lastPrompt, "This task was switched from "+wantFrom+" to "+wantTo) {
		t.Fatalf("new run prompt lacks the handoff:\n%s", lastPrompt)
	}
	o.mu.Lock()
	_, switching := o.switching["tsk_active_switch"]
	o.mu.Unlock()
	if switching {
		t.Fatal("switch guard left behind")
	}
}

func TestSwitchTaskClearsQueueHoldAndStartsFresh(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	setFakeAgentsOnPath(t, "claude", "codex")
	now := time.Now().UTC()
	resets := now.Add(time.Hour).UTC().Truncate(time.Second)
	createSwitchRow(t, st, "tsk_queued_switch", func(task *model.Task) {
		task.Status = model.TaskQueued
		task.AgentKind = "claude"
		task.AgentModel = "claude-sonnet-5"
		task.AgentEffort = "medium"
		task.AutoStart = false
	})
	if _, err := st.SetTaskQueueHold(ctx, "tsk_queued_switch", &model.QueueHold{
		Reason: model.QueueHoldUsageExhausted, Kind: "claude", Account: DefaultClaudeAccountID,
		ResetsAt: &resets, Since: now,
	}); err != nil {
		t.Fatal(err)
	}
	if !o.markUsageLimited(ctx, "tsk_queued_switch", "queue_hold", model.QueueHoldUsageExhausted) {
		t.Fatal("mark failed")
	}

	if _, err := o.SwitchTask(ctx, "tsk_queued_switch", SwitchTaskInput{
		AgentKind: "codex", AgentModel: "gpt-5", AgentEffort: "high",
	}); err != nil {
		t.Fatalf("SwitchTask: %v", err)
	}
	waitTaskStatus(t, st, "tsk_queued_switch", model.TaskReview)
	task, err := st.GetTask(ctx, "tsk_queued_switch")
	if err != nil {
		t.Fatal(err)
	}
	if task.AgentKind != "codex" || task.AgentModel != "gpt-5" || task.AgentEffort != "high" ||
		task.AgentAccount != "" || task.AgentConfigDir != "" {
		t.Fatalf("task fields = %+v", task)
	}
	if task.QueueHold != nil || task.UsageLimited {
		t.Fatalf("hold/marker survived: hold=%+v limited=%v", task.QueueHold, task.UsageLimited)
	}
	types := eventTypes(t, st, "tsk_queued_switch")
	if types[eventQueueReleased] != 1 || types["task.switched"] != 1 ||
		types[eventTaskUsageLimited] != 2 || types[eventQueueHoldOverridden] != 0 ||
		types["task.stopped"] != 0 {
		t.Fatalf("events = %v", types)
	}
	rel := eventPayload(t, st, "tsk_queued_switch", eventQueueReleased)
	if rel["reason"] != "switched" || rel["kind"] != "claude" || rel["account"] != DefaultClaudeAccountID {
		t.Fatalf("queue.released = %v", rel)
	}
	marker := eventPayload(t, st, "tsk_queued_switch", eventTaskUsageLimited)
	if marker["limited"] != false || marker["source"] != "switched" {
		t.Fatalf("clear marker event = %v", marker)
	}
	sw := eventPayload(t, st, "tsk_queued_switch", "task.switched")
	if sw["from_kind"] != "claude" || sw["from_account"] != DefaultClaudeAccountID ||
		sw["from_account_label"] != "Default" ||
		sw["from"] != "Claude Code (Default) · claude-sonnet-5" ||
		sw["to_kind"] != "codex" || sw["to"] != "Codex · gpt-5" ||
		sw["to_account"] != "" || sw["to_account_label"] != "" {
		t.Fatalf("task.switched = %v", sw)
	}
	runs, err := st.ListRuns(ctx, "tsk_queued_switch")
	if err != nil || len(runs) != 1 || runs[0].AgentKind != "codex" || runs[0].Resumed {
		t.Fatalf("runs = %+v, %v, want one fresh codex run", runs, err)
	}

	// A queued task held for plan usage is eligible even when its marker was
	// not set (for example a hold left from an earlier pass).
	createSwitchRow(t, st, "tsk_queued_hold_only", func(task *model.Task) {
		task.Status = model.TaskQueued
		task.AutoStart = false
	})
	if _, err := st.SetTaskQueueHold(ctx, "tsk_queued_hold_only", &model.QueueHold{
		Reason: model.QueueHoldUsageExhausted, Kind: "claude", Account: DefaultClaudeAccountID,
		ResetsAt: &resets, Since: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.SwitchTask(ctx, "tsk_queued_hold_only", SwitchTaskInput{AgentKind: "codex"}); err != nil {
		t.Fatalf("switch from hold alone: %v", err)
	}
	waitTaskStatus(t, st, "tsk_queued_hold_only", model.TaskReview)
	if task, _ := st.GetTask(ctx, "tsk_queued_hold_only"); task.QueueHold != nil || task.UsageLimited {
		t.Fatalf("hold-only task kept hold/marker: %+v", task)
	}
	types = eventTypes(t, st, "tsk_queued_hold_only")
	if types[eventQueueReleased] != 1 || types[eventTaskUsageLimited] != 0 {
		t.Fatalf("hold-only events = %v, want a release and no marker change", types)
	}
}

func TestSwitchTaskStopsNonStartableTaskBeforeStarting(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	setFakeAgentsOnPath(t, "claude", "codex")
	createSwitchRow(t, st, "tsk_waiting_switch", func(task *model.Task) {
		task.Status = model.TaskWaiting
		task.UsageLimited = true
	})
	view, err := o.SwitchTask(ctx, "tsk_waiting_switch", SwitchTaskInput{
		AgentKind: "codex", AgentModel: "gpt-5", AgentEffort: "high",
	})
	if err != nil {
		t.Fatalf("SwitchTask: %v", err)
	}
	if view == nil {
		t.Fatal("nil view")
	}
	waitTaskStatus(t, st, "tsk_waiting_switch", model.TaskReview)
	task, err := st.GetTask(ctx, "tsk_waiting_switch")
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskReview || task.AgentKind != "codex" || task.UsageLimited {
		t.Fatalf("task after switch = %+v", task)
	}
	types := eventTypes(t, st, "tsk_waiting_switch")
	if types["task.stopped"] != 1 || types["task.switched"] != 1 {
		t.Fatalf("events = %v, want task.stopped and task.switched", types)
	}
	if reason := eventPayload(t, st, "tsk_waiting_switch", "task.stopped")["reason"]; reason != "switched" {
		t.Fatalf("task.stopped reason = %v", reason)
	}
}

func TestSwitchTaskStartFailureReturnsSwitchStartError(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	work := addTestClaudeAccount(t, o, "Work")

	checkSwitchStartErr := func(err error, wantTo string) *SwitchStartError {
		t.Helper()
		var sse *SwitchStartError
		if !errors.As(err, &sse) {
			t.Fatalf("SwitchTask err = %v, want *SwitchStartError", err)
		}
		if sse.To != wantTo {
			t.Fatalf("SwitchStartError.To = %q, want %q", sse.To, wantTo)
		}
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("SwitchStartError unwrap = %v, want ErrUnavailable", err)
		}
		return sse
	}

	// The default account alias canonicalizes to the stored empty account and
	// the default config dir.
	createSwitchRow(t, st, "tsk_start_fail_default", func(task *model.Task) {
		task.Status = model.TaskQueued
		task.AgentKind = "codex"
		task.AgentModel = "gpt-5"
		task.AutoStart = false
	})
	if !o.markUsageLimited(ctx, "tsk_start_fail_default", "queue_hold", model.QueueHoldUsageExhausted) {
		t.Fatal("mark failed")
	}
	_, err := o.SwitchTask(ctx, "tsk_start_fail_default", SwitchTaskInput{
		AgentKind: "claude", AgentAccount: " default ", AgentModel: "claude-opus-5", AgentEffort: "high",
	})
	checkSwitchStartErr(err, "Claude Code (Default) · claude-opus-5")
	task, err := st.GetTask(ctx, "tsk_start_fail_default")
	if err != nil {
		t.Fatal(err)
	}
	if task.AgentKind != "claude" || task.AgentAccount != "" || task.AgentConfigDir != defaultClaudeAccount().ConfigDir ||
		task.AgentModel != "claude-opus-5" || task.AgentEffort != "high" {
		t.Fatalf("task after failed switch start = %+v", task)
	}
	if task.Status != model.TaskQueued || task.UsageLimited || task.QueueHold != nil {
		t.Fatalf("task state after failed switch start = %+v", task)
	}
	sw := eventPayload(t, st, "tsk_start_fail_default", "task.switched")
	if sw["to_kind"] != "claude" || sw["to_account"] != DefaultClaudeAccountID ||
		sw["to_account_label"] != "Default" || sw["to_model"] != "claude-opus-5" ||
		sw["to_effort"] != "high" || sw["to"] != "Claude Code (Default) · claude-opus-5" {
		t.Fatalf("task.switched = %v", sw)
	}
	marker := eventPayload(t, st, "tsk_start_fail_default", eventTaskUsageLimited)
	if marker["limited"] != false || marker["source"] != "switched" {
		t.Fatalf("marker clear event = %v", marker)
	}

	// A named Claude account stores its id and config directory.
	createSwitchRow(t, st, "tsk_start_fail_named", func(task *model.Task) {
		task.Status = model.TaskQueued
		task.AgentKind = "codex"
		task.AgentAccount = ""
		task.AgentConfigDir = ""
		task.AutoStart = false
	})
	if !o.markUsageLimited(ctx, "tsk_start_fail_named", "queue_hold", model.QueueHoldUsageExhausted) {
		t.Fatal("mark failed")
	}
	_, err = o.SwitchTask(ctx, "tsk_start_fail_named", SwitchTaskInput{
		AgentKind: "claude", AgentAccount: work.ID, AgentModel: "claude-sonnet-5", AgentEffort: "max",
	})
	checkSwitchStartErr(err, "Claude Code (Work) · claude-sonnet-5")
	task, err = st.GetTask(ctx, "tsk_start_fail_named")
	if err != nil {
		t.Fatal(err)
	}
	if task.AgentKind != "claude" || task.AgentAccount != work.ID || task.AgentConfigDir != work.ConfigDir ||
		task.AgentModel != "claude-sonnet-5" || task.AgentEffort != "max" || task.UsageLimited {
		t.Fatalf("task after named failed switch start = %+v", task)
	}
	sw = eventPayload(t, st, "tsk_start_fail_named", "task.switched")
	if sw["to_account"] != work.ID || sw["to_account_label"] != "Work" ||
		sw["to"] != "Claude Code (Work) · claude-sonnet-5" {
		t.Fatalf("named task.switched = %v", sw)
	}
	for _, id := range []string{"tsk_start_fail_default", "tsk_start_fail_named"} {
		o.mu.Lock()
		_, switching := o.switching[id]
		o.mu.Unlock()
		if switching {
			t.Fatalf("switch guard left behind for %s", id)
		}
	}
}
