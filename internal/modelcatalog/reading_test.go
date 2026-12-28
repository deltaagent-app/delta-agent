package modelcatalog

import (
	"slices"
	"testing"
)

// A block recognises a model however a platform spells it, and says so when
// a choice leaves the version open.
func TestRead(t *testing.T) {
	c := New(Claude("opus", "5.6"), Claude("sonnet", "5.6"), Claude("haiku", "5.5"))
	for _, tc := range []struct {
		choice, id string
		families   []string
	}{
		{"claude-opus-5-6", "claude-opus-5-6", []string{"claude-opus"}},
		{"claude-opus-5-6[1m]", "claude-opus-5-6", []string{"claude-opus"}},
		{" Claude-Opus-5-6 ", "claude-opus-5-6", []string{"claude-opus"}},
		{"claude-agent/claude-opus-5-6", "claude-opus-5-6", []string{"claude-opus"}},
		{"openrouter/anthropic/claude-opus-5.6", "claude-opus-5-6", []string{"claude-opus"}},
		{"claude-haiku-5-5-20260301", "claude-haiku-5-5", []string{"claude-haiku"}},
		{"us.anthropic.claude-sonnet-4-5-20250929-v1:0", "claude-sonnet-4-5", []string{"claude-sonnet"}},
		{"claude-opus-4-20250514", "claude-opus-4", []string{"claude-opus"}},
		{"claude-opus-4-0", "claude-opus-4", []string{"claude-opus"}},
		{"claude-3-5-sonnet-20241022", "claude-sonnet-3-5", []string{"claude-sonnet"}},
		// A line the catalogue does not list yet.
		{"claude-saga-6", "claude-saga-6", []string{"claude-saga"}},

		{"opus", "", []string{"claude-opus"}},
		{"opus[1m]", "", []string{"claude-opus"}},
		{"claude-agent/opus", "", []string{"claude-opus"}},
		{"opusplan", "", []string{"claude-opus", "claude-sonnet"}},
		{"claude-opus,newest", "", []string{"claude-opus"}},
		{"opencode-go/glm,newest", "", []string{"glm"}},
		{"", "", nil},
		{"default", "", nil},
		{"best", "", nil},

		{"gpt-6.2-sol", "gpt-6.2-sol", []string{"gpt-sol"}},
		{"openai/gpt-6.2-sol", "gpt-6.2-sol", []string{"gpt-sol"}},
		{"gpt-6.2-sol-fast", "gpt-6.2-sol-fast", []string{"gpt-sol"}},
		{"opencode-go/glm-5.4", "glm-5.4", nil},
		{"something-unknown", "something-unknown", nil},
	} {
		got := c.Read(tc.choice)
		if got.ID != tc.id || !slices.Equal(got.Families, tc.families) {
			t.Errorf("Read(%q) = %+v, want %q in %v", tc.choice, got, tc.id, tc.families)
		}
	}
}

func TestReadingIn(t *testing.T) {
	c := Default()
	for _, tc := range []struct {
		choice, family string
		want           bool
	}{
		{"claude-opus-5-6[1m]", "claude-opus", true},
		{"claude-opus-5-6", "claude-sonnet", false},
		{"opusplan", "claude-sonnet", true},
		{"gpt-6.2-sol-fast", "gpt-sol", true},
		{"gpt-6.2-sol", "gpt-luna", false},
		// Placed by the provider's list only; the id says the same.
		{"opencode-go/glm-5.4", "glm", true},
		{"glm-5.4-flash", "glm", false},
		{"glm-5.4-flash", "glm-flash", true},
		{"", "claude-opus", false},
		{"default", "claude-opus", false},
	} {
		if got := c.Read(tc.choice).In(tc.family); got != tc.want {
			t.Errorf("Read(%q).In(%q) = %v", tc.choice, tc.family, got)
		}
	}
}

func TestOutsideClaudeLine(t *testing.T) {
	c := Default()
	for _, tc := range []struct {
		choice, line string
		want         bool
	}{
		{"claude-sonnet-5-6", "opus", true},
		{"claude-haiku-5-5", "opus", true},
		{"claude-opus-5-6", "opus", false},
		{"claude-opus-5-6", "sonnet", true},
		// However the model is written.
		{"sonnet", "opus", true},
		{"sonnet[1m]", "opus", true},
		{"claude-sonnet,newest", "opus", true},
		{"claude-agent/claude-sonnet-5-6", "opus", true},
		{"us.anthropic.claude-sonnet-5-6-20261001-v1:0", "opus", true},
		{"claude-3-5-sonnet-20241022", "opus", true},
		{"opus", "opus", false},
		{"claude-opus,newest", "opus", false},
		// opusplan runs both.
		{"opusplan", "opus", false},
		{"opusplan", "sonnet", false},
		{"opusplan", "haiku", true},
		// In doubt.
		{"", "opus", false},
		{"default", "opus", false},
		{"my-model", "opus", false},
		{"claude-nova-6", "opus", false},
		{"claude-sonnet-5-6", "nova", false},
		{"claude-sonnet-5-6", "", false},
	} {
		if got := c.OutsideClaudeLine(tc.choice, tc.line); got != tc.want {
			t.Errorf("OutsideClaudeLine(%q, %q) = %v, want %v", tc.choice, tc.line, got, tc.want)
		}
	}
}

// A name is compared as an id is written, however a person writes it.
func TestNameKey(t *testing.T) {
	for name, want := range map[string][2]string{
		"Claude Opus 5.6": {"claude-opus-5-6", "claude-opus-5-6"},
		"claude-opus-5-6": {"claude-opus-5-6", "claude-opus-5-6"},
		" OPUS ":          {"opus", "opus"},
		"the latest Opus": {"the-latest-opus", "opus"},
		"Opus (newest)":   {"opus-newest", "opus"},
		"GPT-6.2  Sol":    {"gpt-6-2-sol", "gpt-6-2-sol"},
		"???":             {"", ""},
	} {
		if got := [2]string{NameKey(name), FamilyKey(name)}; got != want {
			t.Errorf("%q is %q, want %q", name, got, want)
		}
	}
}
