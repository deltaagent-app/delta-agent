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

	"deltaagent.app/delta-agent/internal/agentproposal"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
)

const codexChatCache = `{"models":[
	{"slug":"gpt-6.2-sol","display_name":"GPT-6.2 Sol","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"},{"effort":"max"},{"effort":"ultra"}]},
	{"slug":"gpt-6-sol","display_name":"GPT-6 Sol","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]},
	{"slug":"gpt-6.1-terra","display_name":"GPT-6.1 Terra","visibility":"list","supported_reasoning_levels":[{"effort":"medium"},{"effort":"persistent"}]}]}`

// withCodex installs a signed-in Codex on the machine o runs on, of which
// gpt-6.1-terra has no price.
func withCodex(t *testing.T, o *Orchestrator) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	signInCodex(t, time.Now().Add(24*time.Hour))
	writeTestFile(t, filepath.Join(codexHome(), "models_cache.json"), codexChatCache)
	codexOn(t, nil)
	o.prices = testCatalog(t, `{"openai":{"models":{
		"gpt-6.2-sol":{"id":"gpt-6.2-sol","cost":{"input":1,"output":2}},
		"gpt-6-sol":{"id":"gpt-6-sol","cost":{"input":1,"output":2}}}}}`)
	setConfig(o, func(c *config.Config) { c.Agents.Allowed = append(slices.Clone(c.Agents.Allowed), "codex") })
}

// codexOn is a machine the jail was verified on with Codex, or not (err).
func codexOn(t *testing.T, err error) {
	t.Helper()
	old := codexPlatform
	t.Cleanup(func() { codexPlatform = old })
	codexPlatform = func() error { return err }
}

func codexChoice(mdl, effort string) model.ChatChoice {
	return model.ChatChoice{Kind: "codex", Model: mdl, Effort: effort}
}

