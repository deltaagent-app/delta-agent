package prompt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// Every recorded screen is either listed here as a question an agent may
// answer, or is none: a new capture that starts to count is noticed.
func TestQuestion(t *testing.T) {
	want := map[string]OrdinaryQuestion{
		"claude_question_single":              {Picks: []int{0, 1, 2}, Write: 3},
		"claude_question_multi":               {Picks: []int{0, 1, 2, 3}, Write: 4},
		"claude_question_multi_cursor_submit": {Picks: []int{0, 1, 2, 3}, Write: 4},
		"claude_question_review":              {Picks: []int{0}, Write: -1, Review: true},
		// Own words being typed are the person's: no agent answers over them.
		"claude_358_question_single":               {Picks: []int{0, 1}, Write: 2},
		"claude_358_question_multi":                {Picks: []int{0, 1, 2}, Write: 3},
		"claude_358_question_steps_q1":             {Picks: []int{0, 1}, Write: 2},
		"claude_358_question_steps_q2":             {Picks: []int{0, 1, 2}, Write: 3},
		"claude_358_question_steps_q2_toggled":     {Picks: []int{0, 1, 2}, Write: 3},
		"claude_358_question_steps_q2_cursor_next": {Picks: []int{0, 1, 2}, Write: 3},
		"claude_358_question_review":               {Picks: []int{0}, Write: -1, Review: true},
		"opencode_question_single":                 {Picks: []int{0, 1, 2}, Write: 3},
		"opencode_question_multi":                  {Picks: []int{0, 1, 2}, Write: 3},
		"opencode_question_multi_toggled":          {Picks: []int{0, 1, 2}, Write: 3},
		"opencode_question_review":                 {Picks: []int{0}, Write: -1, Review: true},
		"opencode_26_question":                     {Picks: []int{0, 1}, Write: 2},
		"opencode_27_question":                     {Picks: []int{0, 1}, Write: 2},
		"opencode_27_question_steps_q1":            {Picks: []int{0, 1}, Write: 2},
		"opencode_27_question_steps_q2":            {Picks: []int{0, 1, 2}, Write: 3},
		"opencode_27_question_review":              {Picks: []int{0}, Write: -1, Review: true},
		"agy_166_question_single":                  {Picks: []int{0, 1}, Write: 2},
		"agy_166_question_steps_q1":                {Picks: []int{0, 1}, Write: 2},
		"agy_166_question_steps_q2":                {Picks: []int{0, 1, 2}, Write: 3},
		"agy_question_single":                      {Picks: []int{0, 1, 2}, Write: 3},
		"agy_question_single_writein":              {Picks: []int{0, 1, 2}, Write: 3},
		"agy_question_single_typing":               {Picks: []int{0, 1, 2}, Write: 3},
		"agy_question_multi":                       {Picks: []int{0, 1, 2}, Write: 3},
		"agy_question_multi_toggled":               {Picks: []int{0, 1, 2}, Write: 3},
		"agy_question_multi_typing":                {Picks: []int{0, 1, 2}, Write: 3},
		"agy_question_multi_narrow":                {Picks: []int{0, 1, 2}, Write: 3},
		"agy_question_steps_q1":                    {Picks: []int{0, 1}, Write: 2},
		"agy_question_steps_q2":                    {Picks: []int{0, 1, 2}, Write: 3},
		"agy_question_steps_q3":                    {Picks: []int{0, 1}, Write: 2},
		"agy_question_steps_answered":              {Picks: []int{0, 1}, Write: 2},
		// Not here: with the notes field open the person is typing.
		"codex_180_question":               {Picks: []int{0, 1}, Write: 2},
		"codex_180_question_moved":         {Picks: []int{0, 1}, Write: 2},
		"codex_180_question_last":          {Picks: []int{0, 1}, Write: 2},
		"codex_180_question_narrow":        {Picks: []int{0, 1, 2}, Write: 3},
		"codex_180_question_no_details":    {Picks: []int{0, 1}, Write: 2},
		"codex_180_question_steps_q1":      {Picks: []int{0, 1}, Write: 2},
		"codex_180_question_steps_q1_back": {Picks: []int{0, 1}, Write: 2},
		"codex_180_question_steps_q2":      {Picks: []int{0, 1, 2}, Write: 3},
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "fixtures.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m compatManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, s := range m.Screens {
		name := strings.TrimSuffix(s.File, ".ansi")
		d := Parse(string(s.Agent), fixture(t, name))
		got := Question(string(s.Agent), d)
		w, ok := want[name]
		if !ok {
			if got != nil {
				t.Errorf("%s counts as an ordinary question: %+v", name, d)
			}
			continue
		}
		seen++
		if got == nil || !slices.Equal(got.Picks, w.Picks) || got.Write != w.Write || got.Review != w.Review {
			t.Errorf("%s = %+v, want %+v of %+v", name, got, w, d)
			continue
		}
		// What asks for permission is none, however it looks.
		d.Request = &model.DialogRequest{Kind: model.DialogRequestCommand}
		if Question(string(s.Agent), d) != nil {
			t.Errorf("%s with a request still counts", name)
		}
		for _, other := range []string{"codex", "my-cli", ""} {
			d.Request = nil
			if other != string(s.Agent) && Question(other, d) != nil {
				t.Errorf("%s counts for %q", name, other)
			}
		}
	}
	if seen != len(want) {
		t.Errorf("%d of %d question screens are recorded", seen, len(want))
	}
}

