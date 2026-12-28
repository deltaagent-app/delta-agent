package model

import (
	"strings"
	"time"
)

// Kinds of news about a task that an agent of Agent mode started, or ran the
// checks of.
const (
	// FollowUpReview: its turn settled into review.
	FollowUpReview = "review"
	// FollowUpFailed: it failed.
	FollowUpFailed = "failed"
	// FollowUpQuestion: its agent shows a question or a permission prompt.
	FollowUpQuestion = "question"
	// FollowUpStuck: it waits for a person without one that could be read,
	// or is paused at its spend limit.
	FollowUpStuck = "stuck"
	// FollowUpAnswered: it answered a question about the code, and Delta Agent
	// marked it done.
	FollowUpAnswered = "answered"
	// FollowUpLimit: a usage limit stopped it. It goes before the name that
	// the news was recorded under ("limit:review:12"), when the thread is
	// told: a log can name the limit just after the turn settled.
	FollowUpLimit = "limit"
	// FollowUpMerged: its request was merged on the Git host. The address of
	// the request comes after it, so each is told once.
	FollowUpMerged = "merged"
	// FollowUpChecks: the checks that the agent ran for it are finished. The
	// action that ran them comes after it.
	FollowUpChecks = "checks"
	// FollowUpBakeOff: every contender of a bake-off that the agent created
	// has settled. It is told on one of the contenders.
	FollowUpBakeOff = "bake_off"
)

// Why a thread does not go on by itself, beside the reasons a scheduled run is
// skipped for (AgentSkip…).
const (
	// FollowUpHeldRow: MaxFollowUpsInRow automatic turns since the person's
	// last message.
	FollowUpHeldRow = "in_a_row"
	// FollowUpHeldLoop: without a limit on the turns of a day, the last
	// MaxFollowUpsInRow of them told nothing new, and neither would the next.
	FollowUpHeldLoop = "loop"
	// FollowUpHeldDay: AgentLimits.TurnsPerDay with this agent today.
	FollowUpHeldDay = "day"
	// FollowUpHeldOff: the person lets this agent begin no turn by itself.
	FollowUpHeldOff = "off"
	// FollowUpHeldUsage: the plan of the thread's account is full.
	FollowUpHeldUsage = "usage_exhausted"
)

// MaxFollowUpsInRow bounds the automatic turns of a thread without a message
// from the person. How many there are in a day is theirs to set (AgentLimits).
// Where they lifted that limit, it bounds those that tell no new fact instead.
const MaxFollowUpsInRow = 5

// AgentFollowUp is one piece of news about a task for the thread whose agent
// started it.
type AgentFollowUp struct {
	TaskID, RunID string
	// Event names the news within the run: its kind, then what tells it from
	// the next of that kind.
	Event    string
	ThreadID string
	ActionID string
	// State is pending, sent or dropped. Held is why a pending one waits.
	State, Held string
	// Turn is the automatic turn that told the agent.
	Turn      int64
	Tries     int
	CreatedAt time.Time
	// Limited: a usage limit stopped the task, as its thread is told now.
	Limited bool
	// At is when it happened. It is not kept: recording the news makes it the
	// thread's last activity.
	At time.Time
}

// Kind is the FollowUp… kind of the news.
func (f AgentFollowUp) Kind() string {
	kind, _, _ := strings.Cut(f.Event, ":")
	return kind
}

// States of an AgentFollowUp.
const (
	FollowUpPending = "pending"
	FollowUpSent    = "sent"
	FollowUpDropped = "dropped"
)

// TurnFollowUp marks an automatic turn: one Delta Agent started because of
// tasks the thread's agent had started.
type TurnFollowUp struct {
	// Tasks are the tasks it was about, where the reader still reaches them.
	Tasks []TaskNews `json:"tasks,omitempty"`
}

// TaskNews is a task as it is now, with the news the turn was about: review,
// failed, question, stuck, answered, limit, merged or checks.
type TaskNews struct {
	AgentTaskRef
	Event string `json:"event"`
}

// ThreadFollowUp is news that waits for a next automatic turn.
type ThreadFollowUp struct {
	Waiting int `json:"waiting"`
	// Held is why it does not start: in_a_row, loop, day, off,
	// usage_exhausted or a reason a scheduled run is skipped for. Absent when
	// it only takes a moment.
	Held string `json:"held,omitempty"`
}
