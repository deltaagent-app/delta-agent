package orchestrator

import (
	"context"
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

func setAccountDefault(t *testing.T, o *Orchestrator, kind, account, platform, mdl, effort string) model.AgentAccount {
	t.Helper()
	saved, err := o.SetAgentAccountDefault(context.Background(), AgentAccountInput{
		Kind: kind, Account: account, DefaultAgentKind: platform, DefaultModel: &mdl, DefaultEffort: &effort,
	})
	if err != nil {
		t.Fatalf("SetAgentAccountDefault(%s/%s): %v", kind, account, err)
	}
	return saved
}

func TestSetAgentAccountModelDefault(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		c.Agents.OtherModels = []string{"claude", "codex"}
	})
	ctx := context.Background()
	work := addTestClaudeAccount(t, o, "Work")

	saved := setAccountDefault(t, o, "claude", work.ID, "claude", " claude-opus-5-6 ", "HIGH")
	if saved.DefaultModel != "claude-opus-5-6" || saved.DefaultEffort != "high" {
		t.Fatalf("saved = %+v", saved)
	}
	// Absent keeps the choice while the platform stays.
	saved, err := o.SetAgentAccountDefault(ctx, AgentAccountInput{Kind: "claude", Account: work.ID, DefaultAgentKind: "claude"})
	if err != nil || saved.DefaultModel != "claude-opus-5-6" || saved.DefaultEffort != "high" {
		t.Fatalf("same platform = %+v, %v", saved, err)
	}
	// Another platform names its models differently, so the choice is cleared.
	saved, err = o.SetAgentAccountDefault(ctx, AgentAccountInput{Kind: "claude", Account: work.ID, DefaultAgentKind: "opencode"})
	if err != nil || saved.DefaultModel != "" || saved.DefaultEffort != "" {
		t.Fatalf("other platform = %+v, %v", saved, err)
	}

	setAccountDefault(t, o, "claude", work.ID, "opencode", "claude-agent/claude-opus-5-6", "max")
	setAccountDefault(t, o, "codex", "", "opencode", "openai/gpt-6-sol", "")
	setAccountDefault(t, o, "opencode", "", "claude", "opencode-go/glm-5.3", "")
	setAccountDefault(t, o, "opencode", "mistral", "opencode", "mistral/devstral", "")
	accounts, err := o.ListAgentAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := accountByKey(accounts, "claude", work.ID); got.DefaultModel != "claude-agent/claude-opus-5-6" || got.DefaultEffort != "max" {
		t.Fatalf("listed = %+v", got)
	}

	for name, in := range map[string][5]string{
		"other plan's model":  {"claude", "default", "claude", "opencode-go/glm-5.3", ""},
		"no provider prefix":  {"claude", "default", "opencode", "claude-opus-5-6", ""},
		"another provider":    {"opencode", "mistral", "opencode", "google/gemini-pro", ""},
		"effort but no model": {"claude", "default", "opencode", "", "high"},
		"unknown effort":      {"claude", "default", "claude", "", "enormous"},
		"bad model id":        {"claude", "default", "claude", "--flag", ""},
	} {
		if _, err := o.SetAgentAccountDefault(ctx, AgentAccountInput{
			Kind: in[0], Account: in[1], DefaultAgentKind: in[2], DefaultModel: &in[3], DefaultEffort: &in[4],
		}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s = %v, want ErrInvalid", name, err)
		}
	}
}

func TestTaskTakesAccountModelDefault(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	installFakeAgent(t, "codex")
	installFakeAgent(t, "opencode")
	ctx := context.Background()
	work := addTestClaudeAccount(t, o, "Work")
	setAccountDefault(t, o, "claude", "default", "claude", "claude-sonnet-5-6", "medium")
	setAccountDefault(t, o, "claude", work.ID, "opencode", "claude-agent/claude-opus-5-6", "max")
	setAccountDefault(t, o, "codex", "", "codex", "", "high")

	repo := t.TempDir()
	off := false
	create := func(name string, in CreateTaskInput, mdl, effort string) model.Task {
		t.Helper()
		in.Prompt, in.RepoPath, in.Autostart = "work", repo, &off
		view, err := o.CreateTask(ctx, in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if view.AgentModel != mdl || view.AgentEffort != effort {
			t.Errorf("%s = %q/%q, want %q/%q", name, view.AgentModel, view.AgentEffort, mdl, effort)
		}
		return view.Task
	}
	create("inherits", CreateTaskInput{AgentKind: "claude"}, "claude-sonnet-5-6", "medium")
	create("explicit CLI default", CreateTaskInput{AgentKind: "claude", AgentModel: strp(""), AgentEffort: strp("")}, "", "")
	create("another model drops the effort", CreateTaskInput{AgentKind: "claude", AgentModel: strp("claude-haiku-5-5")}, "claude-haiku-5-5", "")
	create("own effort", CreateTaskInput{AgentKind: "claude", AgentEffort: strp("low")}, "claude-sonnet-5-6", "low")
	create("effort without a model", CreateTaskInput{AgentKind: "codex"}, "", "high")
	create("not the account's default platform", CreateTaskInput{AgentKind: "claude", AgentAccount: &work.ID}, "", "")
	onWork := create("Claude account on OpenCode", CreateTaskInput{AgentKind: "opencode", AgentAccount: &work.ID},
		"claude-agent/claude-opus-5-6", "max")
	if onWork.AgentAccount != work.ID {
		t.Errorf("OpenCode task account = %q, want %q", onWork.AgentAccount, work.ID)
	}

	mara := testAgent(t, o, "", model.AgentProfile{Name: "Mara", AgentKind: "claude", AgentModel: "claude-opus-5-6"})
	create("kept settings win", CreateTaskInput{kept: keptOf(t, o, mara.ID)}, "claude-opus-5-6", "")

	// A queued task moved to another platform takes that account's default.
	queued := create("codex task", CreateTaskInput{AgentKind: "codex", AgentEffort: strp("")}, "", "")
	edited, err := o.EditTask(ctx, queued.ID, EditTaskInput{AgentKind: strp("claude")})
	if err != nil {
		t.Fatal(err)
	}
	if edited.AgentModel != "claude-sonnet-5-6" || edited.AgentEffort != "medium" {
		t.Errorf("edited = %q/%q", edited.AgentModel, edited.AgentEffort)
	}

	// A schedule stores what its runs will use.
	minutes := 60
	name, prompt, kind := "Nightly", "sweep", "claude"
	sched, err := o.CreateSchedule(ctx, "", ScheduleInput{
		Name: &name, Prompt: &prompt, RepoPath: &repo, AgentKind: &kind, IntervalMinutes: &minutes,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sched.AgentModel != "claude-sonnet-5-6" || sched.AgentEffort != "medium" {
		t.Errorf("schedule = %q/%q", sched.AgentModel, sched.AgentEffort)
	}
}
