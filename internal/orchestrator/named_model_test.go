package orchestrator

import (
	"errors"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// Every spelling people use ends at one version that is offered, or is refused
// with the names there are. None becomes another model.
func TestNamedModels(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(c choiceCase)
		// want is what the card gets, model what then runs; or all of refused is
		// in the error.
		want, model string
		refused     []string
	}{
		{name: "Opus", want: "Opus 5.6", model: "claude-opus-5-6"},
		{name: " claude  OPUS ", want: "Opus 5.6", model: "claude-opus-5-6"},
		{name: "claude-opus", want: "Opus 5.6", model: "claude-opus-5-6"},
		{name: "claude-opus,newest", want: "Opus 5.6", model: "claude-opus-5-6"},
		{name: "Opus (newest)", want: "Opus 5.6", model: "claude-opus-5-6"},
		{name: "the latest Claude Opus", want: "Opus 5.6", model: "claude-opus-5-6"},
		{name: "opus 5.6", want: "Opus 5.6", model: "claude-opus-5-6"},
		{name: "Claude Opus 5.5", want: "Opus 5.5", model: "claude-opus-5-5"},
		{name: "claude-opus-5-5", want: "Opus 5.5", model: "claude-opus-5-5"},
		{name: "Opus 5.6 [1m]", want: "claude-opus-5-6[1m]", model: "claude-opus-5-6[1m]"},
		{name: "GPT Sol", want: "GPT-6.2 Sol", model: "gpt-6.2-sol"},
		{name: "gpt 6.2 sol", want: "GPT-6.2 Sol", model: "gpt-6.2-sol"},
		{name: "GLM", want: "GLM 5.4", model: "opencode-go/glm-5.4"},
		{name: "glm 5.4 flash", want: "GLM 5.4 Flash", model: "opencode-go/glm-5.4-flash"},
		{name: "opencode-go/glm", want: "opencode-go/glm-5.4", model: "opencode-go/glm-5.4"},
		{name: "Gemini Neon", want: "Gemini 4 Neon", model: "gemini-4-neon"},

		{name: "Claude", refused: []string{`"Claude" can mean several models`, "Opus 5.6", "Sonnet 5.6", "Haiku 5.5"}},
		{name: "GPT 6.2", refused: []string{"several models", "GPT-6.2 Sol", "GPT-6.2 Luna"}},
		{name: "Opus 5", refused: []string{"several models", "Opus 5.6, Opus 5.5"}},
		{name: "opusplan", refused: []string{"several models", "Opus 5.6", "Sonnet 5.6"}},
		{name: "Sol", refused: []string{"no agent that can run here", "The closest is GPT-6.2 Sol"}},
		{name: "Opus 9", refused: []string{`"Opus 9"`, "Possible names: ", "Opus 5.6"}},
		{name: "Llama", refused: []string{`"Llama"`, "Possible names: ", "Opus 5.6", "GLM 5.4"}},
		{name: "???", refused: []string{"Possible names: "}},
		{name: "openrouter/glm", refused: []string{"several models", "GLM 5.4"}},

		{name: "a blocked version, by its family", set: func(c choiceCase) {
			c.Request.Named.Model = "Claude Opus"
			c.block(PreferenceBlock{Kind: BlockModel, Model: "claude-opus-5-6"})
		}, want: "Opus 5.5", model: "claude-opus-5-5"},
		{name: "a blocked version, by its name", set: func(c choiceCase) {
			c.Request.Named.Model = "Opus 5.6"
			c.block(PreferenceBlock{Kind: BlockModel, Model: "claude-opus-5-6"})
		}, refused: []string{"Opus 5.6 is blocked"}},
		{name: "a blocked family", set: func(c choiceCase) {
			c.Request.Named.Model = "Claude Opus"
			c.block(PreferenceBlock{Kind: BlockFamily, Family: "claude-opus"})
		}, refused: []string{"Opus is blocked"}},
		{name: "a model the named subscription does not have", set: func(c choiceCase) {
			c.Request.Named = ChoiceNamed{Subscription: &planCodex, Model: "Opus"}
		}, refused: []string{"no agent that can run here offers", "GPT-6.2 Sol"}},
		{name: "an effort the model does not take", set: func(c choiceCase) {
			c.Request.Named = ChoiceNamed{Model: "GPT Sol", Effort: "max"}
		}, refused: []string{"does not take the effort max"}},
		{name: "a newest version that only one account offers", set: func(c choiceCase) {
			c.Request.Named.Model = "Opus"
			c.Options = filterOptions(c.Options, func(o choiceOption) bool { return o.Account != "" || o.Key != "claude-opus-5-6" })
			c.usage(planWork, session(70))
		}, want: "Opus 5.6", model: "claude-opus-5-6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newChoiceCase(t, model.DifficultyNormal)
			c.Request.Named.Model = tc.name
			if tc.set != nil {
				tc.set(c)
			}
			got, err := c.exactNamed()
			if tc.refused != nil {
				if err == nil {
					t.Fatalf("it means %q", got)
				}
				for _, want := range tc.refused {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the refusal lacks %q: %v", want, err)
					}
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("it means %q, %v; want %q", got, err, tc.want)
			}
			c.Request.Named.Model = got
			if choice, err := chooseModel(c.choiceSnapshot); err != nil || choice.AgentModel != tc.model {
				t.Fatalf("%q ran %+v, %v", got, choice, err)
			}
		})
	}
}

// A spend limit is not about the model: the start says that itself.
func TestNamedModelUnderASpendLimit(t *testing.T) {
	c := newChoiceCase(t, model.DifficultyNormal)
	c.Request.Named.Model = "Opus"
	for i := range c.Options {
		c.Options[i].Hold = &model.QueueHold{Reason: model.QueueHoldProjectBudgetReached}
	}
	if got, err := c.exactNamed(); err != nil || got != "Opus 5.6" {
		t.Fatalf("it means %q, %v", got, err)
	}
	var held *ProjectCostError
	if _, err := chooseModel(c.choiceSnapshot); !errors.As(err, &held) {
		t.Fatalf("err = %v", err)
	}
}
