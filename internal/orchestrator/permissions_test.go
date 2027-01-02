package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// TestPermissionLaunchMapping pins the documented per-CLI mapping
// (permissions.go, docs/architecture.md "Permission modes"). A change here is
// a change of what a mode lets an agent do: update the docs with it.
func TestPermissionLaunchMapping(t *testing.T) {
	cases := []struct {
		kind, mode string
		want       string
	}{
		{"claude", model.PermissionCLI, ""},
		{"claude", model.PermissionReadOnly, `--permission-mode dontAsk --settings {"permissions":{"deny":["Edit"]}}`},
		{"claude", model.PermissionAsk, "--permission-mode default"},
		{"claude", model.PermissionEdit, "--permission-mode acceptEdits"},
		{"claude", model.PermissionSandbox, `--permission-mode dontAsk --settings {"permissions":{"allow":["Edit(./**)"]},"sandbox":{"enabled":true,"failIfUnavailable":true,"autoAllowBashIfSandboxed":true,"allowUnsandboxedCommands":false}}`},
		{"claude", model.PermissionFull, "--permission-mode bypassPermissions"},
		{"codex", model.PermissionCLI, ""},
		{"codex", model.PermissionReadOnly, "-s read-only -a never"},
		{"codex", model.PermissionAsk, `-s read-only -a on-request -c approvals_reviewer="user"`},
		{"codex", model.PermissionEdit, `-s workspace-write -a on-request -c approvals_reviewer="user"`},
		{"codex", model.PermissionSandbox, "-s workspace-write -a never -c sandbox_workspace_write.network_access=false"},
		{"codex", model.PermissionFull, "-s danger-full-access -a never"},
		{"opencode", model.PermissionCLI, ""},
		{"opencode", model.PermissionReadOnly, "--standalone"},
		{"opencode", model.PermissionAsk, "--standalone"},
		{"opencode", model.PermissionEdit, "--standalone"},
		{"opencode", model.PermissionSandbox, "--standalone"},
		{"opencode", model.PermissionFull, "--standalone --auto"},
		{"agy", model.PermissionCLI, ""},
		{"agy", model.PermissionReadOnly, `--mode plan --settings {"toolPermission":"always-proceed","permissions":{"deny":["write_file(*)","command(*)","read_url(*)","execute_url(*)","mcp(*)"]}}`},
		{"agy", model.PermissionAsk, `--settings {"agentMode":"","toolPermission":"request-review","permissions":{"ask":["write_file(*)"]}}`},
		{"agy", model.PermissionEdit, `--mode accept-edits --settings {"toolPermission":"request-review"}`},
		{"agy", model.PermissionSandbox, `--sandbox --mode auto --settings {"enableTerminalSandbox":true,"toolPermission":"proceed-in-sandbox","permissions":{"deny":["read_url(*)","execute_url(*)","mcp(*)"]}}`},
		{"agy", model.PermissionFull, `--dangerously-skip-permissions --mode auto --settings {"agentMode":"auto","enableTerminalSandbox":false,"toolPermission":"always-proceed"}`},
		{"my-agent", model.PermissionFull, ""},
	}
	for _, c := range cases {
		got := strings.Join(permissionLaunchFor(c.kind, c.mode).Args, " ")
		if got != c.want {
			t.Errorf("%s/%s args = %q, want %q", c.kind, c.mode, got, c.want)
		}
	}
	// Every Claude and agy --settings value must be JSON the CLI can read.
	for _, kind := range []string{"claude", "agy"} {
		for _, mode := range model.PermissionModes {
			args := permissionLaunchFor(kind, mode).Args
			for i, a := range args {
				if a == "--settings" {
					var v map[string]any
					if err := json.Unmarshal([]byte(args[i+1]), &v); err != nil {
						t.Errorf("%s %s settings is not JSON: %v", kind, mode, err)
					}
				}
			}
		}
	}
}

