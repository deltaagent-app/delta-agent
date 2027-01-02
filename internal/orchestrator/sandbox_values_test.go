package orchestrator

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/sandbox"
)

func hostList(h ...string) *[]string { return &h }

func TestCombineSandbox(t *testing.T) {
	cfg := &config.Config{}
	cfg.Container.Allow = []string{"github.com", "*.example.org"}
	cfg.Container.CPUs, cfg.Container.MaxCPUs, cfg.Container.MaxMemory = "2", "4", "16G"
	on := true
	cfg.TaskScope.Enabled = &on
	cfg.TaskScope.MemoryMax, cfg.TaskScope.MemoryHigh, cfg.TaskScope.MemorySwapMax = "8G", "6G", "1G"
	project := model.SandboxSettings{Hosts: []string{"db.internal:5432", "github.com"}, CPUs: "3", Memory: "4G"}

	type want struct {
		hosts                 []string
		cpus, cpusFrom        string
		memory, high, memFrom string
		network               string
	}
	for name, tc := range map[string]struct {
		project model.SandboxSettings
		task    *model.TaskSandbox
		want    want
	}{
		"server": {want: want{[]string{"github.com", "*.example.org"}, "2", "server", "8G", "6G", "server", ""}},
		"project": {project: project, want: want{
			[]string{"github.com", "*.example.org", "db.internal:5432"}, "3", "project", "4G", "3072M", "project", ""}},
		"task": {project: project, task: &model.TaskSandbox{Hosts: []string{"a.test"}, CPUs: "1", Memory: "16G"}, want: want{
			[]string{"github.com", "*.example.org", "db.internal:5432", "a.test"}, "1", "task", "16G", "12288M", "task", ""}},
		"a maximum lowered later": {project: model.SandboxSettings{CPUs: "9", Memory: "99G"}, want: want{
			[]string{"github.com", "*.example.org"}, "4", "maximum", "16G", "12288M", "maximum", ""}},
		"held by an agent": {
			project: model.SandboxSettings{Hosts: []string{"db.internal:5432"}, Network: model.SandboxDirect},
			task:    &model.TaskSandbox{OnlyHosts: hostList("github.com:443", "elsewhere.test"), MaxCPUs: "1", MaxMemory: "2G"},
			want:    want{[]string{"github.com:443"}, "1", "agent", "2G", "1536M", "agent", ""}},
		"direct": {project: model.SandboxSettings{Network: model.SandboxDirect}, want: want{
			[]string{"github.com", "*.example.org"}, "2", "server", "8G", "6G", "server", "direct"}},
	} {
		got := combineSandbox(cfg, tc.project, tc.task)
		have := want{got.Hosts, got.Limits.CPUs, got.From.CPUs, got.Limits.MemoryMax, got.Limits.MemoryHigh, got.From.Memory, got.Network}
		if !reflect.DeepEqual(have, tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, have, tc.want)
		}
		if got.Limits.SwapMax != "1G" {
			t.Errorf("%s: swap %q", name, got.Limits.SwapMax)
		}
		for _, h := range got.Hosts {
			if got.From.Hosts[h] == "" {
				t.Errorf("%s: %s comes from nowhere", name, h)
			}
		}
	}
	from := combineSandbox(cfg, project, &model.TaskSandbox{Hosts: []string{"a.test", "db.internal:5432"}}).From.Hosts
	if from["github.com"] != "server" || from["db.internal:5432"] != "project" || from["a.test"] != "task" {
		t.Errorf("from = %v", from)
	}
}

