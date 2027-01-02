package model

import (
	"encoding/json"
	"slices"
	"time"
)

// Autonomy is how far an agent of Agent mode goes in Work without asking the
// person it works for. Only that person sets it.
type Autonomy string

const (
	// AutonomyAsk puts every change to the person first.
	AutonomyAsk Autonomy = "ask"
	// AutonomyManage, the default, makes ordinary changes on its own. One
	// that reaches people outside Delta Agent waits.
	AutonomyManage Autonomy = "manage"
	// AutonomyAutopilot makes those too; it is also the level for closing
	// and merging work once an agent can.
	AutonomyAutopilot Autonomy = "autopilot"
)

func (a Autonomy) Valid() bool { return a.rank() > 0 }

// Below reports whether an agent does less by itself on a than on b.
func (a Autonomy) Below(b Autonomy) bool { return a.rank() < b.rank() }

func (a Autonomy) rank() int {
	return slices.Index([]Autonomy{AutonomyAsk, AutonomyManage, AutonomyAutopilot}, a) + 1
}

// BuiltinAgent is what a person set for the Agent everyone has.
type BuiltinAgent struct {
	Autonomy Autonomy `json:"autonomy"`
	// Limits and Paused are as in ThreadAgent.
	Limits AgentLimits `json:"limits"`
	Paused bool        `json:"paused,omitempty"`
	// CloseTasks and CloseIssues are as in ThreadAgent.
	CloseTasks  bool `json:"close_tasks,omitempty"`
	CloseIssues bool `json:"close_issues,omitempty"`
	// PushBranches is as in ThreadAgent.
	PushBranches bool `json:"push_branches,omitempty"`
	// PullBranches is as in ThreadAgent.
	PullBranches bool `json:"pull_branches,omitempty"`
	// Choice is the account, model and effort its threads start from.
	Choice ChatChoice `json:"choice,omitzero"`
}

