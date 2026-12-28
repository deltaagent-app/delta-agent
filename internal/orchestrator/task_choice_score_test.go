package orchestrator

import (
	"errors"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
)

var choiceNow = time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)

func choiceIn(d time.Duration) *time.Time {
	at := choiceNow.Add(d)
	return &at
}

// Limits as the providers report them.
func session(percent float64) limits.Window {
	return limits.Window{Key: "session", Label: "5-hour", Percent: percent, ResetsAt: choiceIn(3 * time.Hour)}
}

func weekly(percent float64) limits.Window {
	return limits.Window{Key: "weekly", Label: "Weekly", Percent: percent, ResetsAt: choiceIn(72 * time.Hour)}
}

// choiceCase is a snapshot under construction: every subscription has room
// until a test says otherwise.
type choiceCase struct{ *choiceSnapshot }

func newChoiceCase(t *testing.T, difficulty string) choiceCase {
	t.Helper()
	catalog := claudeCatalog(t, "fable 5.2", "opus 5.6", "opus 5.5", "sonnet 5.6", "haiku 5.5")
	s := &choiceSnapshot{
		Now: choiceNow, Request: ChoiceRequest{Difficulty: difficulty, Reason: "because"},
		Plans: map[planAt]choicePlan{},
		Preferences: &EffectivePreferences{
			allowedKind: func(string) bool { return true }, catalog: catalog,
			accountNames: map[string]string{DefaultClaudeAccountID: "Personal", "acc_work": "Work"},
		},
	}
	add := func(kind, account, id, label, line, version string, efforts ...string) {
		s.Options = append(s.Options, choiceOption{
			AgentCandidate: AgentCandidate{Kind: kind, Account: account, Model: id},
			Label:          label, Key: catalog.Read(id).ID, Line: line, Version: version, Efforts: efforts,
		})
	}
	for _, account := range []string{"", "acc_work"} {
		for _, m := range catalog.Claude() {
			add("claude", account, m.ID, m.Label, m.Family, m.Version, claudeEfforts...)
		}
	}
	for _, line := range []string{"astra", "sol", "terra", "luna"} {
		add("codex", "", "gpt-6.2-"+line, "GPT-6.2 "+line, "gpt-"+line, "6.2", "low", "medium", "high", "xhigh")
	}
	add("opencode", "", "opencode-go/glm-5.4", "GLM 5.4", "glm", "5.4", "low", "high", "max")
	add("opencode", "", "opencode-go/glm-5.4-flash", "GLM 5.4 Flash", "glm-flash", "5.4")
	add("agy", "", "gemini-4-neon", "Gemini 4 Neon", "gemini-neon", "4", "low", "medium", "high")
	add("agy", "", "gemini-helium", "Gemini Helium", "gemini-helium", "", "low", "medium", "high")
	c := choiceCase{s}
	for _, plan := range []model.UsagePlan{planClaude, {Kind: "claude", Account: "acc_work"}, planCodex, planOpenCode} {
		c.usage(plan, session(10), weekly(10))
	}
	c.usage(planAgy, limits.Window{Key: "gemini-weekly", Label: "Gemini · Weekly", Percent: 10, ResetsAt: choiceIn(72 * time.Hour)},
		limits.Window{Key: "3p-weekly", Label: "Claude and GPT · Weekly", Percent: 10, ResetsAt: choiceIn(72 * time.Hour)})
	return c
}

var planAgy = model.UsagePlan{Kind: "agy"}
var planWork = model.UsagePlan{Kind: "claude", Account: "acc_work"}

func (c choiceCase) edit(plan model.UsagePlan, edit func(*choicePlan)) {
	p := c.Plans[planAt{Plan: plan}]
	p.Label = plan.Kind + plan.Account
	edit(&p)
	c.Plans[planAt{Plan: plan}] = p
}

func (c choiceCase) usage(plan model.UsagePlan, windows ...limits.Window) {
	c.edit(plan, func(p *choicePlan) {
		p.Known = true
		p.Usage = limits.Provider{Kind: plan.Kind, Account: plan.Account, Status: limits.StatusOK, Windows: windows}
	})
}