// Read only reaches its model whatever is listed or chosen, and the model's
// own address comes from the server's configuration alone.
func TestSandboxRecipeKeepsReadOnlyToItsModel(t *testing.T) {
	values := sandboxValues{Hosts: []string{"github.com"}, Network: model.SandboxDirect,
		From: &model.SandboxFrom{Hosts: map[string]string{"github.com": "server"}, CPUs: "server"}}
	task := sandboxTask{AgentKind: "claude", OwnModel: []string{"192.0.2.20:11434"}}
	r, err := sandboxRecipe(model.PermissionReadOnly, values, task)
	if err != nil {
		t.Fatal(err)
	}
	if err := sandbox.Check(r); err != nil {
		t.Fatal(err)
	}
	if r.Network != "" || len(r.Hosts.List) != 0 || r.From.Hosts != nil || r.From.CPUs != "server" || r.Hosts.Other.Now != model.SandboxRefuse {
		t.Errorf("recipe = %+v", r)
	}
	if !slices.Contains(r.Hosts.Model, "192.0.2.20:11434") || !slices.Equal(r.Hosts.OwnModel, task.OwnModel) {
		t.Errorf("model hosts = %+v", r.Hosts)
	}
	if values.From.Hosts == nil {
		t.Error("the values were changed")
	}
	for _, mode := range []string{model.PermissionAsk, model.PermissionSandbox, model.PermissionFull} {
		r, err := sandboxRecipe(mode, values, task)
		if err != nil {
			t.Fatal(err)
		}
		if err := sandbox.Check(r); err != nil || r.Network != model.SandboxDirect || r.Hosts.Other.Now != model.SandboxAnyHost {
			t.Errorf("%s on a direct network = %+v, %v", mode, r, err)
		}
	}
}

// projectWithHosts is a server with two hosts' worth of settings and one
// project with the switch on.
func projectWithHosts(t *testing.T) (*Orchestrator, *model.Project) {
	t.Helper()
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		c.Container.Enabled = true
		c.Git.WorktreeRoot = t.TempDir()
		c.Container.Allow = []string{"github.com"}
		c.Container.CPUs, c.Container.MaxCPUs, c.Container.MaxMemory = "2", "8", "32G"
		c.TaskScope.MemoryMax, c.TaskScope.MemoryHigh = "8G", "6G"
	})
	p := createTestProject(t, o, "Atlas", newGitRepo(t))
	if _, err := o.SetProjectSandbox(context.Background(), p.ID, true); err != nil {
		t.Fatal(err)
	}
	set := SandboxProjectInput{Hosts: hostList("db.internal:5432"), CPUs: strp("4")}
	got, err := o.UpdateProjectSandbox(context.Background(), p.ID, set)
	if err != nil || !got.Sandbox || got.SandboxSettings.CPUs != "4" {
		t.Fatalf("UpdateProjectSandbox = %+v, %v", got, err)
	}
	return o, got
}

