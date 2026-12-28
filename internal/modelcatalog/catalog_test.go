package modelcatalog

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestClaudeCatalogue(t *testing.T) {
	c := Default()
	newest := map[string]bool{}
	for _, m := range c.Claude() {
		got, ok := c.Identify(m.ID)
		if !ok || got != m {
			t.Errorf("Identify(%q) = %+v, %v", m.ID, got, ok)
		}
		if IsFamily(m.ID) || Unresolved(m.ID) {
			t.Errorf("%q reads as a family", m.ID)
		}
		// The menus show the newest version of each family first.
		first, _ := Newest(c.Claude(), m.Family)
		if !newest[m.Family] && first.ID != m.ID {
			t.Errorf("%s is listed before the newest %s", m.ID, first.ID)
		}
		newest[m.Family] = true
	}
	if m := Claude("opus", "5.6"); m.ID != "claude-opus-5-6" || m.Label != "Opus 5.6" || m.Family != "claude-opus" {
		t.Errorf("Claude(opus, 5.6) = %+v", m)
	}
	if m := Claude("opus", "6"); m.ID != "claude-opus-6" || m.Label != "Opus 6" {
		t.Errorf("Claude(opus, 6) = %+v", m)
	}
}

func TestIdentifyRefusesWhatItDoesNotKnow(t *testing.T) {
	c := New(Claude("opus", "5.6"))
	for _, id := range []string{
		"", "opus", "opus[1m]", "best", "default", "claude-opus-5-6[1m]", "claude-opus-5-6-20260101",
		"claude-opus-9-9", "claude-opus", "gpt-5.5", "gpt-5.6", "gpt-6.2-sol-fast", "gpt-6-cyber", "gpt-5.4-mini",
		"gpt-20260101-sol", "opencode-go/glm-5.4", "gemini-4-neon", "claude-opus,newest",
	} {
		if m, ok := c.Identify(id); ok {
			t.Errorf("Identify(%q) = %+v, want unknown", id, m)
		}
	}
	if m, ok := c.Identify("gpt-6.2-sol"); !ok || m.Family != "gpt-sol" || m.Version != "6.2" || m.Label != "GPT-6.2 Sol" {
		t.Errorf("Identify(gpt-6.2-sol) = %+v, %v", m, ok)
	}
}

// The rows are models as OpenCode and OpenCode Go list them.
func TestDerive(t *testing.T) {
	c := Default()
	for _, tc := range []struct {
		id, family, name, status string
		wantFamily, wantVersion  string
	}{
		{"glm-5.4", "glm", "GLM-5.4", "active", "glm", "5.4"},
		{"glm-5.4", "glm", "GLM-5.4", "", "glm", "5.4"},
		{"glm-5.3-flash", "glm-flash", "GLM-5.3-Flash", "active", "glm-flash", "5.3"},
		{"qwen3.8-max", "qwen-max", "Qwen3.8 Max", "active", "qwen-max", "3.8"},
		{"qwen4-max", "qwen-max", "Qwen4 Max", "active", "qwen-max", "4"},
		{"kimi-k3", "kimi", "Kimi K3", "active", "kimi", "3"},
		{"kimi-k3.1-pro", "kimi-pro", "Kimi K3.1 Pro", "active", "kimi-pro", "3.1"},
		{"minimax-m4", "minimax-m", "MiniMax M4", "active", "minimax-m", "4"},
		{"minimax-m3.1-flash", "minimax-m-flash", "MiniMax M3.1 Flash", "active", "minimax-m-flash", "3.1"},
		{"deepseek-v4-pro", "deepseek-pro", "DeepSeek V4 Pro", "active", "deepseek-pro", "4"},
		{"deepseek-v4.1-flash", "deepseek-flash", "DeepSeek V4.1 Flash 1214", "active", "deepseek-flash", "4.1"},
		{"deepseek-v4.1-flash-fast", "deepseek-flash-fast", "DeepSeek V4.1 Flash 1214 Fast", "active", "deepseek-flash-fast", "4.1"},
		{"hy4", "hy", "Hy4", "active", "hy", "4"},
		{"step-5", "step", "Step 5", "active", "step", "5"},
		{"muse-ember-1.1", "muse-ember", "Muse Ember 1.1", "active", "muse-ember", "1.1"},
		{"claude-haiku-5-5", "claude-haiku", "Claude Haiku 5.5", "active", "claude-haiku", "5.5"},
		{"gpt-6.2-sol", "gpt-sol", "GPT-6.2 Sol", "active", "gpt-sol", "6.2"},

		// A variant is not a version.
		{"glm-5.3-fast", "glm", "GLM-5.3 Fast", "active", "", ""},
		{"kimi-k3.1-pro-fast", "kimi-pro", "Kimi K3.1 Pro Fast", "active", "", ""},
		{"gpt-6.2-sol-fast", "gpt-sol", "GPT-6.2 Sol Fast", "active", "", ""},
		// The family is coarser than the model, or missing.
		{"gemini-4-argon", "gemini", "Gemini 4 Argon", "active", "", ""},
		{"gpt-5.6", "gpt-sol", "GPT-5.6", "active", "", ""},
		{"gpt-5.5", "gpt", "GPT-5.5", "active", "", ""},
		{"antigravity-claude-opus-5-5-high", "", "Claude Opus 5.5 (High) (Antigravity)", "active", "", ""},
		// No version, a preview, a name that says another version, a date.
		{"beam-contributor", "beam", "Beam Contributor", "active", "", ""},
		{"beam", "beam", "Beam 1.0", "active", "", ""},
		{"subq-savant-1.5", "subq-savant", "SubQ Savant 1.5", "beta", "", ""},
		{"hy4-flash", "hy-flash", "Hy4.1 flash", "active", "", ""},
		{"mistral-large-2512", "mistral-large", "Mistral Large 2512", "active", "", ""},
		// A Claude version the catalogue does not know stays a pin, whatever
		// the list says.
		{"claude-opus-9-9", "claude-opus", "Claude Opus 9.9", "active", "", ""},
		{"opus", "claude-opus", "Opus", "active", "", ""},
		// A broken family key.
		{"glm-5.4", "GLM", "GLM-5.4", "active", "", ""},
		{"glm-5.4", "glm,newest", "GLM-5.4", "active", "", ""},
	} {
		m, ok := c.Derive(Listed{ID: tc.id, Family: tc.family, Name: tc.name, Status: tc.status})
		if ok != (tc.wantFamily != "") || m.Family != tc.wantFamily || m.Version != tc.wantVersion {
			t.Errorf("Derive(%s of %q) = %+v, %v; want %q %q", tc.id, tc.family, m, ok, tc.wantFamily, tc.wantVersion)
		}
	}
}