func TestCodexChatChoice(t *testing.T) {
	w := newChoiceWorld(t)
	withCodex(t, w.o)
	ctx := t.Context()
	id := testThread(t, w.o)
	w.expect(t, id, "nobody chose Codex", "Default//")
	for _, c := range []struct {
		choice model.ChatChoice
		want   string
	}{
		{codexChoice("", ""), "ChatGPT/gpt-6.2-sol/"},
		{codexChoice("gpt-sol,newest", "max"), "ChatGPT/gpt-6.2-sol/max"},
		{codexChoice("gpt-6-sol", "high"), "ChatGPT/gpt-6-sol/high"},
		{codexChoice("gpt-6.1-terra", "medium"), "ChatGPT/gpt-6.1-terra/medium"},
	} {
		w.choose(t, id, c.choice)
		if m := w.expect(t, id, "question", c.want); m.Run.Kind != "codex" || m.Run.Account != "" {
			t.Errorf("%+v ran on %+v", c.choice, m.Run)
		}
	}
	writeTestFile(t, filepath.Join(codexHome(), "config.toml"), "model = \"gpt-6-sol\"\nmodel_reasoning_effort = \"ultra\"\n")
	w.choose(t, id, codexChoice("", ""))
	w.expect(t, id, "Codex's own default", "ChatGPT/gpt-6-sol/")

	for name, c := range map[string]struct {
		choice model.ChatChoice
		code   string
	}{
		"a model it does not list":      {codexChoice("gpt-5.6-luna", ""), model.AgentSkipModelGone},
		"a family it does not list":     {codexChoice("gpt-luna,newest", ""), model.AgentSkipModelGone},
		"an effort the model lacks":     {codexChoice("gpt-6-sol", "max"), model.AgentSkipModelGone},
		"an effort that is not one":     {codexChoice("gpt-6.1-terra", "persistent"), ""},
		"an effort that means another":  {codexChoice("gpt-6.2-sol", "ultra"), ""},
		"an account, which it has none": {model.ChatChoice{Kind: "codex", Account: w.work.ID}, ""},
	} {
		_, err := w.o.UpdateThread(ctx, chatOwner, id, ThreadPatch{Choice: &c.choice})
		if err == nil || c.code != "" && choiceCode(err) != c.code || c.code == "" && !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// What the person blocks holds for Codex as for Claude.
	setPreferences(t, w.o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{BlockedModels: []string{"gpt-6.2-sol"}})
	w.choose(t, id, codexChoice("gpt-sol,newest", ""))
	w.expect(t, id, "passes over a blocked version", "ChatGPT/gpt-6-sol/")
	w.choose(t, id, codexChoice("", ""))
	setPreferences(t, w.o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{BlockedFamilies: []string{"gpt-sol"}})
	w.refuse(t, id, model.AgentSkipModelBlocked, "")
	setPreferences(t, w.o, chatOwner, model.PreferenceEverywhere, "", model.ModelPreferences{BlockedPlans: []model.UsagePlan{{Kind: "codex"}}})
	w.refuse(t, id, model.AgentSkipBlocked, "")
}

// What takes Codex away after it was chosen is said. Claude never answers
// instead.
func TestCodexChatUnavailable(t *testing.T) {
	w := newChoiceWorld(t)
	withCodex(t, w.o)
	id := testThread(t, w.o)
	w.choose(t, id, codexChoice("", ""))
	listed := func() *ChatAccount {
		t.Helper()
		got, err := w.o.ChatChoices(t.Context(), chatOwner, "", id)
		if err != nil {
			t.Fatal(err)
		}
		for i := range got.Accounts {
			if got.Accounts[i].Kind == "codex" {
				return &got.Accounts[i]
			}
		}
		return nil
	}
	if a := listed(); a == nil || a.Unavailable != "" || !a.SignedIn || len(a.Models) != 3 {
		t.Fatalf("%+v", a)
	}

	codexOn(t, errors.New("another platform"))
	w.refuse(t, id, model.AgentSkipCodexUnavailable, "only verified on Linux")
	if a := listed(); a == nil || a.Unavailable != "platform" || a.SignedIn || len(a.Models)+len(a.Families) != 0 {
		t.Errorf("on another platform: %+v", a)
	}
	codexOn(t, nil)

	cache := filepath.Join(codexHome(), "models_cache.json")
	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	w.refuse(t, id, model.AgentSkipCodexUnavailable, "Use Codex once")
	writeTestFile(t, cache, codexChatCache)

	path := os.Getenv("PATH")
	_, rest, _ := strings.Cut(path, string(os.PathListSeparator))
	if _, err := lookAgentBinary("codex"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	w.refuse(t, id, model.AgentSkipCodexUnavailable, "not installed")
	if a := listed(); a != nil {
		t.Errorf("not installed: %+v", a)
	}
	t.Setenv("PATH", rest)

	setConfig(w.o, func(c *config.Config) { c.Agents.Allowed = []string{"claude"} })
	w.refuse(t, id, model.AgentSkipCodexUnavailable, "turned off")
	if a := listed(); a != nil {
		t.Errorf("turned off: %+v", a)
	}
	w.choose(t, id, model.ChatChoice{})
	w.expect(t, id, "Claude is a choice away", "Default//")
}

func TestCodexChatChoicesList(t *testing.T) {
	w := newChoiceWorld(t)
	withCodex(t, w.o)
	resets := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	full := claudeUsage("", fullWindow(resets))
	full.Kind = limits.KindCodex
	usage := &fakeUsage{}
	usage.set(full)
	w.o.SetUsageSource(usage)
	id := testThread(t, w.o)
	w.choose(t, id, codexChoice("gpt-sol,newest", "high"))
	got, err := w.o.ChatChoices(t.Context(), chatOwner, "", id)
	if err != nil {
		t.Fatal(err)
	}
	a := got.Accounts[len(got.Accounts)-1]
	if a.Kind != "codex" || a.Account != "" || a.Label != "ChatGPT" || !a.SignedIn || a.PerTurn || !a.Full || a.ResetsAt == nil || !a.ResetsAt.Equal(resets) {
		t.Errorf("%+v", a)
	}
	var efforts []string
	for _, m := range a.Models {
		efforts = append(efforts, m.ID+" "+strings.Join(m.Efforts, ","))
	}
	if want := []string{"gpt-6.2-sol low,high,max", "gpt-6-sol low,high", "gpt-6.1-terra medium"}; !slices.Equal(efforts, want) {
		t.Errorf("efforts %q, want %q", efforts, want)
	}
	if !slices.Equal(a.Efforts, []string{"low", "high", "max"}) || a.Families[0].Choice != "gpt-sol,newest" || a.Families[0].Version != "6.2" || !slices.Equal(a.Families[0].Efforts, a.Efforts) {
		t.Errorf("%+v", a)
	}
	for _, c := range got.Accounts[:len(got.Accounts)-1] {
		if c.Kind != "claude" || c.Full || !slices.Equal(c.Efforts, claudeEfforts) {
			t.Errorf("%+v", c)
		}
	}
	if ranOn(got.Thread.Run) != "ChatGPT/gpt-6.2-sol/high" || got.Thread.PerTurn || ranOn(got.Automatic.Run) != "Default//" {
		t.Errorf("thread %+v, automatic %+v", got.Thread, got.Automatic)
	}
}

func TestCodexChatSpend(t *testing.T) {
	w := costingWorld(t)
	withCodex(t, w.o)
	id := testThread(t, w.o)
	w.choose(t, id, codexChoice("gpt-6-sol", ""))
	bill := func(billing string) {
		t.Helper()
		if _, err := w.o.SetAgentBilling(t.Context(), AgentBillingInput{Kind: "codex", Billing: billing}); err != nil {
			t.Fatal(err)
		}
	}

	// A plan nobody said how to bill counts, as for Claude.
	w.expect(t, id, "question", "ChatGPT/gpt-6-sol/")
	w.spent(t, 1, 0)
	w.limit(t, model.SpendPolicy{DailyLimitCents: wholeDollars(1)})
	asked := len(w.ran)
	m, err := w.ask(t, id, "over the limit")
	if err != nil || m.Failure != model.AgentSkipBudget || len(w.ran) != asked {
		t.Fatalf("over the limit: %v, %+v", err, m)
	}
	w.spent(t, 1, 0)

	// A model without a price would escape the limit: it is refused, not
	// offered, and refused again when a limit is set after it was chosen.
	unpriced := codexChoice("gpt-6.1-terra", "")
	if _, err := w.o.UpdateThread(t.Context(), chatOwner, id, ThreadPatch{Choice: &unpriced}); choiceCode(err) != model.AgentSkipModelUnpriced {
		t.Fatalf("chose a model without a price: %v", err)
	}
	offered := func() bool {
		t.Helper()
		got, err := w.o.ChatChoices(t.Context(), chatOwner, "", id)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(got.Accounts[len(got.Accounts)-1].Models, func(m ChatModel) bool { return m.ID == unpriced.Model })
	}
	if offered() {
		t.Error("offers a model no limit can count")
	}
	w.limit(t, model.SpendPolicy{})
	w.choose(t, id, unpriced)
	w.expect(t, id, "no limit", "ChatGPT/gpt-6.1-terra/")
	w.spent(t, 2, 0)
	w.limit(t, model.SpendPolicy{MonthlyLimitCents: wholeDollars(100)})
	w.refuse(t, id, model.AgentSkipModelUnpriced, "price")
	run := newCodexRun(unpriced.Model, "")
	if err := w.o.checkChatBudget(t.Context(), run, false); choiceCode(err) != model.AgentSkipModelUnpriced {
		t.Errorf("a limit set after the turn began: %v", err)
	}

	// A subscription costs nothing, whatever the model, and once the plan is
	// marked as one that holds for what ran before.
	bill(model.BillingSubscription)
	if !offered() {
		t.Error("a subscription hides a model")
	}
	w.expect(t, id, "on the plan", "ChatGPT/gpt-6.1-terra/")
	waitTurnSlots(t, w.o)
	if s, err := w.o.SpendStatus(t.Context()); err != nil || s.SpentTodayUSD != 0 {
		t.Fatalf("%+v, %v", s, err)
	}
}

// Work's rules for who may use Codex hold in chat.
func TestCodexChatFollowsWorkPolicy(t *testing.T) {
	w := newChoiceWorld(t)
	withCodex(t, w.o)
	ctx := t.Context()
	atlas := createTestProject(t, w.o, "Codex work", t.TempDir())
	all, limited := true, false
	if _, err := w.o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleAdmin, Password: "ada-password-1", AllProjects: &all}); err != nil {
		t.Fatal(err)
	}
	person := func(name string, grants ...model.ProjectGrant) string {
		t.Helper()
		u, err := w.o.CreateUser(ctx, CreateUserInput{Username: name, Role: userauth.RoleOperator, Password: name + "-password-1", AllProjects: &limited, Projects: grants})
		if err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	bob, fay := person("bob", model.ProjectGrant{ProjectID: atlas.ID, Role: userauth.RoleOperator}), person("fay")
	kinds := func(allowed ...string) {
		t.Helper()
		_, revision, err := w.o.st.ProjectCostPolicy(ctx, atlas.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.o.SetProjectCostPolicy(ctx, atlas.ID, revision, model.ProjectCostPolicy{AllowedAgentKinds: allowed}); err != nil {
			t.Fatal(err)
		}
	}
	choose := func(owner string) error {
		t.Helper()
		th, err := w.o.CreateThread(ctx, owner, "Mine")
		if err != nil {
			t.Fatal(err)
		}
		c := codexChoice("", "")
		_, err = w.o.UpdateThread(ctx, owner, th.ID, ThreadPatch{Choice: &c})
		return err
	}
	kinds("claude", "codex")
	if err := choose(bob); err != nil {
		t.Fatal(err)
	}
	kinds("claude")
	if err := choose(bob); choiceCode(err) != model.AgentSkipCodexNotAllowed {
		t.Errorf("a project without Codex: %v", err)
	}
	if err := choose(fay); choiceCode(err) != model.AgentSkipCodexNotAllowed {
		t.Errorf("no project: %v", err)
	}
	kinds("codex")
	if err := choose(bob); err != nil {
		t.Errorf("a project with only Codex: %v", err)
	}
}

// Somebody else's default does not send what a person writes to OpenAI.
func TestSharedCodexDefaultIsNoChoice(t *testing.T) {
	w := newShareWorld(t, model.AutonomyManage)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	noManagedSettings(t, w.o)
	w.o.modelCatalog = claudeCatalog(t, "opus 5.6", "sonnet 5.6")
	withCodex(t, w.o)
	def := codexChoice("", "")
	w.patch(t, ThreadAgentPatch{Choice: &def})
	cass := w.thread(t, w.cas)
	if pick := w.o.chatRunFor(t.Context(), w.cas, cass); choiceCode(pick.err) != model.AgentSkipCodexNotChosen {
		t.Fatalf("%+v", pick)
	}
	if _, err := w.o.UpdateThread(t.Context(), w.cas, cass, ThreadPatch{Choice: &def}); err != nil {
		t.Fatal(err)
	}
	if pick := w.o.chatRunFor(t.Context(), w.cas, cass); pick.err != nil || pick.run.kind() != "codex" {
		t.Fatalf("%+v", pick)
	}
}

func TestCodexSetupModels(t *testing.T) {
	w := newChoiceWorld(t)
	withCodex(t, w.o)
	ctx := context.Background()
	run := newCodexRun("gpt-6.2-sol", "")
	if got := w.o.setupModels(ctx, run); !slices.Equal(got, []string{"sol", "terra"}) {
		t.Errorf("suggests from %q", got)
	}
	for _, name := range []string{"sol", "gpt-sol", "gpt-6.2-sol", "gpt-sol,newest"} {
		p, ok := agentproposal.Parse(`{"summary":"s","agents":[{"name":"Reviewer","purpose":"p","instructions":"Review every change for mistakes before it ships.","model":{"family":"` + name + `","effort":"high"}}]}`)
		if !ok {
			t.Fatal("unreadable")
		}
		if c, dropped := w.o.setupChoice(ctx, chatOwner, run, p.Agents[0]); c != codexChoice("gpt-sol,newest", "high") || dropped != "" {
			t.Errorf("%s became %+v (%s)", name, c, dropped)
		}
	}
	was := model.ThreadAgentSetup{Agents: []model.ProposedAgent{{Name: "A", Choice: codexChoice("gpt-sol,newest", "high")}}}
	claude := newChatRun(defaultClaudeAccount(), "", "")
	if c, ok := keptChoice(was, agentproposal.Agent{Name: "a", Family: "sol"}, claude); !ok || c != was.Agents[0].Choice {
		t.Errorf("a change by Claude lost the person's choice: %+v", c)
	}
	if _, ok := keptChoice(was, agentproposal.Agent{Name: "a", Family: "opus"}, claude); ok {
		t.Error("kept a choice the change replaced")
	}
}
