package prompt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// The fixtures are real `agent.read` captures (recent_unwrapped, ANSI kept)
// of Claude Code 2.1, Codex 0.169/0.172 and OpenCode 2.3 dialogs, trimmed and with
// local paths replaced. The codex_startup_splash and codex_idle* screens are
// codex-cli 0.177.3 in the built-in host, read with ANSI kept.
// codex_179_* and opencode_26_* are visible ANSI screens from Capture screen
// on built-in host tasks (18 Dec 2026, codex-cli 0.179.0 and OpenCode 2.6.4).
// opencode_27_* and agy_166_* are the same of OpenCode 2.7.0 and Antigravity
// CLI 1.6.6 (30 Dec 2026), with the conversation above the request cut.
// Temporary paths, task and branch suffixes and quota figures are masked
// at their original widths.
func fixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name+".ansi"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

type want struct {
	title, question, context string
	layout                   string
	cursor                   int
	cancelable, multi        bool
	labels                   []string
	steps                    []string
}

func check(t *testing.T, got *model.Dialog, w want) {
	t.Helper()
	if got == nil {
		t.Fatal("Parse returned nil, want a dialog")
	}
	if got.Title != w.title {
		t.Errorf("title = %q, want %q", got.Title, w.title)
	}
	if got.Question != w.question {
		t.Errorf("question = %q, want %q", got.Question, w.question)
	}
	if w.context != "" && !strings.Contains(got.Context, w.context) {
		t.Errorf("context = %q, want it to contain %q", got.Context, w.context)
	}
	if got.Layout != w.layout {
		t.Errorf("layout = %q, want %q", got.Layout, w.layout)
	}
	if got.Cursor != w.cursor {
		t.Errorf("cursor = %d, want %d", got.Cursor, w.cursor)
	}
	if got.Cancelable != w.cancelable {
		t.Errorf("cancelable = %v, want %v", got.Cancelable, w.cancelable)
	}
	if got.Multi != w.multi {
		t.Errorf("multi = %v, want %v", got.Multi, w.multi)
	}
	var labels []string
	for i, o := range got.Options {
		if o.Index != i {
			t.Errorf("option %d has index %d", i, o.Index)
		}
		labels = append(labels, o.Label)
	}
	if strings.Join(labels, " | ") != strings.Join(w.labels, " | ") {
		t.Errorf("labels = %q, want %q", labels, w.labels)
	}
	var steps []string
	for _, s := range got.Steps {
		steps = append(steps, s.Label)
	}
	if strings.Join(steps, ",") != strings.Join(w.steps, ",") {
		t.Errorf("steps = %q, want %q", steps, w.steps)
	}
	if got.ID == "" {
		t.Error("ID is empty")
	}
}

func TestParseClaudeBashPermission(t *testing.T) {
	got := Parse("claude", fixture(t, "claude_bash"))
	check(t, got, want{
		title: "Bash command", question: "Do you want to proceed?", context: "touch made-by-test.txt && ls -la",
		layout: LayoutList, cursor: 0, cancelable: true,
		labels: []string{
			"Yes",
			"Yes, and always allow access to /home/dev/sandbox from this project",
			"Yes, and switch to auto mode",
			"No",
		},
	})
	if d := got.Options[2].Detail; d != "auto mode handles these prompts for you" {
		t.Errorf("gray suffix should become the detail, got %q", d)
	}
	if strings.Contains(got.Context, "Tip:") {
		t.Errorf("context keeps the tip line: %q", got.Context)
	}
}

func TestParseClaudeTrustUnnumbered(t *testing.T) {
	check(t, Parse("claude", fixture(t, "claude_trust")), want{
		title:      "Accessing workspace",
		question:   "Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known open source project, or work from your team). If not, take a moment to review what's in this folder first.",
		context:    "/home/dev/sandbox",
		layout:     LayoutList,
		cursor:     0,
		cancelable: true,
		labels:     []string{"No, exit", "Yes, I trust this folder"},
	})
}

// Claude 2.1.332 asks this at startup when a CLAUDE.md it loads imports a file
// outside the working directory; herdr reports the agent idle meanwhile.
func TestParseClaudeExternalImports(t *testing.T) {
	check(t, Parse("claude", fixture(t, "claude_external_imports")), want{
		question:   "Allow external CLAUDE.md file imports?",
		context:    "/home/dev/AGENTS.md",
		layout:     LayoutList,
		cursor:     0,
		cancelable: true,
		labels:     []string{"No, disable external imports", "Yes, allow external imports"},
	})
}

