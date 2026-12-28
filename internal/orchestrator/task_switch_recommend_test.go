package orchestrator

import (
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
)

func TestGoOnAfterALimit(t *testing.T) {
	opus := model.Task{AgentKind: "claude", AgentModel: "claude-opus-5-6", AgentEffort: "high"}
	const none = ""
	for _, tc := range []struct {
		name    string
		task    model.Task
		stopped model.UsagePlan
		set     func(c choiceCase)
		want    string // kind, account and model
		effort  string
		state   string
		reason  string // of the ChoiceError when nothing is wanted
	}{
		{name: "another account of the same agent, model and effort", task: opus, stopped: planClaude,
			set:  func(c choiceCase) { c.usage(planClaude, session(100)) },
			want: "claude acc_work claude-opus-5-6", effort: "high", state: model.HeadroomRoom},
		{name: "a family goes on as its newest version", task: model.Task{AgentKind: "claude", AgentModel: "claude-opus"}, stopped: planClaude,
			set:  func(c choiceCase) { c.usage(planClaude, session(100)) },
			want: "claude acc_work claude-opus-5-6", state: model.HeadroomRoom},
		{name: "another agent when the other account is full", task: opus, stopped: planClaude,
			set: func(c choiceCase) {
				c.usage(planClaude, session(100))
				c.usage(planWork, weekly(100))
				c.only(planClaude, planWork, planCodex)
			},
			want: "codex  gpt-6.2-sol", effort: "high", state: model.HeadroomRoom},
		{name: "another agent with room before an account that is nearly full", task: opus, stopped: planClaude,
			set: func(c choiceCase) {
				c.usage(planClaude, session(100))
				c.usage(planWork, session(90))
				c.only(planClaude, planWork, planCodex)
			},
			want: "codex  gpt-6.2-sol", effort: "high", state: model.HeadroomRoom},
		{name: "never a blocked subscription", task: opus, stopped: planClaude,
			set: func(c choiceCase) {
				c.usage(planClaude, session(100))
				c.block(PreferenceBlock{Kind: BlockSubscription, Plan: &planWork})
				c.block(PreferenceBlock{Kind: BlockSubscription, Plan: &planCodex})
			},
			want: "agy  gemini-4-neon", effort: "high", state: model.HeadroomRoom},
		{name: "the stopped plan is not suggested when its reading lags", task: opus, stopped: planClaude,
			set: func(c choiceCase) { c.only(planClaude) }, want: none, reason: ChoiceNothingSuits},
		{name: "another model on the plan when the limit is of one model", task: opus, stopped: planClaude,
			set: func(c choiceCase) {
				c.only(planClaude)
				c.usage(planClaude, session(10), limits.Window{Key: "weekly-opus", Label: "Weekly · Opus", Percent: 100, ResetsAt: choiceIn(1e9)})
			},
			want: "claude  claude-sonnet-5-6", effort: "xhigh", state: model.HeadroomRoom},
		{name: "nothing has room", task: opus, stopped: planClaude,
			set: func(c choiceCase) {
				for _, p := range []model.UsagePlan{planClaude, planWork, planCodex, planOpenCode} {
					c.usage(p, session(100))
				}
				c.usage(planAgy, limits.Window{Key: "gemini-weekly", Label: "Gemini · Weekly", Percent: 100, ResetsAt: choiceIn(1e9)})
			},
			want: none, reason: ChoiceNoHeadroom},
		{name: "API-key billing only where the project allows it", task: opus, stopped: planClaude,
			set: func(c choiceCase) {
				c.only(planClaude, planWork)
				c.edit(planWork, func(p *choicePlan) { p.Billing = model.BillingAPIKey })
			},
			want: none, reason: ChoiceNothingSuits},
		{name: "API-key billing is named", task: opus, stopped: planClaude,
			set: func(c choiceCase) {
				c.only(planClaude, planWork)
				c.APIKeys = true
				c.edit(planWork, func(p *choicePlan) { p.Billing = model.BillingAPIKey })
			},
			want: "claude acc_work claude-opus-5-6", effort: "high", state: model.HeadroomAPIKey},
		{name: "Codex goes on with Claude", task: model.Task{AgentKind: "codex", AgentModel: "gpt-6.2-sol", AgentEffort: "medium"}, stopped: planCodex,
			set:  func(c choiceCase) { c.usage(planCodex, session(100)); c.only(planCodex, planClaude) },
			want: "claude  claude-sonnet-5-6", effort: "medium", state: model.HeadroomRoom},
		{name: "OpenCode goes on with Codex", task: model.Task{AgentKind: "opencode", AgentModel: "opencode-go/glm-5.4", AgentEffort: "high"}, stopped: planOpenCode,
			set:  func(c choiceCase) { c.usage(planOpenCode, session(100)); c.only(planOpenCode, planCodex) },
			want: "codex  gpt-6.2-sol", effort: "medium", state: model.HeadroomRoom},
		{name: "Antigravity goes on with Claude", task: model.Task{AgentKind: "agy", AgentModel: "gemini-4-neon", AgentEffort: "high"}, stopped: planAgy,
			set: func(c choiceCase) {
				c.usage(planAgy, limits.Window{Key: "gemini-weekly", Label: "Gemini · Weekly", Percent: 100, ResetsAt: choiceIn(1e9)})
				c.only(planAgy, planClaude)
			},
			want: "claude  claude-opus-5-6", effort: "high", state: model.HeadroomRoom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newChoiceCase(t, "")
			c.Request.Difficulty = switchDifficulty(&Orchestrator{modelCatalog: c.Preferences.catalog}, tc.task)
			tc.set(c)
			got, err := c.goOnWith(tc.task, tc.stopped)
			if tc.want == none {
				var ce *ChoiceError
				if got != nil || !errors.As(err, &ce) || ce.Reason != tc.reason {
					t.Fatalf("got %+v, %v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if have := got.Kind + " " + got.Account + " " + got.Model; have != tc.want || got.effort != tc.effort || got.room.state != tc.state {
				t.Errorf("goes on with %s %q %s", have, got.effort, got.room.state)
			}
		})
	}
}

func TestSwitchDifficulty(t *testing.T) {
	o := &Orchestrator{}
	for _, tc := range []struct{ mdl, effort, want string }{
		{"claude-haiku-4-5", "", model.DifficultySmall}, {"claude-opus-4-5", "high", model.DifficultyHard},
		{"claude-opus-4-5", "xhigh", model.DifficultyVeryHard}, {"claude-sonnet-4-5", "", model.DifficultyNormal},
		{"gemini-4-neon", "", model.DifficultyHard}, {"", "", model.DifficultyNormal}, {"who-knows", "max", model.DifficultyNormal},
	} {
		if got := switchDifficulty(o, model.Task{AgentModel: tc.mdl, AgentEffort: tc.effort}); got != tc.want {
			t.Errorf("%s %s is %s", tc.mdl, tc.effort, got)
		}
	}
	said := model.Task{AgentModel: "claude-opus-4-5", Choice: &model.TaskChoice{Difficulty: model.DifficultySmall}}
	if got := switchDifficulty(o, said); got != model.DifficultySmall {
		t.Errorf("a difficulty that was said is %s", got)
	}
}
