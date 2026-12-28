package model

import (
	"slices"
	"time"
)

// A recurring question its owner puts to one of their private Agent
// threads. It belongs to the thread and dies with it; it has no project and
// creates no task.

// What a scheduled run leaves in the thread.
const (
	// AgentScheduleReply is an ordinary turn, with the conversation so far.
	AgentScheduleReply = "reply"
	// AgentScheduleReport is a revision of the schedule's own report, with
	// its summary as the turn's answer.
	AgentScheduleReport = "report"
)

// AgentScheduleMaxFailures is how many runs may fail in a row before the
// schedule is switched off.
const AgentScheduleMaxFailures = 5

// Why a scheduled run was skipped: the turn's failure code. A skip for one
// of the first four, or for a reached spend limit, says nothing about the
// schedule itself and does not count as a failure (AgentSkipCounts).
const (
	// AgentSkipPaused: the server was paused when it was due.
	AgentSkipPaused = "paused"
	// AgentSkipAgentPaused: the owner paused the thread's agent.
	AgentSkipAgentPaused = "agent_paused"
	// AgentSkipMissed: the server did not run when it was due, and the
	// schedule skips missed runs.
	AgentSkipMissed = "missed"
	// AgentSkipBusy: no slot came free in time.
	AgentSkipBusy = "busy"
	// AgentSkipAccount: the owner's account is disabled or may not ask.
	AgentSkipAccount = "account_off"
	// AgentSkipReportsFull: the thread holds the most reports it can.
	AgentSkipReportsFull = "reports_full"
	// AgentSkipBlocked: the owner blocked the subscription the thread runs on.
	AgentSkipBlocked = "subscription_blocked"
	// AgentSkipModelBlocked: the owner blocked the thread's model.
	AgentSkipModelBlocked = "model_blocked"
	// AgentSkipAccountRemoved: the thread's Claude account is removed.
	AgentSkipAccountRemoved = "claude_account_removed"
	// AgentSkipAccountNotAllowed: no project the owner works in allows the
	// thread's Claude account.
	AgentSkipAccountNotAllowed = "claude_account_not_allowed"
	// AgentSkipModelGone: the account no longer offers the thread's model.
	AgentSkipModelGone = "model_unavailable"
	// AgentSkipAccountPerTurn: the thread follows the default of somebody
	// else's agent, on an account that costs money per turn.
	AgentSkipAccountPerTurn = "claude_account_per_turn"
	// AgentSkipCodexNotChosen: the thread follows the default of somebody
	// else's agent, which is Codex: only the person chooses that.
	AgentSkipCodexNotChosen = "codex_not_chosen"
	// AgentSkipCodexNotAllowed: no project the owner works in allows Codex.
	AgentSkipCodexNotAllowed = "codex_not_allowed"
	// AgentSkipCodexUnavailable: Codex cannot write replies on this server.
	AgentSkipCodexUnavailable = "codex_unavailable"
	// AgentSkipModelUnpriced: a spend limit cannot count the thread's model.
	AgentSkipModelUnpriced = "model_unpriced"
	// AgentSkipAgent: the owner cannot use the thread's agent now
	// (AgentThread.AgentOff).
	AgentSkipAgent = "agent_off"
	// AgentSkipBudget and AgentSkipAutomationBudget: a spend limit for all
	// projects, or the one for automations, is reached.
	AgentSkipBudget           = QueueHoldPlatformBudgetReached
	AgentSkipAutomationBudget = QueueHoldAutomationBudgetReached
)

// AgentSkipsPassing are the reasons of a skip that end by themselves.
var AgentSkipsPassing = []string{AgentSkipPaused, AgentSkipAgentPaused, AgentSkipMissed, AgentSkipBusy, AgentSkipBudget, AgentSkipAutomationBudget}

// AgentSkipCounts reports whether a skip for reason counts as a failure.
func AgentSkipCounts(reason string) bool { return !slices.Contains(AgentSkipsPassing, reason) }

// AgentSchedule is a recurring question.
type AgentSchedule struct {
	ID       string `json:"id"`
	ThreadID string `json:"thread_id"`
	// ThreadTitle and ThreadArchived are the thread's, on each read. An
	// archived thread's schedules do not run.
	ThreadTitle    string `json:"thread_title"`
	ThreadArchived bool   `json:"thread_archived,omitempty"`
	Question       string `json:"question"`
	// Output is reply or report.
	Output string `json:"output"`
	// Weekdays ("mon".."sun") and Times ("HH:MM") are local to Timezone.
	Weekdays []string `json:"weekdays"`
	Times    []string `json:"times"`
	Timezone string   `json:"timezone"`
	// MissedRun is run_once or skip, as a Work schedule's.
	MissedRun string `json:"missed_run"`
	Enabled   bool   `json:"enabled"`
	// Notify sends a notification when a run ends; NotifyText also puts the
	// answer (a report's summary) in it.
	Notify     bool `json:"notify"`
	NotifyText bool `json:"notify_text"`
	// Failures counts the runs that failed in a row. Stopped is set when
	// they switched the schedule off.
	Failures int  `json:"failures"`
	Stopped  bool `json:"stopped,omitempty"`
	// ReportID is the report its runs write, once one exists.
	ReportID  string            `json:"report_id,omitempty"`
	NextRunAt time.Time         `json:"next_run_at"`
	LastRun   *AgentScheduleRun `json:"last_run,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
}

// AgentScheduleRun is a schedule's newest run: a turn of its thread.
type AgentScheduleRun struct {
	Turn int64 `json:"turn"`
	// State and Failure are the turn's; a skipped run is failed with the
	// reason as its failure.
	State   string `json:"state"`
	Failure string `json:"failure,omitempty"`
	// Run is the account the turn ran on, as on its opener.
	Run *ChatRun  `json:"run,omitempty"`
	At  time.Time `json:"at"`
	TurnSchedule
}

// TurnSchedule marks a turn a schedule started or skipped.
type TurnSchedule struct {
	// ScheduleID may name a schedule deleted since.
	ScheduleID string `json:"schedule_id"`
	// DueAt is the occurrence; absent for a run started by hand.
	DueAt *time.Time `json:"due_at,omitempty"`
	// Missed counts the earlier occurrences the run stands for.
	Missed int `json:"missed,omitempty"`
	// ReportID and Revision are the report revision the run saved.
	ReportID string `json:"report_id,omitempty"`
	Revision int    `json:"revision,omitempty"`
}