func TestParseClaudeQuestionSingle(t *testing.T) {
	got := Parse("claude", fixture(t, "claude_question_single"))
	check(t, got, want{
		question: "Which color should the button be?", layout: LayoutList, cursor: 0, cancelable: true,
		labels: []string{"Red", "Blue", "Green", "Type something.", "Chat about this"},
		steps:  []string{"Color", "Extras"},
	})
	if got.Options[0].Detail != "Warm" || got.Options[1].Detail != "Calm" {
		t.Errorf("descriptions = %q, %q", got.Options[0].Detail, got.Options[1].Detail)
	}
	if !got.Options[3].Input || got.Options[4].Input {
		t.Errorf("only Type something takes text: %+v", got.Options)
	}
	if got.Options[0].Checked != nil {
		t.Error("single-select options must not carry a checkbox")
	}
}

func TestParseClaudeQuestionMulti(t *testing.T) {
	got := Parse("claude", fixture(t, "claude_question_multi"))
	check(t, got, want{
		question: "Which extras do you want?", layout: LayoutList, cursor: 0, cancelable: true, multi: true,
		labels: []string{"Shadow", "Rounded corners", "Icon", "Animation", "Type something", "Submit", "Chat about this"},
		steps:  []string{"Color", "Extras"},
	})
	if !got.Steps[0].Done || got.Steps[1].Done {
		t.Errorf("steps = %+v, want Color done", got.Steps)
	}
	submit := got.Options[5]
	if !submit.Submit || submit.Number != 0 || submit.Checked != nil {
		t.Errorf("Submit row = %+v", submit)
	}
	if got.Options[6].Number != 6 || got.Options[6].Checked != nil {
		t.Errorf("Chat about this keeps its number and is not a toggle: %+v", got.Options[6])
	}
	for _, o := range got.Options[:5] {
		if o.Checked == nil || *o.Checked {
			t.Errorf("%s should be an unchecked toggle", o.Label)
		}
	}
}

func TestParseClaudeQuestionMultiCursorOnSubmit(t *testing.T) {
	unchecked := Parse("claude", fixture(t, "claude_question_multi"))
	got := Parse("claude", fixture(t, "claude_question_multi_cursor_submit"))
	if got == nil || got.Cursor != 5 || !got.Options[5].Submit {
		t.Fatalf("cursor on the Submit row not recognised: %+v", got)
	}
	if !*got.Options[0].Checked || *got.Options[1].Checked || !*got.Options[2].Checked {
		t.Errorf("checkbox states not read: %+v", got.Options)
	}
	// Ticking boxes and moving the cursor is answering the same dialog.
	if got.ID != unchecked.ID {
		t.Errorf("ID changed with cursor/checkbox state: %s vs %s", got.ID, unchecked.ID)
	}
}

func TestParseClaudeQuestionReview(t *testing.T) {
	check(t, Parse("claude", fixture(t, "claude_question_review")), want{
		title: "Review your answers", question: "Ready to submit your answers?",
		context: "● Which extras do you want?\n→ Shadow, Icon",
		layout:  LayoutList, cursor: 0,
		labels: []string{"Submit answers", "Cancel"},
		steps:  []string{"Color", "Extras"},
	})
}

// Claude Code 2.1.358 draws its questions in a new form: a heading, no row to
// chat, and "Next" where more questions follow.
func TestParseClaude358Questions(t *testing.T) {
	single := Parse("claude", fixture(t, "claude_358_question_single"))
	check(t, single, want{
		title: "Ask · Word rule", question: "Does 'well-known' count as one word or two for wc.py's word count?",
		layout: LayoutList, cursor: 0, cancelable: true,
		labels: []string{"Two words (Recommended)", "One word", "Type something else"},
	})
	if !single.Options[2].Input || single.Options[1].Input || single.Options[1].Detail == "" {
		t.Errorf("single options = %+v", single.Options)
	}
	typing := Parse("claude", fixture(t, "claude_358_question_single_typing"))
	if typing == nil || typing.Cursor != 2 || typing.Options[2].Label != "xy" || typing.Question != "Which colour?" {
		t.Errorf("typing = %+v", typing)
	}

	multi := Parse("claude", fixture(t, "claude_358_question_multi"))
	check(t, multi, want{
		title: "Ask · Sizes", question: "Which sizes?", layout: LayoutList, cursor: 0, cancelable: true, multi: true,
		labels: []string{"Small", "Medium", "Large", "Type something else", "Submit"},
	})
	if !multi.Options[4].Submit || !multi.Options[3].Input || multi.Options[2].Detail != "Large size" {
		t.Errorf("multi options = %+v", multi.Options)
	}
	written := Parse("claude", fixture(t, "claude_358_question_multi_typing"))
	onSubmit := Parse("claude", fixture(t, "claude_358_question_multi_cursor_submit"))
	if written == nil || onSubmit == nil || written.Cursor != 3 || onSubmit.Cursor != 4 || written.ID != onSubmit.ID {
		t.Fatalf("typed = %+v, on Submit = %+v", written, onSubmit)
	}
	if !*written.Options[0].Checked || *written.Options[1].Checked || !*written.Options[3].Checked || written.Options[3].Label != "xy" {
		t.Errorf("typed options = %+v", written.Options)
	}

	check(t, Parse("claude", fixture(t, "claude_358_question_steps_q1")), want{
		question: "Which colour?", layout: LayoutList, cursor: 0, cancelable: true,
		labels: []string{"Red", "Blue", "Type something else"}, steps: []string{"Colour", "Sizes"},
	})
	second := Parse("claude", fixture(t, "claude_358_question_steps_q2"))
	check(t, second, want{
		question: "Which sizes?", layout: LayoutList, cursor: 0, cancelable: true, multi: true,
		labels: []string{"Small", "Medium", "Large", "Type something else", "Next"}, steps: []string{"Colour", "Sizes"},
	})
	if !second.Steps[0].Done || second.Steps[1].Done || !second.Options[4].Submit {
		t.Errorf("second = %+v", second)
	}
	// A ticked box marks the question's own tab too: still the same dialog.
	toggled := Parse("claude", fixture(t, "claude_358_question_steps_q2_toggled"))
	next := Parse("claude", fixture(t, "claude_358_question_steps_q2_cursor_next"))
	if toggled == nil || next == nil || toggled.ID != second.ID || next.ID != second.ID || next.Cursor != 4 || !*toggled.Options[2].Checked || !toggled.Steps[1].Done {
		t.Errorf("toggled = %+v, next = %+v", toggled, next)
	}

	check(t, Parse("claude", fixture(t, "claude_358_question_review")), want{
		title: "Review your answers", context: "Colour:  Blue\nSizes:   Large",
		layout: LayoutList, cursor: 0, cancelable: true,
		labels: []string{"Submit answers", "Cancel"}, steps: []string{"Colour", "Sizes"},
	})
}