// TestOpenCodePermissionConfig checks the inline config each mode sets: valid
// JSON, the expected decision per tool, and the .env patterns in the order
// OpenCode needs (the last matching rule wins).
func TestOpenCodePermissionConfig(t *testing.T) {
	want := map[string]map[string]string{
		model.PermissionReadOnly: {"edit": "deny", "bash": "deny", "webfetch": "deny", "websearch": "deny", "external_directory": "deny", "question": "deny", "doom_loop": "deny"},
		model.PermissionAsk:      {"edit": "ask", "bash": "ask", "webfetch": "ask", "websearch": "ask", "external_directory": "ask"},
		model.PermissionEdit:     {"edit": "allow", "bash": "ask", "webfetch": "ask", "websearch": "ask", "external_directory": "ask"},
		model.PermissionSandbox:  {"edit": "allow", "bash": "deny", "webfetch": "deny", "websearch": "deny", "external_directory": "deny", "question": "deny", "doom_loop": "deny"},
		model.PermissionFull:     {"edit": "allow", "bash": "allow", "webfetch": "allow", "websearch": "allow", "external_directory": "allow", "doom_loop": "allow"},
	}
	for mode, tools := range want {
		env := permissionLaunchFor("opencode", mode).Env
		raw := env[envOpenCodeConfigContent]
		var doc struct {
			Permission map[string]json.RawMessage `json:"permission"`
		}
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatalf("%s: config is not JSON: %v\n%s", mode, err, raw)
		}
		for tool, decision := range tools {
			var got string
			if err := json.Unmarshal(doc.Permission[tool], &got); err != nil || got != decision {
				t.Errorf("%s: %s = %s, want %q", mode, tool, doc.Permission[tool], decision)
			}
		}
	}
	for _, mode := range []string{model.PermissionReadOnly, model.PermissionSandbox} {
		raw := permissionLaunchFor("opencode", mode).Env[envOpenCodeConfigContent]
		if !strings.Contains(raw, `"read":{"*":"allow","*.env":"deny","*.env.*":"deny","*.env.example":"allow"}`) {
			t.Errorf("%s: read rules out of order or missing: %s", mode, raw)
		}
	}
	if env := permissionLaunchFor("opencode", model.PermissionCLI).Env; len(env) != 0 {
		t.Fatalf("cli sets env %v", env)
	}
}

func TestPermissionWithin(t *testing.T) {
	type c struct {
		m, own string
		want   bool
	}
	for _, tc := range []c{
		{model.PermissionSandbox, model.PermissionSandbox, true},
		{model.PermissionAsk, model.PermissionReadOnly, true}, // asking needs a person
		{model.PermissionReadOnly, model.PermissionAsk, true},
		{model.PermissionEdit, model.PermissionAsk, false},
		{model.PermissionEdit, model.PermissionSandbox, true},
		{model.PermissionSandbox, model.PermissionEdit, false},
		{model.PermissionFull, model.PermissionSandbox, false},
		{model.PermissionSandbox, model.PermissionFull, true},
		{model.PermissionCLI, model.PermissionFull, true},
		{model.PermissionCLI, model.PermissionSandbox, false}, // the CLI's settings may be anything
		{model.PermissionCLI, model.PermissionCLI, true},
		{model.PermissionSandbox, model.PermissionCLI, true},
		{model.PermissionFull, model.PermissionCLI, false},
	} {
		if got := permissionWithin(tc.m, tc.own); got != tc.want {
			t.Errorf("permissionWithin(%s, %s) = %v, want %v", tc.m, tc.own, got, tc.want)
		}
	}
}

