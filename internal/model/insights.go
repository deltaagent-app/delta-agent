package model

import "time"

// Insights bounds. A request may ask for 1–26 local calendar weeks; the
// default is the current week plus the seven before it.
const (
	InsightsDefaultWeeks = 8
	InsightsMaxWeeks     = 26
)

// InsightsLongContextTokens is the peak context above which Insights counts
// a run as long: where long-context pricing starts, and where the cost of a
// session concentrates.
const InsightsLongContextTokens = 200_000

// InsightsContextRunsMax caps the runs InsightContext lists.
const InsightsContextRunsMax = 100

// ProjectInsights is the aggregated history behind a project's Insights page:
// spend per agent per week, time work waited on the human, task outcomes and
// retries, and schedule outcomes. Every per-week slice is aligned with Weeks,
// oldest first; the last week is the current, partial one.
type ProjectInsights struct {
	ProjectID   string    `json:"project_id"`
	GeneratedAt time.Time `json:"generated_at"`
	// Timezone abbreviates the zone the weeks are cut in (such as "CET");
	// weeks start on Monday 00:00 there.
	Timezone string `json:"timezone"`
	// TimezoneName is that zone's IANA name: the caller's own (their
	// account's, else their browser's), else the server's.
	TimezoneName string        `json:"timezone_name"`
	From         time.Time     `json:"from"`
	To           time.Time     `json:"to"`
	Weeks        []InsightWeek `json:"weeks"`
	// Agents names every agent key the sections below refer to.
	Agents    []InsightAgent    `json:"agents"`
	Cost      InsightCost       `json:"cost"`
	Context   InsightContext    `json:"context"`
	Waits     InsightWaits      `json:"waits"`
	Outcomes  InsightOutcomes   `json:"outcomes"`
	Schedules []InsightSchedule `json:"schedules"`
}

// CrossProjectInsights is spend across every project over the same local
// calendar weeks as ProjectInsights: the whole window, each week, one row per
// project with runs in it, and one for unfiled tasks. The totals count every
// task, as the platform spend limits do.
type CrossProjectInsights struct {
	GeneratedAt time.Time `json:"generated_at"`
	// Timezone abbreviates the zone the weeks are cut in (such as "CET");
	// weeks start on Monday 00:00 there.
	Timezone string `json:"timezone"`
	// TimezoneName is that zone's IANA name: the caller's own (their
	// account's, else their browser's), else the server's.
	TimezoneName string        `json:"timezone_name"`
	From         time.Time     `json:"from"`
	To           time.Time     `json:"to"`
	Weeks        []InsightWeek `json:"weeks"`
	// Total is the window's spend over every project and the unfiled tasks.
	// Weekly is aligned with Weeks, oldest first; the last week is the
	// current, partial one.
	Total    InsightSpend   `json:"total"`
	Weekly   []InsightSpend `json:"weekly"`
	Projects []ProjectSpend `json:"projects"`
	// Unfiled is the part of Total that tasks of no project spent; nil when
	// none of them ran in the window.
	Unfiled *UnfiledSpend `json:"unfiled,omitempty"`
}

// ProjectSpend is one project's share of the window, in total and per week.
type ProjectSpend struct {
	ProjectID string         `json:"project_id"`
	Name      string         `json:"name"`
	Path      string         `json:"path"`
	Archived  bool           `json:"archived,omitempty"`
	Total     InsightSpend   `json:"total"`
	Weeks     []InsightSpend `json:"weeks"`
}

// UnfiledSpend is what tasks filed to no project spent in the window, in
// total and per week.
type UnfiledSpend struct {
	Total InsightSpend   `json:"total"`
	Weeks []InsightSpend `json:"weeks"`
}

// InsightWeek is one ISO week in the zone the weeks are cut in (the caller's
// timezone, else the server's).
type InsightWeek struct {
	// Label is the ISO week, "2026-W48".
	Label string `json:"label"`
	// Start is Monday 00:00 in that zone.
	Start time.Time `json:"start"`
	// Date is that Monday as a calendar date in that zone, "2026-11-23".
	Date string `json:"date"`
}