// An answer or a header with a question mark in it is neither the title nor the
// question of its page.
func TestParseClaude358QuestionMarks(t *testing.T) {
	review := strings.Replace(fixture(t, "claude_358_question_review"), "Blue", "Why?", 1)
	if got := Parse("claude", review); got == nil || got.Title != "Review your answers" || got.Question != "" || got.Context != "Colour:  Why?\nSizes:   Large" {
		t.Errorf("review = %+v", got)
	}
	single := strings.Replace(fixture(t, "claude_358_question_single"), "Word rule", "Proceed?", 1)
	if got := Parse("claude", single); got == nil || got.Title != "Ask · Proceed?" || Question("claude", got) == nil {
		t.Errorf("single = %+v", got)
	}
}

func TestParseClaude358OtherDialogs(t *testing.T) {
	bash := Parse("claude", fixture(t, "claude_358_bash"))
	if bash == nil || bash.Request == nil || bash.Request.Command != "touch hello.txt && mkdir made && mv hello.txt made/" || len(bash.Options) != 4 {
		t.Errorf("bash = %+v", bash)
	}
	check(t, Parse("claude", fixture(t, "claude_358_plan")), want{
		question: "Would you like to proceed?", layout: LayoutList, cursor: 0, cancelable: true,
		labels: []string{"Yes, and use auto mode", "Yes, manually approve edits", "Tell Claude what to change"},
	})
}

func TestParseClaudePlanApproval(t *testing.T) {
	got := Parse("claude", fixture(t, "claude_plan"))
	check(t, got, want{
		question: "Claude has written up a plan and is ready to execute. Would you like to proceed?",
		layout:   LayoutList, cursor: 0,
		labels: []string{"Yes, and use auto mode", "Yes, manually approve edits", "Tell Claude what to change"},
	})
	if !got.Options[2].Input {
		t.Error("Tell Claude what to change takes text")
	}
	again := Parse("claude", fixture(t, "claude_plan_again"))
	if again == nil || again.ID != got.ID {
		t.Errorf("the same dialog shown twice must fingerprint the same")
	}
	typing := Parse("claude", fixture(t, "claude_plan_typing"))
	if typing == nil || typing.Cursor != 2 || typing.Options[2].Label != "Use printf instead of echo" {
		t.Fatalf("typed feedback row = %+v", typing)
	}
}

func TestParseCodexCommand(t *testing.T) {
	got := Parse("codex", fixture(t, "codex_command"))
	check(t, got, want{
		question: "Would you like to run the following command?",
		context:  "$ touch b.txt",
		layout:   LayoutList, cursor: 0, cancelable: true,
		labels: []string{
			"Yes, proceed",
			"Yes, and don't ask again for commands that start with `touch b.txt`",
			"No, and tell Codex what to do differently",
		},
	})
	for i, hk := range []string{"y", "p", "esc"} {
		if got.Options[i].Hotkey != hk {
			t.Errorf("option %d hotkey = %q, want %q", i, got.Options[i].Hotkey, hk)
		}
	}
	if strings.Contains(got.Context, "Running") {
		t.Errorf("context reaches into the transcript: %q", got.Context)
	}
}