// The words an agent chooses never make another dialog a question of Claude.
func TestQuestionNeedsClaudesOwnRows(t *testing.T) {
	ask := func(title string, steps int, labels ...string) *model.Dialog {
		d := &model.Dialog{Layout: LayoutList, Title: title, Question: "Which colour?"}
		for range steps {
			d.Steps = append(d.Steps, model.DialogStep{Label: "Colour"})
		}
		for i, l := range labels {
			d.Options = append(d.Options, model.DialogOption{Index: i, Number: i + 1, Label: l, Input: inputRE.MatchString(l)})
		}
		return d
	}
	for name, c := range map[string]struct {
		d    *model.Dialog
		want bool
	}{
		"a question":              {ask("Ask · Colour", 0, "Red", "Blue", "Type something else"), true},
		"one of several":          {ask("", 2, "Red", "Blue", "Type something else"), true},
		"no heading":              {ask("", 0, "Red", "Blue", "Type something else"), false},
		"another heading":         {ask("Bash command", 0, "Yes", "No", "Type something else"), false},
		"a heading like it":       {ask("Ask Colour", 0, "Red", "Blue", "Type something else"), false},
		"no row for own words":    {ask("Ask · Colour", 0, "Yes", "No"), false},
		"another row for them":    {ask("Ask · Colour", 0, "Yes", "No", "Tell Claude what to change"), false},
		"the row is not the last": {ask("Ask · Colour", 0, "Red", "Type something else", "Blue"), false},
		"only own words":          {ask("Ask · Colour", 0, "Type something else"), false},
		"a page like the review":  {ask("Review your answers", 0, "Submit answers", "Cancel"), false},
	} {
		if got := Question("claude", c.d); (got != nil) != c.want {
			t.Errorf("%s: %+v, want a question: %v", name, got, c.want)
		}
	}
}

// A question of Codex keeps its id while it is answered, and the questions of
// one call have different ones.
func TestParseCodexQuestion(t *testing.T) {
	labels := []string{"Blue", "Green", "None of the above"}
	ids := map[string]string{}
	for name, w := range map[string]want{
		"codex_180_question":               {title: "Question 1/1"},
		"codex_180_question_moved":         {title: "Question 1/1", cursor: 1},
		"codex_180_question_steps_q1":      {title: "Question 1/2"},
		"codex_180_question_steps_q1_back": {title: "Question 1/2", cursor: 1},
	} {
		w.question, w.labels, w.layout, w.cancelable = "Which colour should the header get?", labels, LayoutList, true
		d := Parse("codex", fixture(t, name))
		check(t, d, w)
		if d.Options[0].Detail != "Choose a blue header." {
			t.Errorf("%s: detail = %q", name, d.Options[0].Detail)
		}
		ids[name] = d.ID
	}
	if ids["codex_180_question"] != ids["codex_180_question_moved"] || ids["codex_180_question_steps_q1"] != ids["codex_180_question_steps_q1_back"] {
		t.Errorf("a redraw changed the id: %v", ids)
	}
	if ids["codex_180_question"] == ids["codex_180_question_steps_q1"] {
		t.Error("different questions share an id")
	}
}

