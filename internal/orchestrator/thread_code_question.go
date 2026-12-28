package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// How an agent of Agent mode asks something about the code of a project. The
// task that answers may only read: task_question.go keeps it to that, and
// question_done.go says how it ends.
//
// The agent gives the question and whether it is hard. Delta Agent writes the
// brief around it, chooses the model and holds the mode, so there is nothing
// to ask for that would let the task do more.
//
// A next question goes to the task that answered the one before:
//
//	its session is live      it gets the question as a message
//	its session has ended    it is started again and gets it then
//	it cannot go on          a new task gets the earlier question and answer
//
// Which of these it is gets decided when the agent asks, and is stored with
// the change: what the person accepts is what happens.

const (
	askCodeName = "ask_code"

	// maxCodeQuestion bounds a question, in characters.
	maxCodeQuestion = 4000

	// askSame and askNew are askCodeInput.Route.
	askSame = "same_session"
	askNew  = "new_task"
)

var askCodeAction = agentAction{
	name: askCodeName,
	area: areaTasks,
	description: "Asks how something in the code of a project works, or where it is. A coding agent looks in the project's repository, may only read, and answers with files and lines. Use it whenever the person wants to know something about the code, and start_task only for work that changes something. " +
		"Ask one clear question. For a next question about the same answer give task_id: it then goes on where that one was. " +
		"It can take some minutes: you hear in this conversation when it has answered, and the person reads the answer on its card. Delta Agent closes the question itself.",
	input: toolInput([]string{"project_id", "question"}, map[string]any{
		"project_id": projectField,
		"question":   toolText("The question, with everything needed to understand it: the task cannot read this conversation. Leave out what is private to it: everyone in the project can read the question."),
		"hard":       map[string]any{"type": "boolean", "description": "True only when the answer takes real searching or reasoning through several parts of the code. Leave it out for an ordinary question."},
		"task_id":    toolText("Only for a next question: the task that answered the one before."),
		"named":      namedField,
	}),
	plan: planAskCode, made: madeAskCode, starts: true, repeats: true,
}

type askCodeInput struct {
	ProjectID string       `json:"project_id"`
	Question  string       `json:"question"`
	Hard      bool         `json:"hard,omitempty"`
	TaskID    string       `json:"task_id,omitempty"`
	Named     *startNaming `json:"named,omitempty"`
	// Route is how a next question goes on. Delta Agent sets it; what the
	// model gives is replaced.
	Route string `json:"route,omitempty"`
}