func TestParseCodexTrust(t *testing.T) {
	// Codex's trust dialog defaults to "Trust and continue": the old fixed
	// down+enter mapping would have picked "Back to Agent Command Center".
	got := Parse("codex", fixture(t, "codex_trust"))
	check(t, got, want{
		title:    "Folder access",
		question: "Trust this folder? Codex can read, edit, and run files here, subject to your permission settings. Folder settings can run code automatically, even without a model request. Continue only if you trust these files. Your trust decision will be saved.",
		context:  "/home/dev/sandbox4",
		layout:   LayoutList, cursor: 0, cancelable: true,
		labels: []string{"Trust and continue", "Back to Agent Command Center"},
	})

	// In a worktree, Codex also names the repository that will be trusted.
	worktree := Parse("codex", fixture(t, "codex_179_trust"))
	check(t, worktree, want{
		title: "Folder access", question: got.Question,
		context: "Trusting will apply to the repository root:\n/tmp/platform-smoke-Ab12Cd/repo",
		layout:  LayoutList, cursor: 0, cancelable: true,
		labels: []string{"Trust and continue", "Back to Agent Command Center"},
	})
}

// The MCP tool-call approval of Codex 0.172 (captured through herdr from a
// session calling a stdio and an http MCP server, without
// default_tools_approval_mode). Codex draws it as a form on its own
// background panel: a "Field 1/1" progress line, the question, the call's
// arguments, then options with a column-aligned description.
func TestParseCodexMCPToolApproval(t *testing.T) {
	labels := []string{"Allow", "Allow for this session", "Always allow", "Cancel"}
	details := []string{
		"Run the tool and continue",
		"Run the tool and remember this choice for this session",
		"Run the tool and remember this choice for future tool calls",
		"Cancel this tool call",
	}
	got := Parse("codex", fixture(t, "codex_mcp_tool"))
	check(t, got, want{
		question: `Allow the probe-stdio MCP server to run tool "stdio_echo"?`,
		context:  "text: hello stdio_echo",
		layout:   LayoutList, cursor: 0, cancelable: true,
		labels: labels,
	})
	if got.Context != "text: hello stdio_echo" {
		t.Errorf("context reaches outside the dialog: %q", got.Context)
	}
	for i, d := range details {
		if got.Options[i].Detail != d {
			t.Errorf("option %d detail = %q, want %q", i, got.Options[i].Detail, d)
		}
	}

	// Moving the cursor redraws the progress line as "Field 1/1 (1 required
	// unanswered)". The dialog must keep its id, or the answer flow reports
	// that it changed while the highlight was moving.
	moved := Parse("codex", fixture(t, "codex_mcp_tool_moved"))
	check(t, moved, want{
		question: got.Question, context: got.Context,
		layout: LayoutList, cursor: 1, cancelable: true,
		labels: labels,
	})
	if moved.ID != got.ID {
		t.Error("moving the highlight changed the fingerprint")
	}

	// The next call's approval, with the first call's "+ Show details" in
	// the transcript within reach above the panel.
	http := Parse("codex", fixture(t, "codex_mcp_tool_http"))
	check(t, http, want{
		question: `Allow the probe-http MCP server to run tool "http_echo"?`,
		context:  "text: hello http_echo",
		layout:   LayoutList, cursor: 0, cancelable: true,
		labels: labels,
	})
	if http.Context != "text: hello http_echo" {
		t.Errorf("context reaches outside the dialog: %q", http.Context)
	}
	if http.ID == got.ID {
		t.Error("approvals for different tools share a fingerprint")
	}

	// Without styling the description column is still split off.
	plain := Parse("codex", Plain(fixture(t, "codex_mcp_tool")))
	if plain == nil {
		t.Fatal("plain capture not parsed")
	}
	for i, l := range labels {
		if plain.Options[i].Label != l || plain.Options[i].Detail != details[i] {
			t.Errorf("plain option %d = %q / %q, want %q / %q", i, plain.Options[i].Label, plain.Options[i].Detail, l, details[i])
		}
	}
}

func TestParseOpenCodePermissionButtons(t *testing.T) {
	got := Parse("opencode", fixture(t, "opencode_permission"))
	check(t, got, want{
		title: "Permission required", context: "$ touch c.txt",
		layout: LayoutButtons, cursor: 0,
		labels: []string{"Allow once", "Always allow", "Reject"},
	})
	moved := Parse("opencode", fixture(t, "opencode_permission_reject_selected"))
	if moved == nil || moved.Cursor != 2 {
		t.Fatalf("highlighted Reject not found: %+v", moved)
	}
	if moved.ID != got.ID {
		t.Error("moving the highlight changed the fingerprint")
	}
	// The same buttons asking about another command are another dialog: an
	// answer meant for the first must not land on the second.
	other := Parse("opencode", strings.ReplaceAll(fixture(t, "opencode_permission"), "touch c.txt", "rm -rf build"))
	if other == nil || other.Context != "$ rm -rf build" {
		t.Fatalf("other command not parsed: %+v", other)
	}
	if other.ID == got.ID {
		t.Error("permission requests for different commands share a fingerprint")
	}
}

