package model

import (
	"slices"
	"time"
)

// States of an AgentPlan.
const (
	PlanDraft = "draft"
	// PlanCreating: its new project is being made.
	PlanCreating = "creating"
	PlanCreated  = "created"
)

// Whether the work of an AgentPlan starts by itself. "" is that the person did
// not choose it.
const (
	PlanStartsOn      = "on"
	PlanStartsStopped = "stopped"
	// PlanStartsDone: every issue of it was started, closed or deleted.
	PlanStartsDone = "done"
)

// AgentPlan is a plan an agent of Agent mode drafted in a thread: a parent
// issue with ordered sub-issues. Nothing of it exists in Work until the person
// approves it, whatever the agent's level.
type AgentPlan struct {
	ID string `json:"id"`
	// Turn is the Seq of the opener whose turn last wrote it.
	Turn     int64  `json:"turn"`
	State    string `json:"state"`
	Revision int    `json:"revision"`
	// Edited: the person changed it since the agent last wrote it.
	Edited bool `json:"edited,omitempty"`
	// Untrusted: it was written after reading web pages or private files.
	// TaskOutput: after reading what the agent of a task wrote.
	Untrusted  bool `json:"untrusted,omitempty"`
	TaskOutput bool `json:"task_output,omitempty"`
	// Project is where the issues go, as the reader may see it now. Without
	// a name nothing else of the plan is told. NewProject is the project the
	// approval creates first.
	Project    *SourceProjectRef `json:"project,omitempty"`
	NewProject *PlanProject      `json:"new_project,omitempty"`
	Parent     PlanIssue         `json:"parent"`
	Items      []PlanItem        `json:"items"`
	// Error is why the last approval did not get through.
	Error string `json:"error,omitempty"`
	// Tracker is the external tracker (github, …) an approval would also
	// create the issues in, as things are now.
	Tracker string `json:"tracker,omitempty"`
	// CloneJob is the clone it waits for while creating: its progress is GET
	// /api/projects/clone/jobs/{id}.
	CloneJob string `json:"clone_job,omitempty"`

	// Starts is a PlanStarts… value, Hold what keeps all of it from
	// starting, and AtOnce how many tasks the agent may have open at a time.
	Starts string    `json:"starts,omitempty"`
	Hold   *PlanWait `json:"hold,omitempty"`
	AtOnce int       `json:"at_once,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// ProjectID is the stored end of Project. StartsLevel is the agent's
	// level when the person chose to start the work.
	ProjectID   string   `json:"-"`
	StartsLevel Autonomy `json:"-"`
}

// PlanProject is a project that is made with a plan: what create_project asks
// for. Folder is the full path.
type PlanProject struct {
	Start       string `json:"start"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Folder      string `json:"folder"`
	URL         string `json:"url,omitempty"`
	Branch      string `json:"branch,omitempty"`
	// Connection is the name of the one a clone signs in with, "" for none.
	Connection *string `json:"connection,omitempty"`
	// Unlinked: the thread's agent is someone else's, so it cannot work in
	// the project and starts nothing there.
	Unlinked bool `json:"unlinked,omitempty"`
}

// PlanIssue is what an issue of a plan says.
type PlanIssue struct {
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Priority    int      `json:"priority"`
	Labels      []string `json:"labels,omitempty"`
	// IssueID is the issue it became. Issue is that one as it is now, absent
	// once it was deleted.
	IssueID string    `json:"issue_id,omitempty"`
	Issue   *IssueRef `json:"issue,omitempty"`
}

// PlanItem is one sub-issue of a plan.
type PlanItem struct {
	// ID is its name within the plan. It never changes.
	ID string `json:"id"`
	PlanIssue
	// BlockedBy are the ids of the items that have to be finished first.
	BlockedBy []string `json:"blocked_by,omitempty"`
	// Difficulty is one of Difficulties, Reason why: the subscription and the
	// model that do the work are chosen from it.
	Difficulty string `json:"difficulty"`
	Reason     string `json:"reason,omitempty"`
	// Wait is why its work does not start yet; Start the action that started
	// it.
	Wait  *PlanWait    `json:"wait,omitempty"`
	Start *AgentAction `json:"start,omitempty"`
}

