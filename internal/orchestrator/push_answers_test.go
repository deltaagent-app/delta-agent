package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
)

// TestQuickAnswersOnCapturedDialogs runs the button rule over the dialogs the
// agent CLIs really draw (internal/prompt/testdata): permission prompts get
// their "allow once" and "no", two-option prompts both options, and
// questions, plans and forms none.
func TestQuickAnswersOnCapturedDialogs(t *testing.T) {
	cases := map[string][]string{
		"claude_bash.ansi":             {"Yes", "No"},
		"claude_external_imports.ansi": {"No, disable external imports", "Yes, allow external imports"},
		"claude_trust.ansi":            {"No, exit", "Yes, I trust this folder"},
		"codex_command.ansi":           {"Yes, proceed", "No, and tell Codex what to do differently"},
		"codex_mcp_tool.ansi":          {"Allow", "Cancel"},
		"codex_trust.ansi":             {"Trust and continue", "Back to Agent Command Center"},
		"opencode_permission.ansi":     {"Allow once", "Reject"},
		// A plan's last option takes text; a question offers "Type
		// something"; multi-select, review steps and a lone Submit are
		// forms. None of them is a simple approval.
		"claude_plan.ansi":              nil,
		"claude_question_single.ansi":   nil,
		"claude_question_multi.ansi":    nil,
		"claude_question_review.ansi":   nil,
		"opencode_question_single.ansi": nil,
		"opencode_question_multi.ansi":  nil,
		"opencode_question_review.ansi": nil,
	}
	for file, want := range cases {
		t.Run(file, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "prompt", "testdata", file))
			if err != nil {
				t.Fatal(err)
			}
			agent := strings.SplitN(file, "_", 2)[0]
			d := prompt.Parse(agent, string(raw))
			if d == nil {
				t.Fatalf("%s does not parse as a dialog", file)
			}
			got := quickAnswers(d)
			if want == nil {
				if got != nil {
					t.Fatalf("buttons %+v on a dialog that is not a simple approval", got)
				}
				return
			}
			if got == nil || got.ID != d.ID || len(got.Actions) != len(want) {
				t.Fatalf("buttons = %+v, want %q for dialog %s", got, want, d.ID)
			}
			for i, a := range got.Actions {
				if a.Label != want[i] || d.Options[a.Option].Label != want[i] {
					t.Fatalf("button %d = %+v (option %q), want %q", i, a, d.Options[a.Option].Label, want[i])
				}
			}
		})
	}
}

func TestQuickAnswersRefusesWhatCannotBeSteered(t *testing.T) {
	yesNo := func() *model.Dialog {
		return &model.Dialog{ID: "abc", Layout: prompt.LayoutList, Cursor: 0, Options: []model.DialogOption{
			{Index: 0, Label: "Yes"}, {Index: 1, Label: "No"},
		}}
	}
	if quickAnswers(yesNo()) == nil {
		t.Fatal("a plain yes/no dialog gets no buttons")
	}
	checked := false
	for name, mutate := range map[string]func(*model.Dialog){
		"no id":          func(d *model.Dialog) { d.ID = "" },
		"cursor unseen":  func(d *model.Dialog) { d.Cursor = -1 },
		"confirm layout": func(d *model.Dialog) { d.Layout = prompt.LayoutConfirm },
		"multi-select":   func(d *model.Dialog) { d.Multi = true },
		"question steps": func(d *model.Dialog) { d.Steps = []model.DialogStep{{Label: "Colour"}} },
		"one option":     func(d *model.Dialog) { d.Options = d.Options[:1] },
		"input option":   func(d *model.Dialog) { d.Options[1].Input = true },
		"submit row":     func(d *model.Dialog) { d.Options[1].Submit = true },
		"checkbox":       func(d *model.Dialog) { d.Options[0].Checked = &checked },
		"blank label":    func(d *model.Dialog) { d.Options[1].Label = " " },
		"five options": func(d *model.Dialog) {
			for i := 2; i < 5; i++ {
				d.Options = append(d.Options, model.DialogOption{Index: i, Label: "More"})
			}
		},
	} {
		d := yesNo()
		mutate(d)
		if got := quickAnswers(d); got != nil {
			t.Errorf("%s: buttons %+v", name, got)
		}
	}
	if quickAnswers(nil) != nil {
		t.Error("nil dialog: buttons")
	}

	long := yesNo()
	long.Options[0].Label = strings.Repeat("Yes, and don't ask again ", 10)
	if got := quickAnswers(long); len(got.Actions[0].Label) > pushActionLabelMax {
		t.Errorf("label of %d bytes, want at most %d", len(got.Actions[0].Label), pushActionLabelMax)
	}
}

func TestPushCarriesAnswerButtonsOnlyForNeedsInput(t *testing.T) {
	o, st := newWebhookOrchestrator(t, nil)
	createWebhookTask(t, st, "tsk_btn", model.TaskRunning)
	task, err := st.GetTask(t.Context(), "tsk_btn")
	if err != nil {
		t.Fatal(err)
	}
	dialog := &model.Dialog{ID: "f00d", Title: "Bash command", Question: "Do you want to proceed?",
		Layout: prompt.LayoutList, Options: []model.DialogOption{
			{Index: 0, Label: "Yes"}, {Index: 1, Label: "Yes, and don't ask again"}, {Index: 2, Label: "No"},
		}}

	var push pushMessage
	mustRoundTrip(t, o.taskOutbound(config.WebhookEventNeedsInput, task, model.TaskNeedsInput, "", nil, dialog).payload(formatWebPush), &push)
	if push.Dialog == nil || push.Dialog.ID != "f00d" || len(push.Dialog.Actions) != 2 ||
		push.Dialog.Actions[0] != (pushAction{Option: 0, Label: "Yes"}) ||
		push.Dialog.Actions[1] != (pushAction{Option: 2, Label: "No"}) {
		t.Fatalf("needs_input push dialog = %+v", push.Dialog)
	}

	// Only the push format carries them.
	var generic map[string]any
	mustRoundTrip(t, o.taskOutbound(config.WebhookEventNeedsInput, task, model.TaskNeedsInput, "", nil, dialog).payload(config.WebhookFormatGeneric), &generic)
	if _, ok := generic["dialog"]; ok {
		t.Fatalf("generic payload carries the dialog: %+v", generic)
	}

	// A review has nothing to answer.
	push = pushMessage{}
	mustRoundTrip(t, o.taskOutbound(config.WebhookEventReview, task, model.TaskReview, "", nil, nil).payload(formatWebPush), &push)
	if push.Dialog != nil {
		t.Fatalf("review push dialog = %+v", push.Dialog)
	}
}

func TestNoticeDialogMasksOptionLabels(t *testing.T) {
	m := newSecretMasker([]maskedValue{{"s3cr3t-token-value", "[secret API_TOKEN]"}})
	d := &model.Dialog{ID: "f00d", Question: "Run curl -H s3cr3t-token-value?", Options: []model.DialogOption{
		{Index: 0, Label: "Yes"}, {Index: 1, Label: "Yes, and don't ask again for curl -H s3cr3t-token-value"},
	}}
	got := maskDialog(m, d)
	if strings.Contains(got.Question, "s3cr3t") || strings.Contains(got.Options[1].Label, "s3cr3t") ||
		!strings.Contains(got.Options[1].Label, "[secret API_TOKEN]") {
		t.Fatalf("masked dialog = %+v", got)
	}
	if got.ID != "f00d" || !strings.Contains(d.Options[1].Label, "s3cr3t") {
		t.Fatalf("the fingerprint changed or the original was masked in place: %+v / %+v", got, d)
	}
}