func TestParseOpenCode26Permissions(t *testing.T) {
	for name, context := range map[string]string{
		"opencode_26_permission": "$ touch sample.txt",
		"opencode_26_edit":       "→ Edit README.md\n\n1 - # smoke\n1 + # Example",
	} {
		t.Run(name, func(t *testing.T) {
			raw := fixture(t, name)
			check(t, Parse("opencode", raw), want{
				title: "Permission required", context: context,
				layout: LayoutButtons, cursor: 0,
				labels: []string{"Allow once", "Always allow", "Reject"},
			})
			if d := Parse("opencode", sgrRE.ReplaceAllString(raw, "")); d == nil || d.Cursor != -1 {
				t.Errorf("without styling the selected button is unknown, got %+v", d)
			}
		})
	}
}

func TestParseOpenCode27Permissions(t *testing.T) {
	for name, context := range map[string]string{
		"opencode_27_permission": "$ touch sample.txt",
		"opencode_27_edit":       "→ Edit README.md\n\n1 - # smoke\n1 + # Example",
		"opencode_27_write":      "→ Edit notes.txt\n\n1 + hello",
		"opencode_27_fetch":      "% WebFetch https://example.com\n\nURL: https://example.com",
	} {
		t.Run(name, func(t *testing.T) {
			check(t, Parse("opencode", fixture(t, name)), want{
				title: "Permission required", context: context,
				layout: LayoutButtons, cursor: 0,
				labels: []string{"Allow once", "Always allow", "Reject"},
			})
		})
	}
}

func TestParseOpenCodeQuestions(t *testing.T) {
	steps := Parse("opencode", fixture(t, "opencode_27_question_steps_q2"))
	check(t, steps, want{
		title: "Questions", question: "Which sizes?",
		layout: LayoutList, cursor: 0, cancelable: true, multi: true,
		labels: []string{"Small", "Medium", "Large", "Type your own answer"},
		steps:  []string{"Color", "Sizes"},
	})

	one := Parse("opencode", fixture(t, "opencode_26_question"))
	check(t, one, want{
		title: "Questions", question: "Which color?",
		layout: LayoutList, cursor: 0, cancelable: true,
		labels: []string{"Red", "Blue", "Type your own answer"},
	})

	single := Parse("opencode", fixture(t, "opencode_question_single"))
	check(t, single, want{
		title: "Questions", question: "Which color should the button be?",
		layout: LayoutList, cursor: 0, cancelable: true,
		labels: []string{"Red", "Blue", "Green", "Type your own answer"},
		steps:  []string{"Color", "Extras"},
	})
	if single.Options[0].Detail != "warm" || !single.Options[3].Input {
		t.Errorf("options = %+v", single.Options)
	}

	multi := Parse("opencode", fixture(t, "opencode_question_multi"))
	check(t, multi, want{
		title: "Questions", question: "Which extras do you want?",
		layout: LayoutList, cursor: 0, cancelable: true, multi: true,
		labels: []string{"Shadow", "Rounded corners", "Icon", "Type your own answer"},
		steps:  []string{"Color", "Extras"},
	})

	// OpenCode draws no cursor glyph: the highlighted row is found from its
	// color, and ticked rows are not mistaken for it.
	toggled := Parse("opencode", fixture(t, "opencode_question_multi_toggled"))
	if toggled == nil || toggled.Cursor != 2 {
		t.Fatalf("cursor = %+v, want 2", toggled)
	}
	if !*toggled.Options[0].Checked || *toggled.Options[1].Checked || !*toggled.Options[2].Checked {
		t.Errorf("checkbox states = %+v", toggled.Options)
	}
	if toggled.ID != multi.ID {
		t.Error("toggling changed the fingerprint")
	}

	review := Parse("opencode", fixture(t, "opencode_question_review"))
	check(t, review, want{
		title: "Questions", context: "Color: Blue\nExtras: Shadow, Icon",
		layout: LayoutConfirm, cursor: 0, cancelable: true,
		labels: []string{"Submit"},
		steps:  []string{"Color", "Extras"},
	})
}

