package orchestrator

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// What an agent of Agent mode recommends for a permission request of a task
// that its thread started. It is a note beside the request on the card the
// person has already, and answers nothing: there is no tool for that, and the
// person answers through AnswerDialog as without it.
//
// A dialog's ID is a fingerprint of its text, so the same command asked again
// has it again. A recommendation goes by RequestID instead, which names one time
// that a dialog is open. It lives with the live run, in memory only: after a
// restart, an answer or a new turn, an earlier recommendation is over.

const recommendAnswerName = "recommend_answer"

// askedOnce names the time that a run's dialog is open.
type askedOnce struct {
	// dialog is the fingerprint of the dialog that id is for.
	dialog, id string
}

// askedLocked returns the RequestID of the dialog that ar shows, "" without
// one. Each place that sets or clears the dialog calls it, so that one that
// comes back gets another. o.mu is held.
func (ar *activeRun) askedLocked() string {
	switch {
	case ar.dialog == nil:
		ar.asked = askedOnce{}
	case ar.asked.id == "" || ar.asked.dialog != ar.dialog.ID:
		ar.asked = askedOnce{dialog: ar.dialog.ID, id: "ask_" + strings.ToLower(rand.Text())}
	}
	return ar.asked.id
}

// askedAnew ends the request a run shows: whatever it shows next is a new one.
func (o *Orchestrator) askedAnew(taskID, runID string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if cur, ok := o.active[taskID]; ok && cur.run.ID == runID {
		cur.asked = askedOnce{}
	}
}

// requestOpen is the RequestID of a run's dialog, "" when it shows another.
func (o *Orchestrator) requestOpen(taskID, runID, dialogID string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if cur, ok := o.active[taskID]; ok && cur.run.ID == runID && cur.dialog != nil && cur.dialog.ID == dialogID {
		return cur.askedLocked()
	}
	return ""
}

// askedPermission is a permission request as get_task gives it with result:
// the agent of the task wrote all of it.
type askedPermission struct {
	ID      string        `json:"request_id"`
	Kind    string        `json:"kind"`
	Asks    string        `json:"asks"`
	Text    string        `json:"text,omitempty"`
	Context string        `json:"context,omitempty"`
	Options []askedOption `json:"options"`
}

func permissionOf(mask *secretMasker, w taskWaits) *askedPermission {
	if w.request == nil {
		return nil
	}
	d := maskDialog(mask, w.request)
	r := d.Request
	asks := cmp.Or(r.Command, strings.Join(r.Lines, "\n"), strings.Join(r.Paths, "\n"), r.URL,
		strings.TrimSpace(r.Server+" "+cmp.Or(r.Tool, r.Name, r.Title)))
	out := &askedPermission{ID: w.request.RequestID, Kind: r.Kind, Asks: clipText(asks, 2000), Text: clipText(dialogHeading(d), 1000), Context: clipText(d.Context, 2000)}
	for i, o := range d.Options {
		out.Options = append(out.Options, askedOption{i, clipText(o.Label, 300), clipText(o.Detail, 500)})
	}
	return out
}

// startsCard are the actions that put a task on a card of the thread, and so its
// requests above the message box (STARTS in web/src/lib/taskCards.ts).
var startsCard = []string{startIssueName, startTaskName, "ask_code", "retry_task", "start_queued_task", "follow_up_task", "run_automation"}

// cardedHere reports whether the thread shows the requests of a task.
func (o *Orchestrator) cardedHere(ctx context.Context, owner, thread, task string) (bool, error) {
	acts, err := o.st.AgentActions(ctx, owner, thread)
	return slices.ContainsFunc(acts, func(a model.AgentAction) bool {
		return a.State == model.ActionDone && a.TaskID == task && slices.Contains(startsCard, a.Name)
	}), err
}

// proposalReason checks and masks why an agent proposes something.
func proposalReason(mask *secretMasker, reason string) (string, error) {
	reason = strings.TrimSpace(mask.Mask(reason))
	switch {
	case reason == "":
		return "", fmt.Errorf("%w: reason is required: the person reads why you propose this", ErrInvalid)
	case utf8.RuneCountInString(reason) > maxProposalReason:
		return "", fmt.Errorf("%w: reason is at most %d characters", ErrInvalid, maxProposalReason)
	}
	return reason, nil
}

var recommendAnswerAction = agentAction{
	name:     recommendAnswerName,
	area:     areaTasks,
	deferred: true,
	description: "Shows the person which option you recommend for a permission request that a task of this conversation waits on, with your reason, beside the request on the card they answer it on. It answers nothing: only they do. " +
		"Read the request with get_task and result first. It counts for that one request only, also when the task asks the same again. A second recommendation for it replaces the first.",
	input: toolInput([]string{"task_id", "request_id", "option", "reason"}, map[string]any{
		"task_id":    taskField,
		"request_id": toolText("request_id of the permission request, from get_task."),
		"option":     map[string]any{"type": "integer", "description": "The index of the option you recommend."},
		"reason":     toolText("Why, in one or two sentences: what it does and what can go wrong. The person sees it as your words."),
	}),
	draft: recommendAnswer,
}