func planAskCode(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in askCodeInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	project, err := p.changeProject(ctx, o, in.ProjectID)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return plan, err
	}
	in.ProjectID = project.ID
	if in.Question, err = taskText(mask, in.Question); err != nil {
		return plan, err
	}
	if in.Question == "" {
		return plan, fmt.Errorf("%w: question is required", ErrInvalid)
	}
	if n := len([]rune(in.Question)); n > maxCodeQuestion {
		return plan, fmt.Errorf("%w: the question has %d characters; at most %d. Ask one thing at a time", ErrInvalid, n, maxCodeQuestion)
	}
	if in.Named != nil {
		if err := o.namesNoReader(in.Named.Subscription, in.Named.Model); err != nil {
			return plan, err
		}
	}
	// A short look: a light model is enough unless the agent says otherwise.
	choice := startChoice{Difficulty: model.DifficultySmall, Reason: "a question about the code, which only reads", Named: in.Named}
	if in.Hard {
		choice.Difficulty, choice.Reason = model.DifficultyHard, "a hard question about the code, which only reads"
	}
	choice, choose, err := choice.request(ctx, o, p, project, nil, true, mask)
	if err != nil {
		return plan, err
	}
	in.Named = choice.Named

	caller := p.caller(project)
	var earlier *model.Task
	if in.TaskID = strings.TrimSpace(in.TaskID); in.TaskID == "" {
		in.Route = ""
	} else {
		if earlier, err = askedBefore(ctx, o, p, project.ID, in.TaskID); err != nil {
			return plan, err
		}
		in.TaskID = earlier.ID
	}
	plan.project, plan.title = project.ID, truncate(strings.Join(strings.Fields(in.Question), " "), maxTaskTitle)
	plan.same = func(act model.AgentAction, _ bool) bool {
		var was askCodeInput
		return json.Unmarshal(act.Input, &was) == nil && was.ProjectID == in.ProjectID && was.Question == in.Question && was.TaskID == in.TaskID
	}
	if earlier != nil {
		// Who names a model wants that one, and a session keeps its own.
		same := in.Named == nil && in.Route != askNew
		var ready error
		if same {
			ready = o.takesNextQuestion(ctx, *earlier)
		}
		var ends *sessionOver
		switch {
		case in.Route == askSame && errors.As(ready, &ends):
			// Accepted on a card that said where it goes.
			plan.input = in
			return plan, conflict("the earlier session can no longer go on: %s. Ask the question again", ends.why)
		case same && ready != nil && !errors.As(ready, &ends):
			plan.input = in
			return plan, ready
		case same && ready == nil:
			in.Route = askSame
			plan.input = in
			return planNextQuestion(ctx, o, p, caller, plan, *earlier, in)
		}
		in.Route = askNew
	}
	plan.input = in
	if plan.limit, err = p.limitReached(ctx, o, ""); err != nil {
		return plan, err
	}
	plan.spared = choose.Spared
	plan.run = func(ctx context.Context, id string) (string, error) {
		return o.makeTask(ctx, id, func(id string) error {
			question := &model.TaskQuestion{Text: in.Question}
			var before *earlierQuestion
			if earlier != nil {
				question.Follows = earlier.ID
				before = o.answeredBefore(ctx, *earlier)
			}
			_, err := o.CreateTaskAs(ctx, caller, CreateTaskInput{id: id, ProjectID: project.ID, Title: plan.title,
				Prompt: questionBrief(in.Question, before), Choose: &choose, question: question})
			return p.namedRefusal(choose, err)
		})
	}
	return plan, nil
}

// askedBefore is the question another one goes on from.
func askedBefore(ctx context.Context, o *Orchestrator, p *actionPerson, projectID, id string) (*model.Task, error) {
	task, _, err := p.changeTask(ctx, o, id)
	switch {
	case err != nil:
		return nil, err
	case task.ProjectID != projectID:
		return nil, fmt.Errorf("%w: task %s is in another project", ErrInvalid, task.ID)
	case !task.IsQuestion():
		return nil, conflict("this task did not answer a question, it does work: read it with get_task, or ask without task_id")
	}
	return task, nil
}

// sessionOver is why the session of a question takes no next one. Its task can
// still be followed by a new one.
type sessionOver struct{ why string }

func (e *sessionOver) Error() string { return e.why }

// takesNextQuestion reports whether the task of a question takes the next one
// in the same session: nil, a *sessionOver, or why it cannot be asked now.
//
// It has to be a session that was held to reading and changed nothing, in a
// worktree of its own: in a shared checkout or a folder it would answer from
// other code than it read before.
func (o *Orchestrator) takesNextQuestion(ctx context.Context, task model.Task) error {
	switch task.Status {
	case model.TaskReview, model.TaskDone, model.TaskFailed, model.TaskStopped:
	case model.TaskNeedsInput:
		return o.takesReply(task)
	default:
		return conflict("this task still works on the question before: wait until it has answered, or ask without task_id")
	}
	q := task.Question
	switch {
	case q.TakenOver:
		return &sessionOver{"the person took that conversation over"}
	case task.Status == model.TaskDone && !q.Answered:
		return &sessionOver{"the person closed it"}
	case q.Held != "" && q.Held != model.QuestionHeldNoAnswer && q.Held != model.QuestionHeldNotCompared:
		return &sessionOver{questionHeldWords(q.Held)}
	case q.Pending != "" && task.Status == model.TaskReview:
		return conflict("this task is about to get another question: wait until it has answered that")
	}
	if err := o.questionRefusal(task); err != nil {
		return &sessionOver{err.Error()}
	}
	runs, err := o.st.ListRuns(ctx, task.ID)
	if err != nil {
		return err
	}
	if len(runs) == 0 || runs[len(runs)-1].WorktreePath == "" {
		return &sessionOver{"it had no worktree of its own"}
	}
	if task.Status == model.TaskReview {
		return nil
	}
	if o.resumeCandidateFor(task, runs, startOptions{Resume: true}) == nil {
		return &sessionOver{"its session cannot be taken up again"}
	}
	there, err := o.checkoutExists(task, runs[len(runs)-1].WorktreePath)
	if err != nil {
		return fmt.Errorf("%w: could not look for the worktree of the earlier question: %w", ErrUnavailable, err)
	}
	if !there {
		return &sessionOver{"its worktree was cleaned up"}
	}
	return nil
}

