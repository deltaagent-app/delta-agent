package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/transcript"
)

// ErrDialogChanged reports that the dialog on screen is no longer the one the
// caller answered: the agent moved on, or the question was never the one the
// UI showed. Nothing was sent. The API maps it to 409 dialog_changed.
var ErrDialogChanged = errors.New("dialog changed")

const (
	// dialogReadLines is how much history is read when the visible screen
	// cannot be. The tallest dialogs (plan approval, multi-select with
	// descriptions) fit.
	dialogReadLines = 60
	// dialogReadTimeout bounds one agent.read.
	dialogReadTimeout = 3 * time.Second
	// dialogSettleTimeout is how long a key press may take to redraw the
	// dialog before the answer is abandoned.
	dialogSettleTimeout = 1500 * time.Millisecond
	// focusSettleTimeout is how long arrow presses may take to show on screen.
	// They are sent once and never repeated, so this is the whole budget.
	focusSettleTimeout = 3 * time.Second
	// agentStatusReadTimeout bounds one status read so a slow herdr call
	// cannot stall the event loop.
	agentStatusReadTimeout = 2 * time.Second
	// noteTailRunes is how much of a note that is longer than its field has to
	// be in view.
	noteTailRunes = 24
	// maxTypedAnswer caps free text typed into a dialog's input row.
	maxTypedAnswer = 4000
	// pendingPromptChars caps the plain dialog text kept for the dashboard.
	pendingPromptChars = 2000
)

// DialogAnswer is a choice on the dialog the UI showed. Exactly one of
// Option, Selected and Cancel is set.
type DialogAnswer struct {
	// DialogID is the dialog's fingerprint as shown to the user. The answer
	// is refused if the agent now shows a different dialog.
	DialogID string `json:"dialog_id"`
	// Option is the index of the option to choose in a single-choice dialog.
	Option *int `json:"option,omitempty"`
	// Selected lists the option indexes to leave checked (or fill in for a
	// non-checkbox input row) in a multi-select dialog before submitting it.
	// An empty list submits nothing checked.
	Selected []int `json:"selected,omitempty"`
	// Text is typed into the chosen (or checked) input option, such as
	// Claude's "Type something." or "Tell Claude what to change", or as the note
	// of an option that takes one.
	Text string `json:"text,omitempty"`
	// Cancel dismisses the dialog with Esc.
	Cancel bool `json:"cancel,omitempty"`
}

func (a *DialogAnswer) validate() error {
	a.DialogID = strings.TrimSpace(a.DialogID)
	if a.DialogID == "" {
		return fmt.Errorf("%w: dialog_id is required", ErrInvalid)
	}
	set := 0
	if a.Option != nil {
		set++
	}
	if a.Selected != nil {
		set++
	}
	if a.Cancel {
		set++
	}
	if set != 1 {
		return fmt.Errorf("%w: set exactly one of option, selected or cancel", ErrInvalid)
	}
	a.Text = oneLine(a.Text)
	if len([]rune(a.Text)) > maxTypedAnswer {
		return fmt.Errorf("%w: text is longer than %d characters", ErrInvalid, maxTypedAnswer)
	}
	return nil
}

// oneLine flattens text for an inline input row: a newline would submit it.
func oneLine(s string) string {
	return strings.TrimSpace(strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(s))
}

// liveAgent identifies the agent an answer is sent to.
type liveAgent struct {
	taskID string
	runID  string
	target string // agent name, or the pane id when the agent has none
	paneID string
	kind   string
	// unreported is set for a dialog herdr reports idle: it is read with
	// prompt.Asking and only the screen shows when it closes.
	unreported bool
	// transport is the run's, which says how the answer gets there.
	transport string
	// logged is set for an unreported question only the agent's log proves:
	// it is read with prompt.Parse while the log holds it open.
	logged bool
	// folderTrust is the remembered folder-trust approval answering the
	// dialog, nil for a person's answer or an auto-answer rule
	// (folder_trust.go).
	folderTrust *prompt.FolderTrust
	// rule is the auto-answer rule sending the answer, nil for a person's
	// (dialog_rules.go). The answer is recorded as the rule's, with request,
	// the request the rule allowed: the dialog's own, or what the agent's
	// log named for it in call, the agent's tool call (dialog_confirm.go).
	rule    *model.DialogRule
	request *model.DialogRequest
	call    string
}

// claimAnswer marks an answer in flight for taskID so two clicks cannot
// interleave their key presses on the same dialog.
func (o *Orchestrator) claimAnswer(taskID string) (liveAgent, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	if !ok {
		return liveAgent{}, conflict("task %s has no live agent", taskID)
	}
	if ar.answering {
		return liveAgent{}, conflict("an answer to this dialog is already being sent")
	}
	ar.answering = true
	target := ar.run.AgentName
	if target == "" {
		target = ar.run.PaneID
	}
	return liveAgent{
		taskID: taskID, runID: ar.run.ID, target: target,
		paneID: ar.run.PaneID, kind: ar.run.AgentKind, unreported: ar.unreported,
		logged: ar.unreported && ar.loggedQuestion, transport: ar.run.Transport,
	}, nil
}

func (o *Orchestrator) releaseAnswer(la liveAgent) {
	var deferred *herdr.AgentStatusEvent
	o.mu.Lock()
	if cur, ok := o.active[la.taskID]; ok && cur.run.ID == la.runID {
		cur.answering = false
		deferred, cur.deferredStatus = cur.deferredStatus, nil
	}
	o.mu.Unlock()
	if deferred == nil {
		return
	}
	// The answer settled the task from what it saw; a change since (the
	// agent finishing, or blocking again) still has to land. The held event
	// can be stale by now, so replay the agent's current status instead.
	ctx := context.Background()
	if status, err := o.agentStatus(ctx, la.target); err == nil {
		deferred.AgentStatus = status
	}
	o.onAgentStatus(ctx, *deferred)
}

