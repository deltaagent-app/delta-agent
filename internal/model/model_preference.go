package model

import "time"

// Scopes of a person's model preferences, from the widest to the narrowest.
const (
	// PreferenceEverywhere is all of the person's work.
	PreferenceEverywhere = "everywhere"
	// PreferenceProject is their work in one project.
	PreferenceProject = "project"
	// PreferenceAgent is one agent of Agent mode (ThreadAgent).
	PreferenceAgent = "agent"
)

// PreferenceScope names where a setting was made.
type PreferenceScope struct {
	// Scope is one of the Preference constants.
	Scope string `json:"scope"`
	// ID is the project or the agent; empty for everywhere.
	ID string `json:"scope_id"`
}

// ModelPreferences are one person's settings in one scope: which
// subscriptions and model families they prefer and which subscriptions,
// families and versions must not be used.
type ModelPreferences struct {
	PreferenceScope
	// Plans and Families are orders, the most preferred first. Nil sets none
	// here, so a wider scope's applies; an empty list is a choice for no
	// order.
	Plans    []UsagePlan `json:"plans"`
	Families []string    `json:"families"`
	// The blocks add up over a person's scopes. A family is a key of the
	// model catalogue ("claude-opus") and a model an exact id without its
	// provider prefix ("claude-opus-5-6").
	BlockedPlans    []UsagePlan `json:"blocked_plans"`
	BlockedFamilies []string    `json:"blocked_families"`
	BlockedModels   []string    `json:"blocked_models"`
	// Revision counts the changes of this scope; 0 when nothing was saved.
	Revision  int64      `json:"revision"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}