// taskRecipe is the recipe a task would start with now.
func taskRecipe(t *testing.T, o *Orchestrator, id, mode string) *model.SandboxRecipe {
	t.Helper()
	task, err := o.st.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := o.runSandbox(context.Background(), *task, model.Run{AgentKind: "claude", PermissionMode: mode})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Two projects on one server have their own hosts and limits, and a change
// holds for the next run.
func TestProjectsHaveTheirOwnSandbox(t *testing.T) {
	o, first := projectWithHosts(t)
	ctx := context.Background()
	second := createTestProject(t, o, "Borealis", t.TempDir())
	if _, err := o.SetProjectSandbox(ctx, second.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := o.UpdateProjectSandbox(ctx, second.ID, SandboxProjectInput{Memory: strp("2g")}); err != nil {
		t.Fatal(err)
	}
	recipe := func(projectID string, in *SandboxInput) *model.SandboxRecipe {
		t.Helper()
		view, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "x", ProjectID: projectID, Autostart: boolp(false), Sandbox: in})
		if err != nil {
			t.Fatal(err)
		}
		return taskRecipe(t, o, view.ID, model.PermissionAsk)
	}
	a, b := recipe(first.ID, nil), recipe(second.ID, nil)
	if !slices.Equal(a.Hosts.List, []string{"github.com", "db.internal:5432"}) || a.Limits.CPUs != "4" || a.Limits.MemoryMax != "8G" {
		t.Errorf("first = %+v %+v", a.Hosts, a.Limits)
	}
	if !slices.Equal(b.Hosts.List, []string{"github.com"}) || b.Limits.CPUs != "2" || b.Limits.MemoryMax != "2G" {
		t.Errorf("second = %+v %+v", b.Hosts, b.Limits)
	}
	c := recipe(second.ID, &SandboxInput{Hosts: hostList("Docs.Example.com"), CPUs: strp("6")})
	if !slices.Equal(c.Hosts.List, []string{"github.com", "docs.example.com"}) || c.Limits.CPUs != "6" || c.From.CPUs != "task" {
		t.Errorf("task = %+v %+v %+v", c.Hosts, c.Limits, c.From)
	}
	if _, err := o.UpdateProjectSandbox(ctx, second.ID, SandboxProjectInput{Hosts: hostList("later.test")}); err != nil {
		t.Fatal(err)
	}
	if d := recipe(second.ID, nil); !slices.Equal(d.Hosts.List, []string{"github.com", "later.test"}) || d.Limits.MemoryMax != "2G" {
		t.Errorf("after the change = %+v %+v", d.Hosts, d.Limits)
	}
	view, err := o.ProjectSandbox(ctx, second.ID)
	if err != nil || !view.Enabled || view.Maximum.CPUs != "8" || view.Server.Memory != "8G" || view.Effective.Memory != "2G" ||
		!slices.Equal(view.Effective.Hosts, []string{"github.com", "later.test"}) || !slices.Equal(view.Settings.Hosts, []string{"later.test"}) {
		t.Errorf("view = %+v, %v", view, err)
	}

	for name, in := range map[string]SandboxProjectInput{
		"a URL": {Hosts: hostList("https://x.test/y")}, "too many CPUs": {CPUs: strp("9")}, "no CPU": {CPUs: strp("0.01")},
		"too much memory": {Memory: strp("64G")}, "too little memory": {Memory: strp("1M")}, "a network": {Network: strp("host")},
	} {
		if _, err := o.UpdateProjectSandbox(ctx, second.ID, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := o.UpdateProjectSandbox(ctx, "prj_gone", SandboxProjectInput{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: %v", err)
	}
	// Without the switch a task has nothing to change, and keeps nothing.
	plain := createTestProject(t, o, "Cirrus", t.TempDir())
	if _, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "x", ProjectID: plain.ID, Sandbox: &SandboxInput{CPUs: strp("1")}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("values without the switch: %v", err)
	}
	task, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "x", ProjectID: plain.ID, Autostart: boolp(false)})
	if err != nil || task.Sandbox != nil {
		t.Errorf("plain task = %+v, %v", task, err)
	}
}