// AnswerDialog answers the dialog the agent is showing with the option the
// user picked. It re-reads the screen first and refuses with
// ErrDialogChanged when the dialog is not the one the user saw. Navigation is
// verified against the redrawn screen before anything is confirmed, so a
// mis-read never presses Enter on the wrong option. Success means the dialog
// closed or the agent moved on to its next question.
func (o *Orchestrator) AnswerDialog(ctx context.Context, taskID string, ans DialogAnswer) error {
	if err := ans.validate(); err != nil {
		return err
	}
	if o.client() == nil {
		return ErrUnavailable
	}
	la, err := o.claimAnswer(taskID)
	if err != nil {
		return err
	}
	defer o.releaseAnswer(la)
	if err := o.answerClaimed(ctx, la, ans); err != nil {
		return err
	}
	o.personActsIn(ctx, taskID)
	return nil
}

// answerClaimed answers the dialog of the agent la, whose answer claim the
// caller holds: a person's through AnswerDialog, or a rule's.
func (o *Orchestrator) answerClaimed(ctx context.Context, la liveAgent, ans DialogAnswer) error {
	taskID := la.taskID
	status, err := o.agentStatus(ctx, la.target)
	if err != nil {
		return err
	}
	if status != "blocked" && !la.unreported {
		o.log.Info("dialog: answer refused", "task", taskID, "reason", "not blocked", "status", status)
		return conflict("the agent is not waiting for an answer (it is %s)", status)
	}
	d, plain, err := o.readDialog(ctx, la)
	if err != nil {
		return err
	}
	if d == nil || d.ID != ans.DialogID {
		o.log.Info("dialog: answer refused", "task", taskID, "reason", "dialog changed", "want", ans.DialogID, "shown", dialogID(d))
		o.setPending(taskID, la.runID, plain, d)
		o.publish(events.TaskNeedsInput, taskID, la.runID, 0)
		return fmt.Errorf("%w: the agent is showing a different dialog now; pick again", ErrDialogChanged)
	}

	request := o.requestOpen(taskID, la.runID, d.ID)
	summary, last, err := o.routeOf(la.transport).answer(ctx, la, d, ans)
	if err != nil {
		o.log.Info("dialog: answer not sent", "task", taskID, "dialog", d.ID, "cursor", d.Cursor, "err", err)
		o.capturePending(ctx, taskID, la.runID, la.target)
		o.keepNeedsInput(taskID, "answer not sent")
		return err
	}
	// The question is the agent's text and the answer may be typed: both are
	// masked before they reach the timeline, as is what a rule allowed.
	masker := o.maskerForTask(ctx, taskID)
	payload := map[string]any{
		"dialog": d.ID, "question": masker.Mask(dialogHeading(d)), "answer": masker.Mask(summary),
	}
	if request != "" {
		payload["request_id"] = request
	}
	if la.rule != nil {
		payload["by"] = "rule"
		payload["rule"] = la.rule.ID
		payload["rule_kind"] = la.rule.Kind
		payload["rule_match"] = la.rule.Match
		payload["rule_pattern"] = masker.Mask(la.rule.Pattern)
		if r := answeredRequest(la, d); r != nil {
			payload["request"] = r.Kind
			if r.Command != "" {
				payload["command"] = masker.Mask(r.Command)
			}
			if len(r.Paths) > 0 {
				paths := make([]string, len(r.Paths))
				for i, p := range r.Paths {
					paths[i] = masker.Mask(p)
				}
				payload["paths"] = paths
			}
			if r.URL != "" {
				payload["url"] = masker.Mask(r.URL)
			}
			if r.Server != "" {
				payload["server"] = masker.Mask(r.Server)
			}
			if r.Tool != "" {
				payload["tool"] = masker.Mask(r.Tool)
			}
		}
		if la.call != "" {
			// The agent's tool call that named what the screen showed.
			payload["call"] = la.call
		}
	} else if la.folderTrust != nil {
		payload["by"] = "folder_trust"
		payload["folder"] = masker.Mask(la.folderTrust.Path)
	}
	o.timeline(ctx, taskID, la.runID, "dialog.answer", payload)
	// Typing into an input row redraws it with the typed text, which gives
	// the same dialog a new fingerprint: both count as "still open".
	same := map[string]bool{d.ID: true}
	if last != nil {
		same[last.ID] = true
	}
	if d.Subagent {
		// Its view showed the request gone: the same one on screen now is
		// another subagent's.
		same = nil
	}
	if err := o.confirmAnswer(ctx, la, d, same, summary); err != nil {
		return err
	}
	if la.rule == nil && la.folderTrust == nil && ans.Option != nil {
		o.maybeRememberFolderTrust(ctx, la, d, *ans.Option)
	}
	return nil
}

// performAnswer drives the dialog to the requested answer and confirms it. It
// returns a short human summary of what was chosen and the dialog as last
// seen before confirming (nil when it was not re-read).
func (o *Orchestrator) performAnswer(ctx context.Context, la liveAgent, d *model.Dialog, ans DialogAnswer) (string, *model.Dialog, error) {
	if d.NotesOpen {
		// Whoever opened them is typing: any key would go into their text,
		// and Enter would submit it.
		return "", nil, conflict("the notes of this question are open in the terminal; finish the answer there")
	}
	switch {
	case ans.Cancel:
		if !d.Cancelable {
			return "", nil, fmt.Errorf("%w: this dialog cannot be dismissed", ErrInvalid)
		}
		if err := o.client().AgentSendKeys(ctx, la.target, []string{"esc"}); err != nil {
			return "", nil, err
		}
		return "Dismissed", nil, nil
	case ans.Selected != nil:
		if !d.Multi {
			return "", nil, fmt.Errorf("%w: selected is only valid for a multi-select dialog", ErrInvalid)
		}
		return o.answerMulti(ctx, la, d, ans.Selected, ans.Text)
	}

	idx := *ans.Option
	if idx < 0 || idx >= len(d.Options) {
		return "", nil, fmt.Errorf("%w: option %d does not exist", ErrInvalid, idx)
	}
	opt := d.Options[idx]
	if d.Subagent {
		return opt.Label, nil, o.answerSubagent(ctx, la, d, idx)
	}
	if d.Multi {
		if opt.Submit {
			return o.answerMulti(ctx, la, d, checkedIndexes(d), ans.Text)
		}
		if opt.Checked != nil {
			return "", nil, fmt.Errorf("%w: use selected to check options of a multi-select dialog", ErrInvalid)
		}
	}
	if opt.Input && ans.Text == "" {
		return "", nil, fmt.Errorf("%w: %q needs text", ErrInvalid, opt.Label)
	}
	if la.kind == transcript.AgentCodex && ans.Text != "" && !opt.Input && !opt.Note {
		// The row took a note when the card showed it. Without the words it
		// would be another answer.
		return "", nil, conflict("%q takes no note as it is on screen now; answer in the terminal", opt.Label)
	}
	d, err := o.focusOption(ctx, la, d, idx)
	if err != nil {
		return "", nil, err
	}
	summary := opt.Label
	if opt.Input || (opt.Note && ans.Text != "") {
		if d, err = o.typeIntoOption(ctx, la, d, idx, ans.Text); err != nil {
			return "", nil, err
		}
		summary = fmt.Sprintf("%s: %s", opt.Label, ans.Text)
	} else if opt.Note {
		return summary, d, o.chooseWithoutNote(ctx, la, d, idx)
	}
	if err := o.client().AgentSendKeys(ctx, la.target, []string{"enter"}); err != nil {
		return "", nil, err
	}
	return summary, d, nil
}

