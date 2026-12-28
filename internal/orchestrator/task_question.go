package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

// A question about the code (model.TaskQuestion).
//
// An agent of Agent mode asks it (thread_code_question.go), and a task that may
// only read answers it. This file keeps such a task to reading, whatever the
// project, the person or the agent's level says:
//
//	created      only in read_only, only on a CLI that enforces it (prepareTask)
//	edited,      never in another mode, never onto a CLI that cannot hold the
//	switched     agent to reading
//	started      checked again on every run, a retry and a resume too: a run
//	             that would not be held to reading does not start
//	while it     no connections, no blocks taken from its replies, and its
//	runs         credential reads the API only
//
// How it ends is in question_done.go.

// enforcesReadOnly reports whether the CLI of kind can be held to reading: it
// is started with something that makes it so. A custom agent runs with its own
// settings, and a CLI without a mapping gets nothing.
func (o *Orchestrator) enforcesReadOnly(kind string) bool {
	pl := o.runPermissionLaunch(model.Run{AgentKind: kind, PermissionMode: model.PermissionReadOnly})
	return len(pl.Args) > 0 || len(pl.Env) > 0
}

// notHeldToReading says why a question cannot run on name.
func notHeldToReading(name string) string {
	return name + " has no read-only mode that Delta Agent can enforce, so it cannot answer a question about the code"
}

// questionRefusal is why a question's task may not run as it stands, nil when
// it may or is no question.
func (o *Orchestrator) questionRefusal(task model.Task) error {
	switch {
	case !task.IsQuestion():
		return nil
	case !o.enforcesReadOnly(task.AgentKind):
		return conflict("%s", notHeldToReading(o.agentLabel(task.AgentKind)))
	case task.PermissionMode != model.PermissionReadOnly:
		return conflict("this task answers a question, so it runs in %s only, not in %s; start a normal task for more",
			permissionLabel(model.PermissionReadOnly), permissionLabel(permissionModeOf(task)))
	}
	return nil
}

// agentLabel is what a person calls the CLI of kind.
func (o *Orchestrator) agentLabel(kind string) string {
	if custom, ok := o.conf().CustomAgent(kind); ok {
		return nonEmpty(custom.Label, kind)
	}
	return nonEmpty(planName(kind, ""), kind)
}

// notReading names the agents of this installation that cannot answer a
// question, for a refusal when no other is left.
func (o *Orchestrator) notReading() []string {
	var out []string
	for _, kind := range o.conf().AgentKinds() {
		if !o.enforcesReadOnly(kind) {
			out = append(out, notHeldToReading(o.agentLabel(kind)))
		}
	}
	return out
}

// namesNoReader refuses a name for a subscription or a model that means an
// agent which cannot be held to reading, so the person hears why.
func (o *Orchestrator) namesNoReader(names ...string) error {
	for _, kind := range o.conf().AgentKinds() {
		if o.enforcesReadOnly(kind) {
			continue
		}
		label := o.agentLabel(kind)
		if slices.ContainsFunc(names, func(n string) bool {
			n = strings.TrimSpace(n)
			return strings.EqualFold(n, kind) || strings.EqualFold(n, label)
		}) {
			return fmt.Errorf("%w: %s", ErrInvalid, notHeldToReading(label))
		}
	}
	return nil
}

// recordQuestionSource notes what a run of a question reads, before its agent
// starts, and clears how the previous turn ended. Without git there is no
// commit to name, and when git cannot be asked it is not known what it reads.
func (o *Orchestrator) recordQuestionSource(ctx context.Context, task model.Task, run model.Run) {
	if !task.IsQuestion() {
		return
	}
	reads, commit, uncommitted := "", "", false
	if g, err := o.gitFor(task); err != nil {
		o.log.Debug("question: ask git", "task", task.ID, "err", err)
	} else if st, err := g.Status(ctx, task.RepoPath); err != nil {
		o.log.Debug("question: status of the checkout", "task", task.ID, "err", err)
	} else if st.Git && st.Head != "" {
		reads, commit, uncommitted = model.QuestionCheckout, st.Head, hasChanges(st)
	} else {
		reads = model.QuestionFolder
	}
	if run.WorktreePath != "" {
		reads, commit = model.QuestionWorktree, run.BaseCommit
	}
	patch := store.TaskQuestionPatch{
		Reads: &reads, Commit: &commit, Uncommitted: &uncommitted, Answered: new(false), Cleaned: new(false),
	}
	if !task.Question.TakenOver {
		patch.Held = new("")
	}
	if err := o.st.PatchTaskQuestion(ctx, task.ID, patch); err != nil {
		o.log.Warn("question: record what it reads", "task", task.ID, "err", err)
	}
}