// InsightAgent is one row of the per-agent sections: a named agent (agent
// profile) or, for tasks started without one, the agent kind.
type InsightAgent struct {
	// Key is the profile id, or "kind:<agent kind>" for unnamed work.
	Key       string `json:"key"`
	ProfileID string `json:"profile_id,omitempty"`
	// Kind is set for unnamed rows only.
	Kind     string `json:"kind,omitempty"`
	Name     string `json:"name"`
	Emoji    string `json:"emoji,omitempty"`
	Accent   string `json:"accent,omitempty"`
	Archived bool   `json:"archived,omitempty"`
	// Deleted reports a profile id whose profile row no longer exists.
	Deleted bool `json:"deleted,omitempty"`
}

// InsightTokens are token counts as the agents reported them. Kinds count
// input differently: Codex includes cached input in InputTokens, Claude and
// OpenCode report it only as CacheRead.
type InsightTokens struct {
	Input      int64 `json:"input_tokens"`
	Output     int64 `json:"output_tokens"`
	Reasoning  int64 `json:"reasoning_tokens"`
	CacheRead  int64 `json:"cache_read_tokens"`
	CacheWrite int64 `json:"cache_write_tokens"`
}

// InsightSpend is the usage of the runs that started in a period. A resumed
// run only counts what it added to the session it inherited.
type InsightSpend struct {
	Runs int `json:"runs"`
	// CostReportedRuns counts runs with a cost: Claude's own once its agent
	// exited, and list price wherever an agent reports none (a Claude agent
	// before it exits, Codex, OpenCode on a subscription).
	CostReportedRuns int     `json:"cost_reported_runs"`
	CostUSD          float64 `json:"cost_usd"`
	// APIKeyUSD and SubscriptionUSD split CostUSD by the billing mode of
	// each run's account, by the rule spend limits use: the mode
	// the run recorded, else its account's current one, else API key.
	// APIKeyUSD is what spend limits count; SubscriptionUSD is the
	// list-price value of work on a subscription, which costs nothing per
	// token.
	APIKeyUSD       float64       `json:"api_key_usd"`
	SubscriptionUSD float64       `json:"subscription_usd"`
	Tokens          InsightTokens `json:"tokens"`
}

// InsightAgentCost is one agent's spend, in total and per week.
type InsightAgentCost struct {
	Agent string         `json:"agent"`
	Total InsightSpend   `json:"total"`
	Weeks []InsightSpend `json:"weeks"`
}

// InsightModelCost is the window's spend for one agent kind and model. Model
// is empty when the agent never reported one.
type InsightModelCost struct {
	Kind  string       `json:"kind"`
	Model string       `json:"model"`
	Total InsightSpend `json:"total"`
}

// InsightCost attributes run usage to the week the run started.
type InsightCost struct {
	Total  InsightSpend       `json:"total"`
	Weeks  []InsightSpend     `json:"weeks"`
	Agents []InsightAgentCost `json:"agents"`
	Models []InsightModelCost `json:"models"`
}

// InsightContext is how the window's runs used their agents' context, over
// the runs with context figures (RunContext). A run counts in the week it
// started, at what it added itself, as in InsightCost.
type InsightContext struct {
	// LongTokens is the peak above which a run counts as long.
	LongTokens int64 `json:"long_tokens"`
	// MeasuredRuns counts the window's runs with context figures and
	// MeasuredCostUSD what they cost; LongRuns and LongCostUSD are the part
	// of them whose peak passed LongTokens.
	MeasuredRuns    int     `json:"measured_runs"`
	MeasuredCostUSD float64 `json:"measured_cost_usd"`
	LongRuns        int     `json:"long_runs"`
	LongCostUSD     float64 `json:"long_cost_usd"`
	// CompactedRuns counts the runs that compacted, Compactions their
	// compactions.
	CompactedRuns int `json:"compacted_runs"`
	Compactions   int `json:"compactions"`
	// RewriteRuns counts the runs with a cache rewrite; CacheRewrites and
	// CacheRewriteTokens sum them (RunContext).
	RewriteRuns        int   `json:"rewrite_runs"`
	CacheRewrites      int   `json:"cache_rewrites"`
	CacheRewriteTokens int64 `json:"cache_rewrite_tokens"`
	// Runs lists the runs that stand out (long, compacted or with a cache
	// rewrite), costliest first, at most InsightsContextRunsMax.
	Runs []InsightContextRun `json:"runs"`
}

