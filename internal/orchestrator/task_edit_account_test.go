package orchestrator

import (
	"context"
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestResolveAgentAccountDefaultAlias(t *testing.T) {
	work := agentAccountLayer{kind: "claude", account: "cacct_work"}
	cases := []struct {
		name string
		kind string
		req  *string
		want string
	}{
		{"claude explicit alias", "claude", strp(" default "), ""},
		{"other kind explicit alias", "codex", strp(" default "), ""},
		{"claude explicit empty", "claude", strp(""), ""},
		{"named account unchanged", "claude", strp(" cacct_work "), "cacct_work"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveAgentAccount(tc.kind, tc.req, nil, work); got != tc.want {
				t.Fatalf("resolveAgentAccount = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEditQueuedTaskKindSwitchInheritsKeptAccount(t *testing.T) {
	installFakeAgent(t, "codex")
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()
	work := addTestClaudeAccount(t, o, "Work")
	profile := createTestProfile(t, o, "Mara", "", "", nil)
	setAgent(t, o, profile.ID, func(p *model.AgentProfile) { p.AgentAccount = work.ID })

	created, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "switch me", RepoPath: repo, kept: keptOf(t, o, profile.ID),
		AgentKind: "codex", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if created.AgentAccount != "" || created.AgentConfigDir != "" {
		t.Fatalf("codex task account/dir = %q/%q, want empty", created.AgentAccount, created.AgentConfigDir)
	}

	view, err := o.EditTask(ctx, created.ID, EditTaskInput{AgentKind: strp("claude")})
	if err != nil {
		t.Fatalf("switch to claude: %v", err)
	}
	if view.AgentAccount != work.ID || view.AgentConfigDir != work.ConfigDir {
		t.Fatalf("inherited account/dir = %q/%q, want %q/%q",
			view.AgentAccount, view.AgentConfigDir, work.ID, work.ConfigDir)
	}

	view, err = o.EditTask(ctx, created.ID, EditTaskInput{AgentKind: strp("codex")})
	if err != nil || view.AgentAccount != "" || view.AgentConfigDir != "" {
		t.Fatalf("switch to codex = %+v, %v; want no account", view, err)
	}

	// The default alias is accepted for every kind and pins the default account
	// on Claude instead of inheriting the kept named account.
	view, err = o.EditTask(ctx, created.ID, EditTaskInput{
		AgentKind: strp("claude"), AgentAccount: strp(DefaultClaudeAccountID),
	})
	if err != nil || view.AgentAccount != "" || view.AgentConfigDir != defaultClaudeAccount().ConfigDir {
		t.Fatalf("explicit default = %+v, %v", view, err)
	}
	view, err = o.EditTask(ctx, created.ID, EditTaskInput{
		AgentKind: strp("codex"), AgentAccount: strp(DefaultClaudeAccountID),
	})
	if err != nil || view.AgentAccount != "" || view.AgentConfigDir != "" {
		t.Fatalf("codex default alias = %+v, %v", view, err)
	}

	// Creation normalises the same alias before checking the resolved kind.
	aliasTask, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "default alias", RepoPath: repo, kept: keptOf(t, o, profile.ID),
		AgentKind: "codex", AgentAccount: strp(DefaultClaudeAccountID), Autostart: boolp(false),
	})
	if err != nil || aliasTask.AgentAccount != "" || aliasTask.AgentConfigDir != "" {
		t.Fatalf("codex task with default alias = %+v, %v", aliasTask, err)
	}

	// A removed kept pin refuses a kind switch rather than silently using
	// different credentials, and the refused edit leaves the task unchanged.
	view, err = o.EditTask(ctx, created.ID, EditTaskInput{AgentKind: strp("codex")})
	if err != nil {
		t.Fatalf("prepare stale pin: %v", err)
	}
	if err := o.DeleteClaudeAccount(ctx, work.ID); err != nil {
		t.Fatalf("DeleteClaudeAccount: %v", err)
	}
	if _, err := o.EditTask(ctx, created.ID, EditTaskInput{AgentKind: strp("claude")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("switch with removed kept account = %v, want ErrInvalid", err)
	}
	stored, err := st.GetTask(ctx, created.ID)
	if err != nil || stored.AgentKind != "codex" || stored.AgentAccount != "" {
		t.Fatalf("task after refused switch = %+v, %v", stored, err)
	}
}

// agentFields is what a task resolved its agent and credentials to.
type agentFields struct {
	Kind, Model, Effort, Account, ConfigDir string
}

func agentFieldsOf(v *model.TaskView) agentFields {
	return agentFields{
		Kind: v.AgentKind, Model: v.AgentModel, Effort: v.AgentEffort,
		Account: v.AgentAccount, ConfigDir: v.AgentConfigDir,
	}
}

// TestEditQueuedTaskKindSwitchMatchesCreate edits a queued codex task to
// Claude and checks it resolves to exactly what a task created with the same
// kept settings and request resolves to: account, config directory, model,
// effort, taking the settings off and every explicit account override. A task
// from before the upgrade, which names its archived agent, resolves the same.
func TestEditQueuedTaskKindSwitchMatchesCreate(t *testing.T) {
	installFakeAgent(t, "codex")
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()
	work := addTestClaudeAccount(t, o, "Work")
	personal := addTestClaudeAccount(t, o, "Personal")

	pinned := testAgent(t, o, "", model.AgentProfile{
		Name: "Pinned", AgentKind: "claude", AgentModel: "sonnet",
		AgentEffort: "high", AgentAccount: work.ID,
	})
	dirOf := map[string]string{
		"": defaultClaudeAccount().ConfigDir, work.ID: work.ConfigDir, personal.ID: personal.ConfigDir,
	}

	cases := []struct {
		name        string
		edit        EditTaskInput
		wantAccount string
	}{
		{"kind only inherits the pin",
			EditTaskInput{AgentKind: strp("claude")}, work.ID},
		{"empty kind takes the kept kind and pin",
			EditTaskInput{AgentKind: strp("")}, work.ID},
		{"settings taken off do not leave the pin",
			EditTaskInput{ProfileID: strp(""), AgentKind: strp("claude")}, ""},
		{"explicit named account overrides the pin",
			EditTaskInput{AgentKind: strp("claude"), AgentAccount: strp(personal.ID)}, personal.ID},
		{"explicit empty selects the default account",
			EditTaskInput{AgentKind: strp("claude"), AgentAccount: strp("")}, ""},
		{"explicit default alias selects the default account",
			EditTaskInput{AgentKind: strp("claude"), AgentAccount: strp(" default ")}, ""},
	}
	for _, tc := range cases {
		for _, old := range []bool{false, true} {
			name := tc.name
			if old {
				name += ", task from before the upgrade"
			}
			t.Run(name, func(t *testing.T) {
				task, err := o.CreateTask(ctx, CreateTaskInput{
					Prompt: "switch me", RepoPath: repo, kept: keptOf(t, o, pinned.ID),
					AgentKind: "codex", Autostart: boolp(false),
				})
				if err != nil {
					t.Fatalf("CreateTask codex: %v", err)
				}
				if got := agentFieldsOf(task); got != (agentFields{Kind: "codex"}) {
					t.Fatalf("codex task resolved %+v, want only the kind", got)
				}
				if old {
					asAgentTask(t, o, task.ID, pinned.ID)
				}
				edited, err := o.EditTask(ctx, task.ID, tc.edit)
				if err != nil {
					t.Fatalf("EditTask: %v", err)
				}

				fresh := CreateTaskInput{
					Prompt: "fresh", RepoPath: repo, kept: keptOf(t, o, pinned.ID),
					AgentKind: *tc.edit.AgentKind, AgentAccount: tc.edit.AgentAccount,
					Autostart: boolp(false),
				}
				if tc.edit.ProfileID != nil {
					fresh.kept = nil
				}
				ref, err := o.CreateTask(ctx, fresh)
				if err != nil {
					t.Fatalf("CreateTask reference: %v", err)
				}
				got, want := agentFieldsOf(edited), agentFieldsOf(ref)
				if got != want {
					t.Fatalf("edited task resolved %+v, a new task with the same settings %+v", got, want)
				}
				if got.Kind != "claude" || got.Account != tc.wantAccount ||
					got.ConfigDir != dirOf[tc.wantAccount] {
					t.Fatalf("edited task resolved %+v, want claude on %q (%s)",
						got, tc.wantAccount, dirOf[tc.wantAccount])
				}
			})
		}
	}
}

// TestEditQueuedTaskKindSwitchInheritsTemplateDefaults covers the creation
// layer that is not active for the task's original kind: a Claude template's
// model, effort and account apply when a codex task switches to Claude,
// unless the edit names an override.
func TestEditQueuedTaskKindSwitchInheritsTemplateDefaults(t *testing.T) {
	installFakeAgent(t, "codex")
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()
	work := addTestClaudeAccount(t, o, "Work")
	personal := addTestClaudeAccount(t, o, "Personal")

	tpl, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("Claude preset"), Prompt: strp("preset brief"),
		AgentKind: strp("claude"), AgentModel: strp("opus"), AgentEffort: strp("high"),
		AgentAccount: strp(work.ID),
	})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	fallback := testAgent(t, o, "", model.AgentProfile{
		Name: "Fallback", AgentKind: "claude",
		AgentModel: "sonnet", AgentEffort: "low", AgentAccount: personal.ID,
	})

	task, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "switch me", RepoPath: repo, TemplateID: tpl.ID, kept: keptOf(t, o, fallback.ID),
		AgentKind: "codex", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.TemplateID != tpl.ID {
		t.Fatalf("created template_id = %q, want %q", task.TemplateID, tpl.ID)
	}
	if got := agentFieldsOf(task); got != (agentFields{Kind: "codex"}) {
		t.Fatalf("codex task resolved %+v, want only the kind", got)
	}

	edited, err := o.EditTask(ctx, task.ID, EditTaskInput{AgentKind: strp("claude")})
	if err != nil {
		t.Fatalf("switch to claude: %v", err)
	}
	want := agentFields{
		Kind: "claude", Model: "opus", Effort: "high",
		Account: work.ID, ConfigDir: work.ConfigDir,
	}
	if got := agentFieldsOf(edited); got != want {
		t.Fatalf("template defaults = %+v, want %+v", got, want)
	}

	if _, err := o.EditTask(ctx, task.ID, EditTaskInput{AgentKind: strp("codex")}); err != nil {
		t.Fatalf("switch back to codex: %v", err)
	}
	if err := o.DeleteClaudeAccount(ctx, work.ID); err != nil {
		t.Fatalf("DeleteClaudeAccount: %v", err)
	}
	if _, err := o.EditTask(ctx, task.ID, EditTaskInput{AgentKind: strp("claude")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("switch with removed template account = %v, want ErrInvalid", err)
	}
	edited, err = o.EditTask(ctx, task.ID, EditTaskInput{
		AgentKind: strp("claude"), AgentModel: strp("sonnet"), AgentEffort: strp("low"),
		AgentAccount: strp(personal.ID),
	})
	if err != nil {
		t.Fatalf("explicit overrides: %v", err)
	}
	want = agentFields{
		Kind: "claude", Model: "sonnet", Effort: "low",
		Account: personal.ID, ConfigDir: personal.ConfigDir,
	}
	if got := agentFieldsOf(edited); got != want {
		t.Fatalf("explicit overrides = %+v, want %+v", got, want)
	}

	// A deleted template is provenance only; it must not block the edit or
	// erase the kept fallback.
	if _, err := o.EditTask(ctx, task.ID, EditTaskInput{AgentKind: strp("codex")}); err != nil {
		t.Fatalf("switch to codex before template delete: %v", err)
	}
	if err := o.DeleteTemplate(ctx, tpl.ID); err != nil {
		t.Fatalf("DeleteTemplate: %v", err)
	}
	edited, err = o.EditTask(ctx, task.ID, EditTaskInput{AgentKind: strp("claude")})
	if err != nil {
		t.Fatalf("switch after template delete: %v", err)
	}
	if got := agentFieldsOf(edited); got != want {
		t.Fatalf("kept fallback = %+v, want %+v", got, want)
	}
}

// TestEditQueuedSubtaskKindSwitchMatchesCreate covers the last creation
// layer the task still records: a same-kind parent's account applies when
// no kept settings pin one, and a kept pin outranks the parent.
func TestEditQueuedSubtaskKindSwitchMatchesCreate(t *testing.T) {
	installFakeAgent(t, "codex")
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()
	work := addTestClaudeAccount(t, o, "Work")
	personal := addTestClaudeAccount(t, o, "Personal")
	pinned := testAgent(t, o, "", model.AgentProfile{Name: "Pinned", AgentKind: "claude", AgentAccount: personal.ID})

	parent, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "parent", RepoPath: repo, AgentKind: "claude",
		AgentAccount: strp(work.ID), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask parent: %v", err)
	}
	for _, tc := range []struct {
		name                 string
		kept                 *model.KeptSettings
		wantAccount, wantDir string
	}{
		{"parent account", nil, work.ID, work.ConfigDir},
		{"kept pin outranks parent", keptOf(t, o, pinned.ID), personal.ID, personal.ConfigDir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			child, err := o.CreateTask(ctx, CreateTaskInput{
				Prompt: "child", RepoPath: repo, ParentID: parent.ID, kept: tc.kept,
				AgentKind: "codex", Autostart: boolp(false),
			})
			if err != nil {
				t.Fatalf("CreateTask child: %v", err)
			}
			edited, err := o.EditTask(ctx, child.ID, EditTaskInput{AgentKind: strp("claude")})
			if err != nil {
				t.Fatalf("EditTask: %v", err)
			}
			ref, err := o.CreateTask(ctx, CreateTaskInput{
				Prompt: "fresh child", RepoPath: repo, ParentID: parent.ID, kept: tc.kept,
				AgentKind: "claude", Autostart: boolp(false),
			})
			if err != nil {
				t.Fatalf("CreateTask reference: %v", err)
			}
			got, want := agentFieldsOf(edited), agentFieldsOf(ref)
			if got != want {
				t.Fatalf("edited subtask resolved %+v, a new subtask %+v", got, want)
			}
			if got.Account != tc.wantAccount || got.ConfigDir != tc.wantDir {
				t.Fatalf("edited subtask resolved %+v, want %q (%s)",
					got, tc.wantAccount, tc.wantDir)
			}
		})
	}
}