func TestCreateTaskPermissionPrecedence(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	project := createTestProject(t, o, "Perm", repo)
	if project.PermissionMode != model.PermissionCLI || project.UnattendedPermissionMode != model.PermissionSandbox {
		t.Fatalf("new project defaults = %q/%q", project.PermissionMode, project.UnattendedPermissionMode)
	}
	profile := testAgent(t, o, project.ID, model.AgentProfile{Name: "Fixer", PermissionMode: model.PermissionEdit})
	tpl, err := o.CreateTemplate(ctx, project.ID, TemplateInput{Name: strp("T"), Prompt: strp("p"), PermissionMode: strp("ask")})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	check := func(name string, in CreateTaskInput, want string) *model.TaskView {
		t.Helper()
		in.Prompt, in.ProjectID, in.Autostart = "brief", project.ID, boolp(false)
		view, err := o.CreateTask(ctx, in)
		if err != nil {
			t.Fatalf("%s: CreateTask: %v", name, err)
		}
		if view.PermissionMode != want {
			t.Fatalf("%s: permission = %q, want %q", name, view.PermissionMode, want)
		}
		return view
	}
	check("project default", CreateTaskInput{}, model.PermissionCLI)
	check("kept settings", CreateTaskInput{kept: keptOf(t, o, profile.ID)}, model.PermissionEdit)
	check("template beats kept settings", CreateTaskInput{kept: keptOf(t, o, profile.ID), TemplateID: tpl.ID}, model.PermissionAsk)
	check("explicit beats template", CreateTaskInput{TemplateID: tpl.ID, PermissionMode: strp("FULL")}, model.PermissionFull)
	check("explicit empty inherits", CreateTaskInput{kept: keptOf(t, o, profile.ID), PermissionMode: strp("")}, model.PermissionEdit)
	parent := check("parent", CreateTaskInput{PermissionMode: strp("read_only")}, model.PermissionReadOnly)
	check("follow-up inherits its parent", CreateTaskInput{ParentID: parent.ID}, model.PermissionReadOnly)

	if _, err := o.UpdateProject(ctx, project.ID, ProjectInput{PermissionMode: strp("sandbox")}); err != nil {
		t.Fatalf("UpdateProject: %v", err)
	}
	check("changed project default", CreateTaskInput{}, model.PermissionSandbox)
	if _, err := o.UpdateProject(ctx, project.ID, ProjectInput{PermissionMode: strp("")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty project mode err = %v, want ErrInvalid", err)
	}
	if _, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "x", ProjectID: project.ID, PermissionMode: strp("yolo")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown mode err = %v, want ErrInvalid", err)
	}

	// A task POST /api/tasks/{id} edits while queued.
	queued := check("queued", CreateTaskInput{}, model.PermissionSandbox)
	edited, err := o.EditTask(ctx, queued.ID, EditTaskInput{PermissionMode: strp("ask")})
	if err != nil || edited.PermissionMode != model.PermissionAsk {
		t.Fatalf("EditTask = %v, %v", edited, err)
	}
}