// PlanWait is why something of a started plan does not start.
type PlanWait struct {
	// Why is a PlanWait… or PlanHold… value.
	Why string `json:"why"`
	// Issues are the ones it waits for.
	Issues []IssueRef `json:"issues,omitempty"`
	// Text says more, in Delta Agent's words.
	Text string `json:"text,omitempty"`
}

// Why an item of a started plan does not start yet.
const (
	// PlanWaitBlocked: an issue before it is not done.
	PlanWaitBlocked = "blocked"
	// PlanWaitIssueOpen: so it is, but its task is done: what is left is that
	// a person marks the issue done. An agent on Autopilot that finished the
	// task has closed it already, if it could.
	PlanWaitIssueOpen = "issue_open"
	// PlanWaitUnmerged: that is done, but the work of its task is not merged.
	PlanWaitUnmerged = "unmerged"
	// PlanWaitUncommitted: it is merged, but the task's worktree has changes
	// that were never committed.
	PlanWaitUncommitted = "uncommitted"
	// PlanWaitUnknown: whether it is merged cannot be told now.
	PlanWaitUnknown = "unknown"
	// PlanWaitCancelled and PlanWaitGone: it was cancelled or deleted, so the
	// person decides.
	PlanWaitCancelled = "cancelled"
	PlanWaitGone      = "gone"
	// PlanWaitParked: the issue itself is not in todo.
	PlanWaitParked = "parked"
	// PlanWaitTask: it has a task that did not come from the plan.
	PlanWaitTask = "task"
	// PlanWaitRoom, PlanWaitTasksToday and PlanWaitSpentToday: a limit of the
	// agent is reached (AgentLimits).
	PlanWaitRoom       = ApprovalManyTasks
	PlanWaitTasksToday = ApprovalTasksToday
	PlanWaitSpentToday = ApprovalSpentToday
	// PlanWaitUsage: no subscription or model may take the work now.
	PlanWaitUsage = "usage"
	// PlanWaitFailed: its task could not be started. Only the person has that
	// tried again.
	PlanWaitFailed = "failed"
)

// Why nothing of a started plan starts.
const (
	// PlanHoldPaused: Delta Agent or the project is paused, PlanHoldAgentPaused
	// that the person paused the agent.
	PlanHoldPaused      = "paused"
	PlanHoldAgentPaused = "agent_paused"
	// PlanHoldThread: the conversation is archived.
	PlanHoldThread = "thread"
	// PlanHoldAccount: the person may not work with agents any more,
	// PlanHoldAgent not with this one, and PlanHoldProject not in the project.
	PlanHoldAccount = "account"
	PlanHoldAgent   = "agent"
	PlanHoldProject = "project"
	// PlanHoldLink: the agent is not linked to the project.
	PlanHoldLink = "link"
	// PlanHoldLevel: the agent may do less by itself than when the person
	// chose to start the work.
	PlanHoldLevel = "level"
	// PlanHoldArchived: the project is archived, PlanHoldModule that it has
	// no issues any more.
	PlanHoldArchived = "archived"
	PlanHoldModule   = "module"
	// PlanHoldParent: the plan's own issue is closed or deleted.
	PlanHoldParent = "parent"
)

// PlanOrder is the order in which items can be made: each after the ones it
// waits for, and otherwise as they stand. When some wait for each other, circle
// holds the ids of one such round, each waiting for the next and the last for
// the first. Blockers that are not items are ignored.
func PlanOrder(items []PlanItem) (order []int, circle []string) {
	at := make(map[string]int, len(items))
	for i, item := range items {
		at[item.ID] = i
	}
	const (
		open = iota
		entered
		left
	)
	state := make([]int, len(items))
	var path []string
	var visit func(i int) bool
	visit = func(i int) bool {
		switch state[i] {
		case left:
			return true
		case entered:
			circle = slices.Clone(path[slices.Index(path, items[i].ID):])
			return false
		}
		state[i] = entered
		path = append(path, items[i].ID)
		// In outline order, so that the result does not depend on how the
		// blockers are listed.
		var before []int
		for _, id := range items[i].BlockedBy {
			if n, ok := at[id]; ok {
				before = append(before, n)
			}
		}
		slices.Sort(before)
		for _, n := range before {
			if !visit(n) {
				return false
			}
		}
		path = path[:len(path)-1]
		state[i] = left
		order = append(order, i)
		return true
	}
	for i := range items {
		if !visit(i) {
			return nil, circle
		}
	}
	return order, nil
}
