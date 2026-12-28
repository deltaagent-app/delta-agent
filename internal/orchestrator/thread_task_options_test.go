package orchestrator

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
	"deltaagent.app/delta-agent/internal/worktree"
)

// optionWorld is a startWorld whose project is a git repository with a library
// of its own, beside a project with one of its own that nothing here may use.
type optionWorld struct {
	*startWorld
	runner *store.RunnerRecord
	// ids of what the project has, by option, and of the other project's.
	rubric, skill, memory, template, task                     string
	otherRubric, otherSkill, otherMemory, otherTempl, otherTk string
	other                                                     *model.Project
}

func newOptionWorld(t *testing.T) *optionWorld {
	t.Helper()
	repo := newGitRepo(t)
	gitRun(t, repo, "branch", "half-done")
	// Only the fake agents are on the start world's PATH: git joins them.
	git, bin := must(exec.LookPath("git"))(t), t.TempDir()
	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	w := &optionWorld{startWorld: newStartWorld(t)}
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+bin)
	o := w.o
	setConfig(o, func(c *config.Config) { c.Git.Worktrees = true })
	o.wt = worktree.New(filepath.Join(t.TempDir(), "worktrees"))
	w.project = createTestProject(t, o, "Harbor", repo)
	w.other = createTestProject(t, o, "Orbit", t.TempDir())
	w.runner = mustRunner(t, o.st, "gpu-box", 0, "gpu")
	fill := func(p *model.Project) (rubric, skill, memory, template string) {
		ctx := t.Context()
		rubric = must(o.CreateRubric(ctx, p.ID, RubricInput{Name: strp(p.Name + " ready"), Criteria: &[]string{"Tests pass"}}))(t).ID
		skill = must(o.CreateSkill(ctx, p.ID, SkillInput{Name: strp(p.Name + " release"), Instructions: strp("Tag it.")}))(t).ID
		memory = must(o.CreateMemory(ctx, p.ID, MemoryInput{Content: strp(p.Name + " deploys on Fridays")}))(t).ID
		template = must(o.CreateTemplate(ctx, p.ID, TemplateInput{Name: strp(p.Name + " fix"), Prompt: strp("Follow the " + p.Name + " steps."),
			PermissionMode: strp(string(model.PermissionFull))}))(t).ID
		return
	}
	w.rubric, w.skill, w.memory, w.template = fill(w.project)
	w.otherRubric, w.otherSkill, w.otherMemory, w.otherTempl = fill(w.other)
	createQueuedIn(t, o, w.project, "tsk_first")
	createQueuedIn(t, o, w.other, "tsk_orbit")
	w.task, w.otherTk = "tsk_first", "tsk_orbit"
	return w
}

func withOpts(options map[string]any) map[string]any { return map[string]any{"options": options} }

func (w *optionWorld) started(t *testing.T, id string) *model.Task {
	t.Helper()
	return must(w.o.st.GetTask(t.Context(), id))(t)
}

