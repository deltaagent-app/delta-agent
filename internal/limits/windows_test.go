package limits

import (
	"slices"
	"strings"
	"testing"
)

// lineNames is a ModelLines that knows these lines, and reads a model's from
// its name.
type lineNames []string

func (l lineNames) OutsideClaudeLine(modelID, line string) bool {
	known := func(name string) bool { return slices.Contains(l, name) }
	return known(line) && !strings.Contains(modelID, line) &&
		slices.ContainsFunc(strings.Split(modelID, "-"), known)
}

func TestClaudeWindowsForModel(t *testing.T) {
	lines := lineNames{"opus", "sonnet", "haiku", "fable"}
	provider := Provider{Kind: KindClaude, Windows: []Window{
		{Key: "session"}, {Key: "weekly"}, {Key: "monthly"},
		{Key: "weekly-opus"}, {Key: "weekly-sonnet"}, {Key: "weekly-claude-opus"}, {Key: "weekly-opus-4-8"},
		{Key: "weekly-nova"}, {Key: "weekly-opus-and-sonnet"}, {Key: "weekly-non-opus"}, {Key: "weekly-5"}, {Key: "weekly-"},
	}}
	shared := []string{"session", "weekly", "monthly"}
	// What does not name one known line counts for every model.
	doubtful := []string{"weekly-nova", "weekly-opus-and-sonnet", "weekly-non-opus", "weekly-5", "weekly-"}
	all := make([]string, 0, len(provider.Windows))
	for _, w := range provider.Windows {
		all = append(all, w.Key)
	}
	for _, tc := range []struct {
		name, model string
		lines       ModelLines
		want        []string
	}{
		{"opus", "claude-opus-5-6", lines, slices.Concat(shared, []string{"weekly-opus", "weekly-claude-opus", "weekly-opus-4-8"}, doubtful)},
		{"sonnet", "claude-sonnet-5-6", lines, slices.Concat(shared, []string{"weekly-sonnet"}, doubtful)},
		{"haiku", "claude-haiku-5-5", lines, slices.Concat(shared, doubtful)},
		{"no model", "", lines, all},
		{"an unknown model", "claude-nova-6", lines, all},
		{"no catalogue", "claude-sonnet-5-6", nil, all},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, w := range provider.WindowsForModel(tc.model, tc.lines) {
				got = append(got, w.Key)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("WindowsForModel(%q) = %v, want %v", tc.model, got, tc.want)
			}
		})
	}

	// Another provider's window of the same name is everybody's.
	codex := Provider{Kind: KindCodex, Windows: []Window{{Key: "weekly-opus"}}}
	if got := codex.WindowsForModel("claude-sonnet-5-6", lines); len(got) != 1 {
		t.Fatalf("Codex windows = %v, want unchanged", got)
	}
}