// AgentAction is one change in Work an Agent turn made or proposes.
type AgentAction struct {
	ID string `json:"id"`
	// Turn is the Seq of the turn's opener.
	Turn int64 `json:"turn"`
	// Name is the action (create_issue), Title what it is about in the
	// agent's words and Input everything it asks for.
	Name  string          `json:"name"`
	Title string          `json:"title"`
	Input json.RawMessage `json:"input"`
	// Approval is why the person has to accept it; absent when the agent
	// acted on its own.
	Approval string `json:"approval,omitempty"`
	// Limit is the limit of the agent it had reached (ApprovalManyTasks to
	// ApprovalKeptFree), also when it waits for another reason.
	Limit string `json:"limit,omitempty"`
	State string `json:"state"`
	// Error says why carrying it out failed; a card can then still wait.
	Error string `json:"error,omitempty"`
	// Project is the project it acts in, or the one it made, as the reader
	// may see it now.
	Project *SourceProjectRef `json:"project,omitempty"`
	// Issue is the issue it made or is about, as it is now: absent once that
	// was deleted or its project is out of the reader's reach.
	Issue *IssueRef `json:"issue,omitempty"`
	// Tasks are the task it started or is about, or the queued ones it
	// orders, under the same conditions.
	Tasks []AgentTaskRef `json:"tasks,omitempty"`
	// Note is the note it saved; absent once that was deleted.
	Note *AgentNote `json:"note,omitempty"`
	// What accepting it means as things are now, for a waiting action only.
	// Tracker is the external tracker (github, …) it would write to, Now what
	// the fields it changes hold (of an issue, or of a library record), and
	// Refs the other issues it names.
	Tracker string         `json:"tracker,omitempty"`
	Now     map[string]any `json:"now,omitempty"`
	Refs    []IssueRef     `json:"refs,omitempty"`
	// OptionNames says what the ids in Input's options are called now, for a
	// waiting start. One that is gone has no name.
	OptionNames map[string]string `json:"option_names,omitempty"`
	// CloneJob is the clone that carries it out while it runs: its progress
	// is GET /api/projects/clone/jobs/{id}.
	CloneJob string `json:"clone_job,omitempty"`
	// Request is the pull or merge request a done push opened or added to.
	Request *ActionRequest `json:"request,omitempty"`
	// NextRuns is when a schedule that waits to be created, edited or resumed
	// would run first if that were accepted now.
	NextRuns []time.Time `json:"next_runs,omitempty"`
	// Queued counts the queued tasks a stop-all that has not run would hold.
	Queued int `json:"queued,omitempty"`
	// CanUndo: the person can put back what it changed, and UndoneAt is when
	// they did.
	CanUndo  bool       `json:"can_undo,omitempty"`
	UndoneAt *time.Time `json:"undone_at,omitempty"`
	// Sensitive: no level or setting skips its card, and only a person in a
	// signed-in session of their own accepts it.
	Sensitive bool `json:"sensitive,omitempty"`
	// Confirm is what the person has to type to accept it, for a waiting one that
	// asks for that. The server compares it.
	Confirm string `json:"confirm,omitempty"`
	// Typed names the secret values the person types on the card to accept it,
	// for a waiting one that needs some. The values themselves are in no
	// action: they go with the acceptance to the encrypted store.
	Typed []string `json:"typed,omitempty"`
	// DecidedAt is when the person accepted or rejected its card, and DecidedBy
	// their name then, "" without user accounts. Absent while it waits and for
	// one the agent made by itself.
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	DecidedBy string     `json:"decided_by,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`

	// DecidedByID is the account behind DecidedBy, or ActorOperator.
	DecidedByID string `json:"-"`
	// ProjectID, TargetID and TaskID are the stored ends of Project, Issue
	// and Tasks. A reader gets them through those, checked.
	ProjectID string `json:"-"`
	TargetID  string `json:"-"`
	TaskID    string `json:"-"`
	// EventID is the timeline event that holds what it replaced, 0 for none.
	EventID int64 `json:"-"`
}