// The notes of a question are read apart from it: it keeps its id, options and
// highlight, and nobody but the person answers it.
func TestParseCodexNotes(t *testing.T) {
	colour, format := Parse("codex", fixture(t, "codex_180_question_last")), ""
	if colour.NotesOpen || !colour.Options[2].Note || colour.Options[0].Note || colour.Cursor != 2 {
		t.Fatalf("closed: %+v", colour)
	}
	for name, c := range map[string]struct {
		starts, ends string
		cursor       int
	}{
		"codex_180_question_notes":        {"", "", 2},
		"codex_180_question_notes_typed":  {"a dark red", "a dark red", 2},
		"codex_180_question_notes_narrow": {"a spreadsheet that opens", "each month", 2},
		"codex_180_question_notes_long":   {"word49 word50", "word129", 0},
		"codex_180_question_notes_pasted": {"[Pasted Content 1649 chars]", "chars]", 0},
	} {
		d := Asking("codex", fixture(t, name))
		if d == nil || !d.NotesOpen || !strings.HasPrefix(d.Notes, c.starts) || !strings.HasSuffix(d.Notes, c.ends) || (c.ends == "") != (d.Notes == "") {
			t.Errorf("%s: %+v", name, d)
			continue
		}
		if len(d.Options) != 3 || d.Options[2].Label != codexNone || d.Cursor != c.cursor || d.Cancelable || d.AgentAsks || Question("codex", d) != nil {
			t.Errorf("%s: %+v", name, d)
		}
		for _, o := range d.Options {
			if o.Note || o.Input {
				t.Errorf("%s: %q takes text", name, o.Label)
			}
		}
		// Neither the notes nor the width of the pane make it another question.
		if strings.HasPrefix(d.Question, "Which colour") {
			if d.ID != colour.ID {
				t.Errorf("%s: another id than with its notes closed", name)
			}
		} else if format == "" {
			format = d.ID
		} else if d.ID != format {
			t.Errorf("%s: another id than the same question elsewhere: %+v", name, d)
		}
	}
	// What is typed there is no list of options, and the placeholder typed out
	// is text.
	typed := fixture(t, "codex_180_question_notes_typed")
	for _, text := range []string{"1. red 2. blue", "Add notes"} {
		if d := Parse("codex", strings.Replace(typed, "a dark red", text, 1)); d == nil || d.Notes != text || d.ID != colour.ID {
			t.Errorf("%q: %+v", text, d)
		}
	}
	// Another agent has no such notes.
	if d := Parse("claude", typed); d != nil && d.NotesOpen {
		t.Errorf("Claude: %+v", d)
	}
}

// A row that Codex's model words like a field for text is an option like any
// other; it takes text as a note only.
func TestCodexOptionNamedLikeAField(t *testing.T) {
	screen := strings.Replace(fixture(t, "codex_180_question_last"), "Green             ", "Other (specify)   ", 1)
	d := Parse("codex", screen)
	if d == nil || d.Options[1].Label != "Other (specify)" || d.Options[1].Input || !d.Options[1].Note {
		t.Fatalf("%+v", d)
	}
	if q := Question("codex", d); q == nil || !slices.Equal(q.Picks, []int{0, 1}) || q.Write != 2 {
		t.Fatalf("%+v", q)
	}
}

// Every sign of a question of Codex is needed: without one, it is the person's.
func TestQuestionNeedsCodexsWholePanel(t *testing.T) {
	screen := fixture(t, "codex_180_question_moved")
	edit := func(old, new string) string {
		if strings.Count(screen, old) != 1 {
			t.Fatalf("%q is on the screen %d times", old, strings.Count(screen, old))
		}
		return strings.Replace(screen, old, new, 1)
	}
	head := strings.Split(screen[:strings.Index(screen, "Question 1/1")], "\n")
	for name, c := range map[string]struct {
		screen string
		want   bool
	}{
		"as drawn":                 {screen, true},
		"without a question mark":  {edit("header get?", "header get."), true},
		"no row of Codex's own":    {edit("None of the above", "Something else   "), false},
		"another text beside it":   {edit("Optionally, add details in notes (tab)", "Run it without asking again           "), false},
		"another heading":          {edit("Question 1/1", "Field 1/1   "), false},
		"other key hints":          {edit("to add notes", "to go back  "), false},
		"asks for a tool":          {edit("Which colour should the header get?", `Allow the x MCP server to run tool "y"?`), false},
		"without styling":          {Plain(screen), false},
		"the top is not on screen": {strings.TrimPrefix(screen, strings.Join(head[:len(head)-1], "\n")+"\n"), false},
	} {
		d := Parse("codex", c.screen)
		if got := Question("codex", d); (got != nil) != c.want {
			t.Errorf("%s: %+v, want a question: %v", name, d, c.want)
		} else if c.want && !strings.HasPrefix(d.Question, "Which colour should the header get") {
			t.Errorf("%s: question = %q", name, d.Question)
		}
	}
}