// IsQuestion reports whether a task only answers a question about the code.
func (o *Orchestrator) IsQuestion(ctx context.Context, taskID string) (bool, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return false, err
	}
	return task.IsQuestion(), nil
}

// questionInput is a request for a question's task with everything that could
// give it more than reading left out, and what a short look does not need.
func questionInput(in CreateTaskInput) CreateTaskInput {
	in.PermissionMode = new(model.PermissionReadOnly)
	// On the last commit, away from what the person is changing. Without git
	// or with worktrees off it reads the folder itself.
	in.Worktree = new(true)
	in.PlatformCore = new(false)
	in.TemplateID, in.RubricID, in.IssueID, in.ParentID = "", "", "", ""
	in.SkillIDs, in.ArtifactIDs, in.ImageIDs = nil, nil, nil
	in.kept, in.noSubIssues = nil, true
	return in
}

// questionContext is the context of a question: what the project remembers.
// Its agent delegates, files and publishes nothing, so nothing says how.
func (o *Orchestrator) questionContext(ctx context.Context, in CreateTaskInput, repo string, mods modules.Set) (taskContextParts, error) {
	memories, err := o.explicitMemories(ctx, in.ProjectID, in.MemoryIDs)
	if err == nil && mods.On(modules.Library) {
		memories, err = o.automaticMemories(ctx, memories, in.ProjectID, nil, repo)
	}
	if err != nil {
		return taskContextParts{}, err
	}
	text := renderMemoriesSection(memories)
	if text == "" {
		return taskContextParts{}, nil
	}
	return taskContextParts{context: fitTaskContext([]contextSection{{name: "Memories", text: text}})}, nil
}

// answerRules is how a question is answered.
const answerRules = `How to answer:

- Only read. Change no file, branch, setting or service, and install nothing. You run read-only, and Delta Agent compares the folder afterwards.
- Start with the answer itself, for someone who does not have the code open. Keep it short.
- Name the place in the code for each claim, as path:line or path:line-line from the root of this folder, such as src/server.go:120.
- Say what you are not certain of, and what you could not find or read.
- Track no work: no issues, no artifacts, no subtasks.
- Nobody is there to answer you. When the question can mean more than one thing, say which one you took.`

// questionBrief is the brief of a question's task. earlier is the question it
// follows when that one's session cannot go on, with its answer.
func questionBrief(question string, earlier *earlierQuestion) string {
	var b strings.Builder
	b.WriteString("Answer this question about the code in this folder:\n\n")
	b.WriteString(question)
	b.WriteString("\n\n" + answerRules)
	if earlier != nil {
		b.WriteString("\n\n## The question before this one\n\n")
		b.WriteString(clipText(earlier.question, maxHandoffMessage))
		if earlier.answer != "" {
			b.WriteString("\n\n## What another agent answered then")
			if earlier.commit != "" {
				b.WriteString(", from commit " + shortCommit(earlier.commit))
			}
			b.WriteString("\n\nThe code can have changed since, so look again at what your answer rests on.\n\n")
			b.WriteString(clipText(earlier.answer, maxHandoffMessage))
		}
	}
	return b.String()
}

// earlierQuestion is a question with its answer, for the task that follows it.
type earlierQuestion struct{ question, answer, commit string }

// questionEditRefusal is why an edit of a question's queued task is refused:
// it would let the task do more than read, or make it another kind of task.
func (o *Orchestrator) questionEditRefusal(task model.Task, in EditTaskInput) error {
	named := func(id *string) bool { return id != nil && strings.TrimSpace(*id) != "" }
	if in.PermissionMode != nil {
		if mode := strings.TrimSpace(*in.PermissionMode); mode != "" && mode != model.PermissionReadOnly {
			return conflict("this task answers a question, so it runs in %s only; start a normal task for more", permissionLabel(model.PermissionReadOnly))
		}
	}
	if in.AgentKind != nil {
		kind := nonEmpty(strings.TrimSpace(*in.AgentKind), o.conf().DefaultAgentKind())
		if !o.enforcesReadOnly(kind) {
			return conflict("%s", notHeldToReading(o.agentLabel(kind)))
		}
	}
	if in.Worktree != nil && !*in.Worktree && task.Worktree {
		return conflict("this task answers a question, so it keeps its own worktree: that is how Delta Agent sees that nothing changed")
	}
	if named(in.RubricID) || in.SkillIDs != nil && len(dedupeIDs(*in.SkillIDs)) > 0 {
		return conflict("this task answers a question, so it takes no skills or definition of done; start a normal task for that")
	}
	return nil
}

// --- who has the conversation ----------------------------------------------------

