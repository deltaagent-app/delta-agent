package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
)

// How an agent of Agent mode answers the question of a task's agent.
//
// Only an ordinary question (prompt.Question): a permission prompt, a plan to
// approve and everything Delta Agent cannot read for certain are the person's,
// at every level. The agent has to have read the question, so its turn rests
// on what a task's agent wrote, and every other change of it waits. Picking
// from the options the question offers is the one exception (actionPlan.picks):
// it tells the task nothing that the task did not write itself. An answer in
// the agent's own words always waits for the person, because it can carry text
// of the private conversation into the task. The task is under way, so none of
// the person's limits holds an answer (thread_agent_limits.go).

const answerTaskName = "answer_task"

var answerTaskAction = agentAction{
	name: answerTaskName,
	area: areaTasks,
	description: "Answers the question a task waits on, when get_task says waits_for question. Read the question first with get_task and result. Give the indexes of the options that answer it: one, or several when the question takes several. " +
		"Answer only when this conversation settles what the person wants; else tell them that the task asks something. Give text only when no option fits: an answer in your own words waits for the person's approval, and everyone in the project can read it. " +
		"A question can be one of a series: read the task again after you answered. It never answers a permission request; only the person does that.",
	input: toolInput([]string{"task_id", "question_id"}, map[string]any{
		"task_id":     taskField,
		"question_id": toolText("The id of the question, from get_task."),
		"options":     map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "The indexes of the options to choose, from get_task."},
		"text":        toolText("An answer in your own words, on one line, for a question with own_words. Only when no option fits."),
	}),
	plan: planAnswerTask, made: madeAnswer, repeats: true,
}

type answerTaskInput struct {
	TaskID   string `json:"task_id"`
	Question string `json:"question_id"`
	Options  []int  `json:"options,omitempty"`
	Text     string `json:"text,omitempty"`
	// Asked and Picked are the question and the chosen options in words, for
	// the card. They are read from the task each time, never taken from a call.
	Asked  string   `json:"asked,omitempty"`
	Picked []string `json:"picked,omitempty"`
}

func planAnswerTask(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in answerTaskInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	task, _, err := p.changeTask(ctx, o, in.TaskID)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, task.ProjectID)
	if err != nil {
		return plan, err
	}
	in.TaskID, in.Question = task.ID, strings.TrimSpace(in.Question)
	if in.Text, err = taskText(mask, oneLine(in.Text)); err != nil {
		return plan, err
	}
	if len([]rune(in.Text)) > maxTypedAnswer {
		return plan, fmt.Errorf("%w: an answer holds at most %d characters", ErrInvalid, maxTypedAnswer)
	}
	if task.Status != model.TaskNeedsInput {
		return plan, conflict("this task asks nothing now: it is %s", strings.ReplaceAll(string(task.Status), "_", " "))
	}
	waits := o.taskWaitsFor(task.ID)
	switch {
	case waits.kind == waitsSpend:
		return plan, errSpendPaused
	case waits.kind != waitsQuestion:
		return plan, conflict("this task waits for a decision that only the person makes; they do that on the task's card or page")
	case waits.dialog.ID != in.Question:
		return plan, conflict("this task asks something else now; read it again with get_task")
	}
	d := maskDialog(mask, waits.dialog)
	answer, err := answerOf(&in, waits.question, d)
	if err != nil {
		return plan, err
	}
	in.Asked, in.Picked = dialogHeading(d), nil
	for _, i := range in.Options {
		in.Picked = append(in.Picked, d.Options[i].Label)
	}
	plan.project, plan.task, plan.title, plan.input = task.ProjectID, task.ID, mask.Mask(task.Title), in
	plan.picks = in.Text == ""
	if !plan.picks {
		plan.asks = model.ApprovalOwnWords
	}
	plan.run = func(ctx context.Context, _ string) (string, error) {
		err := o.AnswerDialog(ctx, task.ID, answer)
		if errors.Is(err, ErrDialogChanged) {
			err = conflict("this task asks something else now")
		}
		return task.ID, err
	}
	return plan, nil
}

// answerOf checks an answer against the question and says how to give it. It
// puts the options in order, each once.
func answerOf(in *answerTaskInput, q *prompt.OrdinaryQuestion, d *model.Dialog) (DialogAnswer, error) {
	ans := DialogAnswer{DialogID: d.ID, Text: in.Text}
	slices.Sort(in.Options)
	in.Options = slices.Compact(in.Options)
	for _, i := range in.Options {
		if !slices.Contains(q.Picks, i) {
			return ans, fmt.Errorf("%w: %d is not an option that answers this question", ErrInvalid, i)
		}
	}
	chosen := in.Options
	if in.Text != "" {
		if q.Write < 0 {
			return ans, fmt.Errorf("%w: this question takes no answer in your own words", ErrInvalid)
		}
		chosen = append(slices.Clone(chosen), q.Write)
	}
	switch {
	case len(chosen) == 0:
		return ans, fmt.Errorf("%w: name an option, or give text", ErrInvalid)
	case d.Multi:
		ans.Selected = chosen
	case len(chosen) > 1:
		return ans, fmt.Errorf("%w: this question takes one answer", ErrInvalid)
	default:
		ans.Option = &chosen[0]
	}
	return ans, nil
}

// madeAnswer looks for the answer on the task's timeline.
func madeAnswer(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err != nil {
		return "", err
	}
	var in answerTaskInput
	if err := json.Unmarshal(act.Input, &in); err != nil {
		return "", err
	}
	answered, err := o.st.AnsweredSince(ctx, in.TaskID, in.Question, act.UpdatedAt)
	if err != nil || !answered {
		return "", err
	}
	return in.TaskID, nil
}

// askedQuestion is an ordinary question as get_task gives it with result: the
// agent of the task wrote all of it.
type askedQuestion struct {
	ID      string        `json:"question_id"`
	Text    string        `json:"text"`
	Context string        `json:"context,omitempty"`
	Options []askedOption `json:"options"`
	// Several: it takes more than one option. OwnWords: it takes text.
	Several  bool `json:"several,omitempty"`
	OwnWords bool `json:"own_words,omitempty"`
}

type askedOption struct {
	Index  int    `json:"index"`
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
}

func questionOf(mask *secretMasker, w taskWaits) *askedQuestion {
	if w.question == nil {
		return nil
	}
	d := maskDialog(mask, w.dialog)
	q := &askedQuestion{ID: d.ID, Text: clipText(dialogHeading(d), 2000), Context: clipText(d.Context, 2000), Several: d.Multi, OwnWords: w.question.Write >= 0}
	for _, i := range w.question.Picks {
		q.Options = append(q.Options, askedOption{i, clipText(d.Options[i].Label, 300), clipText(d.Options[i].Detail, 500)})
	}
	return q
}