func (c choiceCase) open(plan model.UsagePlan, mdl string, n int) {
	c.edit(plan, func(p *choicePlan) {
		for range n {
			p.Open = append(p.Open, model.Task{AgentKind: plan.Kind, AgentModel: mdl})
		}
	})
}

// only keeps the options of these subscriptions.
func (c choiceCase) only(plans ...model.UsagePlan) {
	c.Options = filterOptions(c.Options, func(o choiceOption) bool { return slices.Contains(plans, o.plan()) })
}

func (c choiceCase) block(b PreferenceBlock) {
	b.Scope = model.PreferenceEverywhere
	c.Preferences.Blocks = append(c.Preferences.Blocks, b)
}

func TestChooseModel(t *testing.T) {
	const small, normal, hard, veryHard = model.DifficultySmall, model.DifficultyNormal, model.DifficultyHard, model.DifficultyVeryHard
	for _, tc := range []struct {
		name       string
		difficulty string
		set        func(c choiceCase)
		// want is account/model@effort headroom.
		want string
	}{
		// Each difficulty, on each platform alone.
		{"small on Claude", small, func(c choiceCase) { c.only(planClaude) }, "claude/claude-haiku-5-5@medium room"},
		{"normal on Claude", normal, func(c choiceCase) { c.only(planClaude) }, "claude/claude-sonnet-5-6@medium room"},
		{"hard on Claude", hard, func(c choiceCase) { c.only(planClaude) }, "claude/claude-opus-5-6@high room"},
		{"very hard on Claude", veryHard, func(c choiceCase) { c.only(planClaude) }, "claude/claude-fable-5-2@high room"},
		{"small on ChatGPT", small, func(c choiceCase) { c.only(planCodex) }, "codex/gpt-6.2-luna@medium room"},
		{"normal on ChatGPT", normal, func(c choiceCase) { c.only(planCodex) }, "codex/gpt-6.2-sol@medium room"},
		{"hard on ChatGPT", hard, func(c choiceCase) { c.only(planCodex) }, "codex/gpt-6.2-sol@high room"},
		{"very hard on ChatGPT", veryHard, func(c choiceCase) { c.only(planCodex) }, "codex/gpt-6.2-astra@high room"},
		{"small on OpenCode Go, on a model without efforts", small, func(c choiceCase) { c.only(planOpenCode) },
			"opencode/opencode-go/glm-5.4-flash@ room"},
		{"normal on OpenCode Go", normal, func(c choiceCase) { c.only(planOpenCode) }, "opencode/opencode-go/glm-5.4@high room"},
		{"hard on OpenCode Go", hard, func(c choiceCase) { c.only(planOpenCode) }, "opencode/opencode-go/glm-5.4@max room"},
		{"normal on Antigravity", normal, func(c choiceCase) { c.only(planAgy) }, "agy/gemini-helium@medium room"},
		{"hard on Antigravity", hard, func(c choiceCase) { c.only(planAgy) }, "agy/gemini-4-neon@high room"},
		{"an effort the version does not take is lowered", veryHard, func(c choiceCase) { c.only(planAgy) },
			"agy/gemini-4-neon@high room"},

		// A costlier model only when no suited one may run at all.
		{"small work does not go to Sonnet because Haiku's plan is tight", small, func(c choiceCase) {
			c.only(planClaude)
			c.usage(planClaude, session(95))
		}, "claude/claude-haiku-5-5@medium tight"},
		{"small work goes to Sonnet at low when Haiku is blocked", small, func(c choiceCase) {
			c.only(planClaude)
			c.block(PreferenceBlock{Kind: BlockFamily, Family: "claude-haiku"})
		}, "claude/claude-sonnet-5-6@low room"},

		// The person's orders.
		{"the family order", hard, func(c choiceCase) { c.Preferences.Families = []string{"glm", "claude-opus"} },
			"opencode/opencode-go/glm-5.4@max room"},
		{"a preferred family that does not suit changes nothing", small, func(c choiceCase) {
			c.only(planClaude)
			c.Preferences.Families = []string{"claude-opus"}
		}, "claude/claude-haiku-5-5@medium room"},
		{"the subscription order", hard, func(c choiceCase) { c.Preferences.Plans = []model.UsagePlan{planCodex, planClaude} },
			"codex/gpt-6.2-sol@high room"},
		{"families before subscriptions", hard, func(c choiceCase) {
			c.Preferences.Plans = []model.UsagePlan{planCodex, planWork}
			c.Preferences.Families = []string{"claude-opus"}
		}, "claude:acc_work/claude-opus-5-6@high room"},
		{"a preferred subscription near its limit loses from one with room", hard, func(c choiceCase) {
			c.Preferences.Plans = []model.UsagePlan{planCodex, planClaude}
			c.usage(planCodex, session(10), weekly(85))
		}, "claude/claude-opus-5-6@high room"},
		{"a preferred family near its limit too", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.Preferences.Families = []string{"claude-opus"}
			c.usage(planClaude, session(80))
		}, "codex/gpt-6.2-sol@high room"},

		// Headroom.
		{"the most room decides without an order", hard, func(c choiceCase) {
			c.usage(planClaude, session(60), weekly(10))
			c.usage(planCodex, session(30), weekly(30))
			c.usage(planWork, session(10), weekly(55))
			c.usage(planAgy, weekly(70))
		}, "codex/gpt-6.2-sol@high room"},
		{"a used-up subscription", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.usage(planClaude, session(100))
			c.usage(planCodex, session(90))
		}, "codex/gpt-6.2-sol@high tight"},
		{"a limit whose reset has passed is empty again", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.usage(planClaude, limits.Window{Key: "session", Percent: 100, ResetsAt: choiceIn(-time.Minute)})
			c.usage(planCodex, session(50))
		}, "claude/claude-opus-5-6@high room"},
		{"a limit that resets soon weighs less", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.usage(planClaude, limits.Window{Key: "session", Percent: 90, ResetsAt: choiceIn(6 * time.Minute)})
			c.usage(planCodex, session(50))
		}, "claude/claude-opus-5-6@high room"},
		{"and as much as ever when it does not", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.usage(planClaude, limits.Window{Key: "session", Percent: 90, ResetsAt: choiceIn(2 * time.Hour)})
			c.usage(planCodex, session(50))
		}, "codex/gpt-6.2-sol@high room"},
		{"open tasks use room", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.usage(planClaude, session(10))
			c.usage(planCodex, session(40))
			c.open(planClaude, "claude-sonnet-5-6", 5)
		}, "codex/gpt-6.2-sol@high room"},
		{"open tasks alone never use a subscription up", hard, func(c choiceCase) {
			c.only(planClaude)
			c.usage(planClaude, session(0))
			c.open(planClaude, "", 14)
		}, "claude/claude-opus-5-6@high crowded"},

		// Limits per group of models.
		{"Antigravity's Gemini limit does not count for Claude there", hard, func(c choiceCase) {
			c.Options = []choiceOption{
				{AgentCandidate: AgentCandidate{Kind: "agy", Model: "gemini-4-neon"}, Line: "gemini-neon", Efforts: agyEfforts},
				{AgentCandidate: AgentCandidate{Kind: "agy", Model: "claude-opus-5-6"}, Line: "claude-opus", Version: "5.6", Efforts: agyEfforts},
			}
			c.usage(planAgy, limits.Window{Key: "gemini-weekly", Percent: 100, ResetsAt: choiceIn(time.Hour)},
				limits.Window{Key: "3p-weekly", Percent: 20, ResetsAt: choiceIn(time.Hour)})
		}, "agy/claude-opus-5-6@high room"},
		{"a weekly limit of Opus's own makes Sonnet the one with room", hard, func(c choiceCase) {
			c.only(planClaude)
			c.usage(planClaude, session(10), weekly(30),
				limits.Window{Key: "weekly-opus", Label: "Weekly · Opus", Percent: 92, ResetsAt: choiceIn(72 * time.Hour)})
		}, "claude/claude-sonnet-5-6@xhigh room"},
		{"also when Opus's is used up", hard, func(c choiceCase) {
			c.only(planClaude)
			c.usage(planClaude, session(10), weekly(30),
				limits.Window{Key: "weekly-opus", Label: "Weekly · Opus", Percent: 100, ResetsAt: choiceIn(72 * time.Hour)})
		}, "claude/claude-sonnet-5-6@xhigh room"},
		{"and work on Sonnet does not use Opus's", hard, func(c choiceCase) {
			c.only(planClaude)
			c.usage(planClaude, limits.Window{Key: "weekly-opus", Label: "Weekly · Opus", Percent: 75, ResetsAt: choiceIn(72 * time.Hour)})
			c.open(planClaude, "claude-sonnet-5-6", 9)
			c.block(PreferenceBlock{Kind: BlockFamily, Family: "claude-sonnet"})
		}, "claude/claude-opus-5-6@high room"},

		// Usage that is not known.
		{"unknown usage loses from a tight subscription", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.edit(planClaude, func(p *choicePlan) { p.Known = false })
			c.usage(planCodex, session(95))
		}, "codex/gpt-6.2-sol@high tight"},
		{"an old reading is not known, whatever it says", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.usage(planClaude, session(0))
			c.edit(planClaude, func(p *choicePlan) { p.Known = false })
			c.usage(planCodex, session(90))
		}, "codex/gpt-6.2-sol@high tight"},
		{"a reading without limits is not known either", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.usage(planClaude)
			c.usage(planCodex, session(90))
		}, "codex/gpt-6.2-sol@high tight"},
		{"unknown usage goes before a used-up subscription", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.edit(planClaude, func(p *choicePlan) { p.Known = false })
			c.usage(planCodex, session(100))
		}, "claude/claude-opus-5-6@high unknown"},

		// Blocks and the project's policy.
		{"a blocked subscription", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.block(PreferenceBlock{Kind: BlockSubscription, Plan: &planClaude})
			c.usage(planCodex, session(95))
		}, "codex/gpt-6.2-sol@high tight"},
		{"a blocked version leaves the one before it", hard, func(c choiceCase) {
			c.only(planClaude)
			c.block(PreferenceBlock{Kind: BlockModel, Model: "claude-opus-5-6"})
		}, "claude/claude-opus-5-5@high room"},
		{"a project that allows one agent", hard, func(c choiceCase) { c.Preferences.policy.AllowedAgentKinds = []string{"codex"} },
			"codex/gpt-6.2-sol@high room"},
		{"a project that allows one Claude account", hard, func(c choiceCase) {
			c.only(planClaude, planWork)
			c.Preferences.policy.AllowedClaudeAccounts = []string{"acc_work"}
			c.usage(planWork, session(95))
		}, "claude:acc_work/claude-opus-5-6@high tight"},
		{"an agent that is not signed in", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.edit(planClaude, func(p *choicePlan) { p.Known, p.SignedOut = false, true })
			c.usage(planCodex, session(95))
		}, "codex/gpt-6.2-sol@high tight"},

		// Work that costs money.
		{"extra usage where the project allows it", hard, func(c choiceCase) {
			c.only(planClaude)
			c.usage(planClaude, session(100))
			c.edit(planClaude, func(p *choicePlan) { p.ExtraUsage = true })
		}, "claude/claude-opus-5-6@high extra_usage"},
		{"extra usage comes after a subscription of unknown usage", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.usage(planClaude, session(100))
			c.edit(planClaude, func(p *choicePlan) { p.ExtraUsage = true })
			c.edit(planCodex, func(p *choicePlan) { p.Known = false })
		}, "codex/gpt-6.2-sol@high unknown"},
		{"an API key where the project allows it, after a tight subscription", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.APIKeys = true
			c.edit(planClaude, func(p *choicePlan) { p.Billing = model.BillingAPIKey })
			c.usage(planCodex, session(95))
		}, "codex/gpt-6.2-sol@high tight"},
		{"an API key when the subscription is used up", hard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.APIKeys = true
			c.edit(planClaude, func(p *choicePlan) { p.Billing = model.BillingAPIKey })
			c.usage(planCodex, session(100))
		}, "claude/claude-opus-5-6@high api_key"},

		// What the person named.
		{"a named subscription, also near its limit", hard, func(c choiceCase) {
			c.Request.Named.Subscription = &planCodex
			c.usage(planCodex, session(97))
		}, "codex/gpt-6.2-sol@high tight"},
		{"a named subscription that is used up: the queue holds the task", hard, func(c choiceCase) {
			c.Request.Named.Subscription = &planCodex
			c.usage(planCodex, session(100))
		}, "codex/gpt-6.2-sol@high full"},
		{"a named subscription billed by API key", hard, func(c choiceCase) {
			c.Request.Named.Subscription = &planCodex
			c.edit(planCodex, func(p *choicePlan) { p.Billing = model.BillingAPIKey })
		}, "codex/gpt-6.2-sol@high api_key"},
		{"a named family, whatever the difficulty", small, func(c choiceCase) { c.Request.Named.Model = "claude-opus" },
			"claude/claude-opus-5-6@low room"},
		{"a named version, on the subscription with the most room", hard, func(c choiceCase) {
			c.Request.Named.Model = "Opus 5.5"
			c.usage(planClaude, session(60))
		}, "claude:acc_work/claude-opus-5-5@high room"},
		{"a named id with a context suffix", hard, func(c choiceCase) {
			c.only(planClaude)
			c.Request.Named.Model = "claude-opus-5-6[1m]"
		}, "claude/claude-opus-5-6[1m]@high room"},
		{"a named alias", normal, func(c choiceCase) { c.Request.Named.Model = "haiku" }, "claude/claude-haiku-5-5@medium room"},
		{"a named effort", hard, func(c choiceCase) {
			c.only(planClaude)
			c.Request.Named.Effort = "max"
		}, "claude/claude-opus-5-6@max room"},
		{"a named effort leaves out the models that do not take it", normal, func(c choiceCase) {
			c.Request.Named.Effort = "max"
			c.only(planCodex, planOpenCode)
		}, "opencode/opencode-go/glm-5.4@max room"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newChoiceCase(t, tc.difficulty)
			tc.set(c)
			got, err := chooseModel(c.choiceSnapshot)
			if err != nil {
				t.Fatal(err)
			}
			kind := got.AgentKind
			if got.AgentAccount != "" {
				kind += ":" + got.AgentAccount
			}
			if s := kind + "/" + got.AgentModel + "@" + got.AgentEffort + " " + got.Headroom; s != tc.want {
				t.Fatalf("chose %s, want %s", s, tc.want)
			}
			if got.Difficulty != tc.difficulty || got.Reason != "because" || !got.ChosenAt.Equal(choiceNow) {
				t.Fatalf("choice = %+v", got)
			}
		})
	}
}