// answerMulti sets each checkbox to the requested state, verifies the screen
// agrees, then submits.
func (o *Orchestrator) answerMulti(ctx context.Context, la liveAgent, d *model.Dialog, selected []int, text string) (string, *model.Dialog, error) {
	want := make(map[int]bool, len(selected))
	input := -1
	for _, i := range selected {
		if i < 0 || i >= len(d.Options) || (d.Options[i].Checked == nil && !d.Options[i].Input) {
			return "", nil, fmt.Errorf("%w: option %d is not a checkbox", ErrInvalid, i)
		}
		want[i] = true
		if d.Options[i].Input {
			input = i
		}
	}
	if input >= 0 && text == "" {
		return "", nil, fmt.Errorf("%w: %q needs text", ErrInvalid, d.Options[input].Label)
	}

	// Number keys typed while the highlight sits on an input row would land
	// in its text field: move off it first.
	if d.Cursor >= 0 && d.Cursor < len(d.Options) && d.Options[d.Cursor].Input {
		for _, opt := range d.Options {
			if !opt.Input {
				next, err := o.focusOption(ctx, la, d, opt.Index)
				if err != nil {
					return "", nil, err
				}
				d = next
				break
			}
		}
	}
	// Toggle every checkbox whose state differs, except an input row that is
	// about to receive text: typing checks it.
	for _, opt := range d.Options {
		if opt.Checked == nil || *opt.Checked == want[opt.Index] || (opt.Index == input && !*opt.Checked) {
			continue
		}
		next, err := o.toggleOption(ctx, la, d, opt)
		if err != nil {
			return "", nil, err
		}
		d = next
	}
	matches := func(x *model.Dialog) bool {
		for _, opt := range x.Options {
			if opt.Checked != nil && opt.Index != input && *opt.Checked != want[opt.Index] {
				return false
			}
		}
		return true
	}
	d, err := o.waitDialog(ctx, la, d.ID, matches)
	if err != nil {
		return "", nil, err
	}
	if !matches(d) {
		return "", nil, conflict("the checkboxes on screen do not match the selection; nothing was submitted")
	}
	labels := d.Options
	if input >= 0 {
		if d, err = o.focusOption(ctx, la, d, input); err != nil {
			return "", nil, err
		}
		if d, err = o.typeIntoOption(ctx, la, d, input, text); err != nil {
			return "", nil, err
		}
		if d == nil {
			return "", nil, conflict("could not read the dialog after typing; check the terminal before submitting")
		}
	}
	if err := o.submitMulti(ctx, la, d, input >= 0); err != nil {
		return "", nil, err
	}

	var picked []string
	for _, opt := range labels {
		if !want[opt.Index] {
			continue
		}
		if opt.Index == input {
			picked = append(picked, fmt.Sprintf("%q", text))
		} else {
			picked = append(picked, opt.Label)
		}
	}
	if len(picked) == 0 {
		return "(none selected)", d, nil
	}
	return strings.Join(picked, ", "), d, nil
}

// toggleOption flips one checkbox: by its number key when it has a single
// digit, otherwise by moving to it and pressing Space (Antigravity CLI) or
// Enter.
func (o *Orchestrator) toggleOption(ctx context.Context, la liveAgent, d *model.Dialog, opt model.DialogOption) (*model.Dialog, error) {
	if opt.Number >= 1 && opt.Number <= 9 {
		if err := o.client().AgentSendKeys(ctx, la.target, []string{strconv.Itoa(opt.Number)}); err != nil {
			return nil, err
		}
		was := *opt.Checked
		return o.waitDialog(ctx, la, d.ID, func(x *model.Dialog) bool {
			c := x.Options[opt.Index].Checked
			return c != nil && *c != was
		})
	}
	d, err := o.focusOption(ctx, la, d, opt.Index)
	if err != nil {
		return nil, err
	}
	if la.kind == transcript.AgentAgy {
		if err := o.client().AgentSendKeys(ctx, la.target, []string{"space"}); err != nil {
			return nil, err
		}
		was := *opt.Checked
		return o.waitDialog(ctx, la, d.ID, func(x *model.Dialog) bool {
			c := x.Options[opt.Index].Checked
			return c != nil && *c != was
		})
	}
	if err := o.client().AgentSendKeys(ctx, la.target, []string{"enter"}); err != nil {
		return nil, err
	}
	return d, nil
}

// submitMulti confirms a multi-select dialog: Claude has a Submit row,
// Antigravity CLI submits with Enter (once focus is off any closed write-in
// row), and OpenCode moves on with Tab when the dialog has question steps.
func (o *Orchestrator) submitMulti(ctx context.Context, la liveAgent, d *model.Dialog, inEditor bool) error {
	for _, opt := range d.Options {
		if !opt.Submit {
			continue
		}
		d, err := o.focusOption(ctx, la, d, opt.Index)
		if err != nil {
			return err
		}
		_ = d
		return o.client().AgentSendKeys(ctx, la.target, []string{"enter"})
	}
	if la.kind == transcript.AgentAgy {
		// On a closed write-in row, Enter opens the editor instead of
		// submitting. Move off it first when no write-in editor is open.
		if !inEditor && d.Cursor >= 0 && d.Cursor < len(d.Options) && d.Options[d.Cursor].Input {
			for _, opt := range d.Options {
				if !opt.Input {
					if _, err := o.focusOption(ctx, la, d, opt.Index); err != nil {
						return err
					}
					break
				}
			}
		}
		return o.client().AgentSendKeys(ctx, la.target, []string{"enter"})
	}
	if len(d.Steps) > 0 {
		return o.client().AgentSendKeys(ctx, la.target, []string{"tab"})
	}
	return conflict("no submit control is visible in this dialog; finish it in the terminal")
}