// Each option reaches the task as if the person had picked it, for both tools,
// and what is left out is the project's default.
func TestStartWithEachOption(t *testing.T) {
	w := newOptionWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	plain := w.started(t, startedID(t, actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, "Plain", nil))[0]))
	if plain.RunnerID != "" || plain.RunnerPool || !plain.Worktree || plain.DependsOn != "" || plain.RubricID != "" {
		t.Fatalf("the project's defaults: runner %q, pool %v, worktree %v", plain.RunnerID, plain.RunnerPool, plain.Worktree)
	}
	for _, tc := range []struct {
		name    string
		options map[string]any
		ok      func(*model.Task) bool
	}{
		{"rubric", map[string]any{"rubric": w.rubric}, func(k *model.Task) bool { return k.RubricID == w.rubric }},
		{"skills", map[string]any{"skills": []string{w.skill}}, func(k *model.Task) bool { return strings.Contains(k.Context, "Harbor release") }},
		{"memories", map[string]any{"memories": []string{w.memory}}, func(k *model.Task) bool { return strings.Contains(k.Context, "Harbor deploys on Fridays") }},
		{"template", map[string]any{"template": w.template}, func(k *model.Task) bool {
			return k.TemplateID == w.template && strings.HasPrefix(k.Prompt, "Follow the Harbor steps.\n\n") && strings.Contains(k.Prompt, "as we agreed")
		}},
		{"depends_on", map[string]any{"depends_on": w.task}, func(k *model.Task) bool { return k.DependsOn == w.task }},
		{"worktree", map[string]any{"worktree": false}, func(k *model.Task) bool { return !k.Worktree }},
		{"start_branch", map[string]any{"start_branch": "half-done"}, func(k *model.Task) bool { return k.StartBranch == "half-done" && k.Worktree }},
		{"runner", map[string]any{"runner": w.runner.ID}, func(k *model.Task) bool { return k.RunnerID == w.runner.ID }},
		{"any runner", map[string]any{"runner": "any"}, func(k *model.Task) bool { return k.RunnerPool && len(k.RunnerLabels) == 0 }},
		{"a pool", map[string]any{"runner": "any:gpu"}, func(k *model.Task) bool { return k.RunnerPool && slices.Equal(k.RunnerLabels, []string{"gpu"}) }},
		{"this server", map[string]any{"runner": "server"}, func(k *model.Task) bool { return k.RunnerID == "" && !k.RunnerPool }},
	} {
		// An agent of its own: one may only start so many tasks a day.
		thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
		iss := createTestIssue(t, o, w.project.ID, "Issue with "+tc.name, IssueInput{Description: strp("Its text.")})
		for _, c := range []toolCall{
			startTaskCall(w.project.ID, "Task with "+tc.name, withOpts(tc.options)),
			startIssueCall(iss, map[string]any{"options": tc.options, "brief": "Do it as we agreed."}),
		} {
			task := w.started(t, startedID(t, actingTurn(t, o, chatOwner, thread, c)[0]))
			if !tc.ok(task) {
				t.Errorf("%s, %s: %+v", c.name, tc.name, task)
			}
			// Whatever the template says, the mode is the project's.
			if task.PermissionMode != plain.PermissionMode {
				t.Errorf("%s, %s: permission mode %q, the project's is %q", c.name, tc.name, task.PermissionMode, plain.PermissionMode)
			}
			if c.name == startIssueName && !strings.Contains(task.Prompt, "Its text.") {
				t.Errorf("%s lost the issue's text: %q", tc.name, task.Prompt)
			}
			setTask(t, o, task.ID, model.TaskDone)
		}
	}
	// Neither more nor less freedom than the project gives.
	for _, mode := range []model.PermissionMode{model.PermissionReadOnly, model.PermissionFull} {
		tpl := must(o.CreateTemplate(t.Context(), w.project.ID, TemplateInput{Name: strp(string(mode)), Prompt: strp("x"), PermissionMode: strp(string(mode))}))(t).ID
		task := w.started(t, startedID(t, actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, "In "+string(mode), withOpts(map[string]any{"template": tpl})))[0]))
		if task.PermissionMode != plain.PermissionMode {
			t.Errorf("a template with %s: %q, the project's is %q", mode, task.PermissionMode, plain.PermissionMode)
		}
	}
	// A person's own task keeps what the template says.
	own := must(o.CreateTask(t.Context(), CreateTaskInput{ProjectID: w.project.ID, Prompt: "Mine", TemplateID: w.template}))(t)
	if own.PermissionMode != model.PermissionFull {
		t.Errorf("a person's task has mode %q", own.PermissionMode)
	}
}

