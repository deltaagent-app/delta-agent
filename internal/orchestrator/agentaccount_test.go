package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func addTestClaudeAccount(t *testing.T, o *Orchestrator, label string) model.ClaudeAccount {
	t.Helper()
	account, err := o.CreateClaudeAccount(context.Background(), ClaudeAccountInput{
		Label: label, ConfigDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("CreateClaudeAccount(%s): %v", label, err)
	}
	return *account
}

func TestResolveAgentAccountPrecedence(t *testing.T) {
	work := agentAccountLayer{kind: "claude", account: "cacct_work"}
	personal := agentAccountLayer{kind: "claude", account: "cacct_personal"}
	plain := agentAccountLayer{kind: "claude"}
	defaultPin := agentAccountLayer{kind: "claude", account: "default"}
	codex := agentAccountLayer{kind: "codex", account: "cacct_work"}
	parent := &model.Task{AgentKind: "claude", AgentAccount: "cacct_parent"}

	cases := []struct {
		name   string
		kind   string
		req    *string
		parent *model.Task
		layers []agentAccountLayer
		want   string
	}{
		{"nothing", "claude", nil, nil, nil, ""},
		{"template", "claude", nil, nil, []agentAccountLayer{work, personal}, "cacct_work"},
		{"profile under plain template", "claude", nil, nil, []agentAccountLayer{plain, personal}, "cacct_personal"},
		{"template default beats profile", "claude", nil, nil, []agentAccountLayer{defaultPin, personal}, ""},
		{"profile default beats parent", "claude", nil, parent, []agentAccountLayer{plain, defaultPin}, ""},
		{"explicit account", "claude", strp("cacct_explicit"), nil, []agentAccountLayer{work}, "cacct_explicit"},
		{"explicit default", "claude", strp(""), nil, []agentAccountLayer{work}, ""},
		{"same-kind parent", "claude", nil, parent, []agentAccountLayer{plain}, "cacct_parent"},
		{"template beats parent", "claude", nil, parent, []agentAccountLayer{work}, "cacct_work"},
		{"other-kind layer ignored", "claude", nil, nil, []agentAccountLayer{codex}, ""},
		{"other-kind parent ignored", "codex", nil, parent, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveAgentAccount(tc.kind, tc.req, tc.parent, tc.layers...); got != tc.want {
				t.Fatalf("resolveAgentAccount = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTemplateProfileAgentAccountDefaults(t *testing.T) {
	installFakeAgent(t, "codex")
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()
	work := addTestClaudeAccount(t, o, "Work")
	personal := addTestClaudeAccount(t, o, "Personal")

	// A named account is a Claude-only default and must exist when stored.
	if _, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("No kind"), Prompt: strp("p"), AgentAccount: strp(work.ID),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("template account without kind err = %v, want ErrInvalid", err)
	}
	if _, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("Codex"), Prompt: strp("p"), AgentKind: strp("codex"), AgentAccount: strp(work.ID),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("codex template account err = %v, want ErrInvalid", err)
	}
	if _, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("Codex default"), Prompt: strp("p"), AgentKind: strp("codex"),
		AgentAccount: strp(DefaultClaudeAccountID),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("codex template default pin err = %v, want ErrInvalid", err)
	}
	if _, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("Missing"), Prompt: strp("p"), AgentKind: strp("claude"), AgentAccount: strp("cacct_missing"),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing template account err = %v, want ErrInvalid", err)
	}

	defaultTemplate, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("Default"), Prompt: strp("p"), AgentKind: strp("claude"),
		AgentAccount: strp(" default "),
	})
	if err != nil || defaultTemplate.AgentAccount != DefaultClaudeAccountID {
		t.Fatalf("default template = %+v, %v; want explicit default pin", defaultTemplate, err)
	}

	workTemplate, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("Work"), Prompt: strp("p"), RepoPath: strp(repo), AgentKind: strp("claude"),
		AgentAccount: strp(work.ID),
	})
	if err != nil || workTemplate.AgentAccount != work.ID {
		t.Fatalf("work template = %+v, %v", workTemplate, err)
	}
	plainTemplate, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name: strp("Plain"), Prompt: strp("p"), RepoPath: strp(repo), AgentKind: strp("claude"),
	})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	personalProfile := createTestProfile(t, o, "Personal", "", "", nil)
	setAgent(t, o, personalProfile.ID, func(p *model.AgentProfile) { p.AgentAccount = personal.ID })
	defaultProfile := createTestProfile(t, o, "Default", "", "", nil)
	setAgent(t, o, defaultProfile.ID, func(p *model.AgentProfile) { p.AgentAccount = DefaultClaudeAccountID })

	parent, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "parent", RepoPath: repo, AgentKind: "claude",
		AgentAccount: strp(personal.ID), Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask parent: %v", err)
	}

	check := func(name string, in CreateTaskInput, wantAccount, wantDir string) *model.TaskView {
		t.Helper()
		in.Prompt, in.RepoPath, in.Autostart = "brief", repo, boolp(false)
		view, err := o.CreateTask(ctx, in)
		if err != nil {
			t.Fatalf("%s: CreateTask: %v", name, err)
		}
		if view.AgentAccount != wantAccount || view.AgentConfigDir != wantDir {
			t.Fatalf("%s: account/dir = %q/%q, want %q/%q", name,
				view.AgentAccount, view.AgentConfigDir, wantAccount, wantDir)
		}
		return view
	}
	workTask := check("template", CreateTaskInput{TemplateID: workTemplate.ID}, work.ID, work.ConfigDir)
	check("profile", CreateTaskInput{kept: keptOf(t, o, personalProfile.ID)}, personal.ID, personal.ConfigDir)
	check("template beats profile", CreateTaskInput{
		TemplateID: workTemplate.ID, kept: keptOf(t, o, personalProfile.ID),
	}, work.ID, work.ConfigDir)
	check("plain template defers to profile", CreateTaskInput{
		TemplateID: plainTemplate.ID, kept: keptOf(t, o, personalProfile.ID),
	}, personal.ID, personal.ConfigDir)
	check("default template beats named profile", CreateTaskInput{
		TemplateID: defaultTemplate.ID, kept: keptOf(t, o, personalProfile.ID),
	}, "", defaultClaudeAccount().ConfigDir)
	check("default profile beats named parent", CreateTaskInput{
		kept: keptOf(t, o, defaultProfile.ID), ParentID: parent.ID,
	}, "", defaultClaudeAccount().ConfigDir)
	check("explicit account beats defaults", CreateTaskInput{
		TemplateID: workTemplate.ID, kept: keptOf(t, o, personalProfile.ID), AgentAccount: strp(work.ID),
	}, work.ID, work.ConfigDir)
	check("explicit default beats defaults", CreateTaskInput{
		TemplateID: workTemplate.ID, kept: keptOf(t, o, personalProfile.ID), AgentAccount: strp(""),
	}, "", defaultClaudeAccount().ConfigDir)
	check("same-kind parent", CreateTaskInput{ParentID: parent.ID}, personal.ID, personal.ConfigDir)
	check("template beats parent", CreateTaskInput{
		TemplateID: workTemplate.ID, ParentID: parent.ID,
	}, work.ID, work.ConfigDir)
	check("plain template defers to parent", CreateTaskInput{
		TemplateID: plainTemplate.ID, ParentID: parent.ID,
	}, personal.ID, personal.ConfigDir)
	check("other-kind task ignores claude defaults", CreateTaskInput{
		TemplateID: workTemplate.ID, kept: keptOf(t, o, personalProfile.ID), AgentKind: "codex",
	}, "", "")

	// An omitted PATCH field preserves an explicit Default pin; "" clears it
	// and restores deferral to the next named source.
	preservedTemplate, err := o.UpdateTemplate(ctx, defaultTemplate.ID, TemplateInput{Name: strp("Default renamed")})
	if err != nil || preservedTemplate.AgentAccount != DefaultClaudeAccountID {
		t.Fatalf("rename default template = %+v, %v; want pin preserved", preservedTemplate, err)
	}
	clearedTemplate, err := o.UpdateTemplate(ctx, defaultTemplate.ID, TemplateInput{AgentAccount: strp("")})
	if err != nil || clearedTemplate.AgentAccount != "" {
		t.Fatalf("clear default template = %+v, %v; want no pin", clearedTemplate, err)
	}
	check("cleared template defers to named profile", CreateTaskInput{
		TemplateID: clearedTemplate.ID, kept: keptOf(t, o, personalProfile.ID),
	}, personal.ID, personal.ConfigDir)
	clearedProfile := setAgent(t, o, defaultProfile.ID, func(p *model.AgentProfile) { p.AgentAccount = "" })
	check("cleared profile defers to named parent", CreateTaskInput{
		kept: keptOf(t, o, clearedProfile.ID), ParentID: parent.ID,
	}, personal.ID, personal.ConfigDir)

	// Schedules and triggers reach the account through their template; they do
	// not carry a second override of their own. The first project adopts the
	// templates created above.
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Accounts"), Path: strp(repo)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	sched, err := o.CreateSchedule(ctx, project.ID, ScheduleInput{
		Name: strp("Nightly"), Prompt: strp("p"), RepoPath: strp(repo), IntervalMinutes: intp(60),
		TemplateID: strp(workTemplate.ID),
	})
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	scheduled, err := o.createTaskFromSchedule(ctx, *sched, "")
	if err != nil || scheduled.AgentAccount != work.ID || scheduled.AgentConfigDir != work.ConfigDir {
		t.Fatalf("scheduled task = %+v, %v; want work account", scheduled, err)
	}
	trigger, err := o.CreateTrigger(ctx, project.ID, TriggerInput{
		Name: strp("Build"), Prompt: strp("p"), TemplateID: strp(workTemplate.ID),
	})
	if err != nil {
		t.Fatalf("CreateTrigger: %v", err)
	}
	triggered, err := o.createTaskFromTrigger(ctx, trigger.Trigger, "brief", "")
	if err != nil || triggered.AgentAccount != work.ID || triggered.AgentConfigDir != work.ConfigDir {
		t.Fatalf("triggered task = %+v, %v; want work account", triggered, err)
	}

	// A kind switch drops the Claude-only default unless the request names one.
	movedTemplate, err := o.UpdateTemplate(ctx, workTemplate.ID, TemplateInput{AgentKind: strp("codex")})
	if err != nil || movedTemplate.AgentAccount != "" {
		t.Fatalf("template kind switch = %+v, %v; want account cleared", movedTemplate, err)
	}

	// Put the template back on Claude, delete the account, and verify new work
	// is refused rather than silently falling back to different credentials.
	workTemplate, err = o.UpdateTemplate(ctx, workTemplate.ID, TemplateInput{
		AgentKind: strp("claude"), AgentAccount: strp(work.ID),
	})
	if err != nil {
		t.Fatalf("restore work template: %v", err)
	}
	if err := o.DeleteClaudeAccount(ctx, work.ID); err != nil {
		t.Fatalf("DeleteClaudeAccount: %v", err)
	}
	if _, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "stale", ProjectID: project.ID, RepoPath: repo, TemplateID: workTemplate.ID, Autostart: boolp(false),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("stale template task err = %v, want ErrInvalid", err)
	}
	if _, err := o.createTaskFromSchedule(ctx, *sched, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("stale scheduled task err = %v, want ErrInvalid", err)
	}
	if _, err := o.createTaskFromTrigger(ctx, trigger.Trigger, "brief", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("stale triggered task err = %v, want ErrInvalid", err)
	}

	// Unrelated maintenance must remain possible with a stale pin. Naming the
	// account still revalidates it, and new work remains refused above.
	renamed, err := o.UpdateTemplate(ctx, workTemplate.ID, TemplateInput{Name: strp("Work renamed")})
	if err != nil || renamed.AgentAccount != work.ID {
		t.Fatalf("rename stale template = %+v, %v", renamed, err)
	}
	if _, err := o.UpdateTemplate(ctx, workTemplate.ID, TemplateInput{
		AgentAccount: strp(work.ID),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("explicit stale template account err = %v, want ErrInvalid", err)
	}

	if stored, err := st.GetTask(ctx, parent.ID); err != nil || stored.AgentConfigDir != personal.ConfigDir {
		t.Fatalf("existing task after account changes = %+v, %v", stored, err)
	}
	if filepath.Clean(parent.AgentConfigDir) != filepath.Clean(personal.ConfigDir) {
		t.Fatalf("parent config dir = %q, want %q", parent.AgentConfigDir, personal.ConfigDir)
	}
	if stored, err := st.GetTask(ctx, workTask.ID); err != nil || stored.AgentConfigDir != work.ConfigDir {
		t.Fatalf("deleted-account task = %+v, %v; want config dir %q", stored, err, work.ConfigDir)
	}
	if _, err := o.UpdateTemplate(ctx, workTemplate.ID, TemplateInput{AgentAccount: strp("")}); err != nil {
		t.Fatalf("clear stale template account: %v", err)
	}
	cleared, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "cleared", ProjectID: project.ID, RepoPath: repo, TemplateID: workTemplate.ID, Autostart: boolp(false),
	})
	if err != nil || cleared.AgentAccount != "" || cleared.AgentConfigDir != defaultClaudeAccount().ConfigDir {
		t.Fatalf("cleared task = %+v, %v; want default account", cleared, err)
	}
}
