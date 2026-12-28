package orchestrator

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/subtasks"
)

// newSubtaskTest is an orchestrator with fake claude and codex binaries, a
// project, and two of its former named agents, whose settings tasks keep.
func newSubtaskTest(t *testing.T) (*Orchestrator, *model.Project, *model.AgentProfile, *model.AgentProfile) {
	t.Helper()
	installFakeAgent(t, "codex")
	// An empty codex home: no cached model list, so the codex menu in the
	// subtask protocol does not depend on this machine.
	t.Setenv("CODEX_HOME", t.TempDir())
	o, _ := newTestOrchestrator(t)
	setConfig(o, func(c *config.Config) { c.Agents.Allowed = []string{"claude", "codex"} })
	project := createTestProject(t, o, "Atlas", t.TempDir())
	backend := testAgent(t, o, project.ID, model.AgentProfile{
		Name: "Backend engineer", Role: "Go services and the SQLite store",
		Instructions: "Keep it simple.", AgentKind: "claude",
	})
	reviewer := testAgent(t, o, project.ID, model.AgentProfile{
		Name: "Reviewer", Role: "Reviews diffs", AgentKind: "codex",
	})
	return o, project, backend, reviewer
}

// startedTask creates a task through the normal path and gives it a run, as
// if it were live, so captured subtasks have a conversation to report into.
func startedTask(t *testing.T, o *Orchestrator, in CreateTaskInput) *model.TaskView {
	t.Helper()
	ctx := context.Background()
	in.Autostart = boolp(false)
	view, err := o.CreateTask(ctx, in)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	now := time.Now().UTC()
	runID := "run_" + view.ID
	if err := o.st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: view.ID, Attempt: 1, HerdrSession: "test",
		AgentKind: view.AgentKind, Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	return view
}

func runMessages(t *testing.T, o *Orchestrator, runID string) string {
	t.Helper()
	msgs, _, err := o.st.ListMessages(context.Background(), runID, 0, 500)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(m.Content)
		b.WriteString("\n")
	}
	return b.String()
}

func subtaskBlock(header, brief string) string {
	return subtasks.Fence + "\n" + header + "\n---\n" + brief + "\n" + subtasks.Closing
}

func TestTaskContextCarriesTheSubtaskProtocol(t *testing.T) {
	o, project, _, reviewer := newSubtaskTest(t)
	ctx := context.Background()

	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "review the change", ProjectID: project.ID, kept: keptOf(t, o, reviewer.ID), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	for _, want := range []string{
		"## Subtasks\nTo hand real, separable work to another run",
		subtasks.Fence + "\nagent: codex\nkey: <short slug>\n---\n<the complete brief: its role, the goal,",
		"worktree: yes (its own git worktree, the default when you have one), model: and effort: (lighter for mechanical edits; a stronger model or",
		"effort only when the work needs it; a line left out takes yours).",
		"Models: any codex model id. Efforts: minimal, low, medium, high, xhigh.",
		"Do not start a subtask on a model more expensive than yours unless the work needs it;\n" +
			"if it does, ask the human first and wait for their answer before starting.",
		"A subtask runs on codex, like you, fresh in the project\ncheckout",
		"outcome reaches you only as a \"Subtask outcome: <key>\" message from the\nhuman: do not wait",
	} {
		if !strings.Contains(view.Context, want) {
			t.Fatalf("context lacks %q:\n%s", want, view.Context)
		}
	}
	// The protocol is Delta Agent's text: it follows the kept role and
	// learning capture, so the cap leaves it out before either.
	role := strings.Index(view.Context, "## Agent role")
	learning := strings.Index(view.Context, "## Learning capture")
	protocol := strings.Index(view.Context, "## Subtasks")
	if role < 0 || learning < role || protocol < learning {
		t.Fatalf("section order role=%d learning=%d subtasks=%d", role, learning, protocol)
	}
	if strings.Contains(view.Context, "## Delegated task") {
		t.Fatalf("a human-created task is not a delegated one:\n%s", view.Context)
	}

	// Switching a queued task's agent renders the protocol for the new kind.
	o.modelCatalog = claudeCatalog(t, "opus 5.6", "haiku 5.5", "opus 5.5")
	edited, err := o.EditTask(ctx, view.ID, EditTaskInput{AgentKind: strp("claude")})
	if err != nil {
		t.Fatalf("EditTask kind: %v", err)
	}
	for _, want := range []string{
		"\nagent: claude\nkey:",
		"A subtask runs on claude under your Claude account, fresh",
		"\nModels: claude-opus-5-6, claude-haiku-5-5, claude-opus-5-5." +
			" Or a family, which becomes its newest version when the subtask starts: claude-opus,newest, claude-haiku,newest." +
			" Efforts: low, medium, high, xhigh, max.\n",
		"Do not start a subtask on a model more expensive than yours unless the work needs it;",
	} {
		if !strings.Contains(edited.Context, want) {
			t.Fatalf("edited context lacks %q:\n%s", want, edited.Context)
		}
	}

	// A plain task gets it too, and no task lists the project's agents.
	plain, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "plain", ProjectID: project.ID, Autostart: boolp(false)})
	if err != nil {
		t.Fatalf("CreateTask plain: %v", err)
	}
	if !strings.Contains(plain.Context, "## Subtasks") {
		t.Fatalf("plain context:\n%s", plain.Context)
	}
	for _, text := range []string{view.Context, plain.Context} {
		for _, gone := range []string{"Project agents", "Backend engineer", "handle", "named agent"} {
			if strings.Contains(text, gone) {
				t.Fatalf("context still has %q:\n%s", gone, text)
			}
		}
	}

	// Turning delegation off drops the protocol.
	setConfig(o, func(c *config.Config) { c.Agents.Subtasks = boolp(false) })
	off, err := o.CreateTask(ctx, CreateTaskInput{Prompt: "plain", ProjectID: project.ID, Autostart: boolp(false)})
	if err != nil {
		t.Fatalf("CreateTask with subtasks off: %v", err)
	}
	if strings.Contains(off.Context, "## Subtasks") {
		t.Fatalf("context with subtasks off:\n%s", off.Context)
	}
}