// The figures the choice shows are the provider's, of the tightest limit.
func TestChooseModelFigures(t *testing.T) {
	c := newChoiceCase(t, model.DifficultyHard)
	c.only(planClaude)
	c.usage(planClaude, session(5), weekly(38))
	c.open(planClaude, "claude-opus-5-6", 2)
	got, err := chooseModel(c.choiceSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if got.Limit == nil || got.Limit.Key != "weekly" || got.Limit.PercentLeft != 62 || !got.Limit.ResetsAt.Equal(*choiceIn(72 * time.Hour)) ||
		got.OpenTasks != 2 || got.ModelLabel != "Opus 5.6" || got.Subscription != planClaude || len(got.Named) != 0 {
		t.Fatalf("choice = %+v, limit %+v", got, got.Limit)
	}
	c.Request.Named = ChoiceNamed{Subscription: &planClaude, Model: "claude-sonnet", Effort: "low"}
	if got, err = chooseModel(c.choiceSnapshot); err != nil || !slices.Equal(got.Named, []string{"subscription", "model", "effort"}) {
		t.Fatalf("named = %+v, %v", got, err)
	}
}

func TestChooseModelNothingLeft(t *testing.T) {
	type want struct {
		reason string // of a ChoiceError
		resets *time.Time
		plans  []model.UsagePlan
		// refused is the reason of a PreferenceError, held of a spend limit.
		refused, held string
		invalid       bool
	}
	for _, tc := range []struct {
		name       string
		difficulty string
		set        func(c choiceCase)
		want       want
	}{
		{"every subscription used up: the first reset is the answer", model.DifficultyHard, func(c choiceCase) {
			c.only(planClaude, planCodex)
			c.usage(planClaude, limits.Window{Key: "weekly", Percent: 100, ResetsAt: choiceIn(5 * time.Hour)},
				limits.Window{Key: "session", Percent: 100, ResetsAt: choiceIn(time.Hour)})
			c.usage(planCodex, limits.Window{Key: "session", Percent: 100, ResetsAt: choiceIn(2 * time.Hour)})
		}, want{reason: ChoiceNoHeadroom, resets: choiceIn(2 * time.Hour), plans: []model.UsagePlan{planCodex, planClaude}}},
		{"a reset nobody reported", model.DifficultyHard, func(c choiceCase) {
			c.only(planCodex)
			c.usage(planCodex, limits.Window{Key: "session", Limited: true})
		}, want{reason: ChoiceNoHeadroom, plans: []model.UsagePlan{planCodex}}},
		{"nearly used up, and the rest is spoken for", model.DifficultyHard, func(c choiceCase) {
			c.only(planCodex)
			c.usage(planCodex, session(92))
			c.open(planCodex, "gpt-6.2-sol", 1)
		}, want{reason: ChoiceNoHeadroom, resets: choiceIn(3 * time.Hour), plans: []model.UsagePlan{planCodex}}},
		{"a used-up subscription is no reason for a costlier model", model.DifficultySmall, func(c choiceCase) {
			c.only(planClaude)
			c.usage(planClaude, session(100))
		}, want{reason: ChoiceNoHeadroom, resets: choiceIn(3 * time.Hour), plans: []model.UsagePlan{planClaude}}},
		{"a named model whose subscription is used up", model.DifficultyHard, func(c choiceCase) {
			c.Request.Named.Model = "gpt-sol"
			c.usage(planCodex, session(100))
		}, want{reason: ChoiceNoHeadroom, resets: choiceIn(3 * time.Hour), plans: []model.UsagePlan{planCodex}}},
		{"no agent offers a model that suits", model.DifficultyVeryHard, func(c choiceCase) {
			c.Options = filterOptions(c.Options, func(o choiceOption) bool { return o.Line == "claude-haiku" })
		}, want{reason: ChoiceNothingSuits}},
		{"an API key the project does not allow", model.DifficultyHard, func(c choiceCase) {
			c.only(planCodex)
			c.edit(planCodex, func(p *choicePlan) { p.Billing = model.BillingAPIKey })
		}, want{reason: ChoiceNothingSuits}},
		{"everything blocked", model.DifficultyHard, func(c choiceCase) {
			c.only(planCodex)
			c.block(PreferenceBlock{Kind: BlockSubscription, Plan: &planCodex})
		}, want{refused: RefusedSubscription}},
		{"a blocked subscription the person named", model.DifficultyHard, func(c choiceCase) {
			c.Request.Named.Subscription = &planCodex
			c.block(PreferenceBlock{Kind: BlockSubscription, Plan: &planCodex})
		}, want{refused: RefusedSubscription}},
		{"a blocked version the person named", model.DifficultyHard, func(c choiceCase) {
			c.Request.Named.Model = "claude-opus-5-6"
			c.block(PreferenceBlock{Kind: BlockModel, Model: "claude-opus-5-6"})
		}, want{refused: RefusedModel}},
		{"a blocked family the person named", model.DifficultyHard, func(c choiceCase) {
			c.Request.Named.Model = "claude-opus"
			c.block(PreferenceBlock{Kind: BlockFamily, Family: "claude-opus"})
		}, want{refused: RefusedFamily}},
		{"a project that allows no agent that is here", model.DifficultyHard, func(c choiceCase) {
			c.only(planCodex)
			c.Preferences.policy.AllowedAgentKinds = []string{"claude"}
		}, want{refused: RefusedProjectPolicy}},
		{"a spend limit", model.DifficultyHard, func(c choiceCase) {
			c.only(planCodex)
			for i := range c.Options {
				c.Options[i].Hold = &model.QueueHold{Reason: model.QueueHoldProjectBudgetReached}
			}
		}, want{held: model.QueueHoldProjectBudgetReached}},
		{"a named model nobody offers", model.DifficultyHard, func(c choiceCase) { c.Request.Named.Model = "claude-opus-9" },
			want{invalid: true}},
		{"a named subscription that is not here", model.DifficultyHard, func(c choiceCase) {
			c.only(planClaude)
			c.Request.Named.Subscription = &planCodex
		}, want{invalid: true}},
		{"a named effort the named model does not take", model.DifficultyHard, func(c choiceCase) {
			c.Request.Named = ChoiceNamed{Model: "gpt-sol", Effort: "max"}
		}, want{reason: ChoiceNothingSuits}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newChoiceCase(t, tc.difficulty)
			tc.set(c)
			got, err := chooseModel(c.choiceSnapshot)
			if err == nil {
				t.Fatalf("chose %+v", got)
			}
			var none *ChoiceError
			var refused *PreferenceError
			var held *ProjectCostError
			switch {
			case tc.want.invalid:
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("err = %v, want invalid", err)
				}
			case tc.want.refused != "":
				if !errors.As(err, &refused) || refused.Refusals[0].Reason != tc.want.refused {
					t.Fatalf("err = %v, want refused for %s", err, tc.want.refused)
				}
			case tc.want.held != "":
				if !errors.As(err, &held) || held.Hold.Reason != tc.want.held {
					t.Fatalf("err = %v, want held for %s", err, tc.want.held)
				}
			default:
				if !errors.As(err, &none) || none.Reason != tc.want.reason || !timesEqual(none.ResetsAt, tc.want.resets) {
					t.Fatalf("err = %#v (%v), want %s until %v", err, err, tc.want.reason, tc.want.resets)
				}
				var plans []model.UsagePlan
				for _, s := range none.Subscriptions {
					plans = append(plans, s.Subscription)
				}
				if !slices.Equal(plans, tc.want.plans) || !errors.Is(err, ErrConflict) {
					t.Fatalf("subscriptions = %v, want %v", plans, tc.want.plans)
				}
			}
		})
	}
}

