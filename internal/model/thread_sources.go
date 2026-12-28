package model

import "time"

// Work sources are read-only Work data a person attaches to a private Agent
// thread: summaries of issues and tasks, their status changes and usage,
// for projects they read and a date range. The server assembles them at
// each turn; the model gets them as data, never tools.

// Date range presets. Each is resolved at every turn in the owner's
// timezone and ends with today, except last_week (the Monday to Sunday
// before this week); custom names two calendar dates.
const (
	SourceToday      = "today"
	SourceThisWeek   = "this_week"
	SourceLastWeek   = "last_week"
	SourceLast7Days  = "last_7_days"
	SourceLast30Days = "last_30_days"
	SourceCustom     = "custom"
)

// Why a selected project gave a turn nothing.
const (
	SourceDroppedNoAccess = "no_access"
	SourceDroppedArchived = "archived"
	SourceDroppedMissing  = "missing"
	SourceDroppedBudget   = "budget"
	SourceDroppedFailed   = "unavailable"
	// SourceDroppedUnlinked: the thread's agent is not linked to it (any more).
	SourceDroppedUnlinked = "not_linked"
)

// Access of a selected or recorded project, as of the read.
const (
	SourceAccessOK       = "ok"
	SourceAccessNone     = "no_access"
	SourceAccessArchived = "archived"
	SourceAccessMissing  = "missing"
	// SourceAccessUnlinked is only for a thread's selection and an agent's
	// notes: the agent is not linked to the project, whatever the reader may
	// open.
	SourceAccessUnlinked = "not_linked"
)

// What a project's usage figures are.
const (
	SourceUsageComplete    = "complete"
	SourceUsagePartial     = "partial"
	SourceUsageMissing     = "missing"
	SourceUsageNone        = "none"
	SourceUsageUnavailable = "unavailable"
)

// SourceRange is the date range of a selection. From and To are calendar
// dates (YYYY-MM-DD, both included) for custom only; Timezone is the IANA
// zone it was saved in. Each turn cuts the days in the owner's timezone
// (their account's, else their browser's) and in Timezone only without one.
type SourceRange struct {
	Preset   string `json:"preset"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Timezone string `json:"timezone"`
}

// ThreadSources is what a thread's owner attached: project ids, in their
// order, and a date range. It is stored on the thread.
type ThreadSources struct {
	Projects []string    `json:"projects"`
	Range    SourceRange `json:"range"`
}

// SourceWindow is a range resolved at one moment: the first and last
// calendar day it covers (both included) and the instants [Start, End).
type SourceWindow struct {
	Preset   string    `json:"preset"`
	Timezone string    `json:"timezone"`
	From     string    `json:"from"`
	To       string    `json:"to"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
}

// ThreadSourcesView is a thread's selection as its owner may see it now:
// a project they no longer reach shows its access, never its name.
type ThreadSourcesView struct {
	Projects []SourceProjectRef `json:"projects"`
	Range    SourceRange        `json:"range"`
	// Window is the range resolved now; absent when it cannot be.
	Window *SourceWindow `json:"window,omitempty"`
}

// SourceProjectRef is one project of a selection or of an agent's links.
type SourceProjectRef struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Access string `json:"access"`
}

// TurnSources records what one turn sent of the selection. It is written
// when the turn starts and read back with the thread; projects the owner no
// longer reaches come back as access no_access, without name, counts or
// citations.
type TurnSources struct {
	GeneratedAt time.Time           `json:"generated_at"`
	Window      SourceWindow        `json:"window"`
	Projects    []TurnSourceProject `json:"projects"`
	Dropped     []DroppedSource     `json:"dropped,omitempty"`
	// Bytes is the size of the data the model received.
	Bytes int `json:"bytes"`
	// Truncated is set when a list or a project did not fit the caps.
	Truncated bool `json:"truncated,omitempty"`
}

// TurnSourceProject is one project a turn sent.
type TurnSourceProject struct {
	ID string `json:"id"`
	// Name and Access are filled on each read, never stored.
	Name   string        `json:"name,omitempty"`
	Access string        `json:"access,omitempty"`
	Counts *SourceCounts `json:"counts,omitempty"`
	// Usage is complete, partial, missing, none or unavailable.
	Usage     string `json:"usage,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	// Stale: figures still changing after the turn read them (runs still
	// active, whose usage is counted so far).
	Stale bool `json:"stale,omitempty"`
	// Partial: a part could not be read or its module is off.
	Partial bool `json:"partial,omitempty"`
	// Cites maps each citation the turn offered (ABC-12, task:tsk_…) to the
	// record's id, so a reply's references link to it.
	Cites map[string]string `json:"cites,omitempty"`
}

// SourceCounts are a project's totals for the window.
type SourceCounts struct {
	IssuesOpened  int `json:"issues_opened"`
	IssuesClosed  int `json:"issues_closed"`
	StatusChanges int `json:"status_changes"`
	TasksCreated  int `json:"tasks_created"`
	Waiting       int `json:"waiting"`
	// IssueChanges and WaitingIssues are the issues' part of StatusChanges
	// and Waiting, so a read after the Issues module went off hides it.
	IssueChanges  int `json:"issue_changes,omitempty"`
	WaitingIssues int `json:"waiting_issues,omitempty"`
	// CostUSD is absent when usage is unavailable or missing.
	CostUSD *float64 `json:"cost_usd,omitempty"`
}

// DroppedSource is a selected project a turn left out, and why.
type DroppedSource struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Reason string `json:"reason"`
}