// TestSubtaskProtocolNeedsNoAgents: subtasks run on a plain agent kind, so a
// project that never had a named agent is told about them too. A task outside
// any project is not.
func TestSubtaskProtocolNeedsNoAgents(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	project := createTestProject(t, o, "Empty", t.TempDir())
	view, err := o.CreateTask(context.Background(), CreateTaskInput{
		Prompt: "plain", ProjectID: project.ID, Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if !strings.Contains(view.Context, "## Subtasks") {
		t.Fatalf("context:\n%s", view.Context)
	}
	unfiled, err := o.CreateTask(context.Background(), CreateTaskInput{
		Prompt: "plain", RepoPath: t.TempDir(), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask unfiled: %v", err)
	}
	if strings.Contains(unfiled.Context, "## Subtasks") {
		t.Fatalf("unfiled context:\n%s", unfiled.Context)
	}
}

func TestCaptureSubtasksStartsTasksOnce(t *testing.T) {
	o, project, _, reviewer := newSubtaskTest(t)
	ctx := context.Background()
	parent := startedTask(t, o, CreateTaskInput{
		Title: "Ship export", Prompt: "ship the export feature", ProjectID: project.ID, kept: keptOf(t, o, reviewer.ID),
	})
	runID := "run_" + parent.ID

	message := "I will split this.\n\n" +
		subtaskBlock("agent: codex\nkey: endpoint\ntitle: Add the export endpoint",
			"Add GET /api/export.\n\n```go\nfunc export() {}\n```\nReport the route and the test you ran.") +
		"\n\n" +
		subtaskBlock("agent: codex\nkey: docs\nafter: endpoint\nworktree: no",
			"Document the export endpoint in docs/contracts/api.md once it exists.")
	o.captureSubtasks(ctx, parent.ID, runID, message)

	list, err := o.st.ListSubtasks(ctx, parent.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("subtasks = %+v, %v", list, err)
	}
	endpoint, docs := list[0], list[1]
	if endpoint.SubtaskKey != "endpoint" || endpoint.ParentID != parent.ID || endpoint.ProfileID != "" ||
		endpoint.AgentKind != "codex" || endpoint.Title != "Add the export endpoint" || !endpoint.AutoStart ||
		endpoint.ProjectID != project.ID || endpoint.RepoPath != parent.RepoPath ||
		endpoint.CreatedByTaskID != parent.ID {
		t.Fatalf("endpoint subtask = %+v", endpoint)
	}
	if !strings.HasPrefix(endpoint.Prompt, "Add GET /api/export.") || !strings.Contains(endpoint.Prompt, "```go") {
		t.Fatalf("brief = %q", endpoint.Prompt)
	}
	if !strings.Contains(endpoint.Context, "## Delegated task") ||
		!strings.Contains(endpoint.Context, `The codex agent of task "Ship export"`) ||
		!strings.Contains(endpoint.Context, "End your final reply with a short outcome summary") {
		t.Fatalf("subtask context:\n%s", endpoint.Context)
	}
	// The settings the parent keeps are the parent's alone.
	if strings.Contains(endpoint.Context, "## Agent role") || (endpoint.ContextInputs != nil && endpoint.ContextInputs.Kept != nil) {
		t.Fatalf("subtask took its parent's role: %+v\n%s", endpoint.ContextInputs, endpoint.Context)
	}
	if docs.SubtaskKey != "docs" || docs.ProfileID != "" || docs.AgentKind != "codex" ||
		docs.DependsOn != endpoint.ID || docs.Worktree {
		t.Fatalf("docs subtask = %+v", docs)
	}

	conversation := runMessages(t, o, runID)
	if !strings.Contains(conversation, `Started 2 subtasks. codex: "Add the export endpoint" (codex); codex:`) {
		t.Fatalf("parent conversation:\n%s", conversation)
	}

	// Re-reading the same reply (a restart, a resume) starts nothing new.
	o.captureSubtasks(ctx, parent.ID, runID, message)
	if again, _ := o.st.ListSubtasks(ctx, parent.ID); len(again) != 2 {
		t.Fatalf("subtasks after re-read = %d", len(again))
	}

	view, err := o.GetTask(ctx, parent.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if len(view.Subtasks) != 2 || len(view.Children) != 0 {
		t.Fatalf("view subtasks=%+v children=%v", view.Subtasks, view.Children)
	}
	if view.Subtasks[0].Profile != nil || view.Subtasks[1].DependsOn != endpoint.ID {
		t.Fatalf("subtask summaries = %+v", view.Subtasks)
	}

	// A human follow-up stays a follow-up, not a subtask.
	if _, err := o.FollowUp(ctx, parent.ID, FollowupInput{Prompt: "next"}); err != nil {
		t.Fatalf("FollowUp: %v", err)
	}
	view, _ = o.GetTask(ctx, parent.ID)
	if len(view.Subtasks) != 2 || len(view.Children) != 1 {
		t.Fatalf("after follow-up subtasks=%d children=%d", len(view.Subtasks), len(view.Children))
	}
}

func TestCaptureSubtasksReportsProblems(t *testing.T) {
	o, project, _, _ := newSubtaskTest(t)
	ctx := context.Background()
	parent := startedTask(t, o, CreateTaskInput{Prompt: "lead", ProjectID: project.ID})
	runID := "run_" + parent.ID

	message := subtaskBlock("agent: designer\nkey: mock", "Draw the export screen mockup.") + "\n" +
		subtaskBlock("agent: backend-engineer\nkey: build", "Build the export endpoint and its test.") + "\n" +
		subtaskBlock("agent: claude\nkey: review\nafter: missing", "Review the export endpoint diff.") + "\n" +
		subtasks.Fence + "\nagent: claude\nno separator here at all\n" + subtasks.Closing
	o.captureSubtasks(ctx, parent.ID, runID, message)

	if list, _ := o.st.ListSubtasks(ctx, parent.ID); len(list) != 0 {
		t.Fatalf("subtasks = %+v", list)
	}
	conversation := runMessages(t, o, runID)
	for _, want := range []string{
		`unknown agent "designer"; write agent: claude`,
		// An old handle asked for a role: it starts nothing and says what to
		// write instead.
		`"Backend engineer" was a named agent, and named agents were archived; write agent: claude and put the role in the brief`,
		`after names "missing", which is not a subtask of this task`,
		"1 block was malformed",
	} {
		if !strings.Contains(conversation, want) {
			t.Fatalf("conversation lacks %q:\n%s", want, conversation)
		}
	}
}

func TestSubtaskRunsOnParentAgentAccountAndChosenModel(t *testing.T) {
	o, project, _, _ := newSubtaskTest(t)
	ctx := context.Background()
	work := addTestClaudeAccount(t, o, "Work")
	parent := startedTask(t, o, CreateTaskInput{
		Title: "Lead", Prompt: "lead the export work", ProjectID: project.ID, AgentKind: "claude",
		AgentAccount: strp(work.ID),
		AgentModel:   strp("opus"), AgentEffort: strp("xhigh"),
	})
	runID := "run_" + parent.ID
	if !strings.Contains(parent.Context, "A subtask runs on claude under your Claude account") {
		t.Fatalf("parent context:\n%s", parent.Context)
	}

	message := subtaskBlock("agent: Claude\nkey: review\nmodel: sonnet\neffort: Low", "Review the export endpoint diff.") + "\n" +
		subtaskBlock("agent: claude\nkey: build", "Build the export endpoint and its test.") + "\n" +
		subtaskBlock("agent: codex\nkey: other", "Write the export docs in codex.") + "\n" +
		subtaskBlock("agent: claude\nkey: bad\neffort: ultra", "Do something with a bad effort.")
	o.captureSubtasks(ctx, parent.ID, runID, message)

	list, err := o.st.ListSubtasks(ctx, parent.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("subtasks = %+v, %v", list, err)
	}
	review, build := list[0], list[1]
	if !strings.Contains(review.Context, "## Subtasks") || strings.Contains(review.Context, "Project agents") {
		t.Fatalf("subtask context:\n%s", review.Context)
	}
	if review.ProfileID != "" || review.AgentKind != "claude" || review.AgentAccount != work.ID ||
		review.AgentConfigDir != work.ConfigDir ||
		review.AgentModel != "sonnet" || review.AgentEffort != "low" {
		t.Fatalf("review subtask = %+v", review)
	}
	if build.ProfileID != "" || build.AgentKind != "claude" || build.AgentAccount != work.ID ||
		build.AgentConfigDir != work.ConfigDir ||
		build.AgentModel != "opus" || build.AgentEffort != "xhigh" {
		t.Fatalf("build subtask = %+v", build)
	}
	conversation := runMessages(t, o, runID)
	for _, want := range []string{
		`claude: "Review the export endpoint diff." (claude, account Work, sonnet, effort low)`,
		`claude: "Build the export endpoint and its test." (claude, account Work, opus, effort xhigh)`,
		`"other": subtasks run on this task's own agent kind, claude, not codex; write agent: claude`,
		`"bad": invalid input: claude effort must be one of low, medium, high, xhigh, max, got "ultra"`,
	} {
		if !strings.Contains(conversation, want) {
			t.Fatalf("conversation lacks %q:\n%s", want, conversation)
		}
	}

	// A parent on the default account passes the default account on.
	plain := startedTask(t, o, CreateTaskInput{Prompt: "lead on the default account", ProjectID: project.ID, AgentKind: "claude"})
	o.captureSubtasks(ctx, plain.ID, "run_"+plain.ID,
		subtaskBlock("agent: claude\nkey: build\nmodel: fable\neffort: max", "Build the export endpoint and its test."))
	children, _ := o.st.ListSubtasks(ctx, plain.ID)
	if len(children) != 1 || children[0].AgentAccount != "" ||
		children[0].AgentConfigDir != defaultClaudeAccount().ConfigDir ||
		children[0].AgentModel != "fable" || children[0].AgentEffort != "max" {
		t.Fatalf("default-account subtask = %+v", children)
	}
}

func TestOpenCodeSubtaskTakesParentModelAndEffort(t *testing.T) {
	o, project, _, _ := newSubtaskTest(t)
	bin := t.TempDir()
	writeFakeBinary(t, bin, "opencode")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	setConfig(o, func(c *config.Config) { c.Agents.Allowed = []string{"claude", "codex", "opencode"} })
	ctx := context.Background()
	parent := startedTask(t, o, CreateTaskInput{
		Prompt: "lead on opencode", ProjectID: project.ID, AgentKind: "opencode",
		AgentModel: strp("opencode-go/kimi-k2"), AgentEffort: strp("max"),
	})
	if !strings.Contains(parent.Context, "A subtask runs on opencode with your model and effort") ||
		!strings.Contains(parent.Context, "\nagent: opencode\n") ||
		strings.Contains(parent.Context, "effort:") || strings.Contains(parent.Context, "Models:") {
		t.Fatalf("parent context:\n%s", parent.Context)
	}
	o.captureSubtasks(ctx, parent.ID, "run_"+parent.ID,
		subtaskBlock("agent: opencode\nkey: build\nmodel: opencode-go/other\neffort: low", "Build the export endpoint and its test."))
	list, _ := o.st.ListSubtasks(ctx, parent.ID)
	if len(list) != 1 || list[0].ProfileID != "" || list[0].AgentKind != "opencode" ||
		list[0].AgentModel != "opencode-go/kimi-k2" || list[0].AgentEffort != "max" ||
		list[0].AgentAccount != "" || list[0].AgentConfigDir != "" {
		t.Fatalf("opencode subtask = %+v", list)
	}
}

func TestCaptureSubtasksHasNoCountLimit(t *testing.T) {
	o, project, _, _ := newSubtaskTest(t)
	ctx := context.Background()
	parent := startedTask(t, o, CreateTaskInput{Prompt: "lead", ProjectID: project.ID})
	if !strings.Contains(parent.Context, "subtask, as many as the work needs:") {
		t.Fatalf("parent context:\n%s", parent.Context)
	}
	runID := "run_" + parent.ID
	const replies, perReply = 2, 10
	for reply := 0; reply < replies; reply++ {
		var b strings.Builder
		for i := 0; i < perReply; i++ {
			fmt.Fprintf(&b, "%s\n", subtaskBlock(fmt.Sprintf("agent: claude\nkey: part-%d-%d", reply, i),
				"Review one part of the change set."))
		}
		o.captureSubtasks(ctx, parent.ID, runID, b.String())
	}
	if list, _ := o.st.ListSubtasks(ctx, parent.ID); len(list) != replies*perReply {
		t.Fatalf("subtasks = %d, want %d", len(list), replies*perReply)
	}
	if conversation := runMessages(t, o, runID); strings.Contains(conversation, "Subtask not started") {
		t.Fatalf("conversation:\n%s", conversation)
	}
}

func TestSubtaskDelegationDepthIsBounded(t *testing.T) {
	o, project, _, _ := newSubtaskTest(t)
	ctx := context.Background()
	root := startedTask(t, o, CreateTaskInput{Prompt: "lead", ProjectID: project.ID})
	o.captureSubtasks(ctx, root.ID, "run_"+root.ID,
		subtaskBlock("agent: claude\nkey: level-one", "Do the first level of the work."))
	level1, _ := o.st.ListSubtasks(ctx, root.ID)
	if len(level1) != 1 || !strings.Contains(level1[0].Context, "## Subtasks") {
		t.Fatalf("level one = %+v", level1)
	}
	child := level1[0]
	childRun := "run_child"
	now := time.Now().UTC()
	if err := o.st.CreateRun(ctx, model.Run{
		ID: childRun, TaskID: child.ID, Attempt: 1, HerdrSession: "test",
		AgentKind: child.AgentKind, Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	o.captureSubtasks(ctx, child.ID, childRun,
		subtaskBlock("agent: claude\nkey: level-two", "Review the first level of the work."))
	level2, _ := o.st.ListSubtasks(ctx, child.ID)
	if len(level2) != 1 {
		t.Fatalf("level two = %+v", level2)
	}
	grandchild := level2[0]
	if strings.Contains(grandchild.Context, subtasks.Fence) ||
		!strings.Contains(grandchild.Context, "cannot start subtasks") {
		t.Fatalf("grandchild context:\n%s", grandchild.Context)
	}
	if depth := o.subtaskDepth(ctx, grandchild); depth != maxSubtaskDepth {
		t.Fatalf("depth = %d", depth)
	}

	grandRun := "run_grand"
	if err := o.st.CreateRun(ctx, model.Run{
		ID: grandRun, TaskID: grandchild.ID, Attempt: 1, HerdrSession: "test",
		AgentKind: grandchild.AgentKind, Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	o.captureSubtasks(ctx, grandchild.ID, grandRun,
		subtaskBlock("agent: claude\nkey: level-three", "Review the second level of the work."))
	if level3, _ := o.st.ListSubtasks(ctx, grandchild.ID); len(level3) != 0 {
		t.Fatalf("level three = %+v", level3)
	}
	if conversation := runMessages(t, o, grandRun); !strings.Contains(conversation, "the delegation limit") {
		t.Fatalf("conversation:\n%s", conversation)
	}
}

func TestSubtaskSettlingIsPostedToParentOnce(t *testing.T) {
	o, project, _, _ := newSubtaskTest(t)
	ctx := context.Background()
	parent := startedTask(t, o, CreateTaskInput{Prompt: "lead", ProjectID: project.ID})
	parentRun := "run_" + parent.ID
	o.captureSubtasks(ctx, parent.ID, parentRun,
		subtaskBlock("agent: claude\nkey: endpoint\ntitle: Add the endpoint", "Add the export endpoint."))
	list, _ := o.st.ListSubtasks(ctx, parent.ID)
	if len(list) != 1 {
		t.Fatalf("subtasks = %+v", list)
	}
	child := list[0]

	o.reportSubtaskStatus(child.ID, "run_child", model.TaskReview, "")
	o.reportSubtaskStatus(child.ID, "run_child", model.TaskReview, "")
	o.reportSubtaskStatus(child.ID, "run_child", model.TaskRunning, "")
	conversation := runMessages(t, o, parentRun)
	if n := strings.Count(conversation, `Subtask "Add the endpoint" (claude) is ready for review.`); n != 1 {
		t.Fatalf("review posted %d times:\n%s", n, conversation)
	}
	if strings.Contains(conversation, "running") {
		t.Fatalf("running should not be posted:\n%s", conversation)
	}

	// Marking the subtask done is a human decision the parent should see.
	if _, err := o.MarkDone(ctx, child.ID); err != nil {
		t.Fatalf("MarkDone: %v", err)
	}
	if conversation := runMessages(t, o, parentRun); !strings.Contains(conversation, `(claude) was marked done.`) {
		t.Fatalf("conversation after done:\n%s", conversation)
	}

	// A follow-up is not a subtask and reports nothing to its parent.
	follow, err := o.FollowUp(ctx, parent.ID, FollowupInput{Prompt: "next"})
	if err != nil {
		t.Fatalf("FollowUp: %v", err)
	}
	before := runMessages(t, o, parentRun)
	o.reportSubtaskStatus(follow.ID, "run_follow", model.TaskReview, "")
	if after := runMessages(t, o, parentRun); after != before {
		t.Fatalf("follow-up posted to parent:\n%s", after)
	}
}

func TestSubtaskBlocksAreStrippedFromRecoveredReplies(t *testing.T) {
	native := []model.Message{
		{Role: model.RoleUser, Kind: model.KindText, Content: "brief"},
		{Role: model.RoleAssistant, Kind: model.KindText,
			Content: "Delegating.\n\n" + subtaskBlock("agent: reviewer", "Review the export diff please.")},
	}
	out := recoveredMessages(native, "brief")
	if len(out) != 1 || out[0].Content != "Delegating." {
		t.Fatalf("recovered = %+v", out)
	}
}

// A subtask of a task in its own worktree gets one too; the block's own choice
// wins.
func TestSubtaskOfWorktreeTaskIsIsolated(t *testing.T) {
	o, _, _, _ := newSubtaskTest(t)
	no := false
	for _, tc := range []struct {
		name   string
		parent bool
		block  *bool
		want   *bool
	}{
		{"isolated parent", true, nil, boolp(true)},
		{"block declines", true, &no, &no},
		{"shared parent", false, nil, nil},
	} {
		in := o.subtaskInput(model.Task{ID: "tsk_p", RepoPath: "/repo", AgentKind: "claude", Worktree: tc.parent},
			subtasks.Proposal{Key: "k", Worktree: tc.block}, "")
		if (in.Worktree == nil) != (tc.want == nil) || (in.Worktree != nil && *in.Worktree != *tc.want) {
			t.Errorf("%s: worktree = %v, want %v", tc.name, in.Worktree, tc.want)
		}
	}
}