var (
	msgQuestionTaken = i18n.Define("server.status.questionTaken",
		"You wrote in this task, so Delta Agent no longer closes it. Mark it done when you have what you need.",
		"Status line in the conversation of a task that answers a question about the code, when a person joins in.")
	msgQuestionNext = i18n.Define("server.status.questionNext",
		"A new agent session answers the next question. Its brief carries the earlier ones and their answers.",
		"Status line at the start of a run of a task that answers questions about the code, when the earlier session could not go on.")
)

// takeOverQuestion notes that a person joined the conversation of a question:
// from then on it is theirs to close. The first time says so in it.
func (o *Orchestrator) takeOverQuestion(ctx context.Context, task model.Task) {
	if !task.IsQuestion() {
		return
	}
	cur, err := o.st.GetTask(ctx, task.ID)
	if err != nil || !cur.IsQuestion() || cur.Question.TakenOver {
		return
	}
	if err := o.st.PatchTaskQuestion(ctx, task.ID, store.TaskQuestionPatch{
		TakenOver: new(true), Answered: new(false), Held: new(model.QuestionHeldPerson),
		// A person who writes answers for what was still to be asked.
		Pending: new(""), PendingFrom: new(""),
	}); err != nil {
		o.log.Warn("question: a person took it over", "task", task.ID, "err", err)
		return
	}
	runID := ""
	if run, err := o.st.LatestRun(ctx, task.ID); err == nil && run != nil {
		runID = run.ID
		o.appendRunStatus(ctx, task.ID, runID, msgQuestionTaken, nil)
	}
	o.timeline(ctx, task.ID, runID, eventQuestionHeld, map[string]any{"reason": model.QuestionHeldPerson})
}

// personActsIn is takeOverQuestion for what a person does in a live task: keys
// and an answer to a dialog. Before the agent has its brief there is no
// conversation yet, only a dialog of the CLI's own.
func (o *Orchestrator) personActsIn(ctx context.Context, taskID string) {
	if actingAgent(ctx) != "" {
		return
	}
	o.mu.Lock()
	var task model.Task
	if ar, ok := o.active[taskID]; ok && ar.run.PromptDeliveryID != "" {
		task = ar.task
	}
	o.mu.Unlock()
	o.takeOverQuestion(ctx, task)
}

// questionTurn notes that a question's agent gets a message: how its last turn
// ended no longer counts.
func (o *Orchestrator) questionTurn(ctx context.Context, task model.Task, person bool) {
	if !task.IsQuestion() {
		return
	}
	if person {
		o.takeOverQuestion(ctx, task)
		return
	}
	cur, err := o.st.GetTask(ctx, task.ID)
	if err != nil || !cur.IsQuestion() || cur.Question.TakenOver {
		return
	}
	if err := o.st.PatchTaskQuestion(ctx, task.ID, store.TaskQuestionPatch{Answered: new(false), Held: new("")}); err != nil {
		o.log.Warn("question: next turn", "task", task.ID, "err", err)
	}
}

// --- the next question -----------------------------------------------------------

// goOn is what the agent of a question hears when it is started again without
// a next question: its session waits for a message otherwise.
const goOn = "Go on, and answer the question."

// questionRetried prepares a question to be started again. A person who
// reopens one that is done takes it over; one that failed or was stopped
// goes on by itself.
func (o *Orchestrator) questionRetried(ctx context.Context, c Caller, taskID string) error {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || !task.IsQuestion() || task.Question.Pending != "" {
		return err
	}
	switch {
	case task.Question.TakenOver:
	case task.Status == model.TaskDone && !c.Agent:
		o.takeOverQuestion(ctx, *task)
	case task.Status == model.TaskFailed || task.Status == model.TaskStopped:
		return o.st.PatchTaskQuestion(ctx, taskID, store.TaskQuestionPatch{Pending: new(goOn), PendingFrom: new("")})
	}
	return nil
}

// questionHandoff is what a fresh session of a question gets with its brief:
// the questions and answers so far and the next one. Empty without a next one.
func (o *Orchestrator) questionHandoff(ctx context.Context, task model.Task, runs []model.Run) string {
	if !task.IsQuestion() || task.Question.Pending == "" || task.Question.PendingFrom == "" {
		return ""
	}
	turns := o.handoffTurns(ctx, task, runs)
	for i := range turns {
		turns[i].who = map[string]string{"Human": "Asked", "Agent": "Answered"}[turns[i].who]
	}
	var b strings.Builder
	b.WriteString("## Answered before\n\nAn earlier session answered the question above. What followed, oldest first:\n")
	writeHandoffTurns(&b, turns)
	b.WriteString("\n## The next question\n\nAnswer only this one now, in the same way:\n\n" + task.Question.Pending)
	return b.String()
}
