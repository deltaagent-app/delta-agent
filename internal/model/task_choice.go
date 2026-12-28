package model

import "time"

// How hard a piece of work is, as the agent that asks for it says.
const (
	DifficultySmall    = "small"
	DifficultyNormal   = "normal"
	DifficultyHard     = "hard"
	DifficultyVeryHard = "very_hard"
)

// Difficulties are the levels from the easiest to the hardest.
func Difficulties() []string {
	return []string{DifficultySmall, DifficultyNormal, DifficultyHard, DifficultyVeryHard}
}

// What a person can name themselves in a choice (TaskChoice.Named).
const (
	NamedSubscription = "subscription"
	NamedModel        = "model"
	NamedEffort       = "effort"
)

// What was known of the chosen subscription's room (TaskChoice.Headroom),
// from the best to the worst.
const (
	// HeadroomRoom: every limit that applies has room.
	HeadroomRoom = "room"
	// HeadroomTight: a limit is nearly reached.
	HeadroomTight = "tight"
	// HeadroomUnknown: its usage could not be read, or the reading was old.
	HeadroomUnknown = "unknown"
	// HeadroomCrowded: there is room now, and the work already open on the
	// subscription is expected to use it.
	HeadroomCrowded = "crowded"
	// HeadroomAPIKey: billed by use, which has no plan limit.
	HeadroomAPIKey = "api_key"
	// HeadroomExtraUsage: the plan is used up and the project allows its
	// extra usage.
	HeadroomExtraUsage = "extra_usage"
	// HeadroomFull: the plan is used up. Only a subscription the person named
	// is chosen like this; the queue holds the task until it resets.
	HeadroomFull = "full"
)

// TaskChoice records why Delta Agent chose a task's subscription, model and
// effort, and the figures it rested on. It is made once, when the task is
// created. Everyone who may see the task sees it, so it says what was chosen
// and never which personal preference or block was behind it.
type TaskChoice struct {
	// Difficulty is one of Difficulties and Reason why, in the words of who
	// asked.
	Difficulty string `json:"difficulty"`
	Reason     string `json:"reason"`

	// What was chosen, as the task stored it.
	AgentKind    string `json:"agent_kind"`
	AgentAccount string `json:"agent_account"`
	AgentModel   string `json:"agent_model"`
	AgentEffort  string `json:"agent_effort"`
	// ModelLabel names the model for people ("Opus 5.6").
	ModelLabel string `json:"model_label"`
	// Subscription is the plan that pays for the model.
	Subscription UsagePlan `json:"subscription"`
	// Named lists what the person asked for themselves (the Named constants).
	Named []string `json:"named"`

	// Headroom is one of the Headroom constants.
	Headroom string `json:"headroom"`
	// Limit is the tightest plan limit that applies to the model; nil when
	// the usage was unknown or the work is billed by use.
	Limit *TaskChoiceLimit `json:"limit,omitempty"`
	// OpenTasks counts the tasks that were running or queued on the
	// subscription.
	OpenTasks int       `json:"open_tasks"`
	ChosenAt  time.Time `json:"chosen_at"`
}

// TaskChoiceLimit is one plan limit as it was read for a choice.
type TaskChoiceLimit struct {
	// Key and Label are the window's (limits.Window).
	Key         string     `json:"key"`
	Label       string     `json:"label"`
	PercentLeft float64    `json:"percent_left"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
}

// Describes reports whether t still runs on what was chosen.
func (c *TaskChoice) Describes(t Task) bool {
	return c.AgentKind == t.AgentKind && c.AgentAccount == t.AgentAccount &&
		c.AgentModel == t.AgentModel && c.AgentEffort == t.AgentEffort
}