// focusLateError says that the highlight did not move in time: nothing was
// confirmed.
type focusLateError struct{ error }

func (e focusLateError) Unwrap() error { return e.error }

// focusOption moves the highlight to option idx and verifies the redrawn
// screen shows it there.
//
// The arrows are sent once. A screen that still shows the old highlight
// proves nothing about the agent, which may only be slow to redraw, and
// Claude's lists wrap: a repeated "down" on its two-option folder-trust dialog
// goes from "Yes, I trust this folder" back to "No, exit". An agent that has
// not caught up within focusSettleTimeout is left alone and nothing is
// confirmed. Once the highlight shows on idx the screen is read once more, and
// it must still be there: a frame drawn between two queued key presses can
// show it on its way past.
func (o *Orchestrator) focusOption(ctx context.Context, la liveAgent, d *model.Dialog, idx int) (*model.Dialog, error) {
	if d.Cursor == idx {
		return d, nil
	}
	if d.Cursor < 0 {
		return nil, conflict("cannot tell which option is highlighted; answer in the terminal")
	}
	label := d.Options[idx].Label
	keys := moveKeys(d.Layout, d.Cursor, idx)
	o.log.Debug("dialog: move highlight", "task", la.taskID, "dialog", d.ID, "from", d.Cursor, "to", idx, "keys", keys)
	if err := o.client().AgentSendKeys(ctx, la.target, keys); err != nil {
		return nil, err
	}
	next, err := o.waitDialogFor(ctx, la, d.ID, focusSettleTimeout, func(x *model.Dialog) bool { return x.Cursor == idx })
	if err != nil {
		return nil, err
	}
	if next.Cursor != idx {
		o.log.Debug("dialog: highlight did not arrive", "task", la.taskID, "dialog", d.ID, "want", idx, "shown", next.Cursor)
		return nil, focusLateError{conflict("the highlight did not reach %q in time; nothing was confirmed, and the agent may still move it", label)}
	}
	held, err := o.waitDialogFor(ctx, la, d.ID, 0, func(*model.Dialog) bool { return true })
	if err != nil {
		return nil, err
	}
	if held.Cursor != idx {
		o.log.Debug("dialog: highlight moved on", "task", la.taskID, "dialog", d.ID, "want", idx, "shown", held.Cursor)
		return nil, conflict("the highlight moved past %q; nothing was confirmed", label)
	}
	return held, nil
}

// moveKeys returns the arrow presses that move a dialog's highlight.
func moveKeys(layout string, from, to int) []string {
	back, fwd := "up", "down"
	if layout == prompt.LayoutButtons {
		back, fwd = "left", "right"
	}
	key, n := fwd, to-from
	if n < 0 {
		key, n = back, -n
	}
	keys := make([]string, n)
	for i := range keys {
		keys[i] = key
	}
	return keys
}

// typeIntoOption types text into the focused input row idx of d and waits
// until it is visible, so Enter never submits an empty or partial answer.
// OpenCode and Antigravity CLI open their editor with Enter first; Claude
// edits the row in place; Codex takes it as a note of the row (typeNote).
//
// The redrawn row shows the typed text instead of its placeholder, which
// changes the dialog's fingerprint. The redrawn dialog is returned after
// checking every other row is unchanged; it is nil when the screen no longer
// parses as a list (an editor took its place).
func (o *Orchestrator) typeIntoOption(ctx context.Context, la liveAgent, d *model.Dialog, idx int, text string) (*model.Dialog, error) {
	if la.paneID == "" {
		return nil, conflict("the agent has no pane to type into")
	}
	if d.Options[idx].Note {
		return o.typeNote(ctx, la, d, idx, text)
	}
	if la.kind == transcript.AgentOpenCode || la.kind == transcript.AgentAgy {
		if err := o.client().AgentSendKeys(ctx, la.target, []string{"enter"}); err != nil {
			return nil, err
		}
		if err := sleepCtx(ctx, o.timing.dialogPoll); err != nil {
			return nil, err
		}
	}
	if err := o.client().PaneSendText(ctx, la.paneID, text); err != nil {
		return nil, err
	}
	probe := []rune(text)
	if len(probe) > 24 {
		probe = probe[:24]
	}
	deadline := time.Now().Add(dialogSettleTimeout)
	for {
		raw, err := o.readScreen(ctx, la.target)
		if err == nil && strings.Contains(prompt.Plain(raw), string(probe)) {
			next := prompt.Parse(la.kind, raw)
			if next != nil && !sameDialogShape(d, next, idx) {
				return nil, fmt.Errorf("%w: the dialog changed while the answer was typed; check the terminal", ErrDialogChanged)
			}
			return next, nil
		}
		if time.Now().After(deadline) {
			return nil, conflict("the typed answer did not appear in the agent's dialog; nothing was submitted")
		}
		if err := sleepCtx(ctx, o.timing.dialogPoll); err != nil {
			return nil, err
		}
	}
}

// typeNote opens the notes of the highlighted row idx of a Codex question with
// Tab and types text there. Nothing is typed before the empty field is on
// screen: in the option list a digit picks an option. On an error the field may
// stay open, which leaves the question to the person.
func (o *Orchestrator) typeNote(ctx context.Context, la liveAgent, d *model.Dialog, idx int, text string) (*model.Dialog, error) {
	if err := o.client().AgentSendKeys(ctx, la.target, []string{"tab"}); err != nil {
		return nil, err
	}
	next, err := o.waitDialog(ctx, la, d.ID, func(x *model.Dialog) bool { return x.NotesOpen })
	if err != nil {
		return nil, err
	}
	if !next.NotesOpen {
		return nil, conflict("the notes of this question did not open; nothing was typed or submitted")
	}
	if next.Cursor != idx || next.Notes != "" {
		return nil, conflict("the notes of this question hold something else; nothing was typed or submitted, finish the answer in the terminal")
	}
	if err := o.client().PaneSendText(ctx, la.paneID, text); err != nil {
		return nil, err
	}
	next, err = o.waitDialog(ctx, la, d.ID, func(x *model.Dialog) bool { return x.NotesOpen && noteShown(x.Notes, text) })
	if err != nil {
		return nil, err
	}
	if !next.NotesOpen || next.Cursor != idx || !noteShown(next.Notes, text) {
		return nil, conflict("the note did not appear in the agent's question; nothing was submitted, finish the answer in the terminal")
	}
	if err := sleepCtx(ctx, o.timing.noteSettle); err != nil {
		return nil, err
	}
	return next, nil
}