// What cannot be is refused with its reason, and nothing starts.
func TestStartOptionsRefused(t *testing.T) {
	w := newOptionWorld(t)
	o := w.o
	ctx := t.Context()
	archived := must(o.CreateSkill(ctx, w.project.ID, SkillInput{Name: strp("Old"), Instructions: strp("x")}))(t).ID
	must(o.UpdateSkill(ctx, archived, SkillInput{Archived: ptrBool(true)}))(t)
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	before := len(tasksIn(t, o, w.project.ID))
	iss := createTestIssue(t, o, w.project.ID, "Never started", IssueInput{})
	for _, tc := range []struct {
		name    string
		options map[string]any
		want    string
	}{
		{"an unknown rubric", map[string]any{"rubric": "rub_x"}, "rub_x"},
		{"an unknown skill", map[string]any{"skills": []string{"skl_x"}}, "skl_x"},
		{"an unknown memory", map[string]any{"memories": []string{"mem_x"}}, "mem_x"},
		{"an unknown template", map[string]any{"template": "tpl_x"}, "template tpl_x not found"},
		{"an unknown task", map[string]any{"depends_on": "tsk_x"}, "not found"},
		{"an unknown branch", map[string]any{"start_branch": "nowhere"}, "nowhere"},
		{"an unknown runner", map[string]any{"runner": "rnr_x"}, "rnr_x"},
		{"a pool nobody is in", map[string]any{"runner": "any:macos"}, "macos"},
		{"a pool without its labels", map[string]any{"runner": "any:"}, "runner is"},
		{"the server with labels", map[string]any{"runner": "server:gpu"}, "runner is"},
		{"a rubric of elsewhere", map[string]any{"rubric": w.otherRubric}, "another project"},
		{"a skill of elsewhere", map[string]any{"skills": []string{w.otherSkill}}, "another project"},
		{"a memory of elsewhere", map[string]any{"memories": []string{w.otherMemory}}, "another project"},
		{"a template of elsewhere", map[string]any{"template": w.otherTempl}, "another project"},
		{"a task out of reach", map[string]any{"depends_on": w.otherTk}, "not linked to that project"},
		{"an archived skill", map[string]any{"skills": []string{archived}}, "archived"},
		{"a branch without a worktree", map[string]any{"start_branch": "half-done", "worktree": false}, "only in a worktree"},
		{"a branch on any runner", map[string]any{"start_branch": "half-done", "runner": "any"}, "one machine"},
		{"the branch of the main checkout", map[string]any{"start_branch": "main"}, "main"},
		{"a permission mode", map[string]any{"permission_mode": "full"}, "permission_mode"},
	} {
		for _, c := range []toolCall{startTaskCall(w.project.ID, "Refused", withOpts(tc.options)), startIssueCall(iss, withOpts(tc.options))} {
			if a := actingTurn(t, o, chatOwner, thread, c)[0]; !a.failed || !strings.Contains(a.text, tc.want) || strings.Contains(a.text, "Orbit") {
				t.Errorf("%s, %s: %s", c.name, tc.name, a.text)
			}
		}
	}

	plain := createTestProject(t, o, "Folder", t.TempDir())
	all := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID, plain.ID)
	if a := actingTurn(t, o, chatOwner, all, startTaskCall(plain.ID, "x", withOpts(map[string]any{"worktree": true})))[0]; !a.failed || !strings.Contains(a.text, "worktree") {
		t.Errorf("a worktree of a plain folder: %s", a.text)
	}
	must(o.UpdateProject(ctx, w.project.ID, ProjectInput{Modules: &map[string]bool{modules.Library: false}}))(t)
	for _, options := range []map[string]any{{"rubric": w.rubric}, {"skills": []string{w.skill}}, {"memories": []string{w.memory}}} {
		if a := actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, "x", withOpts(options)))[0]; !a.failed || !strings.Contains(a.text, "Library") {
			t.Errorf("%v with the Library off: %s", options, a.text)
		}
	}
	if n := len(tasksIn(t, o, w.project.ID)); n != before {
		t.Errorf("%d tasks, %d before", n, before)
	}
}

// A limited person's agent names nothing they cannot reach themselves.
func TestStartOptionsStayInReach(t *testing.T) {
	w := newOptionWorld(t)
	o := w.o
	cas := limitedPerson(t, o, userauth.RoleOperator, model.ProjectGrant{ProjectID: w.project.ID, Role: userauth.RoleOperator})
	thread := agentThread(t, o, cas, model.AutonomyManage, w.project.ID)
	for _, options := range []map[string]any{{"rubric": w.otherRubric}, {"skills": []string{w.otherSkill}}, {"memories": []string{w.otherMemory}},
		{"template": w.otherTempl}, {"depends_on": w.otherTk}} {
		if a := actingTurn(t, o, cas, thread, startTaskCall(w.project.ID, "x", withOpts(options)))[0]; !a.failed || strings.Contains(a.text, "Orbit") {
			t.Errorf("%v: %s", options, a.text)
		}
	}
	// A template whose folder the person may not name.
	away := must(o.CreateTemplate(t.Context(), w.project.ID, TemplateInput{Name: strp("Away"), Prompt: strp("x"), RepoPath: strp(w.other.Path)}))(t).ID
	if a := actingTurn(t, o, cas, thread, startTaskCall(w.project.ID, "x", withOpts(map[string]any{"template": away})))[0]; !a.failed {
		t.Errorf("a folder of another project: %s", a.text)
	}
	list := func(project, kind string) toolCall {
		return toolCall{callToolName, map[string]any{"name": listTaskOptionsName, "arguments": map[string]any{"project_id": project, "kind": kind}}}
	}
	if a := actingTurn(t, o, cas, thread, list(w.other.ID, "skills"))[0]; !a.failed || strings.Contains(a.text, "Orbit") {
		t.Errorf("the options of a project out of reach: %s", a.text)
	}
	startedID(t, actingTurn(t, o, cas, thread, startTaskCall(w.project.ID, "Fine", withOpts(map[string]any{"rubric": w.rubric, "depends_on": w.task})))[0])
}

