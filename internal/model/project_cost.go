package model

import "time"

// ProjectCostPolicy controls admission to new agent work in a project.
// A nil allowlist allows all configured entries. An empty one allows none.
type ProjectCostPolicy struct {
	MonthlyLimitCents *int64 `json:"monthly_limit_cents"`
	// TaskLimitCents pauses a task of this project once it has spent this
	// much since a person last replied. The lower of it and the platform's
	// task limit applies.
	TaskLimitCents        *int64   `json:"task_limit_cents"`
	AllowedAgentKinds     []string `json:"allowed_agent_kinds"`
	AllowedClaudeAccounts []string `json:"allowed_claude_accounts"`
	// ExtraUsage lists the plans whose extra usage (credits or a balance the
	// provider charges past the plan's limits) this project's tasks may
	// spend: they start even when the plan's own usage is at 100%.
	ExtraUsage []UsagePlan `json:"extra_usage"`
}

// UsagePlan names a plan that pays for work, as AgentBilling does.
type UsagePlan struct {
	// Kind is the agent: claude, codex, opencode or agy.
	Kind string `json:"kind"`
	// Account is "default" or a Claude account id for Claude; "" for ChatGPT,
	// OpenCode Go and Antigravity CLI; "mistral" or "google" for OpenCode's
	// provider plans.
	Account string `json:"account"`
}

// ProjectCostStatus is a policy and its recorded spend for the current UTC month.
type ProjectCostStatus struct {
	ProjectCostPolicy
	Revision  int64  `json:"revision"`
	ProjectID string `json:"project_id"`
	// SpentUSD is the spend the monthly limit counts: runs on accounts
	// billed by API key, or with no billing mode yet.
	SpentUSD float64 `json:"spent_usd"`
	// SubscriptionUSD is the list-price value of this month's runs on
	// subscription accounts, which no limit counts.
	SubscriptionUSD float64   `json:"subscription_usd"`
	ResetsAt        time.Time `json:"resets_at"`
}

// Billing modes of an agent account. Spend limits count only API-key work;
// an account with no mode counts like an API key.
const (
	BillingSubscription = "subscription"
	BillingAPIKey       = "api_key"
)

// ValidBilling reports whether b names a billing mode a person can choose.
func ValidBilling(b string) bool { return b == BillingSubscription || b == BillingAPIKey }

// BillingCounted reports whether work billed this way counts toward spend
// limits. The empty mode (not chosen yet) counts.
func BillingCounted(b string) bool { return b != BillingSubscription }

// AgentBilling is one agent account and how it is billed.
type AgentBilling struct {
	// Kind is the agent: claude, codex, opencode or agy.
	Kind string `json:"kind"`
	// Account is "default" or a Claude account id for Claude, and "" for
	// the agents with one account.
	Account string `json:"account"`
	// Label names the account for people: the Claude account's label, or
	// the agent's name.
	Label string `json:"label"`
	// Billing is BillingSubscription, BillingAPIKey, or "" while no mode is
	// chosen (counted like an API key).
	Billing string `json:"billing"`
	// Plan is the subscription the agent itself reports for this account,
	// such as "Max": a hint for choosing, never applied on its own.
	Plan      string     `json:"plan,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// SpendPolicy is the set of limits that apply to all projects together. A
// nil limit is no limit. Budgets (daily, monthly, automation) hold new work
// once reached; the task limit pauses a running agent.
type SpendPolicy struct {
	// DailyLimitCents caps all recorded spend in one UTC day.
	DailyLimitCents *int64 `json:"daily_limit_cents"`
	// MonthlyLimitCents caps all recorded spend in one UTC month.
	MonthlyLimitCents *int64 `json:"monthly_limit_cents"`
	// AutomationDailyLimitCents caps, per UTC day, the spend of tasks a
	// schedule or trigger started and of the tasks their agents created.
	AutomationDailyLimitCents *int64 `json:"automation_daily_limit_cents"`
	// TaskLimitCents pauses any task once it has spent this much since a
	// person last replied to it.
	TaskLimitCents *int64 `json:"task_limit_cents"`
	// AlertPercent sends one warning per limit and period when spend reaches
	// this share of it (1 to 99). Nil sends only the alert at the limit.
	AlertPercent *int `json:"alert_percent"`
}

// SpendStatus is the platform spend policy with the spend it is measured
// against: today and this month (UTC), in all projects and for automations.
type SpendStatus struct {
	SpendPolicy
	Revision int64 `json:"revision"`
	// SpentTodayUSD and SpentMonthUSD are all projects' recorded spend that
	// the limits count: work on API-key accounts and on accounts with no
	// billing mode, Agent chat included.
	SpentTodayUSD float64 `json:"spent_today_usd"`
	SpentMonthUSD float64 `json:"spent_month_usd"`
	// ChatSpentTodayUSD and ChatSpentMonthUSD are the part of it that Agent
	// chat made: replies, reports and scheduled runs of private threads.
	ChatSpentTodayUSD float64 `json:"chat_spent_today_usd"`
	ChatSpentMonthUSD float64 `json:"chat_spent_month_usd"`
	// SubscriptionTodayUSD and SubscriptionMonthUSD are the list-price value
	// of the work on subscription accounts, which no limit counts.
	SubscriptionTodayUSD float64 `json:"subscription_today_usd"`
	SubscriptionMonthUSD float64 `json:"subscription_month_usd"`
	// AutomationSpentTodayUSD is the part of today's counted spend that
	// automations made.
	AutomationSpentTodayUSD float64   `json:"automation_spent_today_usd"`
	DayResetsAt             time.Time `json:"day_resets_at"`
	MonthResetsAt           time.Time `json:"month_resets_at"`
}

// TaskSpend is one task's spend against its task limit, for the task view.
type TaskSpend struct {
	// SinceReplyUSD is what the task spent since a person last replied to
	// it, started it again or handed work back. Like the budgets it counts
	// only work on API-key accounts and on accounts with no billing mode.
	SinceReplyUSD float64 `json:"since_reply_usd"`
	// LimitUSD is the task limit that applies: the lower of the project's
	// and the platform's. Nil when neither sets one.
	LimitUSD *float64 `json:"limit_usd"`
	// Paused is true while the task is held in needs_input because it
	// reached the limit.
	Paused bool `json:"paused"`
	// Subscription is true when the task's work is billed as a subscription
	// (its live run's, else its account's billing mode): the task limit then
	// never counts it.
	Subscription bool `json:"subscription,omitempty"`
}