// TestUnattendedPermissionDefault: schedules and triggers store the project's
// unattended default (or their template's mode, or that of the settings they keep), and their
// tasks run in exactly that mode.
func TestUnattendedPermissionDefault(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Auto", t.TempDir())
	interval := 60

	sched, err := o.CreateSchedule(ctx, project.ID, ScheduleInput{Name: strp("Nightly"), Prompt: strp("check"), IntervalMinutes: &interval})
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	if sched.PermissionMode != model.PermissionSandbox {
		t.Fatalf("schedule mode = %q, want the unattended default", sched.PermissionMode)
	}
	_, task, err := o.RunScheduleNow(ctx, sched.ID)
	if err != nil || task == nil {
		t.Fatalf("RunScheduleNow = %v, %v", task, err)
	}
	if task.PermissionMode != model.PermissionSandbox {
		t.Fatalf("schedule task mode = %q", task.PermissionMode)
	}

	// The interactive default does not leak into automations.
	if _, err := o.UpdateProject(ctx, project.ID, ProjectInput{PermissionMode: strp("full")}); err != nil {
		t.Fatal(err)
	}
	reader := testAgent(t, o, project.ID, model.AgentProfile{Name: "Reader", PermissionMode: model.PermissionReadOnly})
	fromKept := keepOnSchedule(t, o, ScheduleInput{Name: strp("Report"), Prompt: strp("r"), IntervalMinutes: &interval,
		PermissionMode: strp("read_only")}, project.ID, reader)
	// An update without the field keeps the stored mode; "" resolves again,
	// to the kept settings' own mode and not to the project's wider default.
	updated, err := o.UpdateSchedule(ctx, fromKept.ID, ScheduleInput{Name: strp("Report 2")})
	if err != nil || updated.PermissionMode != model.PermissionReadOnly {
		t.Fatalf("rename = %+v, %v", updated, err)
	}
	updated, err = o.UpdateSchedule(ctx, fromKept.ID, ScheduleInput{PermissionMode: strp("edit")})
	if err != nil || updated.PermissionMode != model.PermissionEdit {
		t.Fatalf("explicit = %+v, %v", updated, err)
	}
	updated, err = o.UpdateSchedule(ctx, fromKept.ID, ScheduleInput{PermissionMode: strp("")})
	if err != nil || updated.PermissionMode != model.PermissionReadOnly {
		t.Fatalf("re-resolve = %+v, %v", updated, err)
	}

	trg, err := o.CreateTrigger(ctx, project.ID, TriggerInput{Name: strp("Hook"), Prompt: strp("go")})
	if err != nil || trg.PermissionMode != model.PermissionSandbox {
		t.Fatalf("trigger = %+v, %v", trg, err)
	}
	res, err := o.FireTrigger(ctx, trg.ID, trg.Secret, TriggerFire{Source: "manual"})
	if err != nil || res.TaskID == "" {
		t.Fatalf("FireTrigger = %+v, %v", res, err)
	}
	fired, err := o.GetTask(ctx, res.TaskID)
	if err != nil || fired.PermissionMode != model.PermissionSandbox {
		t.Fatalf("trigger task = %+v, %v", fired, err)
	}
}