// chooseWithoutNote submits the highlighted row idx of a Codex question as it
// is. On its own last row Codex answers the first Enter by opening the notes,
// and takes the row on a second one.
func (o *Orchestrator) chooseWithoutNote(ctx context.Context, la liveAgent, d *model.Dialog, idx int) error {
	if err := o.client().AgentSendKeys(ctx, la.target, []string{"enter"}); err != nil {
		return err
	}
	deadline := time.Now().Add(dialogSettleTimeout)
	for {
		if err := sleepCtx(ctx, o.timing.dialogPoll); err != nil {
			return err
		}
		next, _, err := o.readDialog(ctx, la)
		switch {
		case err != nil:
		case next == nil || next.ID != d.ID:
			return nil // taken
		case next.NotesOpen && (next.Cursor != idx || next.Notes != ""):
			return conflict("the notes of this question hold something else; finish the answer in the terminal")
		case next.NotesOpen:
			return o.client().AgentSendKeys(ctx, la.target, []string{"enter"})
		}
		if time.Now().After(deadline) {
			return nil // confirmAnswer tells what became of it
		}
	}
}

// pastedNoteRE matches what Codex shows in place of more than 1000 characters
// that arrive at once.
var pastedNoteRE = regexp.MustCompile(`\[Pasted Content (\d+) chars\](?: #\d+)?`)

// noteShown reports whether the notes field shows text: all of it, however it
// wraps, or the end of it when the field is too small. Of a long text Codex may
// show the first characters and only the length of the rest.
func noteShown(shown, text string) bool {
	squeeze := func(s string) string { return strings.Join(strings.Fields(s), "") }
	if pasted := pastedNoteRE.FindAllStringSubmatchIndex(shown, -1); pasted != nil {
		if !strings.HasPrefix(squeeze(text), squeeze(shown[:pasted[0][0]])) {
			return false
		}
		size := 0
		for _, m := range pasted {
			n, _ := strconv.Atoi(shown[m[2]:m[3]])
			size += n
		}
		size += len([]rune(pastedNoteRE.ReplaceAllString(shown, "")))
		// A row that ends in a space loses it on screen, and one that breaks a
		// word gains a line break.
		slack := len(pasted) + 1 + strings.Count(shown, "\n")
		return max(size-len([]rune(text)), len([]rune(text))-size) <= slack
	}
	shown, text = squeeze(shown), squeeze(text)
	return shown == text || len([]rune(shown)) >= noteTailRunes && strings.HasSuffix(text, shown)
}

// sameDialogShape reports whether b is a's dialog redrawn: the same question
// and options, except the label of row skip, which may now show typed text.
func sameDialogShape(a, b *model.Dialog, skip int) bool {
	if a.Question != b.Question || a.Title != b.Title || a.Multi != b.Multi || len(a.Options) != len(b.Options) {
		return false
	}
	for i := range a.Options {
		if i == skip {
			continue
		}
		if a.Options[i].Label != b.Options[i].Label || a.Options[i].Submit != b.Options[i].Submit {
			return false
		}
	}
	return true
}

// waitDialog re-reads the screen until done reports true for the dialog
// with the same id, or the settle timeout passes; it then returns the last
// read. A different or missing dialog means the agent moved on under us.
func (o *Orchestrator) waitDialog(ctx context.Context, la liveAgent, id string, done func(*model.Dialog) bool) (*model.Dialog, error) {
	return o.waitDialogFor(ctx, la, id, dialogSettleTimeout, done)
}

// waitDialogFor is waitDialog with its own timeout. A zero timeout reads the
// screen once, one poll interval from now. Only a read that began after the
// deadline gives up: a slow one that began before it shows an older screen.
func (o *Orchestrator) waitDialogFor(ctx context.Context, la liveAgent, id string, timeout time.Duration, done func(*model.Dialog) bool) (*model.Dialog, error) {
	deadline := time.Now().Add(timeout)
	var last *model.Dialog
	for {
		if err := sleepCtx(ctx, o.timing.dialogPoll); err != nil {
			return nil, err
		}
		late := time.Now().After(deadline)
		d, _, err := o.readDialog(ctx, la)
		if err == nil {
			if d == nil || d.ID != id {
				return nil, fmt.Errorf("%w: the dialog changed while it was being answered; check the terminal", ErrDialogChanged)
			}
			last = d
			if done(d) {
				return d, nil
			}
		}
		if late {
			if last == nil {
				return nil, conflict("could not read the agent's dialog")
			}
			return last, nil
		}
	}
}

