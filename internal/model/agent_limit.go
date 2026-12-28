package model

// How much an agent of Agent mode may do by itself for one person: their own
// numbers, also for an agent somebody shares with them. Only they set them.

// AgentLimits are the limits a person set; nil is the default of the agent's
// level (DefaultAgentLimits).
type AgentLimits struct {
	// TasksBeforeAsking is how many tasks it may have open for the person
	// before starting another waits for them.
	TasksBeforeAsking *int `json:"tasks_before_asking,omitempty"`
	// TasksPerDay is how many tasks it may start in a day, and
	// SpendPerDayCents what its tasks may spend in one, before a start waits.
	// Spend is what spend limits count: work on a subscription costs nothing.
	TasksPerDay      *int   `json:"tasks_per_day,omitempty"`
	SpendPerDayCents *int64 `json:"spend_per_day_cents,omitempty"`
	// TurnsPerDay is how many turns it may begin by itself in a day.
	TurnsPerDay *int `json:"turns_per_day,omitempty"`
	// TurnsUnlimited lifts that limit, whatever TurnsPerDay says: only turns
	// that follow each other without a new fact stop then
	// (MaxFollowUpsInRow). False, the default, is the number.
	TurnsUnlimited bool `json:"turns_unlimited,omitempty"`
	// KeptFreePercent is the share of each subscription that its starts leave
	// to the person.
	KeptFreePercent *int `json:"kept_free_percent,omitempty"`
}

// AgentLimitValues are the limits as they hold: what the person set, else the
// default of the level.
type AgentLimitValues struct {
	TasksBeforeAsking int   `json:"tasks_before_asking"`
	TasksPerDay       int   `json:"tasks_per_day"`
	SpendPerDayCents  int64 `json:"spend_per_day_cents"`
	TurnsPerDay       int   `json:"turns_per_day"`
	TurnsUnlimited    bool  `json:"turns_unlimited"`
	KeptFreePercent   int   `json:"kept_free_percent"`
}

// The most each limit can be, and DefaultTasksBeforeAsking, what Manage has
// open without asking.
const (
	DefaultTasksBeforeAsking = 3
	MaxTasksBeforeAsking     = 50
	MaxTasksPerDay           = 500
	MaxTurnsPerDay           = 500
	MaxKeptFreePercent       = 90
)

// DefaultAgentLimits is what holds on a level where the person set nothing.
// On AutonomyAsk every start waits already: its numbers are Manage's.
func DefaultAgentLimits(level Autonomy) AgentLimitValues {
	if level == AutonomyAutopilot {
		return AgentLimitValues{TasksBeforeAsking: 10, TasksPerDay: 50, SpendPerDayCents: 50_00, TurnsPerDay: 50, KeptFreePercent: 10}
	}
	return AgentLimitValues{TasksBeforeAsking: DefaultTasksBeforeAsking, TasksPerDay: 20, SpendPerDayCents: 10_00, TurnsPerDay: 20, KeptFreePercent: 10}
}

// On is what l comes to on a level.
func (l AgentLimits) On(level Autonomy) AgentLimitValues {
	v := DefaultAgentLimits(level)
	override(&v.TasksBeforeAsking, l.TasksBeforeAsking)
	override(&v.TasksPerDay, l.TasksPerDay)
	override(&v.SpendPerDayCents, l.SpendPerDayCents)
	override(&v.TurnsPerDay, l.TurnsPerDay)
	v.TurnsUnlimited = l.TurnsUnlimited
	override(&v.KeptFreePercent, l.KeptFreePercent)
	return v
}

func override[T any](to *T, set *T) {
	if set != nil {
		*to = *set
	}
}

// AgentActivity is what an agent did or proposed for a person, newest first:
// a view on the actions of their threads with it, never a copy.
type AgentActivity struct {
	Entries []AgentActivityEntry `json:"entries"`
	// Projects are the ones the entries are about that the person can open,
	// to filter by.
	Projects []SourceProjectRef `json:"projects"`
	// Next is the cursor of the entries before these, "" for the last ones.
	Next string `json:"next,omitempty"`
}

// AgentActivityEntry is one action with where it came from. Of a project the
// person cannot open any more it holds the time, the action and its state.
type AgentActivityEntry struct {
	AgentAction
	ThreadID string `json:"thread_id"`
	// Why is what the turn that made it answered, in the person's words and
	// clipped, and Scheduled that a schedule asked it. Automatic: nobody asked,
	// the agent went on by itself after news of its tasks, and Why is empty.
	Why       string `json:"why,omitempty"`
	Scheduled bool   `json:"scheduled,omitempty"`
	Automatic bool   `json:"automatic,omitempty"`
	// Hidden: its project is out of the person's reach.
	Hidden bool `json:"hidden,omitempty"`
}