// InsightContextRun is one run of InsightContext.Runs.
type InsightContextRun struct {
	RunID     string `json:"run_id"`
	TaskID    string `json:"task_id"`
	TaskTitle string `json:"task_title"`
	Attempt   int    `json:"attempt"`
	// Agent is the run's key in ProjectInsights.Agents.
	Agent     string    `json:"agent"`
	Kind      string    `json:"kind"`
	Model     string    `json:"model,omitempty"`
	StartedAt time.Time `json:"started_at"`
	// CostUSD is what the run added itself: a resumed run's cost less the
	// attempt's before it.
	CostUSD float64    `json:"cost_usd"`
	Context RunContext `json:"context"`
}

// InsightWaitStats describes time spent in one waiting state.
type InsightWaitStats struct {
	// TotalSeconds is the time tasks spent in the state during the period,
	// split at week boundaries; waits still open count up to now.
	TotalSeconds int64 `json:"total_seconds"`
	// Count, MedianSeconds and P90Seconds describe the waits that ended in
	// the period, each measured whole.
	Count         int   `json:"count"`
	MedianSeconds int64 `json:"median_seconds"`
	P90Seconds    int64 `json:"p90_seconds"`
	// Open is the number of waits still open now (window totals only).
	Open int `json:"open,omitempty"`
}

// InsightWaitWeek is one week of waiting on the human.
type InsightWaitWeek struct {
	NeedsInput InsightWaitStats `json:"needs_input"`
	Review     InsightWaitStats `json:"review"`
}

// InsightWaits is how long work waited on the human: held on a prompt
// (needs_input) and settled for review.
type InsightWaits struct {
	NeedsInput InsightWaitStats  `json:"needs_input"`
	Review     InsightWaitStats  `json:"review"`
	Weeks      []InsightWaitWeek `json:"weeks"`
}

// InsightOutcome counts tasks created in a period by where they are now, with
// their runs. Open is every task not done, failed or stopped.
type InsightOutcome struct {
	Tasks   int `json:"tasks"`
	Done    int `json:"done"`
	Failed  int `json:"failed"`
	Stopped int `json:"stopped"`
	Open    int `json:"open"`
	// Started counts tasks with at least one run, Runs their runs, and
	// Retried those that needed more than one.
	Started int `json:"started"`
	Runs    int `json:"runs"`
	Retried int `json:"retried"`
}

// InsightAgentOutcome is one agent's outcomes for the window.
type InsightAgentOutcome struct {
	Agent string `json:"agent"`
	InsightOutcome
}

// InsightOutcomes groups task outcomes by the week a task was created.
type InsightOutcomes struct {
	Total  InsightOutcome        `json:"total"`
	Weeks  []InsightOutcome      `json:"weeks"`
	Agents []InsightAgentOutcome `json:"agents"`
}

// InsightSchedule is one schedule's record over the window.
type InsightSchedule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	// Deleted marks tasks whose schedule no longer exists; Name is then the
	// title of its last task.
	Deleted bool `json:"deleted,omitempty"`
	InsightOutcome
	// Skipped counts occurrences the scheduler skipped because the previous
	// task was still active; CreateFailed those where creating the task failed.
	Skipped      int                  `json:"skipped"`
	CreateFailed int                  `json:"create_failed"`
	Last         *InsightScheduleLast `json:"last,omitempty"`
}

// Schedule occurrence outcomes besides a task status.
const (
	InsightScheduleSkipped      = "skipped"
	InsightScheduleCreateFailed = "create_failed"
)

// InsightScheduleLast is a schedule's most recent occurrence at any time: the
// current status of its last task, or a skipped or failed occurrence.
type InsightScheduleLast struct {
	Outcome string    `json:"outcome"`
	At      time.Time `json:"at"`
	TaskID  string    `json:"task_id,omitempty"`
}