// confirmAnswer waits for the dialog to close, or to be replaced by the
// agent's next question (any dialog whose id is not in same), then settles
// the task and records the answer. As in waitDialogFor, only a poll that began
// after the deadline gives up.
func (o *Orchestrator) confirmAnswer(ctx context.Context, la liveAgent, d *model.Dialog, same map[string]bool, summary string) error {
	deadline := time.Now().Add(o.timing.answerConfirm)
	var (
		next      *model.Dialog
		nextPlain string
	)
	for {
		if err := sleepCtx(ctx, o.timing.answerPoll); err != nil {
			o.keepNeedsInput(la.taskID, "confirm answer")
			return err
		}
		late := time.Now().After(deadline)
		status, err := o.agentStatus(ctx, la.target)
		if err != nil {
			// The pane can vanish right after an answer (the agent exited).
			// The deadline still applies, or the loop would hold the answer
			// claim until the client gives up.
			if late {
				if next != nil {
					return o.nextDialog(ctx, la, d, summary, next, nextPlain)
				}
				o.log.Info("dialog: answer unconfirmed, agent unreadable", "task", la.taskID, "dialog", d.ID, "err", err)
				o.keepNeedsInput(la.taskID, "agent unreadable")
				return conflict("the answer was sent but the agent could not be read; check the terminal")
			}
			continue
		}
		// The screen outranks the status: herdr can briefly report a
		// paging dialog (OpenCode's step to its review screen) as idle
		// before it notices the next page.
		onScreen, plain, rerr := o.readDialog(ctx, la)
		// herdr reports an unreported dialog idle throughout, so only the
		// screen shows that it is still asking; an unreadable one is
		// taken to be.
		asking := status == "blocked" || (la.unreported && (rerr != nil || onScreen != nil))
		switch {
		case rerr == nil && onScreen != nil && !same[onScreen.ID]:
			// The next question of the same dialog (Claude's tabs, an
			// OpenCode review screen) or a new permission request.
			next, nextPlain = onScreen, plain
			if asking {
				return o.nextDialog(ctx, la, d, summary, next, nextPlain)
			}
			// herdr has no rule for some questions and reads them idle,
			// such as Claude's external-imports question that follows its
			// folder-trust dialog. Park on one as unreported, so it can be
			// answered without herdr's blocked.
			if q := o.unreportedNext(ctx, la, same); q != nil {
				o.recordAnswer(ctx, la, d, summary)
				o.parkOn(ctx, la.taskID, la.runID, q)
				return nil
			}
		case !asking:
			// Gone, or the answered dialog still drawn on an inline screen
			// that the agent has already moved past.
			o.recordAnswer(ctx, la, d, summary)
			o.settleAnswered(ctx, la.taskID, status)
			return nil
		case rerr == nil && onScreen != nil:
			// Blocked on the answered dialog still: not taken yet.
			next = nil
		}
		if late {
			if next != nil {
				return o.nextDialog(ctx, la, d, summary, next, nextPlain)
			}
			o.log.Info("dialog: answer unconfirmed", "task", la.taskID, "dialog", d.ID, "status", status)
			o.capturePending(ctx, la.taskID, la.runID, la.target)
			o.keepNeedsInput(la.taskID, "answer unconfirmed")
			return conflict("the answer was sent but the agent still shows the same dialog; check the terminal")
		}
	}
}

// nextDialog records an accepted answer whose agent now shows another dialog.
func (o *Orchestrator) nextDialog(ctx context.Context, la liveAgent, d *model.Dialog, summary string, next *model.Dialog, plain string) error {
	o.recordAnswer(ctx, la, d, summary)
	o.setPending(la.taskID, la.runID, plain, next)
	o.keepNeedsInput(la.taskID, "next dialog")
	o.publish(events.TaskNeedsInput, la.taskID, la.runID, 0)
	return nil
}

// settleAnswered moves a task out of needs_input once the agent left its
// dialog, delivering a parked initial prompt after a first-run dialog.
func (o *Orchestrator) settleAnswered(ctx context.Context, taskID, status string) {
	o.clearPending(taskID)
	switch status {
	case "idle", "done":
		if o.recoveringFor(taskID) {
			// A stalled prompt waited behind the dialog (an unreported
			// startup question); its recovery sends it and settles the turn.
			if err := o.transition(taskID, model.TaskRunning, model.RunRunning, ""); err != nil {
				o.log.Debug("answer: resume recovery", "task", taskID, "err", err)
			}
			return
		}
		if o.hasPendingInitial(taskID) {
			// The brief goes out now: the turn starts rather than settles.
			// A delivery that cannot happen yet is retried by the next idle
			// observation (the sweep's at the latest).
			if err := o.transition(taskID, model.TaskRunning, model.RunRunning, ""); err != nil {
				o.log.Debug("answer: deliver initial prompt", "task", taskID, "err", err)
			}
			o.maybeDeliverInitial(ctx, taskID)
			return
		}
		// A brief typed before the dialog has not reached the agent yet:
		// the turn has not started, so it cannot be ready for review.
		if o.watchAfterDialog(taskID) {
			return
		}
		if err := o.transition(taskID, model.TaskReview, model.RunRunning, ""); err != nil {
			o.log.Debug("answer: settle review", "task", taskID, "err", err)
		}
	default:
		// Working right after a startup dialog is the agent setting up, not
		// proof that it took a brief typed before the dialog: Codex has
		// been seen to come up idle with that brief gone. The
		// watch keeps the idle that follows from settling into review until
		// the brief's turn has started.
		if o.watchAfterDialog(taskID) {
			return
		}
		if err := o.transition(taskID, model.TaskRunning, model.RunRunning, ""); err != nil {
			o.log.Debug("answer: settle running", "task", taskID, "err", err)
		}
	}
}

// recordAnswer writes the answer into the run's conversation, so the thread
// shows what was asked and what was picked.
func (o *Orchestrator) recordAnswer(ctx context.Context, la liveAgent, d *model.Dialog, summary string) {
	o.mu.Lock()
	if cur, ok := o.active[la.taskID]; ok && cur.run.ID == la.runID {
		cur.answeredDialog, cur.answeredAt = d.ID, time.Now()
		cur.asked = askedOnce{}
		if d.Request != nil || d.Subagent {
			// A permission request comes from a running turn: the agent
			// took its brief, so no startup dialog is left for it to wait
			// behind and afterDialog has nothing to send or type again.
			cur.initialTyped = ""
		}
	}
	o.mu.Unlock()
	heading := dialogHeading(d)
	line := sayStatus(msgAnswered, i18n.Args{"answer": summary})
	if heading != "" {
		line = sayStatus(msgAnsweredQuestion, i18n.Args{"question": truncateRunes(heading, 160), "answer": summary})
	}
	if la.rule != nil {
		// What was allowed, and the rule that allowed it, which the
		// question ("Do you want to proceed?") does not say.
		args := requestArgs(answeredRequest(la, d), 300)
		for k, v := range ruleArgs(*la.rule, 200) {
			args[k] = v
		}
		args["answer"] = summary
		line = sayStatus(msgAnsweredByRule, args)
	} else if la.folderTrust != nil {
		line = sayStatus(msgAnsweredFolderTrust, i18n.Args{
			"folder": truncateRunes(la.folderTrust.Path, 200),
			"answer": summary,
		})
	}
	// A typed answer can be a key the agent asked for.
	o.appendStatusLine(ctx, la.taskID, la.runID, line.masked(o.maskerForTask(ctx, la.taskID)))
}

