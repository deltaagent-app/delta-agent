package model

import "time"

// States of an AgentThread. Exactly one holds, and the first that does wins.
const (
	// ThreadNeedsYou: something in it waits for the person (ThreadNeeds).
	ThreadNeedsYou = "needs_you"
	// ThreadWorking: a reply is being written, or an action or a task the
	// thread started is under way.
	ThreadWorking = "working"
	ThreadRecent  = "recent"
)

// Why a thread needs its person (ThreadNeeds.Reason).
const (
	// NeedsReply: the agent's last reply ends with answers to choose from.
	NeedsReply = "reply"
	// NeedsReplyFailed: the last reply failed.
	NeedsReplyFailed = "reply_failed"
	// NeedsApproval: an action waits to be accepted or rejected.
	NeedsApproval = "approval"
	// NeedsPlan: a drafted plan waits for approval.
	NeedsPlan = "plan"
	// NeedsQuestion and the ones below are about a task the thread started:
	// its agent asks something.
	NeedsQuestion = "question"
	// NeedsPermission: its agent shows a permission prompt.
	NeedsPermission = "permission"
	// NeedsSpendLimit: it is paused at its spend limit.
	NeedsSpendLimit = "spend_limit"
	// NeedsInput: it waits for a person, and what for could not be read.
	NeedsInput = "input"
	// NeedsLimit: a usage limit of its subscription stopped it (LimitStop).
	NeedsLimit = "usage_limit"
	// NeedsReview: it is ready for review.
	NeedsReview = "review"
	// NeedsTaskFailed: it failed.
	NeedsTaskFailed = "task_failed"
)

// ThreadReason is one thing in a thread that waits for its person.
type ThreadReason struct {
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
	// Task is the one it is about, for the reasons of a task.
	Task *AgentTaskRef `json:"task,omitempty"`
	// Handle names this one occurrence for POST …/handled. Absent for a
	// reason that only acting on it ends.
	Handle string `json:"handle,omitempty"`
}

// ThreadNeeds is why a thread needs its person: the reason that has waited
// longest, and the others behind it.
type ThreadNeeds struct {
	ThreadReason
	// Count is how many reasons there are, the first included.
	Count int `json:"count"`
	// Others are the rest, the longest waiting first.
	Others []ThreadReason `json:"others,omitempty"`
}

// ThreadList is GET /api/threads.
type ThreadList struct {
	Threads  []AgentThread    `json:"threads"`
	NeedsYou ThreadNeedsCount `json:"needs_you"`
	// NextCursor asks for the page after this one; "" on the last.
	NextCursor string `json:"next_cursor,omitempty"`
}

// ThreadNeedsCount counts the person's threads that need them and are not
// archived. No search, filter or page changes it.
type ThreadNeedsCount struct {
	Total int `json:"total"`
	// OtherAgents are those with another agent than the one filtered on; 0
	// without that filter.
	OtherAgents int `json:"other_agents"`
	// Agents counts by agent ID, "builtin" for the built-in one. An agent
	// without any is left out.
	Agents map[string]int `json:"agents"`
}
