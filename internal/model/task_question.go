package model

// TaskQuestion marks a task that only answers a question about the code of a
// project. An agent of Agent mode asked it; the task runs in read_only and
// Delta Agent closes it itself when it answered and changed nothing
// (orchestrator/question_done.go). A nil Task.Question is any other task.
type TaskQuestion struct {
	// Text is the question as it was asked. Task.Prompt has it with the rules
	// for answering around it.
	Text string `json:"text"`
	// Follows is the task of an earlier question that this one goes on from,
	// when that task could not take it itself.
	Follows string `json:"follows,omitempty"`

	// Reads says what the task looks at, set at its start: QuestionWorktree,
	// QuestionCheckout or QuestionFolder.
	Reads string `json:"reads,omitempty"`
	// Commit is the commit it reads, empty outside git.
	Commit string `json:"commit,omitempty"`
	// Uncommitted reports that the project's checkout had uncommitted changes
	// at the start. A task in its own worktree did not read those; one in the
	// checkout did.
	Uncommitted bool `json:"uncommitted,omitempty"`

	// Pending is a next question for the task, kept until its agent has it: the
	// session it goes on in may have to start first. PendingFrom is the agent
	// that asks it, empty when Delta Agent itself tells it to go on.
	Pending     string `json:"pending,omitempty"`
	PendingFrom string `json:"pending_from,omitempty"`

	// TakenOver: a person wrote in the task. It is theirs to close from then on.
	TakenOver bool `json:"taken_over,omitempty"`
	// Answered: Delta Agent closed the task, because it answered and changed
	// nothing. Held is why it did not and left it in review (a QuestionHeld…
	// value). Both are about the latest turn and empty while one runs.
	Answered bool   `json:"answered,omitempty"`
	Held     string `json:"held,omitempty"`

	// Cleaned: Delta Agent removed its worktree, some time after it ended.
	Cleaned bool `json:"cleaned,omitempty"`
}

// What a question's task reads (TaskQuestion.Reads).
const (
	// QuestionWorktree: its own worktree on the project's last commit.
	QuestionWorktree = "worktree"
	// QuestionCheckout: the project's own checkout, as it was.
	QuestionCheckout = "checkout"
	// QuestionFolder: a folder without git, or without a commit.
	QuestionFolder = "folder"
)

// Why a question's task stays in review (TaskQuestion.Held).
const (
	// QuestionHeldPerson: a person wrote in the task.
	QuestionHeldPerson = "person"
	// QuestionHeldMode: a run of it was not held to reading.
	QuestionHeldMode = "mode"
	// QuestionHeldSubtasks: it has subtasks.
	QuestionHeldSubtasks = "subtasks"
	// QuestionHeldNoAnswer: its turn ended without an answer.
	QuestionHeldNoAnswer = "no_answer"
	// QuestionHeldChanged: the checkout is not as it was.
	QuestionHeldChanged = "changed"
	// QuestionHeldNoGit: without git there is nothing to compare with.
	QuestionHeldNoGit = "no_git"
	// QuestionHeldNotCompared: git could not say whether something changed.
	QuestionHeldNotCompared = "not_compared"
)

// IsQuestion reports whether the task only answers a question. It is never
// work to review, merge or take further.
func (t Task) IsQuestion() bool { return t.Question != nil }
