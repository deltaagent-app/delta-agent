package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

func setModules(t *testing.T, o *Orchestrator, projectID string, switches map[string]bool) *model.Project {
	t.Helper()
	p, err := o.UpdateProject(context.Background(), projectID, ProjectInput{Modules: &switches})
	if err != nil {
		t.Fatalf("UpdateProject modules %v: %v", switches, err)
	}
	return p
}

// allOff switches every module off in a project.
func allOff() map[string]bool {
	out := map[string]bool{}
	for _, key := range modules.Keys() {
		out[key] = false
	}
	return out
}

func TestSettingsModulesSwitchLiveSurviveRestartAndReset(t *testing.T) {
	ctx := context.Background()
	file := settingsFile(t)
	st := newTestStore(t)
	o := newSettingsOrchestrator(t, file, st)

	// A config.toml without [modules] keeps every module on.
	view := o.Settings(ctx)
	if !slices.Equal(view.Editable.ModulesEnabled.Value, modules.Keys()) || view.Editable.ModulesEnabled.Source != "file" {
		t.Fatalf("modules at boot = %+v", view.Editable.ModulesEnabled)
	}
	if len(view.Modules) != len(modules.Keys()) {
		t.Fatalf("catalogue = %+v", view.Modules)
	}

	view2, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyModulesEnabled: []string{"insights", "issues"}}))
	if err != nil {
		t.Fatalf("set modules: %v", err)
	}
	ed := view2.Editable.ModulesEnabled
	if !slices.Equal(ed.Value, []string{"issues", "insights"}) || ed.Source != "override" ||
		!slices.Equal(ed.FileValue, modules.Keys()) {
		t.Fatalf("modules.enabled = %+v", ed)
	}
	if !o.conf().Modules.Set().On(modules.Issues) || o.conf().Modules.Set().On(modules.Fleet) {
		t.Fatalf("effective = %v", o.conf().Modules.Keys())
	}

	// Stored, so a restart keeps it.
	again := newSettingsOrchestrator(t, file, st)
	if got := again.conf().Modules.Keys(); !slices.Equal(got, []string{"issues", "insights"}) {
		t.Fatalf("after restart = %v", got)
	}

	// Every module off is a valid choice.
	view2, err = o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyModulesEnabled: []string{}}))
	if err != nil || len(view2.Editable.ModulesEnabled.Value) != 0 {
		t.Fatalf("none = %+v %v", view2.Editable.ModulesEnabled, err)
	}

	// The file's set in another order needs no override.
	all := modules.Keys()
	slices.Reverse(all)
	view2, err = o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyModulesEnabled: all}))
	if err != nil || view2.Editable.ModulesEnabled.Source != "file" {
		t.Fatalf("same as the file = %+v %v", view2.Editable.ModulesEnabled, err)
	}

	if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyModulesEnabled: []string{"rockets"}})); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "rockets") {
		t.Fatalf("unknown module = %v", err)
	}
	if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyModulesEnabled: "issues"})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("not a list = %v", err)
	}

	if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{config.KeyModulesEnabled: []string{"fleet"}})); err != nil {
		t.Fatal(err)
	}
	view2, err = o.ResetSettings(ctx, []string{config.KeyModulesEnabled})
	if err != nil || view2.Editable.ModulesEnabled.Source != "file" || !slices.Equal(o.conf().Modules.Keys(), modules.Keys()) {
		t.Fatalf("reset = %+v %v", view2.Editable.ModulesEnabled, err)
	}
	if last := view2.History[0].Payload; last["key"] != config.KeyModulesEnabled || last["action"] != "reset" {
		t.Fatalf("history = %+v", last)
	}
}