// planNextQuestion plans a next question for the session that answered the one
// before. It is a reply to a live one and a retry of one that ended, with the
// checks of both.
func planNextQuestion(ctx context.Context, o *Orchestrator, p *actionPerson, caller Caller, plan actionPlan, task model.Task, in askCodeInput) (actionPlan, error) {
	plan.task = task.ID
	action := taskActionMessage
	var err error
	if task.Status == model.TaskReview {
		plan.limit, err = p.spentToday(ctx, o)
	} else {
		action = taskActionRetry
		plan.limit, err = p.limitReached(ctx, o, task.ID)
	}
	if err == nil {
		err = o.authorizeTaskAction(ctx, caller, task.ID, action)
	}
	if err != nil {
		return plan, err
	}
	plan.run = func(ctx context.Context, _ string) (string, error) {
		if err := p.keepsFree(ctx, o, task); err != nil {
			return "", err
		}
		return task.ID, o.askAgain(ctx, caller, task.ID, in.Question)
	}
	return plan, nil
}

// askAgain gives the task of a question the next one. One that ended keeps it
// until its session is back (askNext).
func (o *Orchestrator) askAgain(ctx context.Context, caller Caller, taskID, question string) error {
	// It can have closed since it was looked at.
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if task.Status == model.TaskReview {
		_, err := o.SendMessageAs(ctx, caller, taskID, agentMessage(actingAgent(ctx), question), nil, nil)
		if !errors.Is(err, ErrConflict) {
			return err
		}
		if task, lookErr := o.st.GetTask(ctx, taskID); lookErr != nil || !task.Status.Terminal() {
			return err
		}
	}
	if err := o.st.PatchTaskQuestion(ctx, taskID, store.TaskQuestionPatch{Pending: &question, PendingFrom: new(actingAgent(ctx))}); err != nil {
		return err
	}
	if err := o.beginRetryAs(ctx, caller, taskID); err != nil {
		if perr := o.st.PatchTaskQuestion(context.WithoutCancel(ctx), taskID, store.TaskQuestionPatch{Pending: new(""), PendingFrom: new("")}); perr != nil {
			o.log.Warn("question: forget the next one", "task", taskID, "err", perr)
		}
		return err
	}
	return nil
}

// answeredBefore is a question with its latest answer, for the task that
// follows it.
func (o *Orchestrator) answeredBefore(ctx context.Context, task model.Task) *earlierQuestion {
	out := &earlierQuestion{question: task.Question.Text, commit: task.Question.Commit}
	run, err := o.st.LatestRun(ctx, task.ID)
	if err != nil || run == nil {
		return out
	}
	if msg, err := o.st.LastAssistantText(ctx, run.ID); err == nil && msg != nil {
		out.answer = strings.TrimSpace(msg.Content)
	}
	return out
}

// madeAskCode finds the task that got a question: the one it started, or the
// earlier one, when that was told or started again since.
func madeAskCode(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	act, err := o.st.GetAgentAction(ctx, owner, thread, id)
	if err != nil {
		return "", err
	}
	if act.TaskID == taskIDFor(id) {
		return madeTask(ctx, o, owner, thread, id)
	}
	var in askCodeInput
	if err := json.Unmarshal(act.Input, &in); err != nil {
		return "", err
	}
	told, err := o.st.TaskWasTold(ctx, act.TaskID, in.Question, act.UpdatedAt)
	if err != nil {
		return "", err
	}
	if told {
		return act.TaskID, nil
	}
	return madeRetry(ctx, o, owner, thread, id)
}
