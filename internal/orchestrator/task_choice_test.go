package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
)

// choiceTest has Claude on two accounts, the default one and work, with a
// usage reading the test sets. Nothing starts: the queue is stopped.
func choiceTest(t *testing.T) (o *Orchestrator, project *model.Project, work string, usage *fakeUsage) {
	t.Helper()
	o, project, _ = preferenceTest(t)
	stopQueueLoop(o)
	setFakeAgentsOnPath(t, "claude")
	work = addTestClaudeAccount(t, o, "Work").ID
	usage = &fakeUsage{}
	o.SetUsageSource(usage)
	return o, project, work, usage
}

func sessionAt(percent float64) limits.Window {
	return limits.Window{Key: "session", Label: "5-hour", Percent: percent, ResetsAt: ptrTime(time.Now().Add(3 * time.Hour))}
}

func chooseInput(project *model.Project, difficulty string) CreateTaskInput {
	return CreateTaskInput{
		Prompt: "do it", ProjectID: project.ID, RepoPath: project.Path,
		Choose: &ChoiceRequest{Difficulty: difficulty, Reason: "touches  the\nqueue"},
	}
}

func countOpenWork(t *testing.T, o *Orchestrator) int {
	t.Helper()
	open, err := o.st.OpenWork(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return len(open)
}

// A task created with choose stores what was chosen, why, and the figures,
// and has them on its timeline. One without it is created as ever.
func TestCreateTaskChoosesModel(t *testing.T) {
	o, project, work, usage := choiceTest(t)
	usage.set(claudeUsage("default", sessionAt(70)), claudeUsage(work, sessionAt(38)))
	view, err := o.CreateTaskAs(t.Context(), Human, chooseInput(project, model.DifficultyHard))
	if err != nil {
		t.Fatal(err)
	}
	if view.AgentKind != "claude" || view.AgentAccount != work || view.AgentModel != "claude-opus-5-6" || view.AgentEffort != "high" {
		t.Fatalf("task runs %s %s %s %s", view.AgentKind, view.AgentAccount, view.AgentModel, view.AgentEffort)
	}
	got, err := o.GetTask(t.Context(), view.ID)
	if err != nil {
		t.Fatal(err)
	}
	c := got.Choice
	if c == nil || c.Difficulty != model.DifficultyHard || c.Reason != "touches the queue" || c.ModelLabel != "Opus 5.6" ||
		c.Headroom != model.HeadroomRoom || c.Limit == nil || c.Limit.PercentLeft != 62 || c.Subscription.Account != work ||
		c.OpenTasks != 0 || c.Named == nil || len(c.Named) != 0 {
		t.Fatalf("choice = %+v", c)
	}
	events, err := o.st.ListEvents(t.Context(), view.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Type == eventTaskChosen {
			found = true
			if e.Payload["difficulty"] != model.DifficultyHard || e.Payload["model"] != "claude-opus-5-6" || e.Payload["limit"] == nil {
				t.Fatalf("event = %+v", e.Payload)
			}
		}
	}
	if !found {
		t.Fatalf("no %s on the timeline: %+v", eventTaskChosen, events)
	}

	// Editing what the queued task runs on leaves its reason behind.
	sonnet := "claude-sonnet-5-6"
	edited, err := o.EditTask(t.Context(), view.ID, EditTaskInput{AgentModel: &sonnet})
	if err != nil {
		t.Fatal(err)
	}
	if edited.Choice != nil {
		t.Fatalf("choice of another model = %+v", edited.Choice)
	}

	plain, err := o.CreateTask(t.Context(), CreateTaskInput{Prompt: "x", ProjectID: project.ID, RepoPath: project.Path})
	if err != nil || plain.Choice != nil || plain.AgentModel != "" {
		t.Fatalf("without choose: %+v, %v", plain, err)
	}
}

// Starts in a row and at the same moment see each other: they do not all
// take the room the reading shows on one subscription.
func TestChoicesSeeEachOther(t *testing.T) {
	for _, atOnce := range []bool{false, true} {
		name := "in a row"
		if atOnce {
			name = "at once"
		}
		t.Run(name, func(t *testing.T) {
			o, project, work, usage := choiceTest(t)
			usage.set(claudeUsage("default", sessionAt(71)), claudeUsage(work, sessionAt(74)))
			const n = 6
			perAccount := map[string]int{}
			var mu sync.Mutex
			var wg sync.WaitGroup
			start := make(chan struct{})
			create := func() {
				view, err := o.CreateTaskAs(context.WithoutCancel(t.Context()), Human, chooseInput(project, model.DifficultyHard))
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				perAccount[view.AgentAccount]++
				mu.Unlock()
			}
			for range n {
				if !atOnce {
					create()
					continue
				}
				wg.Go(func() { <-start; create() })
			}
			close(start)
			wg.Wait()
			if perAccount[""] != n/2 || perAccount[work] != n/2 {
				t.Fatalf("tasks per account = %v", perAccount)
			}
			if len(o.choices.reserved) != 0 {
				t.Fatalf("reservations left: %v", o.choices.reserved)
			}
		})
	}
}

// The last bit of a nearly used-up subscription goes to one task.
func TestChoiceDoesNotOverfillAPlan(t *testing.T) {
	o, project, work, usage := choiceTest(t)
	usage.set(claudeUsage("default", sessionAt(91)), claudeUsage(work, sessionAt(100)))
	var mu sync.Mutex
	var wg sync.WaitGroup
	created, full := 0, 0
	for range 4 {
		wg.Go(func() {
			_, err := o.CreateTaskAs(context.WithoutCancel(t.Context()), Human, chooseInput(project, model.DifficultyHard))
			mu.Lock()
			defer mu.Unlock()
			var none *ChoiceError
			switch {
			case err == nil:
				created++
			case errors.As(err, &none) && none.Reason == ChoiceNoHeadroom && none.ResetsAt != nil:
				full++
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if created != 1 || full != 3 || countOpenWork(t, o) != 1 {
		t.Fatalf("%d created, %d refused, %d tasks", created, full, countOpenWork(t, o))
	}
}

// A refused choice creates no task and leaves no reservation.
func TestChoiceRefusals(t *testing.T) {
	o, project, work, usage := choiceTest(t)
	usage.set(claudeUsage("default", sessionAt(10)), claudeUsage(work, sessionAt(10)))
	claude, empty := "claude", ""
	with := func(edit func(*CreateTaskInput)) CreateTaskInput {
		in := chooseInput(project, model.DifficultyNormal)
		edit(&in)
		return in
	}
	for _, tc := range []struct {
		name string
		in   CreateTaskInput
		want error
		say  string
	}{
		{"an unknown difficulty", with(func(in *CreateTaskInput) { in.Choose.Difficulty = "epic" }), ErrInvalid, "small, normal, hard, very_hard"},
		{"no reason", with(func(in *CreateTaskInput) { in.Choose.Reason = " " }), ErrInvalid, "choose.reason is required"},
		{"a long reason", with(func(in *CreateTaskInput) { in.Choose.Reason = strings.Repeat("é", maxChoiceReason+1) }), ErrInvalid, "at most 300"},
		{"an agent beside it", with(func(in *CreateTaskInput) { in.AgentKind = claude }), ErrInvalid, "choose.named"},
		{"an account beside it", with(func(in *CreateTaskInput) { in.AgentAccount = &empty }), ErrInvalid, "choose.named"},
		{"a model beside it", with(func(in *CreateTaskInput) { in.AgentModel = &empty }), ErrInvalid, "choose.named"},
		{"an unknown model", with(func(in *CreateTaskInput) { in.Choose.Named.Model = "gpt-9" }), ErrInvalid, "gpt-9"},
		// Accepted by the choice, refused by the rest of the request: the
		// reservation goes too.
		{"a bad permission mode", with(func(in *CreateTaskInput) { in.PermissionMode = strp("all") }), ErrInvalid, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := o.CreateTaskAs(t.Context(), Human, tc.in); !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.say) {
				t.Fatalf("err = %v, want %v with %q", err, tc.want, tc.say)
			}
			if n := countOpenWork(t, o); n != 0 || len(o.choices.reserved) != 0 {
				t.Fatalf("%d tasks, reserved %v", n, o.choices.reserved)
			}
		})
	}
	usage.set(claudeUsage("default", sessionAt(100)), claudeUsage(work, sessionAt(100)))
	expireUsageCache(o)
	var none *ChoiceError
	if _, err := o.CreateTaskAs(t.Context(), Human, chooseInput(project, model.DifficultyNormal)); !errors.As(err, &none) ||
		none.Reason != ChoiceNoHeadroom || none.ResetsAt == nil || len(none.Subscriptions) != 2 {
		t.Fatalf("everything used up: %v", err)
	}
	if n := countOpenWork(t, o); n != 0 {
		t.Fatalf("%d tasks", n)
	}
}

// The person behind an agent: their order and blocks count for what it
// creates, and what the agent says about models does not.
func TestChoiceForAnAgent(t *testing.T) {
	o, project, work, usage := choiceTest(t)
	usage.set(claudeUsage("default", sessionAt(10)), claudeUsage(work, sessionAt(30)))
	owner, err := o.CreateTask(t.Context(), CreateTaskInput{Prompt: "lead", ProjectID: project.ID, RepoPath: project.Path})
	if err != nil {
		t.Fatal(err)
	}
	c := Caller{TaskID: owner.ID, Agent: true}
	who, err := o.preferenceOwner(t.Context(), o.creatorOwner(t.Context(), c))
	if err != nil {
		t.Fatal(err)
	}
	setPreferences(t, o, who, model.PreferenceEverywhere, "", model.ModelPreferences{
		Plans:         []model.UsagePlan{{Kind: "claude", Account: work}},
		BlockedModels: []string{"claude-opus-5-6"},
	})
	view, err := o.CreateTaskAs(t.Context(), c, chooseInput(project, model.DifficultyHard))
	if err != nil {
		t.Fatal(err)
	}
	if view.AgentAccount != work || view.AgentModel != "claude-opus-5-5" || view.CreatedByTaskID != owner.ID {
		t.Fatalf("chose %s %s, created by %q", view.AgentAccount, view.AgentModel, view.CreatedByTaskID)
	}
	in := chooseInput(project, model.DifficultyHard)
	in.Choose.Named.Model = "claude-opus-5-6"
	var refused *PreferenceError
	if _, err := o.CreateTaskAs(t.Context(), c, in); !errors.As(err, &refused) {
		t.Fatalf("a blocked model the person named: %v", err)
	}
}

// An agent nobody is signed in to is not chosen while its usage is unknown.
func TestChoiceSkipsSignedOutAgents(t *testing.T) {
	o, project, work, usage := choiceTest(t)
	usage.set(claudeUsage(work, sessionAt(95)))
	view, err := o.CreateTaskAs(t.Context(), Human, chooseInput(project, model.DifficultyHard))
	if err != nil || view.AgentAccount != work || view.Choice.Headroom != model.HeadroomTight {
		t.Fatalf("view = %+v, %v", view, err)
	}
}

// On a runner only what is installed there counts, with that machine's usage.
func TestChoiceOnARunner(t *testing.T) {
	o, project, work, usage := choiceTest(t)
	setFakeAgentsOnPath(t, "claude", "codex", "opencode", "agy")
	usage.set(claudeUsage("default", sessionAt(0)), claudeUsage(work, sessionAt(0)), codexUsage(sessionAt(0)))
	home := t.TempDir()
	repo := home + "/repo"
	r := mustRunner(t, o.st, "box", 2)
	api := &fakeRunnerAPI{folders: map[string]bool{repo: true}}
	connectFakeRunnerAPI(t, o, r.ID, home, api)
	setRunnerClaudeUsage(t, o, r.ID, claudeUsage("default", sessionAt(100)), claudeUsage(work, sessionAt(60)))
	in := chooseInput(project, model.DifficultyHard)
	in.RunnerID, in.RepoPath = &r.ID, repo
	in.Choose.Named.Model = "claude-opus"
	view, err := o.CreateTaskAs(t.Context(), Human, in)
	if err != nil {
		t.Fatal(err)
	}
	if view.RunnerID != r.ID || view.AgentAccount != work || view.Choice.Limit == nil || view.Choice.Limit.PercentLeft != 40 {
		t.Fatalf("view = %+v, choice %+v", view, view.Choice)
	}
	// Installed on this server, not on the runner.
	in.Choose.Named = ChoiceNamed{Subscription: &model.UsagePlan{Kind: "agy"}}
	if _, err := o.CreateTaskAs(t.Context(), Human, in); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an agent the runner does not have: %v", err)
	}
}

// Only a single new task takes choose.
func TestChooseIsForSingleTasks(t *testing.T) {
	o, project, _, _ := choiceTest(t)
	if _, err := o.prepareTask(t.Context(), chooseInput(project, model.DifficultySmall)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}