func TestProjectModulesOverrideTheGlobalSet(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	setConfig(o, func(c *config.Config) {
		keys := []string{modules.GitReview, modules.Issues}
		c.Modules.Enabled = &keys
	})

	created, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host",
		Name: strp("Atlas"), Path: strp(t.TempDir()),
		Modules: &map[string]bool{modules.Fleet: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(created.EnabledModules, []string{"issues", "fleet", "git_review"}) {
		t.Fatalf("created enabled = %v", created.EnabledModules)
	}

	p := setModules(t, o, created.ID, map[string]bool{modules.Issues: false, modules.Insights: true})
	if !slices.Equal(p.EnabledModules, []string{"git_review", "insights"}) || p.Modules[modules.Fleet] {
		t.Fatalf("updated = %v (switches %v)", p.EnabledModules, p.Modules)
	}
	got, err := o.GetProject(ctx, created.ID)
	if err != nil || !slices.Equal(got.EnabledModules, p.EnabledModules) {
		t.Fatalf("GetProject = %v %v", got.EnabledModules, err)
	}
	list, err := o.ListProjects(ctx, false)
	if err != nil || len(list) != 1 || !slices.Equal(list[0].EnabledModules, p.EnabledModules) {
		t.Fatalf("ListProjects = %+v %v", list, err)
	}
	if !o.moduleOn(ctx, created.ID, modules.Insights) || o.moduleOn(ctx, created.ID, modules.Issues) {
		t.Fatal("moduleOn disagrees with the project")
	}
	// An unfiled task follows the global set.
	if !o.moduleOn(ctx, "", modules.Issues) || o.moduleOn(ctx, "", modules.Insights) {
		t.Fatal("moduleOn for no project should follow the global set")
	}

	// A PATCH without modules keeps the switches; {} clears them.
	p, err = o.UpdateProject(ctx, created.ID, ProjectInput{Description: strp("x")})
	if err != nil || !p.Modules[modules.Insights] {
		t.Fatalf("PATCH without modules = %v %v", p.Modules, err)
	}
	p = setModules(t, o, created.ID, map[string]bool{})
	if len(p.Modules) != 0 || !slices.Equal(p.EnabledModules, []string{"issues", "git_review"}) {
		t.Fatalf("cleared = %v %v", p.Modules, p.EnabledModules)
	}

	if _, err := o.UpdateProject(ctx, created.ID, ProjectInput{Modules: &map[string]bool{"rockets": true}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown module = %v", err)
	}
}

// Switching a module off changes what a new task is taught.
func TestModulesOffLeaveTheirContextOut(t *testing.T) {
	o, project, backend, _ := newSubtaskTest(t)
	ctx := context.Background()
	repo := project.Path
	skill, err := o.CreateSkill(ctx, project.ID, SkillInput{
		Name: strp("Release steps"), Instructions: strp("Tag, then publish."),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := o.st.SetProfileSkills(ctx, backend.ID, []string{skill.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.CreateMemory(ctx, project.ID, MemoryInput{
		Content: strp("The staging database is read-only."), Pinned: boolp(true),
	}); err != nil {
		t.Fatal(err)
	}
	compose := func(in CreateTaskInput) string {
		t.Helper()
		in.ProjectID = project.ID
		_, text, err := o.resolveTaskContext(ctx, in, repo, "claude")
		if err != nil {
			t.Fatalf("resolveTaskContext: %v", err)
		}
		return text
	}
	moduleSections := map[string]string{
		modules.Fleet:     "## Subtasks",
		modules.Issues:    "## Work tracking",
		modules.Artifacts: "## Delta Agent artifacts",
		modules.Library:   "### Release steps",
	}

	on := compose(CreateTaskInput{kept: keptOf(t, o, backend.ID)})
	for module, heading := range moduleSections {
		if !strings.Contains(on, heading) {
			t.Fatalf("%s on: context lacks %q:\n%s", module, heading, on)
		}
	}
	for _, want := range []string{"staging database is read-only", "## Learning capture", "## Delta Agent API"} {
		if !strings.Contains(on, want) {
			t.Fatalf("all on: context lacks %q", want)
		}
	}

	for module, heading := range moduleSections {
		switches := map[string]bool{module: false}
		setModules(t, o, project.ID, switches)
		text := compose(CreateTaskInput{kept: keptOf(t, o, backend.ID)})
		if strings.Contains(text, heading) {
			t.Errorf("%s off: context still has %q", module, heading)
		}
		for other, otherHeading := range moduleSections {
			if other != module && !strings.Contains(text, otherHeading) {
				t.Errorf("%s off: context lost %s's %q", module, other, otherHeading)
			}
		}
	}

	setModules(t, o, project.ID, allOff())
	off := compose(CreateTaskInput{kept: keptOf(t, o, backend.ID)})
	for _, gone := range []string{"staging database", "## Learning capture", "## Subtasks", "## Work tracking", "## Skills"} {
		if strings.Contains(off, gone) {
			t.Errorf("all off: context still has %q:\n%s", gone, off)
		}
	}
	// The core stays: the kept role and the API pointer.
	for _, want := range []string{"## Agent role", "You are Backend engineer", "## Delta Agent API"} {
		if !strings.Contains(off, want) {
			t.Errorf("all off: context lacks the core %q:\n%s", want, off)
		}
	}
	// An explicit pick still applies with the Library off.
	if picked := compose(CreateTaskInput{SkillIDs: []string{skill.ID}}); !strings.Contains(picked, "### Release steps") {
		t.Errorf("explicit skill dropped with the Library off:\n%s", picked)
	}
}

func TestModulesOffRemoveTheirGuides(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	cwd := t.TempDir()
	guides := func() []string {
		t.Helper()
		if err := o.writeArtifactGuides(ctx, project.ID, cwd); err != nil {
			t.Fatalf("writeArtifactGuides: %v", err)
		}
		dir := filepath.Dir(filepath.Join(cwd, artifactspkg.GuidePath(automationSkillKey)))
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			out = append(out, strings.TrimSuffix(e.Name(), ".md"))
		}
		return out
	}
	all := guides()
	for _, key := range []string{automationSkillKey, workTrackingSkillKey, artifactsSkillKey, "artifact-html"} {
		if !slices.Contains(all, key) {
			t.Fatalf("all modules on: guides %v lack %s", all, key)
		}
	}
	setModules(t, o, project.ID, allOff())
	if got := guides(); !slices.Equal(got, []string{automationSkillKey, taskProtocolSkillKey, workspaceProtocolSkillKey}) {
		t.Fatalf("all modules off: guides = %v, want the API, task and workspace guides", got)
	}
}

func TestFleetOffRefusesSubtasks(t *testing.T) {
	o, project, _, reviewer := newSubtaskTest(t)
	ctx := context.Background()
	parent := startedTask(t, o, CreateTaskInput{
		Title: "Ship", Prompt: "ship it", ProjectID: project.ID, kept: keptOf(t, o, reviewer.ID),
	})
	runID := "run_" + parent.ID
	setModules(t, o, project.ID, map[string]bool{modules.Fleet: false})

	message := subtaskBlock("agent: codex\nkey: endpoint", "Add the endpoint.")
	o.captureSubtasks(ctx, parent.ID, runID, message)
	if list, _ := o.st.ListSubtasks(ctx, parent.ID); len(list) != 0 {
		t.Fatalf("Fleet off let %d subtasks through", len(list))
	}
	if conv := runMessages(t, o, runID); !strings.Contains(conv, "Subtask not started: the Subtasks module is off") {
		t.Fatalf("parent conversation:\n%s", conv)
	}
	if got := eventPayload(t, o.st, parent.ID, "subtask.refused"); got["reason"] != "module_off" {
		t.Fatalf("subtask.refused = %+v", got)
	}

	setModules(t, o, project.ID, map[string]bool{})
	o.captureSubtasks(ctx, parent.ID, runID, message)
	if list, _ := o.st.ListSubtasks(ctx, parent.ID); len(list) != 1 {
		t.Fatalf("subtasks with Fleet on = %d, want 1", len(list))
	}
}

// TestKeptSettingsHoldEitherWay pins what an upgraded install keeps of its
// named agents: whichever way the fleet (Subtasks) switch is set, a manual task
// and a scheduled one with kept settings run with their defaults, permission
// mode and role. The switch decides only whether they are told about subtasks
// (and, see TestFleetOffRefusesSubtasks, whether subtask blocks start work).
func TestKeptSettingsHoldEitherWay(t *testing.T) {
	o, project, backend, _ := newSubtaskTest(t)
	ctx := context.Background()
	backend = setAgent(t, o, backend.ID, func(p *model.AgentProfile) {
		p.PermissionMode, p.AgentModel = model.PermissionReadOnly, "opus"
	})
	interval := 30
	sched := keepOnSchedule(t, o, ScheduleInput{
		Name: strp("Nightly"), Prompt: strp("check the store"), IntervalMinutes: &interval,
		AgentKind: strp("claude"), AgentModel: strp("opus"), PermissionMode: strp("read_only"),
	}, project.ID, backend)

	check := func(label string, task *model.Task, subtasks bool) {
		t.Helper()
		if task.ProfileID != "" || task.AgentKind != "claude" || task.AgentModel != "opus" ||
			task.PermissionMode != model.PermissionReadOnly {
			t.Errorf("%s: profile %q kind %q model %q mode %q, want the kept settings and no agent",
				label, task.ProfileID, task.AgentKind, task.AgentModel, task.PermissionMode)
		}
		if !strings.Contains(task.Context, "You are Backend engineer") {
			t.Errorf("%s: context lost the kept role:\n%s", label, task.Context)
		}
		if got := strings.Contains(task.Context, "## Subtasks"); got != subtasks {
			t.Errorf("%s: subtasks in context = %v, want %v", label, got, subtasks)
		}
	}

	for _, on := range []bool{true, false} {
		setModules(t, o, project.ID, map[string]bool{modules.Fleet: on})
		label := map[bool]string{true: "subtasks on", false: "subtasks off"}[on]

		manual, err := o.CreateTask(ctx, CreateTaskInput{
			ProjectID: project.ID, kept: keptOf(t, o, backend.ID), Prompt: "manual " + label, Autostart: boolp(false),
		})
		if err != nil {
			t.Fatalf("%s: CreateTask: %v", label, err)
		}
		check(label+" manual", &manual.Task, on)

		makeScheduleDue(t, o.st, sched.ID, time.Now().UTC().Add(-time.Minute))
		o.runDueSchedules(ctx)
		got, err := o.GetSchedule(ctx, sched.ID)
		if err != nil || got.LastTaskID == "" {
			t.Fatalf("%s: schedule did not fire: %+v %v", label, got, err)
		}
		scheduled, err := o.st.GetTask(ctx, got.LastTaskID)
		if err != nil {
			t.Fatalf("%s: scheduled task: %v", label, err)
		}
		check(label+" scheduled", scheduled, on)
		// The next occurrence must not wait on this one.
		if err := o.st.SetTaskStatus(ctx, scheduled.ID, model.TaskStopped, ""); err != nil {
			t.Fatalf("%s: stop scheduled task: %v", label, err)
		}
	}
}

func TestAutomationsOffHoldSchedulesAndTriggers(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	interval := 30
	sched := createAutomationSchedule(t, o, ScheduleInput{
		Name: strp("Nightly"), Prompt: strp("check"), RepoPath: &repo,
		AgentKind: strp("claude"), IntervalMinutes: &interval,
	})
	setConfig(o, func(c *config.Config) {
		keys := []string{modules.Issues}
		c.Modules.Enabled = &keys
	})

	makeScheduleDue(t, st, sched.ID, time.Now().UTC().Add(-time.Minute))
	o.runDueSchedules(ctx)
	if tasks, err := o.ListTasks(ctx, store.TaskFilter{}); err != nil || len(tasks) != 0 {
		t.Fatalf("Automations off: schedule created %d tasks (%v)", len(tasks), err)
	}
	got, err := o.GetSchedule(ctx, sched.ID)
	if err != nil || got.NextRunAt == nil || !got.NextRunAt.After(time.Now()) || !got.Enabled {
		t.Fatalf("schedule after a module-off skip = %+v %v", got, err)
	}
	skips := countEvents(t, st, "schedule.skipped")
	if len(skips) != 1 || skips[0].Payload["reason"] != "module_off" {
		t.Fatalf("schedule.skipped rows = %+v", skips)
	}

	project := createTestProject(t, o, "Atlas", t.TempDir())
	trg, err := o.CreateTrigger(ctx, project.ID, TriggerInput{Name: strp("CI"), Prompt: strp("fix it")})
	if err != nil {
		t.Fatalf("CreateTrigger: %v", err)
	}
	_, result, task, err := o.RunTriggerNow(ctx, trg.ID, TriggerFire{})
	if err != nil || result.Status != TriggerFireSkipped || result.Reason != TriggerSkipModuleOff || task != nil ||
		!strings.Contains(result.Message, "Automations module is off") {
		t.Fatalf("module-off fire = %+v %v", result, err)
	}

	// The project turns Automations on for itself: the trigger fires.
	setModules(t, o, project.ID, map[string]bool{modules.Automations: true})
	if _, result, _, err := o.RunTriggerNow(ctx, trg.ID, TriggerFire{}); err != nil || result.Status != TriggerFireCreated {
		t.Fatalf("fire with the project's Automations on = %+v %v", result, err)
	}
}
