package prompt

import (
	"os"
	"path/filepath"
	"testing"
)

// Only the screen of a Codex that works on beside its question counts: one it
// waits on, a menu, an approval and an ordinary turn do not.
func TestInPassing(t *testing.T) {
	for file, want := range map[string]bool{
		"codex_180_question_passing": true,
		"codex_180_question":         false,
		"codex_180_limits":           false,
		"codex_179_working":          false,
		"codex_179_idle":             false,
		"codex_command":              false,
	} {
		raw, err := os.ReadFile(filepath.Join("testdata", file+".ansi"))
		if err != nil {
			t.Fatal(err)
		}
		if got := InPassing("codex", Plain(string(raw))); got != want {
			t.Errorf("InPassing(%s) = %v, want %v", file, got, want)
		}
	}
	const row = "  ? 2 questions · 9s\n    shift+← to answer\n"
	for name, c := range map[string]struct {
		agent, screen string
		want          bool
	}{
		"several, about to expire": {"codex", row + "\n› Ask Codex to do anything\n", true},
		"another agent":            {"claude", row + "\n› \n", false},
		"approval over it":         {"codex", row + "\n› 1. Yes, proceed (y)\n  2. No (esc)\n", false},
		"no input box":             {"codex", row, false},
		"said in a reply above":    {"codex", row + "a\nb\nc\nd\ne\nf\ng\nh\n› \n", false},
	} {
		if got := InPassing(c.agent, c.screen); got != c.want {
			t.Errorf("%s: InPassing = %v, want %v", name, got, c.want)
		}
	}
}

// The question Codex waits on and its menu near a usage limit, as captured
// from codex-cli 0.180.0.
func TestParseCodex180(t *testing.T) {
	for file, want := range map[string][]string{
		"codex_180_question": {"Blue", "Green", "None of the above"},
		"codex_180_limits":   {"Switch to gpt-6-luna", "Keep current model", "Keep current model (never show again)"},
	} {
		raw, err := os.ReadFile(filepath.Join("testdata", file+".ansi"))
		if err != nil {
			t.Fatal(err)
		}
		d := Asking("codex", string(raw))
		if d == nil {
			t.Errorf("%s: no dialog found", file)
			continue
		}
		var got []string
		for _, o := range d.Options {
			got = append(got, o.Label)
		}
		if len(got) != len(want) {
			t.Errorf("%s: options %q, want %q", file, got, want)
			continue
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s: option %d = %q, want %q", file, i, got[i], want[i])
			}
		}
	}
}