// ActionRequest is the pull or merge request that the branch of a task went to.
type ActionRequest struct {
	URL      string `json:"url"`
	Provider string `json:"provider,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Target   string `json:"target_branch,omitempty"`
	// Existing: it was open already and got Commits new commits.
	Existing  bool `json:"existing,omitempty"`
	Commits   int  `json:"commits,omitempty"`
	Draft     bool `json:"draft,omitempty"`
	Conflicts bool `json:"conflicts,omitempty"`
}

// AgentTaskRef is a task as an action's card names it.
type AgentTaskRef struct {
	ID     string     `json:"id"`
	Title  string     `json:"title"`
	Status TaskStatus `json:"status"`
}

// TaskStarter is the agent of Agent mode that started a task, as only the
// person whose thread it was may see it.
type TaskStarter struct {
	// Agent is its name, "" for the built-in Agent.
	Agent    string `json:"agent,omitempty"`
	ThreadID string `json:"thread_id"`
}

// States of an AgentAction. Running is held only while it is carried out,
// which a clone can take minutes for.
const (
	ActionWaiting  = "waiting"
	ActionRunning  = "running"
	ActionDone     = "done"
	ActionFailed   = "failed"
	ActionRejected = "rejected"
)

// Why an AgentAction waits for the person.
const (
	// ApprovalAskFirst: the agent's level is AutonomyAsk.
	ApprovalAskFirst = "ask_first"
	// ApprovalUntrusted: the turn rests on web pages or private files,
	// which can hold instructions nobody gave.
	ApprovalUntrusted = "untrusted"
	// ApprovalTaskOutput: the turn rests on what the agent of a task wrote,
	// or may do so, and that can repeat what the task read anywhere.
	ApprovalTaskOutput = "task_output"
	// ApprovalNewProject: it creates a project, and a person chooses whether
	// that runs in the sandbox or on the host. No level does without a card.
	ApprovalNewProject = "new_project"
	// ApprovalSetting: it changes a project's settings or a spend limit,
	// which no level or setting does without a card.
	ApprovalSetting = "setting"
	// ApprovalSensitive: the action is declared sensitive, so no level, setting
	// or limit skips its card.
	ApprovalSensitive = "sensitive"
	// ApprovalWorkText: a sensitive action of a turn that rests on text of Work
	// somebody wrote, such as an issue. An ordinary change never waits for it.
	ApprovalWorkText = "work_text"
	// ApprovalExternal: the change goes to the project's issue tracker,
	// where people outside Delta Agent read it.
	ApprovalExternal = "external"
	// ApprovalOpenTask: its issue already has a task that is not finished.
	ApprovalOpenTask = "open_task"
	// ApprovalOwnWords: it answers a task's question in the agent's own words,
	// which can carry text of the private thread into the task.
	ApprovalOwnWords = "own_words"
	// ApprovalClosing: it marks a task done or closes an issue, which the agent
	// may not do by itself, or not for this one.
	ApprovalClosing = "closing"
	// ApprovalCancelling and ApprovalReopening: it cancels accepted work or
	// reopens a closed issue, which only the person decides.
	ApprovalCancelling = "cancelling"
	ApprovalReopening  = "reopening"
	// ApprovalPushing: it pushes a branch to the Git host and opens a request,
	// which the agent may not do by itself, or not for this task.
	ApprovalPushing = "pushing"
	// ApprovalPushFailed: the agent pushed by itself and that did not succeed;
	// the card is for another try.
	ApprovalPushFailed = "push_failed"
	// ApprovalPulling: it brings the branch of a main checkout up to date, which
	// the agent may not do by itself.
	ApprovalPulling = "pulling"
	// ApprovalSwitching: it switches the branch of a main checkout, and
	// ApprovalCleaning: it removes branches and worktrees. No level or setting
	// skips these cards.
	ApprovalSwitching = "switching"
	ApprovalCleaning  = "cleaning"
	// ApprovalCheckCommand: it sets or changes a project check, a command that
	// Delta Agent runs on its machine. No level or setting skips this card.
	ApprovalCheckCommand = "check_command"

	// ApprovalLibrary: it changes a skill, memory, template or learning, whose
	// text steers later tasks, so no level or setting lets an agent do it.
	ApprovalLibrary = "library"
	// ApprovalAutomation: it creates, edits or resumes a schedule or trigger, or
	// runs one whose tasks may do more than the agent can allow. Those start work
	// when nobody looks, so no level or setting skips this card.
	ApprovalAutomation = "automation"
	// ApprovalIssueWork: it changes which tasks an issue has, and the agent can
	// close that issue by itself, so the person checks what it is judged by.
	ApprovalIssueWork = "issue_work"
	// ApprovalStopAll: stopping everything in a project, below Autopilot.
	ApprovalStopAll = "stop_all"
	// ApprovalResuming: lifting a project's pause, at every level.
	ApprovalResuming = "resuming"

	// ApprovalBakeOffChoice: keeping one contender of a bake-off, or none,
	// stops the others and removes their folders. At every level.
	ApprovalBakeOffChoice = "bake_off_choice"

	// The limits of the agent (AgentLimits), which hold at every level.
	//
	// ApprovalManyTasks: it would bring the tasks the agent has open for the
	// person over TasksBeforeAsking.
	ApprovalManyTasks = "many_tasks"
	// ApprovalTasksToday: it started TasksPerDay tasks today.
	ApprovalTasksToday = "tasks_today"
	// ApprovalSpentToday: its tasks spent SpendPerDayCents today.
	ApprovalSpentToday = "spent_today"
	// ApprovalKeptFree: every subscription it could run on, or the one the
	// person named, has no more left than KeptFreePercent.
	ApprovalKeptFree = "kept_free"
)
