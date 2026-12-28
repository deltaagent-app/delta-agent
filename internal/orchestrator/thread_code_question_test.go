package orchestrator

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
	"deltaagent.app/delta-agent/internal/worktree"
)

func askCall(project, question string, more map[string]any) toolCall {
	in := map[string]any{"project_id": project, "question": question}
	for k, v := range more {
		in[k] = v
	}
	return toolCall{askCodeName, in}
}

// withRepo makes the world's project a git repository, whose tasks can have a
// worktree of their own.
func (w *startWorld) withRepo(t *testing.T) *startWorld {
	t.Helper()
	root := t.TempDir()
	setConfig(w.o, func(c *config.Config) { c.Git.Worktrees, c.Git.WorktreeRoot = true, root })
	w.o.wt = worktree.New(root) // New makes it only for a root it is given
	w.project = createTestProject(t, w.o, "Shop", newGitRepo(t))
	return w
}

func taskNow(t *testing.T, o *Orchestrator, id string) *model.Task {
	t.Helper()
	return must(o.st.GetTask(t.Context(), id))(t)
}

// A question becomes a task that may only read, whatever the project gives by
// default, on a light model unless the question is hard.
func TestAskCodeStartsAReadingTask(t *testing.T) {
	w := newStartWorld(t).withRepo(t)
	o, ctx := w.o, t.Context()
	full := model.PermissionFull
	if _, err := o.UpdateProject(ctx, w.project.ID, ProjectInput{PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	const question = "Where does the export pick its columns?"
	got := actingTurn(t, o, chatOwner, thread, askCall(w.project.ID, question, nil),
		askCall(w.project.ID, question, map[string]any{"hard": true}),
		askCall(w.project.ID, "How do retries work?", map[string]any{"hard": true}))
	id, hard := startedID(t, got[0]), startedID(t, got[2])
	if startedID(t, got[1]) != id {
		t.Errorf("the same question was asked twice: %s", got[1].text)
	}
	if n := len(tasksIn(t, o, w.project.ID)); n != 2 {
		t.Fatalf("%d tasks", n)
	}
	task := taskNow(t, o, id)
	if !task.IsQuestion() || task.Question.Text != question || task.PermissionMode != model.PermissionReadOnly || !task.Worktree ||
		task.IssueID != "" || task.Status != model.TaskQueued || !task.AutoStart || task.CreatedByUserID != "" {
		t.Fatalf("task %+v, question %+v", task, task.Question)
	}
	for _, want := range []string{question, "Only read.", "path:line", "not certain", "no issues, no artifacts, no subtasks"} {
		if !strings.Contains(task.Prompt, want) {
			t.Errorf("the brief lacks %q:\n%s", want, task.Prompt)
		}
	}
	if task.Context != "" {
		t.Errorf("the context tells it to do more: %q", task.Context)
	}
	if light, heavy := task.AgentModel, taskNow(t, o, hard).AgentModel; !strings.Contains(light, "haiku") || strings.Contains(heavy, "haiku") {
		t.Errorf("models: %q for a question, %q for a hard one", light, heavy)
	}
	if act := actionsIn(settledTurns(t, o, chatOwner, thread))[0]; act.Name != askCodeName || act.TaskID != id || len(act.Tasks) != 1 {
		t.Errorf("the card %+v", act)
	}
	if v := must(o.GetTaskFor(ctx, chatOwner, id))(t); v.StartedBy == nil || v.StartedBy.ThreadID != thread {
		t.Errorf("started by %+v", v.StartedBy)
	}
}

// What the agent writes in a question goes to a task, so it is masked as every
// brief is, and it is bounded.
func TestAskCodeText(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	const token = "ghp_0123456789abcdefghijklmnopqrstuvwxyz"
	got := actingTurn(t, o, chatOwner, thread, askCall(w.project.ID, "Who reads "+token+"?", nil),
		askCall(w.project.ID, "  ", nil), askCall(w.project.ID, strings.Repeat("a", maxCodeQuestion+1), nil))
	task := taskNow(t, o, startedID(t, got[0]))
	if strings.Contains(task.Prompt+task.Question.Text+task.Title+mustJSON(t, lastAction(t, o, chatOwner, thread)), token) {
		t.Errorf("the token is in the task: %q", task.Prompt)
	}
	if !got[1].failed || !strings.Contains(got[1].text, "question is required") || !got[2].failed || !strings.Contains(got[2].text, "at most 4000") {
		t.Errorf("answers %+v", got[1:])
	}
}

// Asking starts a task and costs usage: it waits where a start waits.
func TestAskCodeLevels(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	ask := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	if a := actingTurn(t, o, chatOwner, ask, askCall(w.project.ID, "Where?", nil))[0]; a.State != model.ActionWaiting {
		t.Fatalf("Ask first: %s", a.text)
	}
	if act, err := decide(t, o, chatOwner, ask, lastAction(t, o, chatOwner, ask).ID, "accept"); err != nil || len(act.Tasks) != 1 ||
		taskNow(t, o, act.Tasks[0].ID).PermissionMode != model.PermissionReadOnly {
		t.Fatalf("accepted: %+v, %v", act, err)
	}

	manage := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	var calls []toolCall
	for i := range model.DefaultTasksBeforeAsking + 1 {
		calls = append(calls, askCall(w.project.ID, "Question "+strings.Repeat("I", i+1), nil))
	}
	for i, a := range actingTurn(t, o, chatOwner, manage, calls...) {
		if want := i == model.DefaultTasksBeforeAsking; (a.State == model.ActionWaiting) != want {
			t.Errorf("Manage, question %d: %s", i+1, a.text)
		}
	}
	if got := lastAction(t, o, chatOwner, manage).Approval; got != model.ApprovalManyTasks {
		t.Errorf("approval %q", got)
	}

	// The answer to a question is a task's text as any other.
	id := lastAction(t, o, chatOwner, ask).TaskID
	auto := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	got := actingTurn(t, o, chatOwner, auto, askCall(w.project.ID, "Before?", nil),
		toolCall{"get_task", map[string]any{"task_id": id, "result": true}}, askCall(w.project.ID, "After?", nil))
	if got[0].State != model.ActionDone || got[2].State != model.ActionWaiting || lastAction(t, o, chatOwner, auto).Approval != model.ApprovalTaskOutput {
		t.Errorf("around an answer: %+v", got)
	}
}

// A project the agent is not linked to does not exist for it, and the person
// has to be allowed to start a task, also when they accept.
func TestAskCodeStaysInReach(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	pulse, orbit := createTestProject(t, o, "Pulse", t.TempDir()), createTestProject(t, o, "Orbit", t.TempDir())
	cas := limitedPerson(t, o, userauth.RoleOperator,
		model.ProjectGrant{ProjectID: w.project.ID, Role: userauth.RoleOperator}, model.ProjectGrant{ProjectID: pulse.ID, Role: userauth.RoleViewer})
	thread := agentThread(t, o, cas, model.AutonomyAutopilot, w.project.ID, pulse.ID)
	got := actingTurn(t, o, cas, thread, askCall(pulse.ID, "Where?", nil), askCall(orbit.ID, "Where?", nil))
	if !got[0].failed || !strings.Contains(got[0].text, "only look") {
		t.Errorf("as a viewer: %s", got[0].text)
	}
	if !got[1].failed || !strings.Contains(got[1].text, "not found") || strings.Contains(got[1].text, "Orbit") {
		t.Errorf("a project they cannot open: %s", got[1].text)
	}
	// The operator opens every project; the agent only its link.
	if a := actingTurn(t, o, chatOwner, agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID), askCall(orbit.ID, "Where?", nil))[0]; !a.failed || strings.Contains(a.text, "Orbit") {
		t.Errorf("an unlinked project: %s", a.text)
	}
	if n := len(tasksIn(t, o, pulse.ID)) + len(tasksIn(t, o, orbit.ID)); n != 0 {
		t.Fatalf("%d tasks", n)
	}

	// The role is looked at again when the person accepts.
	ask := agentThread(t, o, cas, model.AutonomyAsk, w.project.ID)
	actingTurn(t, o, cas, ask, askCall(w.project.ID, "Where?", nil))
	card := lastAction(t, o, cas, ask)
	if _, err := o.UpdateUser(ctx, cas, UpdateUserInput{Projects: &[]model.ProjectGrant{{ProjectID: w.project.ID, Role: userauth.RoleViewer}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := decide(t, o, cas, ask, card.ID, "accept"); !errors.Is(err, ErrActionRole) {
		t.Errorf("accepted as a viewer: %v", err)
	}
	if n := len(tasksIn(t, o, w.project.ID)); n != 0 {
		t.Errorf("%d tasks", n)
	}
}

// Only a CLI that can be held to reading answers a question.
func TestAskCodeNeedsAReader(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	custom := func(c *config.Config, kinds ...string) {
		c.Agents.Allowed = kinds
		c.Agents.Custom = []config.CustomAgent{{Kind: "goose", Label: "Goose", Binary: "goose", ModelFlag: "--model"}}
	}
	setFakeAgentsOnPath(t, "claude", "goose")
	setConfig(o, func(c *config.Config) { custom(c, "claude", "goose"); c.Agents.Default = "goose" })
	for _, kind := range []string{"claude", "codex", "opencode", "agy"} {
		if !o.enforcesReadOnly(kind) {
			t.Errorf("%s is not held to reading", kind)
		}
	}
	for _, kind := range []string{"goose", "unknown", "shell"} {
		if o.enforcesReadOnly(kind) {
			t.Errorf("%s counts as held to reading", kind)
		}
	}

	// Named by the person: refused with the reason. Unnamed: another one.
	got := actingTurn(t, o, chatOwner, thread, askCall(w.project.ID, "Where?", map[string]any{"named": map[string]any{"subscription": "Goose"}}),
		askCall(w.project.ID, "Where?", map[string]any{"named": map[string]any{"model": "goose"}}), askCall(w.project.ID, "Where?", nil))
	for _, a := range got[:2] {
		if !a.failed || !strings.Contains(a.text, "Goose has no read-only mode that Delta Agent can enforce") {
			t.Errorf("named: %s", a.text)
		}
	}
	id := startedID(t, got[2])
	if task := taskNow(t, o, id); task.AgentKind != "claude" || task.PermissionMode != model.PermissionReadOnly {
		t.Errorf("chose %s in %s", task.AgentKind, task.PermissionMode)
	}

	// The only one there is.
	setConfig(o, func(c *config.Config) { custom(c, "goose") })
	if a := actingTurn(t, o, chatOwner, thread, askCall(w.project.ID, "And where else?", nil))[0]; !a.failed || !strings.Contains(a.text, "Goose has no read-only mode") {
		t.Errorf("the only agent: %s", a.text)
	}
	if n := len(tasksIn(t, o, w.project.ID)); n != 1 {
		t.Errorf("%d tasks", n)
	}

	// Neither does a request that leaves the choice out get past it.
	if _, err := o.CreateTask(ctx, CreateTaskInput{ProjectID: w.project.ID, Prompt: "Where?", AgentKind: "goose", question: &model.TaskQuestion{Text: "Where?"}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("created on it: %v", err)
	}
}

// Nothing that is done to a question's task gives it more than reading.
func TestAQuestionKeepsItsMode(t *testing.T) {
	w := newStartWorld(t).withRepo(t)
	o, ctx := w.o, t.Context()
	setFakeAgentsOnPath(t, "claude", "goose")
	setConfig(o, func(c *config.Config) {
		c.Agents.Allowed = []string{"claude", "goose"}
		c.Agents.Custom = []config.CustomAgent{{Kind: "goose", Label: "Goose", Binary: "goose"}}
	})
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	id := startedID(t, actingTurn(t, o, chatOwner, thread, askCall(w.project.ID, "Where?", nil))[0])
	str := func(s string) *string { return &s }
	for name, in := range map[string]EditTaskInput{
		"edit mode":   {PermissionMode: str(model.PermissionEdit)},
		"full mode":   {PermissionMode: str(model.PermissionFull)},
		"cli mode":    {PermissionMode: str(model.PermissionCLI)},
		"another CLI": {AgentKind: str("goose")},
		"no worktree": {Worktree: new(false)},
		"skills":      {SkillIDs: &[]string{"skl_1"}},
		"a rubric":    {RubricID: str("rub_1")},
	} {
		if _, err := o.EditTask(ctx, id, in); !errors.Is(err, ErrConflict) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if task := taskNow(t, o, id); task.PermissionMode != model.PermissionReadOnly || task.AgentKind != "claude" || !task.Worktree || task.Question.TakenOver {
		t.Fatalf("after the refused edits %+v, %+v", task, task.Question)
	}
	// What asks for the mode it has is no change of it.
	if _, err := o.EditTask(ctx, id, EditTaskInput{PermissionMode: str(model.PermissionReadOnly)}); err != nil {
		t.Errorf("its own mode: %v", err)
	}
	setTask(t, o, id, model.TaskFailed)
	if err := o.questionRefusal(model.Task{AgentKind: "claude", PermissionMode: model.PermissionEdit, Question: &model.TaskQuestion{}}); !errors.Is(err, ErrConflict) {
		t.Errorf("a question in edit may run: %v", err)
	}
	// A normal task is not looked at.
	if err := o.questionRefusal(model.Task{AgentKind: "goose", PermissionMode: model.PermissionFull}); err != nil {
		t.Errorf("a normal task: %v", err)
	}
}

// An agent has no other way to talk to a question than to ask the next one.
func TestAskCodeIsTheOnlyWayOn(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	got := actingTurn(t, o, chatOwner, thread, askCall(w.project.ID, "Where?", nil), startTaskCall(w.project.ID, "Intro", nil))
	id, work := startedID(t, got[0]), startedID(t, got[1])
	setTask(t, o, id, model.TaskReview)
	setTask(t, o, work, model.TaskReview)
	got = actingTurn(t, o, chatOwner, thread, replyCall(id, "Now fix it"), askCall(w.project.ID, "Why?", map[string]any{"task_id": work}),
		askCall(w.project.ID, "Why?", map[string]any{"task_id": "tsk_gone"}), taskCall("get_task", id))
	if !got[0].failed || !strings.Contains(got[0].text, askCodeName) {
		t.Errorf("a reply: %s", got[0].text)
	}
	if !got[1].failed || !strings.Contains(got[1].text, "did not answer a question") || !got[2].failed {
		t.Errorf("after other work: %+v", got[1:3])
	}
	if !strings.Contains(got[3].text, `"code_question"`) {
		t.Errorf("get_task does not say what it is: %s", got[3].text)
	}
	if !slices.ContainsFunc(agentActions, func(a agentAction) bool { return a.name == askCodeName }) {
		t.Error("the tool is not registered")
	}
}
