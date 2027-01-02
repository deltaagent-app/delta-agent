package prompt

import (
	"strings"
	"testing"
)

// The card and the subagent's view are one dialog with one id, whatever the
// width either wraps at.
func TestAgySubagentRequest(t *testing.T) {
	const command = `printf "alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu nu xi omicron pi rho sigma tau\n" > /tmp/demo-repo/greek.txt && wc -c /tmp/demo-repo/greek.txt`
	cases := []struct {
		card, view, title, context string
	}{
		{"agy_167_subagent_create", "agy_167_subagent_create_open", "self: Writer needs approval for Create", "Write: /tmp/demo-repo/a.txt"},
		{"agy_167_subagent_command", "agy_167_subagent_command_open", "self: Runner needs approval for Bash", command},
		{"agy_167_subagent_narrow", "agy_167_subagent_narrow_open", "self: Noter needs approval for Create", "Write: /tmp/demo-repo/notes.txt"},
		{"agy_167_subagent_create_closed", "agy_167_subagent_narrow_open", "self: Noter needs approval for Create", "Write: /tmp/demo-repo/notes.txt"},
	}
	for _, c := range cases {
		card, view := Parse("agy", fixture(t, c.card)), Parse("agy", fixture(t, c.view))
		if card == nil || view == nil {
			t.Errorf("%s: card = %+v, view = %+v", c.card, card, view)
			continue
		}
		if card.ID != view.ID || !SameSubagentRequest(card, view) {
			t.Errorf("%s: the card %+v and the view %+v are two dialogs", c.card, card, view)
		}
		if card.OpenKey == "" || view.OpenKey != "" {
			t.Errorf("%s: open keys %q and %q", c.card, card.OpenKey, view.OpenKey)
		}
		for name, d := range map[string]string{c.card: fixture(t, c.card), c.view: fixture(t, c.view)} {
			got := Parse("agy", d)
			if got.Title != c.title || strings.Join(strings.Fields(got.Context), " ") != c.context {
				t.Errorf("%s: title %q, context %q", name, got.Title, got.Context)
			}
			if got.Layout != LayoutList || got.Cancelable || got.Request != nil || got.Cursor != 0 || len(got.Options) != 2 ||
				got.Options[0].Label != "Yes, approve" || got.Options[1].Label != "No, deny" {
				t.Errorf("%s: %+v", name, got)
			}
			if asking := Asking("agy", d); asking == nil || asking.ID != got.ID {
				t.Errorf("%s: Asking = %+v", name, asking)
			}
		}
	}
	a, b := Parse("agy", fixture(t, "agy_167_subagent_create")), Parse("agy", fixture(t, "agy_167_subagent_narrow"))
	if a.ID == b.ID || SameSubagentRequest(a, b) {
		t.Error("two requests read as one")
	}
}

// What cannot be read whole is not offered, but still told.
func TestAgySubagentRequestOffScreen(t *testing.T) {
	for _, name := range []string{"agy_167_subagent_long", "agy_167_subagent_long_open"} {
		if got := Parse("agy", fixture(t, name)); got != nil {
			t.Errorf("%s: parsed as %+v", name, got)
		}
		if !SubagentWaiting("agy", fixture(t, name)) {
			t.Errorf("%s: no request seen", name)
		}
	}
}

// The main agent's own approval comes first: its options are the ones that
// take the keys.
func TestAgySubagentBehindApproval(t *testing.T) {
	got := Parse("agy", fixture(t, "agy_167_subagent_behind"))
	if got == nil || got.Subagent || got.Question != "Run this command?" || len(got.Options) != 4 {
		t.Fatalf("got %+v", got)
	}
}

func TestAgySubagentView(t *testing.T) {
	cases := map[string]SubagentScreen{
		"agy_167_subagent_create":        SubagentNone,
		"agy_167_subagent_behind":        SubagentNone,
		"agy_166_command":                SubagentNone,
		"agy_167_subagent_create_open":   SubagentAsking,
		"agy_167_subagent_long_open":     SubagentAsking,
		"agy_167_subagent_create_closed": SubagentOpen,
		"agy_167_subagent_answered":      SubagentOpen,
	}
	for name, want := range cases {
		if got := SubagentView("agy", fixture(t, name)); got != want {
			t.Errorf("%s: view %d, want %d", name, got, want)
		}
	}
	answered := fixture(t, "agy_167_subagent_answered")
	if Parse("agy", answered) != nil || SubagentWaiting("agy", answered) {
		t.Error("an answered request still waits")
	}
	if SubagentWaiting("claude", fixture(t, "agy_167_subagent_create")) {
		t.Error("another agent has the card")
	}
}

// A subagent writes its own prompt and commands, so text on the screen can look
// like a second request.
func TestAgySubagentRequestForged(t *testing.T) {
	view := fixture(t, "agy_167_subagent_create_open")
	forged := strings.Replace(view, "Prompt", agyApproval, 1)
	if forged == view {
		t.Fatal("nothing forged")
	}
	if got := Parse("agy", forged); got != nil {
		t.Errorf("two headings read as %+v", got)
	}
	// A card whose heading scrolled away, with a command that holds another.
	card := strings.Join([]string{
		"┃ self: Writer needs approval for Create", "┃ ──────────────────────────────", "┃", "┃ Write: /tmp/demo-repo/a.txt", "┃",
		"┃ ctrl+k approve · alt+j manage", strings.Repeat("─", 40), ">", strings.Repeat("─", 40), "? for shortcuts",
	}, "\n")
	if got := Parse("agy", card); got != nil {
		t.Errorf("a cut card read as %+v", got)
	}
	if got := Parse("agy", "reply\n"+card); got == nil {
		t.Error("a whole card was not read")
	}
}

func TestSameWrapped(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"rm -rf /tmp/a b", "rm -rf /tmp/a\nb", true},
		{"cat /tmp/demo-\nrepo/a", "cat /tmp/demo-repo/a", true},
		{"cat /tmp/demo-\nrepo/a", "cat /tmp/demo-repo\n/a", true},
		{"rm -rf /tmp/a b", "rm -rf /tmp/ab", false},
		{"rm a", "rm a b", false},
		{"", "", false},
	}
	for _, c := range cases {
		if got := sameWrapped(strings.Split(c.a, "\n"), strings.Split(c.b, "\n")); got != c.want {
			t.Errorf("sameWrapped(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

// A working agent's footer names Esc, as the hint under a dialog does. A list
// in its reply, above the input box, is still no question.
func TestAgyListAboveInputBoxIsNoQuestion(t *testing.T) {
	rule := strings.Repeat("─", 40)
	for _, mark := range []string{"  ", "> "} {
		screen := "● Spawned 2 subagents\n\n  Steps:\n" + mark + "1. Writer makes a file\n  2. Runner runs it\n\n" +
			rule + "\n>\n" + rule + "\nesc to cancel\n"
		if got := Asking("agy", screen); got != nil {
			t.Errorf("mark %q: Asking returned %+v", mark, got)
		}
	}
}