func TestParseIgnoresScreensWithoutADialog(t *testing.T) {
	if got := Parse("opencode", fixture(t, "opencode_idle")); got != nil {
		t.Fatalf("idle OpenCode parsed as %+v", got)
	}
	cases := map[string]string{
		"empty": "",
		// A numbered list in the agent's reply above an idle input box is
		// history, not a question.
		"history list": strings.Join([]string{
			"● Here is the plan:",
			"  1. Read the config",
			"  2. Patch the loader",
			"  3. Run the tests",
			"",
			"✻ Worked for 12s",
			"",
			"─────────────────────────────────────────────",
			"❯ ",
			"─────────────────────────────────────────────",
			"  ⏵⏵ auto mode on (shift+tab to cycle)",
			"  ~/dev/platform",
			"  status line",
			"  another status line",
			"  more",
			"  even more",
			"  last",
		}, "\n"),
		// Claude's idle input with a placeholder is one marked row, not a list.
		"idle placeholder": strings.Join([]string{
			"─────────────────────────────────────────────",
			`❯ Try "refactor <filepath>"`,
			"─────────────────────────────────────────────",
			"  ⏸ manual mode on · ? for shortcuts",
		}, "\n"),
		"lone option": "Pick one\n❯ 1. Only choice\n\nEnter to select",
	}
	for name, text := range cases {
		if got := Parse("claude", text); got != nil {
			t.Errorf("%s: parsed as %+v", name, got)
		}
	}
}

// Asking accepts the captured dialogs that draw a key hint under their options
// and returns what Parse returns for them. Claude's plan approval and answer
// review draw none, so Asking leaves them out; herdr reports both blocked.
func TestAskingAcceptsDialogsWithAKeyHint(t *testing.T) {
	for _, name := range []string{"claude_plan", "claude_question_review"} {
		if got := Asking("claude", fixture(t, name)); got != nil {
			t.Errorf("%s: no key hint, but Asking returned %+v", name, got)
		}
	}
	cases := map[string]string{
		"agy_trust":                           "agy",
		"agy_question_single":                 "agy",
		"agy_question_multi":                  "agy",
		"claude_bash":                         "claude",
		"claude_external_imports":             "claude",
		"claude_question_multi":               "claude",
		"claude_question_multi_cursor_submit": "claude",
		"claude_question_single":              "claude",
		"claude_trust":                        "claude",
		"codex_command":                       "codex",
		"codex_trust":                         "codex",
		"opencode_permission":                 "opencode",
		"opencode_question_multi":             "opencode",
		"opencode_question_review":            "opencode",
		"opencode_question_single":            "opencode",
	}
	for name, agent := range cases {
		capture := fixture(t, name)
		got := Asking(agent, capture)
		if got == nil {
			t.Errorf("%s: Asking returned nil", name)
			continue
		}
		if want := Parse(agent, capture); got.ID != want.ID {
			t.Errorf("%s: Asking id %s, Parse id %s", name, got.ID, want.ID)
		}
	}
}

// Without a key hint under the options a list is not taken for a question the
// agent waits on, even where Parse finds one.
func TestAskingIgnoresListsWithoutAKeyHint(t *testing.T) {
	if got := Asking("claude", fixture(t, "claude_idle_prompt")); got != nil {
		t.Fatalf("idle Claude with a typed prompt parsed as %+v", got)
	}
	if got := Asking("opencode", fixture(t, "opencode_idle")); got != nil {
		t.Fatalf("idle OpenCode parsed as %+v", got)
	}
	cases := map[string]string{
		"no footer": "Do you want to trust this folder?\n❯ 1. Yes, proceed\n  2. No, exit",
		// "center" and "entered" are not the Enter key.
		"word inside another": strings.Join([]string{
			"Steps:",
			"❯ 1. Center the logo",
			"  2. Update the header",
			"",
			"Text entered by the user stays centered",
		}, "\n"),
		// The hint is too far below to belong to the list.
		"hint far below": strings.Join([]string{
			"● Done:",
			"  1. Read the config",
			"  2. Patch the loader",
			"✻ Worked for 12s",
			"─────────────────────────────────────────────",
			"❯ ",
			"─────────────────────────────────────────────",
			"  ⏵⏵ auto mode on (shift+tab to cycle)",
			"  ~/dev/platform",
			"  press esc to interrupt",
		}, "\n"),
	}
	for name, text := range cases {
		if got := Asking("claude", text); got != nil {
			t.Errorf("%s: Asking returned %+v", name, got)
		}
	}
	if Parse("claude", cases["no footer"]) == nil {
		t.Fatal("Parse should still read the list without a footer")
	}
}

func TestParseAgyTrust(t *testing.T) {
	got := Parse("agy", fixture(t, "agy_trust"))
	check(t, got, want{
		title:    "Accessing workspace",
		question: "Do you trust the contents of this project?",
		context:  "/tmp/demo-project\n\nAntigravity CLI requires permission to read, edit, and execute files here.",
		layout:   LayoutList,
		cursor:   0,
		labels:   []string{"Yes, I trust this folder", "No, exit"},
	})
	moved := Parse("agy", fixture(t, "agy_trust_moved"))
	if moved == nil || moved.Cursor != 1 || moved.ID != got.ID {
		t.Fatalf("agy_trust_moved = %+v (want cursor 1, id %s)", moved, got.ID)
	}
	narrow := Parse("agy", fixture(t, "agy_trust_narrow"))
	if narrow == nil || narrow.Cursor != 0 || narrow.ID != got.ID || narrow.Question != got.Question {
		t.Fatalf("agy_trust_narrow = %+v (want cursor 0, id %s, question %q)", narrow, got.ID, got.Question)
	}
}