// Every line of the table is one the catalogue, or modelLine, can name, and
// no line is in two rows of one level.
func TestDifficultyTable(t *testing.T) {
	for _, d := range model.Difficulties() {
		level, ok := difficultyFits[d]
		if !ok || len(level.fits) == 0 || effortOrder[level.effort] == 0 {
			t.Fatalf("%s: %+v", d, level)
		}
		seen := map[string]bool{}
		for _, row := range append(slices.Clone(level.fits), level.costlier...) {
			if effortOrder[row.effort] == 0 {
				t.Errorf("%s: unknown effort %q", d, row.effort)
			}
			for _, line := range row.lines {
				if seen[line] {
					t.Errorf("%s names %s twice", d, line)
				}
				seen[line] = true
			}
		}
	}
	if len(difficultyFits) != len(model.Difficulties()) {
		t.Fatalf("%d levels", len(difficultyFits))
	}
	for id, want := range map[string]string{
		"gemini-4-neon": "gemini-neon 4", "gemini-helium": "gemini-helium ", "google/gemini-4.1-carbon": "gemini-carbon 4.1",
		"gemini-3.8-flash-thinking": " ", "mistral-large": " ",
	} {
		if line, version := modelLine(AgentModelOption{ID: id}); line+" "+version != want {
			t.Errorf("modelLine(%s) = %q %q, want %q", id, line, version, want)
		}
	}
}

func TestTakenEffort(t *testing.T) {
	for _, tc := range []struct {
		wanted  string
		efforts []string
		want    string
	}{
		{"high", []string{"low", "high", "max"}, "high"},
		{"xhigh", []string{"low", "high", "max"}, "high"},
		{"medium", []string{"none", "high", "max"}, "high"},
		{"medium", []string{"none"}, ""},
		{"medium", nil, ""},
		{"max", []string{"thinking", "low"}, "low"},
	} {
		if got := takenEffort(tc.wanted, tc.efforts); got != tc.want {
			t.Errorf("takenEffort(%s, %v) = %q, want %q", tc.wanted, tc.efforts, got, tc.want)
		}
	}
}