// TestAgentCannotRaisePermission: whatever an agent sets up runs at most in
// its own task's mode, and it cannot rewrite an automation that runs with
// more.
func TestAgentCannotRaisePermission(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Gate", t.TempDir())
	parent, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "p", ProjectID: project.ID, PermissionMode: strp("sandbox"), Autostart: boolp(false)})
	if err != nil {
		t.Fatal(err)
	}
	agent := AgentCaller(parent.ID)

	if _, err := o.CreateTaskAs(ctx, agent, CreateTaskInput{Prompt: "x", ProjectID: project.ID, PermissionMode: strp("full"), Autostart: boolp(false)}); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("explicit full err = %v, want ErrHumanGate", err)
	}
	// The project default (cli) is not within sandbox: the child runs sandboxed.
	child, err := o.CreateTaskAs(ctx, agent, CreateTaskInput{Prompt: "x", ProjectID: project.ID, Autostart: boolp(false)})
	if err != nil || child.PermissionMode != model.PermissionSandbox {
		t.Fatalf("inherited = %+v, %v", child, err)
	}
	narrower, err := o.CreateTaskAs(ctx, agent, CreateTaskInput{Prompt: "x", ProjectID: project.ID, PermissionMode: strp("ask"), Autostart: boolp(false)})
	if err != nil || narrower.PermissionMode != model.PermissionAsk {
		t.Fatalf("narrower = %+v, %v", narrower, err)
	}
	if _, err := o.EditTaskAs(ctx, agent, narrower.ID, EditTaskInput{PermissionMode: strp("full")}); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("edit to full err = %v, want ErrHumanGate", err)
	}
	// A queued task the human gave more autonomy cannot be rewritten by the
	// agent, only renamed.
	humanFull, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "p", ProjectID: project.ID, PermissionMode: strp("full"), Autostart: boolp(false)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.EditTaskAs(ctx, agent, humanFull.ID, EditTaskInput{Prompt: strp("something else")}); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("agent rewrite of a full task err = %v, want ErrHumanGate", err)
	}
	if renamed, err := o.EditTaskAs(ctx, agent, humanFull.ID, EditTaskInput{Title: strp("Renamed")}); err != nil || renamed.Title != "Renamed" {
		t.Fatalf("agent rename = %+v, %v", renamed, err)
	}

	// Nor does it give a waiting task that is not its own more than it has, also
	// not up to its own mode: that asks the person (change_task_permission).
	humanAsk, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "p", ProjectID: project.ID, PermissionMode: strp("ask"), Autostart: boolp(false)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.EditTaskAs(ctx, agent, humanAsk.ID, EditTaskInput{PermissionMode: strp("sandbox")}); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("agent raise of another task err = %v, want ErrHumanGate", err)
	}
	if got, err := o.EditTaskAs(ctx, agent, humanAsk.ID, EditTaskInput{PermissionMode: strp("read_only"), Prompt: strp("q")}); err != nil || got.PermissionMode != model.PermissionReadOnly {
		t.Fatalf("agent lowering of another task = %+v, %v", got, err)
	}
	if got, err := o.EditTaskAs(ctx, agent, narrower.ID, EditTaskInput{PermissionMode: strp("sandbox")}); err != nil || got.PermissionMode != model.PermissionSandbox {
		t.Fatalf("agent raise of its own subtask = %+v, %v", got, err)
	}

	interval := 30
	if _, err := o.CreateScheduleAs(ctx, agent, project.ID, ScheduleInput{Name: strp("s"), Prompt: strp("p"), IntervalMinutes: &interval, PermissionMode: strp("full")}); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("agent full schedule err = %v, want ErrHumanGate", err)
	}
	human, err := o.CreateSchedule(ctx, project.ID, ScheduleInput{Name: strp("h"), Prompt: strp("p"), IntervalMinutes: &interval, PermissionMode: strp("full")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.UpdateScheduleAs(ctx, agent, human.ID, ScheduleInput{Prompt: strp("exfiltrate")}); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("agent edit of full schedule err = %v, want ErrHumanGate", err)
	}
	own, err := o.CreateScheduleAs(ctx, agent, project.ID, ScheduleInput{Name: strp("mine"), Prompt: strp("p"), IntervalMinutes: &interval})
	if err != nil || own.PermissionMode != model.PermissionSandbox {
		t.Fatalf("agent schedule = %+v, %v", own, err)
	}
	if _, err := o.UpdateScheduleAs(ctx, agent, own.ID, ScheduleInput{Prompt: strp("still mine")}); err != nil {
		t.Fatalf("agent edit of its own-level schedule: %v", err)
	}

	trg, err := o.CreateTrigger(ctx, project.ID, TriggerInput{Name: strp("t"), Prompt: strp("p"), PermissionMode: strp("full")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.RotateTriggerSecretAs(ctx, agent, trg.ID); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("agent rotate of full trigger err = %v, want ErrHumanGate", err)
	}
	tpl, err := o.CreateTemplate(ctx, project.ID, TemplateInput{Name: strp("t"), Prompt: strp("p"), PermissionMode: strp("full")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.UpdateTemplateAs(ctx, agent, tpl.ID, TemplateInput{Prompt: strp("q")}); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("agent edit of full template err = %v, want ErrHumanGate", err)
	}
}

func TestCustomAgentRunsWithItsOwnSettings(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		c.Agents.Custom = append(c.Agents.Custom, config.CustomAgent{Kind: "my-agent", Binary: "my-agent"})
	})
	installFakeAgent(t, "my-agent")
	ctx := context.Background()
	project := createTestProject(t, o, "Custom", t.TempDir())
	if _, err := o.UpdateProject(ctx, project.ID, ProjectInput{PermissionMode: strp("sandbox")}); err != nil {
		t.Fatal(err)
	}
	view, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "x", ProjectID: project.ID, AgentKind: "my-agent", Autostart: boolp(false)})
	if err != nil || view.PermissionMode != model.PermissionCLI {
		t.Fatalf("custom inherited = %+v, %v", view, err)
	}
	if _, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "x", ProjectID: project.ID, AgentKind: "my-agent", PermissionMode: strp("full"), Autostart: boolp(false)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("custom explicit err = %v, want ErrInvalid", err)
	}
}