// Antigravity CLI asks before a command when it is not in auto mode.
func TestParseAgyCommand(t *testing.T) {
	check(t, Parse("agy", fixture(t, "agy_166_command")), want{
		title: "Requesting permission for", question: "Run this command?",
		context: "touch sample.txt",
		layout:  LayoutList, cursor: 0, cancelable: true,
		labels: []string{
			"Yes, run command",
			"Yes, and always allow in this conversation for commands that start with 'touch'",
			"Yes, and always allow for commands that start with 'touch' (Persist to settings.json)",
			"No, cancel",
		},
	})
}

// Ask first makes Antigravity CLI ask before a file edit and a new file.
func TestParseAgyFileWrites(t *testing.T) {
	edit := want{
		title: "/home/user/project/README.md  +1 -1", question: "Accept this file edit?",
		context: "1  -  hello\n1  +  goodbye",
		layout:  LayoutList, cursor: 0, cancelable: true,
		labels: []string{"Yes, accept this change", "No, reject this change"},
	}
	create := want{
		title: "/home/user/project/notes.txt  +1", question: "Allow creation of this file?",
		context: "1  +  hi",
		layout:  LayoutList, cursor: 0, cancelable: true,
		labels: []string{"Yes, allow creation", "No, deny creation"},
	}
	check(t, Parse("agy", fixture(t, "agy_166_edit")), edit)
	check(t, Asking("agy", fixture(t, "agy_166_edit")), edit)
	check(t, Parse("agy", fixture(t, "agy_166_create")), create)
	check(t, Asking("agy", fixture(t, "agy_166_create")), create)
}

func TestParseAgyQuestions(t *testing.T) {
	single := Parse("agy", fixture(t, "agy_question_single"))
	check(t, single, want{
		question:   "Question 1/1: Which color should the demo button use?",
		layout:     LayoutList,
		cursor:     0,
		cancelable: true,
		labels:     []string{"Blue", "Green", "Amber", "Write-in..."},
	})
	if !single.Options[3].Input || single.Options[0].Input {
		t.Errorf("single input flags = %+v", single.Options)
	}

	writein := Parse("agy", fixture(t, "agy_question_single_writein"))
	if writein == nil || writein.Cursor != 3 || writein.ID != single.ID || !writein.Options[3].Input {
		t.Fatalf("agy_question_single_writein = %+v (want cursor 3, id %s)", writein, single.ID)
	}

	singleTyping := Parse("agy", fixture(t, "agy_question_single_typing"))
	check(t, singleTyping, want{
		question:   "Question 1/1: Which color should the demo button use?",
		layout:     LayoutList,
		cursor:     3,
		cancelable: true,
		labels:     []string{"Blue", "Green", "Amber", "Write-in..."},
	})

	multi := Parse("agy", fixture(t, "agy_question_multi"))
	check(t, multi, want{
		question:   "Question 1/1: Which toppings do you want?",
		layout:     LayoutList,
		cursor:     0,
		cancelable: true,
		multi:      true,
		labels:     []string{"Cheese", "Olives", "Peppers", "Write-in..."},
	})
	for i := range 3 {
		if multi.Options[i].Checked == nil || *multi.Options[i].Checked {
			t.Errorf("option %d checked = %v, want false", i, multi.Options[i].Checked)
		}
	}
	if multi.Options[3].Checked != nil || !multi.Options[3].Input {
		t.Errorf("Write-in option = %+v, want non-checkbox input", multi.Options[3])
	}

	toggled := Parse("agy", fixture(t, "agy_question_multi_toggled"))
	if toggled == nil || toggled.ID != multi.ID {
		t.Fatalf("agy_question_multi_toggled = %+v (want id %s)", toggled, multi.ID)
	}
	if toggled.Options[0].Checked == nil || !*toggled.Options[0].Checked {
		t.Errorf("toggled option 0 = %+v, want checked", toggled.Options[0])
	}
	if toggled.Options[1].Checked == nil || *toggled.Options[1].Checked {
		t.Errorf("toggled option 1 = %+v, want unchecked", toggled.Options[1])
	}

	multiTyping := Parse("agy", fixture(t, "agy_question_multi_typing"))
	check(t, multiTyping, want{
		question:   "Question 1/1: Which toppings do you want?",
		layout:     LayoutList,
		cursor:     3,
		cancelable: true,
		multi:      true,
		labels:     []string{"Cheese", "Olives", "Peppers", "Write-in..."},
	})
	for i := range 3 {
		if multiTyping.Options[i].Checked == nil || !*multiTyping.Options[i].Checked {
			t.Errorf("multiTyping option %d checked = %v, want true", i, multiTyping.Options[i].Checked)
		}
	}

	narrow := Parse("agy", fixture(t, "agy_question_multi_narrow"))
	if narrow == nil || narrow.ID != multi.ID || !narrow.Multi || len(narrow.Options) != 4 {
		t.Fatalf("agy_question_multi_narrow = %+v (want id %s, multi, 4 options)", narrow, multi.ID)
	}

	q1 := Parse("agy", fixture(t, "agy_question_steps_q1"))
	check(t, q1, want{
		question:   "Question 1/3: Which color theme?",
		layout:     LayoutList,
		cursor:     0,
		cancelable: true,
		labels:     []string{"Light", "Dark", "Write-in..."},
	})
	q2 := Parse("agy", fixture(t, "agy_question_steps_q2"))
	check(t, q2, want{
		question:   "Question 2/3: Which features?",
		layout:     LayoutList,
		cursor:     0,
		cancelable: true,
		multi:      true,
		labels:     []string{"Search", "Export", "Alerts", "Write-in..."},
	})
	q3 := Parse("agy", fixture(t, "agy_question_steps_q3"))
	check(t, q3, want{
		question:   "Question 3/3: Which layout?",
		layout:     LayoutList,
		cursor:     0,
		cancelable: true,
		labels:     []string{"Compact", "Cozy", "Write-in..."},
	})
	if q1.ID == q2.ID || q2.ID == q3.ID {
		t.Errorf("step question IDs collide: %s %s %s", q1.ID, q2.ID, q3.ID)
	}

	answered := Parse("agy", fixture(t, "agy_question_steps_answered"))
	check(t, answered, want{
		question:   "Question 1/2: Which color theme?",
		layout:     LayoutList,
		cursor:     0,
		cancelable: true,
		labels:     []string{"✓ Light", "Dark", "Write-in..."},
	})

	writeinAnswered := Parse("agy", fixture(t, "agy_question_steps_writein_answered"))
	check(t, writeinAnswered, want{
		question:   "Question 2/3: Which features?",
		layout:     LayoutList,
		cursor:     3,
		cancelable: true,
		multi:      true,
		labels:     []string{"Search", "Export", "Alerts", "✓ Basil"},
	})
}