func TestNewestComparesVersionsAsNumbers(t *testing.T) {
	models := []Model{
		{ID: "x-9", Family: "x", Version: "9"},
		{ID: "x-10.2", Family: "x", Version: "10.2"},
		{ID: "x-10.10", Family: "x", Version: "10.10"},
		{ID: "y-11", Family: "y", Version: "11"},
		{ID: "unknown"},
	}
	if m, ok := Newest(models, "x"); !ok || m.ID != "x-10.10" {
		t.Errorf("Newest(x) = %+v, %v", m, ok)
	}
	if _, ok := Newest(models, "z"); ok {
		t.Error("Newest found a family nobody listed")
	}
	if _, ok := Newest(models, ""); ok {
		t.Error("Newest took a model of unknown family")
	}
	same := []Model{{ID: "b", Family: "x", Version: "6"}, {ID: "a", Family: "x", Version: "6.0"}}
	if m, _ := Newest(same, "x"); m.ID != "a" {
		t.Errorf("a tie answered %q", m.ID)
	}
	if Compare("6", "6.1") >= 0 || Compare("6.0", "6") != 0 {
		t.Error("a missing part is zero")
	}
}

func TestParseChoice(t *testing.T) {
	for s, want := range map[string]Choice{
		"claude-opus,newest":              {Family: "claude-opus"},
		"claude-agent/claude-opus,newest": {Provider: "claude-agent", Family: "claude-opus"},
		"opencode-go/glm,newest":          {Provider: "opencode-go", Family: "glm"},
	} {
		got, ok := ParseChoice(s)
		if !ok || got != want || got.String() != s || !IsFamily(s) || !Unresolved(s) {
			t.Errorf("ParseChoice(%q) = %+v, %v (%q)", s, got, ok, got)
		}
	}
	for _, s := range []string{
		"", "opus", "claude-opus", "claude-opus-5-6", ",newest", "/x,newest", "a/,newest", "a/b/c,newest",
		"Claude-Opus,newest", "claude-opus,Newest", "claude-opus, newest", "claude-opus,newest ", "claude-opus,latest",
		"claude-opus,newest,newest", "-x,newest", "--flag,newest", "claude opus,newest",
		strings.Repeat("a", 200) + ",newest",
	} {
		if c, ok := ParseChoice(s); ok {
			t.Errorf("ParseChoice(%q) = %+v, want none", s, c)
		}
	}
}

// labels.json is shared with the web app's own labels.
func TestChoiceLabels(t *testing.T) {
	raw, err := os.ReadFile("testdata/labels.json")
	if err != nil {
		t.Fatal(err)
	}
	var labels map[string]string
	if err := json.Unmarshal(raw, &labels); err != nil {
		t.Fatal(err)
	}
	for choice, want := range labels {
		if got := ChoiceLabel(choice); got != want {
			t.Errorf("ChoiceLabel(%q) = %q, want %q", choice, got, want)
		}
	}
}