func recommendAnswer(ctx context.Context, t *TurnTools, p *actionPerson, input json.RawMessage) (any, error) {
	o := t.o
	var in struct {
		TaskID  string `json:"task_id"`
		Request string `json:"request_id"`
		Option  *int   `json:"option"`
		Reason  string `json:"reason"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	task, _, err := p.changeTask(ctx, o, in.TaskID)
	if err != nil {
		return nil, err
	}
	if here, err := o.cardedHere(ctx, t.owner, t.thread, task.ID); err != nil {
		return nil, err
	} else if !here {
		return nil, conflict("this conversation did not start that task, so its request has no card here; say in your reply what you recommend")
	}
	mask, err := o.maskerForWrite(ctx, task.ProjectID)
	if err != nil {
		return nil, err
	}
	reason, err := proposalReason(mask, in.Reason)
	if err != nil {
		return nil, err
	}
	waits := o.taskWaitsFor(task.ID)
	if task.Status != model.TaskNeedsInput || waits.request == nil {
		return nil, conflict("this task waits on no permission request now")
	}
	if in.Request == "" || waits.request.RequestID != strings.TrimSpace(in.Request) {
		return nil, conflict("that request is no longer open; read the task again with get_task")
	}
	d := maskDialog(mask, waits.request)
	if in.Option == nil || *in.Option < 0 || *in.Option >= len(d.Options) {
		return nil, fmt.Errorf("%w: option is the index of one of the request's options", ErrInvalid)
	}
	advice := model.RequestAdvice{Turn: t.turn, TaskID: task.ID, RunID: waits.run, Request: waits.request.RequestID,
		Option: *in.Option, Label: d.Options[*in.Option].Label, Reason: reason}
	changed, err := o.st.SaveRequestAdvice(ctx, t.owner, t.thread, advice)
	if err := o.threadChanged(t.owner, t.thread, changed, err); err != nil {
		return nil, err
	}
	if changed {
		// Everyone in the project reads this: the reason stays in the thread.
		o.timeline(ctx, task.ID, waits.run, "dialog.recommended", map[string]any{
			"dialog": d.ID, "request_id": advice.Request, "question": dialogHeading(d), "option": advice.Label,
		})
	}
	return struct {
		State string `json:"state"`
		Note  string `json:"note"`
	}{"shown", "The person sees your recommendation beside the request. Nothing is answered: they decide, so do not say that it is allowed or refused."}, nil
}

// DescribeThreadAdvice puts what each turn recommended on its opener, where the
// reader still reaches the task's project, with what became of the request.
func (o *Orchestrator) DescribeThreadAdvice(ctx context.Context, owner string, view *model.AgentThreadView, reader SourceReader) error {
	all, err := o.st.RequestAdvice(ctx, owner, view.ID)
	if err != nil || len(all) == 0 {
		return err
	}
	check, err := o.sourceAccess(ctx, reader)
	if err != nil {
		return err
	}
	byTurn := map[int64][]model.RequestAdvice{}
	for _, a := range all {
		task, err := o.st.GetTask(ctx, a.TaskID)
		if errors.Is(err, store.ErrNotFound) || err == nil && task == nil {
			continue
		}
		if err != nil {
			return err
		}
		if _, name := check.access(task.ProjectID); name == "" {
			continue
		}
		if err := o.adviceState(ctx, &a); err != nil {
			return err
		}
		byTurn[a.Turn] = append(byTurn[a.Turn], a)
	}
	for i := range view.Messages {
		if m := &view.Messages[i]; m.Role == "user" {
			m.Advice = byTurn[m.Seq]
		}
	}
	return nil
}

// adviceState says what became of the request that a is for.
func (o *Orchestrator) adviceState(ctx context.Context, a *model.RequestAdvice) error {
	if w := o.taskWaitsFor(a.TaskID); w.request != nil && w.request.RequestID == a.Request {
		a.State = model.AdviceOpen
		return nil
	}
	a.State = model.AdviceClosed
	answers, err := o.st.TaskEvents(ctx, a.TaskID, "dialog.answer")
	if err != nil {
		return err
	}
	for _, e := range answers {
		if e.Payload["request_id"] == a.Request {
			a.State = model.AdviceAnswered
			a.Answer, _ = e.Payload["answer"].(string)
			a.ByRule = e.Payload["by"] == "rule"
		}
	}
	return nil
}