func TestParseAgyFileAccess(t *testing.T) {
	render := func(path, footer string) string {
		return strings.Join([]string{
			"File access",
			strings.Repeat("─", 80),
			"",
			"Read: " + path,
			"",
			"Allow access to this file?",
			"> 1. Yes, allow access",
			"  2. No, deny access",
			"",
			"  ↑/↓ Navigate",
			footer,
		}, "\n")
	}

	const longPath = "/tmp/demo-platform/worktrees/tsk_demo_long_worktree_path_example/.git"
	longScreen := render(longPath, "esc to cancel   auto · Gemini Helium · xhigh · ⚑ 1 needs you")
	wantLong := want{
		title:      "File access",
		context:    "Read: " + longPath,
		question:   "Allow access to this file?",
		layout:     LayoutList,
		cursor:     0,
		cancelable: true,
		labels:     []string{"Yes, allow access", "No, deny access"},
	}
	check(t, Parse("agy", longScreen), wantLong)
	check(t, Asking("agy", longScreen), wantLong)

	const shortPath = "/tmp/demo/.git"
	shortScreen := render(shortPath, "esc to can  ⚑ 1 needs you")
	wantShort := want{
		title:      "File access",
		context:    "Read: " + shortPath,
		question:   "Allow access to this file?",
		layout:     LayoutList,
		cursor:     0,
		cancelable: true,
		labels:     []string{"Yes, allow access", "No, deny access"},
	}
	check(t, Parse("agy", shortScreen), wantShort)
	check(t, Asking("agy", shortScreen), wantShort)
}

func TestParsePlainTextFallback(t *testing.T) {
	// Without ANSI the parser still finds options; continuation rows become
	// details because there is no style to tell them apart.
	text := strings.Join([]string{
		"Do you want to trust this folder?",
		"❯ 1. Yes, proceed",
		"     Recommended",
		"  2. No, exit",
		"",
		"Enter to confirm · Esc to cancel",
	}, "\n")
	got := Parse("claude", text)
	check(t, got, want{
		question: "Do you want to trust this folder?", layout: LayoutList, cursor: 0, cancelable: true,
		labels: []string{"Yes, proceed", "No, exit"},
	})
	if got.Options[0].Detail != "Recommended" {
		t.Errorf("detail = %q", got.Options[0].Detail)
	}
	moved := Parse("claude", strings.Replace(strings.Replace(text, "❯ 1.", "  1.", 1), "  2. No", "❯ 2. No", 1))
	if moved == nil || moved.Cursor != 1 || moved.ID != got.ID {
		t.Fatalf("moved cursor = %+v", moved)
	}
}