var (
	msgAnswered = i18n.Define("server.status.answered",
		"Answered: {answer}",
		"Status line in a task's conversation: the answer given to the agent's question or approval. {answer} is the option chosen or the text typed.")
	msgAnsweredQuestion = i18n.Define("server.status.answeredQuestion",
		"Answered “{question}”: {answer}",
		"Status line in a task's conversation. {question} is the agent's question, as the agent wrote it; {answer} the option chosen or the text typed.")
	msgAnsweredFolderTrust = i18n.Define("server.status.answeredFolderTrust",
		"Trusted {folder} automatically (remembered for this project): {answer}",
		"Status line in a task's conversation: Delta Agent answered an agent's folder-trust dialog using trust remembered for this project. {folder} is the folder path; {answer} is the option chosen.")
	// msgAnsweredByRule says what a project's rule allowed: the request
	// (requestArgs) and the rule (ruleArgs). The panel labels the line by
	// its code.
	msgAnsweredByRule = i18n.Define("server.status.answeredByRule",
		"Answered by rule: {request, select, "+
			"command {run {command}} "+
			"fetch {fetch {url}} "+
			"tool {use the tool {tool} of the MCP server {server}} "+
			"mcpTool {use the MCP tool {tool}} "+
			"anyTool {use a tool of the MCP server {server}} "+
			"edit {edit {paths}} "+
			"other {allow}} "+
			"({rule, select, "+
			"edit {edits matching {pattern}} "+
			"fetch {fetches from {pattern}} "+
			"tool {tools {ruleTool} of the MCP server {ruleServer}} "+
			"serverTools {every tool of the MCP server {pattern}} "+
			"prefix {commands starting with {pattern}} "+
			"other {the command {pattern}}}). Chose “{answer}”.",
		"Status line in a task's conversation: a project's auto-answer rule answered an approval. "+
			"The first part is what the agent asked to do (a command, a URL, a tool of an MCP server, files); "+
			"the part in parentheses is the rule that allowed it; {answer} is the option chosen.")
)

// requestArgs are the values msgAnsweredByRule names for what a permission
// request asks for: request is its kind, with the values that kind shows,
// each cut at max runes.
func requestArgs(r *model.DialogRequest, max int) i18n.Args {
	cut := func(s string) string { return truncateRunes(s, max) }
	switch {
	case r == nil:
		return i18n.Args{"request": "allow"}
	case r.Kind == model.DialogRequestCommand && r.Command != "":
		return i18n.Args{"request": "command", "command": cut(r.Command)}
	case r.Kind == model.DialogRequestCommand:
		return i18n.Args{"request": "command", "command": cut(strings.Join(r.Lines, " "))}
	case r.Kind == model.DialogRequestFetch:
		return i18n.Args{"request": "fetch", "url": cut(r.URL)}
	case r.Kind == model.DialogRequestTool && r.Tool != "":
		return i18n.Args{"request": "tool", "tool": cut(r.Tool), "server": cut(r.Server)}
	case r.Kind == model.DialogRequestTool && r.Server == "":
		return i18n.Args{"request": "mcpTool", "tool": cut(r.Name)}
	case r.Kind == model.DialogRequestTool:
		return i18n.Args{"request": "anyTool", "server": cut(r.Server)}
	default:
		return i18n.Args{"request": "edit", "paths": cut(strings.Join(r.Paths, ", "))}
	}
}

// answeredRequest is the request a rule's answer to d allowed: the one the
// rule matched when it carries one (what the agent's log named: a wrapped
// command, an OpenCode tool's server and tool), else the dialog's own.
func answeredRequest(la liveAgent, d *model.Dialog) *model.DialogRequest {
	if la.request != nil {
		return la.request
	}
	return d.Request
}

// dialogID is d's fingerprint, or "" for no dialog.
func dialogID(d *model.Dialog) string {
	if d == nil {
		return ""
	}
	return d.ID
}

// dialogHeading is the question a dialog asks, or its title.
func dialogHeading(d *model.Dialog) string {
	if d.Question != "" {
		return d.Question
	}
	return d.Title
}

func checkedIndexes(d *model.Dialog) []int {
	out := []int{}
	for _, opt := range d.Options {
		if opt.Checked != nil && *opt.Checked {
			out = append(out, opt.Index)
		}
	}
	return out
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// readScreen returns the agent's screen with ANSI styling, which the dialog
// parser uses to find descriptions and highlights. The visible screen is read
// first: herdr cannot scroll a blocked full-screen agent's history
// (agent_not_idle), and a dialog is always drawn on screen anyway.
func (o *Orchestrator) readScreen(ctx context.Context, target string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, dialogReadTimeout)
	defer cancel()
	r, err := o.client().AgentRead(ctx, herdr.AgentReadParams{Target: target, Source: "visible", Format: "ansi"})
	if err != nil {
		r, err = o.client().AgentRead(ctx, herdr.AgentReadParams{Target: target, Source: "recent_unwrapped", Lines: dialogReadLines, Format: "ansi"})
	}
	if err != nil {
		return "", err
	}
	return r.Text, nil
}

// readDialog is what the agent asks, over the route its run uses. It returns
// the plain dialog text as well, for the dashboard and as a fallback when no
// options can be recognised.
func (o *Orchestrator) readDialog(ctx context.Context, la liveAgent) (*model.Dialog, string, error) {
	return o.routeTo(la.target).dialog(ctx, la)
}

// readScreenDialog parses the dialog on the agent's screen. An unreported
// dialog is read the way it was found.
func (o *Orchestrator) readScreenDialog(ctx context.Context, la liveAgent) (*model.Dialog, string, error) {
	raw, err := o.readScreen(ctx, la.target)
	if err != nil {
		return nil, "", err
	}
	parse := prompt.Parse
	if la.unreported {
		parse = prompt.Asking
	}
	d := parse(la.kind, raw)
	if d == nil && la.logged {
		if q := o.askingOn(ctx, la.taskID, la.runID, raw); q != nil {
			d = q.dialog
		}
	}
	return d, strings.TrimSpace(tail(prompt.Plain(raw), pendingPromptChars)), nil
}