// Work that would wait for itself is refused: through tasks, and through the
// issues they are for.
func TestStartOptionsCircularDependency(t *testing.T) {
	w := newOptionWorld(t)
	o, ctx := w.o, t.Context()
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)

	// Two tasks that wait for each other already.
	createQueuedIn(t, o, w.project, "tsk_a", "tsk_b")
	for id, on := range map[string]string{"tsk_a": "tsk_b", "tsk_b": "tsk_a"} {
		task := w.started(t, id)
		task.DependsOn = on
		if err := o.st.UpdateTask(ctx, *task); err != nil {
			t.Fatal(err)
		}
	}
	if a := actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, "x", withOpts(map[string]any{"depends_on": "tsk_a"})))[0]; !a.failed || !strings.Contains(a.text, "waits for itself") {
		t.Errorf("a loop of tasks: %s", a.text)
	}

	// Work on the second waits for the first, whose issue the third blocks.
	first := createTestIssue(t, o, w.project.ID, "First", IssueInput{})
	between := createTestIssue(t, o, w.project.ID, "Between", IssueInput{BlockedBy: &[]string{first.Identifier}})
	last := createTestIssue(t, o, w.project.ID, "Last", IssueInput{BlockedBy: &[]string{between.Identifier}})
	onLast := must(o.StartIssue(ctx, w.project.ID, last.ID, CreateTaskInput{}))(t).Task.ID
	after := must(o.CreateTask(ctx, CreateTaskInput{ProjectID: w.project.ID, Prompt: "After", DependsOn: onLast}))(t).ID
	for _, dep := range []string{onLast, after} {
		if a := actingTurn(t, o, chatOwner, thread, startIssueCall(first, withOpts(map[string]any{"depends_on": dep})))[0]; !a.failed || !strings.Contains(a.text, "wait for each other") {
			t.Errorf("a loop through issues by %s: %s", dep, a.text)
		}
	}
	// The other way round is what dependencies are for.
	onFirst := startedID(t, actingTurn(t, o, chatOwner, thread, startIssueCall(first, nil))[0])
	startedID(t, actingTurn(t, o, chatOwner, thread, startIssueCall(between, withOpts(map[string]any{"depends_on": onFirst})))[0])
}