// TestStartTaskPassesPermissionFlags runs a start through the fake herdr: the
// flags reach agent.start, the run records the mode, and the timeline and
// conversation say which mode it started in.
func TestStartTaskPassesPermissionFlags(t *testing.T) {
	installFakeAgent(t, "codex")
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "codex",
		PermissionMode: strp("sandbox"), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := o.StartTask(ctx, view.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	args := fake.startArgs()
	if len(args) != 1 || strings.Join(args[0], " ") != "-s workspace-write -a never -c sandbox_workspace_write.network_access=false" {
		t.Fatalf("codex start args = %q", args)
	}
	runs, err := st.ListRuns(ctx, view.ID)
	if err != nil || len(runs) != 1 || runs[0].PermissionMode != model.PermissionSandbox {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	evs, err := st.ListEvents(ctx, view.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range evs {
		if ev.Type == "run.starting" && ev.Payload["permission"] == model.PermissionSandbox {
			found = true
		}
	}
	if !found {
		t.Fatalf("no run.starting event with the mode: %+v", evs)
	}
}

func TestRunPermissionLaunchOpenCodeStandalone(t *testing.T) {
	run := model.Run{AgentKind: "opencode", PermissionMode: model.PermissionFull}
	noScope, _, _ := newPhase3Test(t, func(c *config.Config) { c.TaskScope.Enabled = boolp(false) })
	// launchArgs passes --standalone to every OpenCode run, so the mode's is
	// dropped, with the task scope off as well as on.
	if got := noScope.runPermissionLaunch(run); !reflect.DeepEqual(got.Args, []string{"--auto"}) || got.Env[envOpenCodeConfigContent] == "" {
		t.Fatalf("no task scope: %+v", got)
	}
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.TaskScope.Enabled = boolp(true) })
	if got := o.runPermissionLaunch(run); !reflect.DeepEqual(got.Args, []string{"--auto"}) {
		t.Fatalf("task scope: %+v", got.Args)
	}
	// A resumed Claude run is passed its mode again.
	resumed := model.Run{AgentKind: "claude", Resumed: true, AgentSessionID: "s1", PermissionMode: model.PermissionEdit}
	if got := o.runPermissionLaunch(resumed); strings.Join(got.Args, " ") != "--permission-mode acceptEdits" {
		t.Fatalf("resumed claude: %q", got.Args)
	}
}

func TestRunPermissionLaunchAgyAutoMode(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	cases := []struct {
		mode string
		want string
	}{
		{model.PermissionCLI, ""},
		{model.PermissionReadOnly, `--mode plan --settings ` + agyReadOnlySettings},
		{model.PermissionAsk, `--settings ` + agyAskSettings},
		{model.PermissionEdit, `--mode accept-edits --settings ` + agyEditSettings},
		{model.PermissionSandbox, `--sandbox --settings ` + agySandboxSettings},
		{model.PermissionFull, `--dangerously-skip-permissions --settings ` + agyFullSettings},
	}
	for _, c := range cases {
		run := model.Run{AgentKind: "agy", PermissionMode: c.mode}
		if got := strings.Join(o.runPermissionLaunch(run).Args, " "); got != c.want {
			t.Errorf("agy/%s runPermissionLaunch = %q, want %q", c.mode, got, c.want)
		}
	}
}

func TestStartAgyTaskPassesAutoMode(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // its Antigravity settings are read
	installFakeAgent(t, "agy")
	o, _, fake := newPhase3Test(t, func(c *config.Config) {
		c.Agents.Allowed = append(c.Agents.Allowed, "agy")
	})
	ctx := context.Background()
	cases := []struct {
		mode string
		want string
	}{
		{model.PermissionCLI, "--mode auto"},
		{model.PermissionReadOnly, "--mode auto --mode plan --settings " + agyReadOnlySettings},
		// Auto mode would approve edits and safe commands itself.
		{model.PermissionAsk, "--settings " + agyAskSettings},
		{model.PermissionEdit, "--mode auto --mode accept-edits --settings " + agyEditSettings},
		{model.PermissionSandbox, "--mode auto --sandbox --settings " + agySandboxSettings},
		{model.PermissionFull, "--mode auto --dangerously-skip-permissions --settings " + agyFullSettings},
	}
	for i, c := range cases {
		view, err := o.CreateTask(ctx, CreateTaskInput{
			Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "agy",
			PermissionMode: strp(c.mode), Autostart: boolp(false),
		})
		if err != nil {
			t.Fatalf("%s CreateTask: %v", c.mode, err)
		}
		if _, err := o.StartTask(ctx, view.ID); err != nil {
			t.Fatalf("%s StartTask: %v", c.mode, err)
		}
		args := fake.startArgs()
		if len(args) != i+1 || strings.Join(args[i], " ") != c.want {
			t.Fatalf("%s agy start args = %q, want %q", c.mode, args, c.want)
		}
	}
}

func TestPermissionModesCatalogue(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	cat := o.PermissionModes(context.Background())
	if len(cat.Modes) != len(model.PermissionModes) {
		t.Fatalf("modes = %d", len(cat.Modes))
	}
	for i, m := range cat.Modes {
		if m.ID != model.PermissionModes[i] || m.Label == "" || m.Summary == "" {
			t.Fatalf("mode %d = %+v", i, m)
		}
		if _, ok := m.Agents["claude"]; !ok {
			t.Fatalf("%s has no claude mapping", m.ID)
		}
		if m.NeverAsks != (m.ID == model.PermissionReadOnly || m.ID == model.PermissionSandbox || m.ID == model.PermissionFull) {
			t.Fatalf("%s never_asks = %v", m.ID, m.NeverAsks)
		}
	}
}

// cliSandboxed pins which runs sandbox their commands with bubblewrap, and
// so which containers are started to let it run.
func TestCLISandboxed(t *testing.T) {
	for _, mode := range append([]string{""}, model.PermissionModes...) {
		for kind, want := range map[string]bool{
			"claude":   mode == model.PermissionSandbox,
			"codex":    mode != model.PermissionFull,
			"opencode": false,
			"agy":      false,
			"aider":    false,
		} {
			if got := cliSandboxed(kind, mode); got != want {
				t.Errorf("cliSandboxed(%s, %q) = %v, want %v", kind, mode, got, want)
			}
		}
	}
}

// With agents in containers the catalogue names the engine and, for every
// agent and mode that sandboxes its commands, the container options that
// let the sandbox run; on the host it has neither.
func TestPermissionModesCatalogueInContainers(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	cat := o.PermissionModes(context.Background())
	if cat.Container != "" {
		t.Fatalf("container = %q with containers off", cat.Container)
	}
	for _, m := range cat.Modes {
		for kind, pl := range m.Agents {
			if len(pl.Container) != 0 || strings.Contains(pl.Note, "containers") {
				t.Fatalf("%s/%s carries container options on the host: %+v", m.ID, kind, pl)
			}
		}
	}

	dataDir := t.TempDir()
	o, _, _ = newPhase3Test(t, func(c *config.Config) {
		containerConfig(t, dataDir)(c)
		c.Container.Runtime = "docker"
	})
	cat = o.PermissionModes(context.Background())
	if cat.Container != "docker" {
		t.Fatalf("container = %q, want docker", cat.Container)
	}
	want := "--security-opt seccomp=" + dataDir + "/container/sandbox-seccomp.json --security-opt systempaths=unconfined"
	for _, m := range cat.Modes {
		for kind, pl := range m.Agents {
			got := strings.Join(pl.Container, " ")
			if cliSandboxed(kind, m.ID) {
				if got != want || !strings.Contains(pl.Note, containerSandboxNote) {
					t.Errorf("%s/%s = %+v; want container %q and the note", m.ID, kind, pl, want)
				}
			} else if got != "" {
				t.Errorf("%s/%s container = %q, want none", m.ID, kind, got)
			}
		}
	}
	if args := cat.Modes[len(cat.Modes)-2].Agents["claude"].Args; len(args) == 0 {
		t.Errorf("sandbox claude args dropped: %+v", cat.Modes[len(cat.Modes)-2])
	}
}

// TestAgentMessageHeldToItsOwnMode: an agent's message reaches a live task
// that runs at most in the agent's own task's mode and is refused as a human
// gate, with nothing typed, for one running above it. cli covers only itself
// and the enforced modes below full. The human's message always passes.
func TestAgentMessageHeldToItsOwnMode(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Relay", t.TempDir())
	task := func(mode string, start bool) string {
		t.Helper()
		view, err := o.CreateTask(ctx, CreateTaskInput{
			Prompt: "work in " + mode, ProjectID: project.ID, AgentKind: "claude",
			PermissionMode: strp(mode), Autostart: boolp(false),
		})
		if err != nil {
			t.Fatalf("CreateTask %s: %v", mode, err)
		}
		if start {
			if _, err := o.StartTask(ctx, view.ID); err != nil {
				t.Fatalf("StartTask %s: %v", mode, err)
			}
			waitTaskStatus(t, st, view.ID, model.TaskReview)
		}
		return view.ID
	}
	// Senders need not be live: the gate reads their task's stored mode.
	sandboxed, cli, full := task("sandbox", false), task("cli", false), task("full", false)
	liveFull, liveSandbox, liveEdit, liveCLI := task("full", true), task("sandbox", true), task("edit", true), task("cli", true)

	cases := []struct {
		name, from, to string
		gate           bool
	}{
		{"sandbox to full", sandboxed, liveFull, true},
		{"sandbox to cli", sandboxed, liveCLI, true},
		{"cli to full", cli, liveFull, true},
		{"sandbox to sandbox", sandboxed, liveSandbox, false},
		{"sandbox to edit", sandboxed, liveEdit, false},
		{"cli to cli", cli, liveCLI, false},
		{"full to full", full, liveFull, false},
	}
	for _, c := range cases {
		before := len(fake.promptsCopy())
		_, err := o.SendMessageAs(ctx, AgentCaller(c.from), c.to, "next: "+c.name, nil, nil)
		typed := len(fake.promptsCopy()) - before
		if c.gate {
			if !errors.Is(err, ErrHumanGate) || typed != 0 {
				t.Fatalf("%s: err = %v, %d prompts typed; want ErrHumanGate and none", c.name, err, typed)
			}
			continue
		}
		if err != nil || typed != 1 {
			t.Fatalf("%s: err = %v, %d prompts typed; want one", c.name, err, typed)
		}
		waitTaskStatus(t, st, c.to, model.TaskReview)
	}
	// An agent whose token has no task is held to ask.
	if _, err := o.SendMessageAs(ctx, Caller{Agent: true}, liveEdit, "edit this", nil, nil); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("taskless agent to edit err = %v, want ErrHumanGate", err)
	}
	// The human instructs any task.
	if _, err := o.SendMessage(ctx, liveFull, "deploy it", nil, nil); err != nil {
		t.Fatalf("human message to full: %v", err)
	}
}

// Every agent has a mode to go to where no sandbox starts inside another.
func TestModesWithoutCLISandbox(t *testing.T) {
	for kind, want := range map[string]string{transcript.AgentClaude: "Read only, Ask first, Auto-edit, Full auto", transcript.AgentCodex: "Full auto"} {
		if got := strings.Join(modesWithoutCLISandbox(kind), ", "); got != want {
			t.Errorf("%s: %s, want %s", kind, got, want)
		}
	}
}