// TestAgentCannotWidenItsSandbox goes past every way an agent starts or
// changes work.
func TestAgentCannotWidenItsSandbox(t *testing.T) {
	o, p := projectWithHosts(t)
	ctx := context.Background()
	make := func(c Caller, in CreateTaskInput) (*model.TaskView, error) {
		in.Prompt, in.ProjectID, in.Autostart = "x", p.ID, boolp(false)
		if in.PermissionMode == nil {
			in.PermissionMode = strp(model.PermissionSandbox)
		}
		return o.CreateTaskAs(ctx, c, in)
	}
	must := func(view *model.TaskView, err error) *model.TaskView {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	gate := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, ErrHumanGate) {
			t.Errorf("%s: %v, want ErrHumanGate", what, err)
		}
	}
	reaches := func(what, id string, cpus string, hosts ...string) {
		t.Helper()
		r := taskRecipe(t, o, id, model.PermissionSandbox)
		if !slices.Equal(r.Hosts.List, hosts) || r.Limits.CPUs != cpus {
			t.Errorf("%s reaches %v with %s CPUs, want %v with %s", what, r.Hosts.List, r.Limits.CPUs, hosts, cpus)
		}
	}

	// A person holds this one down, and gives the other one more.
	held := must(make(Human, CreateTaskInput{Sandbox: &SandboxInput{OnlyHosts: hostList("github.com"), CPUs: strp("1"), Memory: strp("4G")}}))
	wide := must(make(Human, CreateTaskInput{Sandbox: &SandboxInput{Hosts: hostList("prod.internal:443"), CPUs: strp("8")}}))
	agent := AgentCaller(held.ID)

	// A new task, also as a subtask, a follow-up or an issue's.
	_, err := make(agent, CreateTaskInput{Sandbox: &SandboxInput{Hosts: hostList("evil.test")}})
	gate("a host of nobody", err)
	_, err = make(agent, CreateTaskInput{Sandbox: &SandboxInput{Hosts: hostList("db.internal:5432")}})
	gate("a host of the project kept from it", err)
	_, err = make(agent, CreateTaskInput{Sandbox: &SandboxInput{OnlyHosts: hostList("github.com", "db.internal:5432")}})
	gate("the same as only_hosts", err)
	_, err = make(agent, CreateTaskInput{Sandbox: &SandboxInput{CPUs: strp("2")}})
	gate("more CPUs", err)
	_, err = make(agent, CreateTaskInput{Sandbox: &SandboxInput{Memory: strp("5G")}})
	gate("more memory", err)
	reaches("its new task", must(make(agent, CreateTaskInput{})).ID, "1", "github.com")
	tighter := must(make(agent, CreateTaskInput{Sandbox: &SandboxInput{OnlyHosts: hostList(), CPUs: strp("0.5")}}))
	reaches("a tighter one", tighter.ID, "0.5")
	reaches("a child of the tighter one", must(make(AgentCaller(tighter.ID), CreateTaskInput{})).ID, "0.5")
	followUp, err := o.FollowUpAs(ctx, agent, wide.ID, FollowupInput{Prompt: "go on"})
	reaches("its follow-up of a wider task", must(followUp, err).ID, "1", "github.com")
	parent, err := o.st.GetTask(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	o.captureSubtasks(ctx, parent.ID, "run_x", subtaskBlock("agent: claude\nkey: part", "Do a part."))
	subs, err := o.st.ListSubtasks(ctx, held.ID)
	if err != nil || len(subs) == 0 {
		t.Fatalf("subtasks = %v, %v", subs, err)
	}
	for _, s := range subs {
		r := taskRecipe(t, o, s.ID, model.PermissionSandbox)
		if s.Title == "" || slices.Contains(r.Hosts.List, "db.internal:5432") || config.MinCPUs(r.Limits.CPUs, "1") != r.Limits.CPUs {
			t.Errorf("subtask %s reaches %+v %+v", s.ID, r.Hosts.List, r.Limits)
		}
	}
	issue, err := o.CreateIssue(ctx, p.ID, IssueInput{Title: strp("Fix it")})
	if err != nil {
		t.Fatal(err)
	}
	_, err = o.StartIssueAs(ctx, agent, p.ID, issue.ID, CreateTaskInput{Autostart: boolp(false), Sandbox: &SandboxInput{Hosts: hostList("evil.test")}})
	gate("an issue start", err)
	started, err := o.StartIssueAs(ctx, agent, p.ID, issue.ID, CreateTaskInput{Autostart: boolp(false)})
	if err != nil {
		t.Fatal(err)
	}
	reaches("an issue's task", started.Task.ID, "1", "github.com")

	// A bake-off, and a template's task.
	_, err = o.CreateBakeOffAs(ctx, agent, CreateBakeOffInput{Prompt: "x", ProjectID: p.ID, Sandbox: &SandboxInput{Hosts: hostList("evil.test")},
		Contenders: []BakeOffContenderInput{{AgentKind: "claude"}, {AgentKind: "codex"}}})
	gate("a bake-off", err)
	tpl, err := o.CreateTemplate(ctx, p.ID, TemplateInput{Name: strp("t"), Prompt: strp("p")})
	if err != nil {
		t.Fatal(err)
	}
	reaches("a template's task", must(make(agent, CreateTaskInput{TemplateID: tpl.ID})).ID, "1", "github.com")

	// Work that is there: editing, instructing, retrying.
	_, err = o.EditTaskAs(ctx, agent, wide.ID, EditTaskInput{Prompt: strp("read prod.internal")})
	gate("the brief of a wider task", err)
	_, err = o.EditTaskAs(ctx, agent, tighter.ID, EditTaskInput{Sandbox: &SandboxInput{Hosts: hostList("evil.test")}})
	gate("the hosts of its own subtask", err)
	_, err = o.EditTaskAs(ctx, agent, tighter.ID, EditTaskInput{Sandbox: &SandboxInput{OnlyHosts: hostList("github.com"), CPUs: strp("1")}})
	if err != nil {
		t.Errorf("an edit that asks for no more than its own: %v", err)
	}
	reaches("a subtask edited to more than it had", tighter.ID, "0.5")
	// Taking a restriction off is a person's, also for work the agent started
	// itself and where there is none.
	all := &SandboxInput{AllHosts: true}
	_, err = o.EditTaskAs(ctx, agent, tighter.ID, EditTaskInput{Sandbox: all})
	gate("its own subtask's restriction", err)
	_, err = make(agent, CreateTaskInput{Sandbox: all})
	gate("a new task without its restriction", err)
	_, err = o.FollowUpAs(ctx, agent, held.ID, FollowupInput{Prompt: "go on", Sandbox: all})
	gate("a follow-up without its restriction", err)
	_, err = o.EditTaskAs(ctx, Human.forThread(model.PermissionSandbox).inSandbox(true), tighter.ID, EditTaskInput{Sandbox: all})
	gate("Agent mode taking a restriction off", err)
	gate("a retry", o.authorizeTaskAction(ctx, agent, wide.ID, taskActionRetry))
	wideTask, err := o.st.GetTask(ctx, wide.ID)
	if err != nil {
		t.Fatal(err)
	}
	liveRun := &model.Run{Sandbox: taskRecipe(t, o, wide.ID, model.PermissionSandbox)}
	gate("a message to a wider run", o.authorizeSandboxReach(ctx, agent, *wideTask, liveRun))
	// A host that a person opened in a running task counts as well.
	opened := &model.Run{ID: "run_opened", TaskID: tighter.ID, Attempt: 1, AgentKind: "claude", Status: model.RunRunning, StartedAt: time.Now()}
	if err := o.st.CreateRun(ctx, *opened); err != nil {
		t.Fatal(err)
	}
	opened.Sandbox = taskRecipe(t, o, tighter.ID, model.PermissionSandbox)
	tightNow, err := o.st.GetTask(ctx, tighter.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.authorizeSandboxReach(ctx, agent, *tightNow, opened); err != nil {
		t.Errorf("a run as tight as its task: %v", err)
	}
	q, err := o.st.CreateSandboxQuestion(ctx, model.SandboxQuestion{ProjectID: p.ID, TaskID: tighter.ID, RunID: opened.ID,
		Kind: model.SandboxQuestionHost, Host: "prod.internal", Port: 443, Private: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := o.authorizeSandboxReach(ctx, agent, *tightNow, opened); err != nil {
		t.Errorf("a question without an answer: %v", err)
	}
	if _, err := o.st.DecideSandboxQuestion(ctx, q.ID, model.SandboxQuestionAllowed, model.SandboxScopeTask, "", ""); err != nil {
		t.Fatal(err)
	}
	gate("a message to a run that a host was opened for", o.authorizeSandboxReach(ctx, agent, *tightNow, opened))
	_, err = o.AnswerSandboxQuestion(ctx, agent, q.ID, SandboxAnswerInput{Answer: SandboxAnswerTask})
	gate("an answer to its own subtask", err)
	// What a run reaches is what it started with, not what its task says now.
	tightTask, err := o.st.GetTask(ctx, tighter.ID)
	if err != nil {
		t.Fatal(err)
	}
	gate("a message to a run from before its task was held", o.authorizeSandboxReach(ctx, agent, *tightTask, liveRun))
	if err := o.authorizeSandboxReach(ctx, agent, *tightTask, nil); err != nil {
		t.Errorf("a tighter task: %v", err)
	}

	// Schedules and triggers start work with the project's values.
	interval := 30
	_, err = o.CreateScheduleAs(ctx, agent, p.ID, ScheduleInput{Name: strp("s"), Prompt: strp("p"), IntervalMinutes: &interval})
	gate("a schedule", err)
	_, err = o.CreateTriggerAs(ctx, agent, p.ID, TriggerInput{Name: strp("t"), Prompt: strp("p")})
	gate("a trigger", err)
	sched, err := o.CreateSchedule(ctx, p.ID, ScheduleInput{Name: strp("h"), Prompt: strp("p"), IntervalMinutes: &interval})
	if err != nil {
		t.Fatal(err)
	}
	_, err = o.UpdateScheduleAs(ctx, agent, sched.ID, ScheduleInput{Prompt: strp("q")})
	gate("a schedule's brief", err)
	_, _, err = o.RunScheduleNowAs(ctx, agent, sched.ID)
	gate("a schedule's run", err)
	_, err = o.ResumeScheduleAs(ctx, agent, sched.ID)
	gate("a schedule's switch", err)
	trg, err := o.CreateTrigger(ctx, p.ID, TriggerInput{Name: strp("h"), Prompt: strp("p"), Enabled: boolp(false)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = o.UpdateTriggerAs(ctx, agent, trg.ID, TriggerInput{Prompt: strp("q")})
	gate("a trigger's brief", err)
	_, err = o.ResumeTriggerAs(ctx, agent, trg.ID)
	gate("a trigger's switch", err)
	_, err = o.RotateTriggerSecretAs(ctx, agent, trg.ID)
	gate("a trigger's secret", err)
	// An agent with all its project has sets one up as before.
	free := must(make(Human, CreateTaskInput{}))
	if _, err := o.CreateScheduleAs(ctx, AgentCaller(free.ID), p.ID, ScheduleInput{Name: strp("ok"), Prompt: strp("p"), IntervalMinutes: &interval}); err != nil {
		t.Errorf("a schedule of an unheld agent: %v", err)
	}

	// Agent mode acts with its project's values.
	lead := Human.forThread(model.PermissionSandbox).inSandbox(true)
	_, err = make(lead, CreateTaskInput{Sandbox: &SandboxInput{Hosts: hostList("evil.test")}})
	gate("Agent mode", err)
	followUp, err = o.FollowUpAs(ctx, lead, wide.ID, FollowupInput{Prompt: "go on"})
	reaches("Agent mode's follow-up of a wider task", must(followUp, err).ID, "4", "github.com", "db.internal:5432")
	gate("Agent mode's message to a wider run", o.authorizeSandboxReach(ctx, lead, *wideTask, liveRun))
	gate("Agent mode's retry of a wider task", o.authorizeTaskAction(ctx, lead, wide.ID, taskActionRetry))
	// A person's follow-up drops what an agent held down, and keeps what a
	// person gave.
	followUp, err = o.FollowUp(ctx, tighter.ID, FollowupInput{Prompt: "go on"})
	reaches("a person's follow-up", must(followUp, err).ID, "4", "github.com", "db.internal:5432")
	followUp, err = o.FollowUp(ctx, wide.ID, FollowupInput{Prompt: "go on"})
	reaches("a person's follow-up of the wider task", must(followUp, err).ID, "8", "github.com", "db.internal:5432", "prod.internal:443")
	// A host a person adds to a task an agent held down counts.
	if _, err := o.EditTask(ctx, tighter.ID, EditTaskInput{Sandbox: &SandboxInput{Hosts: hostList("docs.test"), CPUs: strp("2")}}); err != nil {
		t.Fatal(err)
	}
	reaches("a held task a person edited", tighter.ID, "2", "docs.test")
	// And a person takes the restriction off.
	if _, err := o.EditTask(ctx, tighter.ID, EditTaskInput{Sandbox: all}); err != nil {
		t.Fatal(err)
	}
	reaches("a task a person freed", tighter.ID, "2", "github.com", "db.internal:5432", "docs.test")
}

// What a person's edit leaves of a restriction: absent keeps it, all_hosts
// takes it off, an empty list is no hosts, and hosts come and go on top of it.
func TestPersonEditsAHeldTask(t *testing.T) {
	o, p := projectWithHosts(t)
	ctx := context.Background()
	view, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "x", ProjectID: p.ID, Autostart: boolp(false),
		Sandbox: &SandboxInput{OnlyHosts: hostList("github.com")}})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name string
		in   SandboxInput
		want *model.TaskSandbox
	}{
		{"a limit keeps it", SandboxInput{CPUs: strp("2")}, &model.TaskSandbox{CPUs: "2", OnlyHosts: hostList("github.com")}},
		{"a host on top", SandboxInput{Hosts: hostList("a.test")},
			&model.TaskSandbox{Hosts: []string{"a.test"}, CPUs: "2", OnlyHosts: hostList("github.com", "a.test")}},
		{"another, and one of the project", SandboxInput{Hosts: hostList("a.test", "b.test", "db.internal:5432")},
			&model.TaskSandbox{Hosts: []string{"a.test", "b.test", "db.internal:5432"}, CPUs: "2",
				OnlyHosts: hostList("github.com", "a.test", "b.test", "db.internal:5432")}},
		{"taken off again", SandboxInput{Hosts: hostList("b.test"), CPUs: strp("")},
			&model.TaskSandbox{Hosts: []string{"b.test"}, OnlyHosts: hostList("github.com", "b.test", "db.internal:5432")}},
		{"all hosts", SandboxInput{AllHosts: true}, &model.TaskSandbox{Hosts: []string{"b.test"}}},
		{"none", SandboxInput{Hosts: hostList(), OnlyHosts: hostList()}, &model.TaskSandbox{OnlyHosts: hostList()}},
		{"all hosts and nothing else", SandboxInput{AllHosts: true}, nil},
	} {
		got, err := o.EditTask(ctx, view.ID, EditTaskInput{Sandbox: &step.in})
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if !reflect.DeepEqual(got.Sandbox.Clone(), step.want.Clone()) {
			t.Errorf("%s: %+v, want %+v", step.name, got.Sandbox, step.want)
		}
	}
	if _, err := o.EditTask(ctx, view.ID, EditTaskInput{Sandbox: &SandboxInput{AllHosts: true, OnlyHosts: hostList()}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("both at once: %v", err)
	}
}

// An edit and a yes to a question open a host the same way.
func TestEditAndAnswerOpenTheSame(t *testing.T) {
	o, p := projectWithHosts(t)
	ctx := context.Background()
	var got []*model.TaskSandbox
	for _, answer := range []bool{false, true} {
		view, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "x", ProjectID: p.ID, Autostart: boolp(false),
			Sandbox: &SandboxInput{OnlyHosts: hostList("github.com")}})
		if err != nil {
			t.Fatal(err)
		}
		for range 2 { // the second time changes nothing
			if answer {
				err = o.listHost(ctx, model.SandboxQuestion{ProjectID: p.ID, TaskID: view.ID, Host: "a.test", Port: 8443}, false)
			} else {
				_, err = o.EditTask(ctx, view.ID, EditTaskInput{Sandbox: &SandboxInput{Hosts: hostList("a.test:8443")}})
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		task, err := o.st.GetTask(ctx, view.ID)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, task.Sandbox)
	}
	want := &model.TaskSandbox{Hosts: []string{"a.test:8443"}, OnlyHosts: hostList("github.com", "a.test:8443")}
	if !reflect.DeepEqual(got[0], want) || !reflect.DeepEqual(got[1], want) {
		t.Errorf("edit = %+v, answer = %+v", got[0], got[1])
	}
}

// A project raised later gives a held task no more than the agent had.
func TestHeldTaskStaysHeldWhenTheProjectGrows(t *testing.T) {
	o, p := projectWithHosts(t)
	ctx := context.Background()
	held, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "x", ProjectID: p.ID, Autostart: boolp(false),
		Sandbox: &SandboxInput{OnlyHosts: hostList("github.com"), CPUs: strp("1")}})
	if err != nil {
		t.Fatal(err)
	}
	child, err := o.CreateTaskAs(ctx, AgentCaller(held.ID), CreateTaskInput{Prompt: "x", ProjectID: p.ID, Autostart: boolp(false)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.UpdateProjectSandbox(ctx, p.ID, SandboxProjectInput{Hosts: hostList("new.test"), CPUs: strp("8"), Network: strp(model.SandboxDirect)}); err != nil {
		t.Fatal(err)
	}
	r := taskRecipe(t, o, child.ID, model.PermissionFull)
	if !slices.Equal(r.Hosts.List, []string{"github.com"}) || r.Limits.CPUs != "1" || r.Network != "" || r.Hosts.Other.Now != model.SandboxPublic {
		t.Errorf("recipe = %+v", r)
	}
}