// setPending caches the dialog shown for a run. A nil dialog with text means
// the agent is blocked on something the parser did not recognise. A new
// question for a task that is already blocked is notified here, as no
// transition will (notifyNewDialog).
//
// A request an auto-answer rule allows is answered by the rule instead, and
// nobody is notified of it (claimRule). The rules are looked up before the
// dialog is cached: a needs_input notice waiting for the dialog then finds
// its notices claimed (awaitNoticeDialog).
func (o *Orchestrator) setPending(taskID, runID, text string, d *model.Dialog) {
	var candidate bool
	var projectID string
	o.mu.Lock()
	cur, ok := o.active[taskID]
	if ok && (runID == "" || cur.run.ID == runID) {
		candidate = ruleCandidateLocked(cur, d, false)
		runID, projectID = cur.run.ID, cur.task.ProjectID
	}
	o.mu.Unlock()
	if !ok || runID == "" {
		return
	}
	var claim *ruleClaim
	outcome := ruleNone
	if candidate {
		claim, outcome = o.claimRule(taskID, runID, projectID, d, claimFresh)
	}

	var fresh bool
	var title string
	var unread map[string]any
	o.mu.Lock()
	if cur, ok := o.active[taskID]; ok && cur.run.ID == runID {
		fresh = newDialogLocked(cur, d)
		title = cur.task.Title
		cur.pending = text
		cur.dialog = shownDialog(cur.dialog, d, claim)
		cur.askedLocked()
		unread = noteUnreadLocked(cur, text, d)
	}
	o.mu.Unlock()
	if unread != nil {
		o.recordUnread(taskID, runID, unread)
	}
	switch outcome {
	case ruleClaimed:
		o.startRuleAnswer(taskID, runID, claim)
		return
	case ruleBusy:
		return
	case ruleConfirming:
		o.confirmLater(taskID, runID, projectID, d)
		return
	}
	if fresh {
		o.notifyNewDialog(taskID, runID, title, d)
	}
}

// noteUnreadLocked reports the timeline payload of a dialog the parser did
// not recognise, the first time an episode of one is cached for cur (text
// shown, no dialog read), and nil otherwise. o.mu is held.
func noteUnreadLocked(cur *activeRun, text string, d *model.Dialog) map[string]any {
	if d != nil || strings.TrimSpace(text) == "" {
		cur.unreadNoted = false
		return nil
	}
	if cur.unreadNoted {
		return nil
	}
	cur.unreadNoted = true
	return map[string]any{
		"agent": cur.run.AgentKind, "agent_version": cur.run.AgentVersion, "agent_compat": cur.run.AgentCompat,
	}
}

// recordUnread writes the timeline row of a dialog the parser did not
// recognise: the task's history then says when Delta Agent could not
// read the agent's screen, and with which CLI version. The screen itself is
// not stored: it can hold anything, and a person captures it for a bug
// report (CaptureScreen).
func (o *Orchestrator) recordUnread(taskID, runID string, payload map[string]any) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	o.timeline(ctx, taskID, runID, "dialog.unrecognised", payload)
}

// shownPending returns the dialog text and parsed dialog cached for a live
// task, masked for the API: both are the agent's screen, which can show a
// value it printed (a permission dialog for `curl -H "Authorization: …"`).
// The cache keeps the raw copies, which answering navigates by; the
// fingerprint a client quotes is unchanged by masking. While the secrets key
// is locked and the project holds sealed values, both are withheld, as the
// terminal view is (Terminal).
func (o *Orchestrator) shownPending(ctx context.Context, taskID, projectID string) (string, *model.Dialog) {
	var text, request string
	var d *model.Dialog
	o.mu.Lock()
	if cur, ok := o.active[taskID]; ok {
		text, d, request = cur.pending, cur.dialog, cur.askedLocked()
	}
	o.mu.Unlock()
	if text == "" && d == nil {
		return "", nil
	}
	if o.maskBlocked(ctx, projectID) {
		return "", nil
	}
	masker := o.maskerFor(ctx, projectID)
	if d = maskDialog(masker, d); d != nil {
		d.RequestID = request
	}
	return masker.Mask(text), d
}

// maskDialog is a copy of d with every text the agent wrote masked: its
// title, question and context, its question tabs, everything its request
// names, and its option labels and details, which a push offers as
// buttons ("Yes, and don't ask again for
// curl -H 'Authorization: …'"). The fingerprint, cursor and layout stay, so
// an answer still matches and navigates.
func maskDialog(masker *secretMasker, d *model.Dialog) *model.Dialog {
	if d == nil {
		return nil
	}
	out := *d
	out.Title, out.Question, out.Context = masker.Mask(d.Title), masker.Mask(d.Question), masker.Mask(d.Context)
	out.Steps = append([]model.DialogStep(nil), d.Steps...)
	for i := range out.Steps {
		out.Steps[i].Label = masker.Mask(out.Steps[i].Label)
	}
	out.Options = append([]model.DialogOption(nil), d.Options...)
	for i := range out.Options {
		out.Options[i].Label = masker.Mask(out.Options[i].Label)
		out.Options[i].Detail = masker.Mask(out.Options[i].Detail)
	}
	if d.Request != nil {
		r := *d.Request
		r.Command = masker.Mask(r.Command)
		r.Lines = maskAll(masker, d.Request.Lines)
		r.Paths = maskAll(masker, d.Request.Paths)
		r.URL, r.Server, r.Tool = masker.Mask(r.URL), masker.Mask(r.Server), masker.Mask(r.Tool)
		r.Name, r.Title = masker.Mask(r.Name), masker.Mask(r.Title)
		// A rule written from what is shown would not match what the agent
		// asked once masking changed any of it.
		r.Masked = r.Command != d.Request.Command || !slices.Equal(r.Lines, d.Request.Lines) ||
			!slices.Equal(r.Paths, d.Request.Paths) || r.URL != d.Request.URL ||
			r.Server != d.Request.Server || r.Tool != d.Request.Tool || r.Name != d.Request.Name ||
			r.Title != d.Request.Title
		out.Request = &r
	}
	return &out
}

// maskAll is a masked copy of list, nil for an empty one.
func maskAll(masker *secretMasker, list []string) []string {
	if len(list) == 0 {
		return nil
	}
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = masker.Mask(s)
	}
	return out
}