// The card shows what the ids are called, and the task gets what the person
// makes of it.
func TestPersonChangesTheOptions(t *testing.T) {
	w := newOptionWorld(t)
	o, ctx := w.o, t.Context()
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	reader, _, err := o.ownerReader(ctx, chatOwner, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	accept := func(id, options string) (*model.AgentAction, error) {
		var raw json.RawMessage
		if options != "" {
			raw = json.RawMessage(options)
		}
		return o.DecideAgentActionWith(ctx, chatOwner, thread, id, "accept", raw, reader)
	}
	ask := func(title string, options map[string]any) model.AgentAction {
		t.Helper()
		if a := actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, title, withOpts(options)))[0]; a.failed || a.State != model.ActionWaiting {
			t.Fatalf("asked: %s", a.text)
		}
		return lastAction(t, o, chatOwner, thread)
	}

	card := ask("Changed", map[string]any{"rubric": w.rubric, "skills": []string{w.skill}, "memories": []string{w.memory}, "template": w.template,
		"depends_on": w.task, "runner": w.runner.ID})
	for id, name := range map[string]string{w.rubric: "Harbor ready", w.skill: "Harbor release", w.memory: "Harbor deploys on Fridays", w.template: "Harbor fix", w.runner.ID: "gpu-box"} {
		if card.OptionNames[id] != name {
			t.Errorf("%s is called %q on the card, not %q", id, card.OptionNames[id], name)
		}
	}
	if card.OptionNames[w.task] == "" {
		t.Error("the task it waits for has no name")
	}
	// Refused: the card stays as it was, and says why.
	if _, err := accept(card.ID, `{"rubric":"`+w.otherRubric+`"}`); err == nil {
		t.Fatal("a rubric of another project was accepted")
	}
	for _, bad := range []string{`{"permission_mode":"full"}`, `{"rubric":7}`, `[]`} {
		if _, err := accept(card.ID, bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	still := lastAction(t, o, chatOwner, thread)
	if still.State != model.ActionWaiting || optionsOf(still) == nil || optionsOf(still).Rubric != w.rubric {
		t.Fatalf("after a refusal: %s %s", still.State, still.Input)
	}
	done, err := accept(card.ID, `{"skills":["`+w.skill+`"],"start_branch":"half-done"}`)
	if err != nil || done.State != model.ActionDone {
		t.Fatalf("accepted: %+v, %v", done, err)
	}
	task := w.started(t, done.TaskID)
	if task.RubricID != "" || !strings.Contains(task.Context, "Harbor release") || strings.Contains(task.Context, "Fridays") || task.TemplateID != "" || task.DependsOn != "" || task.RunnerID != "" || task.StartBranch != "half-done" {
		t.Errorf("the task %+v", task)
	}
	if now := optionsOf(*done); now == nil || now.Rubric != "" || now.StartBranch != "half-done" {
		t.Errorf("the card holds %s", done.Input)
	}

	// Without a change the agent's stand, and {} takes them all off.
	for options, want := range map[string]string{"": w.rubric, "{}": ""} {
		card := ask("Card "+options, map[string]any{"rubric": w.rubric})
		done, err := accept(card.ID, options)
		if err != nil || done.State != model.ActionDone {
			t.Fatalf("%q: %+v, %v", options, done, err)
		}
		if got := w.started(t, done.TaskID).RubricID; got != want {
			t.Errorf("accepted with %q: rubric %q, want %q", options, got, want)
		}
	}

	// Only a start has options.
	iss := createTestIssue(t, o, w.project.ID, "Text", IssueInput{})
	if a := actingTurn(t, o, chatOwner, thread, issueCall("update_issue", iss, map[string]any{"title": "Other"}))[0]; a.failed {
		t.Fatal(a.text)
	}
	if _, err := accept(lastAction(t, o, chatOwner, thread).ID, `{}`); err == nil || !strings.Contains(err.Error(), "no options") {
		t.Errorf("options on a change of an issue: %v", err)
	}
}

// Asked again, a start is the one of before: with a branch that its own task
// now holds, and with other options, which it says.
func TestStartWithOptionsIsNotRepeated(t *testing.T) {
	w := newOptionWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	call := func(options map[string]any) toolAnswer {
		return actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, "Go on", withOpts(options)))[0]
	}
	id := startedID(t, call(map[string]any{"start_branch": "half-done"}))
	if err := o.st.CreateRun(t.Context(), model.Run{ID: "run_1", TaskID: id, Attempt: 1, Branch: "half-done"}); err != nil {
		t.Fatal(err)
	}
	if again := call(map[string]any{"start_branch": "half-done"}); startedID(t, again) != id || strings.Contains(again.text, "other options") {
		t.Errorf("again: %s", again.text)
	}
	if other := call(map[string]any{"rubric": w.rubric}); startedID(t, other) != id || !strings.Contains(other.text, "other options") {
		t.Errorf("with other options: %s", other.text)
	}
}

func TestListTaskOptions(t *testing.T) {
	w := newOptionWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	list := func(kind, query string) toolAnswer {
		return actingTurn(t, o, chatOwner, thread, toolCall{callToolName, map[string]any{"name": listTaskOptionsName,
			"arguments": map[string]any{"project_id": w.project.ID, "kind": kind, "query": query}}})[0]
	}
	for kind, want := range map[string]string{"rubrics": w.rubric, "skills": w.skill, "memories": w.memory, "templates": w.template, "runners": w.runner.ID} {
		if a := list(kind, ""); a.failed || !strings.Contains(a.text, want) || strings.Contains(a.text, "Orbit") {
			t.Errorf("%s: %s", kind, a.text)
		}
		if a := list(kind, "zzz"); a.failed || strings.Contains(a.text, want) {
			t.Errorf("%s with zzz: %s", kind, a.text)
		}
	}
	if a := list("runners", "gpu"); !strings.Contains(a.text, `"default_runner":"server"`) || !strings.Contains(a.text, "gpu-box") {
		t.Errorf("runners: %s", a.text)
	}
	if a := list("branches", ""); !a.failed {
		t.Errorf("an unknown kind: %s", a.text)
	}
	must(o.UpdateProject(t.Context(), w.project.ID, ProjectInput{Modules: &map[string]bool{modules.Library: false}}))(t)
	if a := list("skills", ""); !a.failed || !strings.Contains(a.text, "Library") {
		t.Errorf("with the Library off: %s", a.text)
	}
	if a := list("templates", ""); a.failed || !strings.Contains(a.text, w.template) {
		t.Errorf("templates with the Library off: %s", a.text)
	}
}
