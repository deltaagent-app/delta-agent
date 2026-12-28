package model

import "time"

// ChatChoice is what Agent chat should run on: a thread's own choice, or the
// default of the agent it is with. The zero value is no choice. It is
// comparable, and stored as its four fields.
type ChatChoice struct {
	// Kind is the agent kind that writes the replies: "claude" or "codex".
	Kind string `json:"kind"`
	// Account is the Claude account, "default" or an id. Codex has one
	// sign-in, and none here.
	Account string `json:"account"`
	// Model is a family ("claude-opus,newest"), whose newest version each
	// turn takes, an exact id, or empty for the CLI's own default.
	Model string `json:"model,omitempty"`
	// Effort is a level the CLI takes; empty is the model's own.
	Effort string `json:"effort,omitempty"`
}

// IsZero reports that nothing is chosen.
func (c ChatChoice) IsZero() bool { return c == ChatChoice{} }

// ChatRun is what a turn or a report job ran on, as it was then. It never
// holds more of an account than its label.
type ChatRun struct {
	Kind    string `json:"kind"`
	Account string `json:"account"`
	// AccountLabel is the account's label when the turn ran, so it can still
	// be named once the account is removed.
	AccountLabel string `json:"account_label"`
	// Model is the exact model that answered, as the CLI reported it. Empty
	// when it ended before saying so and no exact one was asked for.
	Model string `json:"model,omitempty"`
	// Effort is the level that was asked for; empty is the model's own.
	Effort string `json:"effort,omitempty"`
	// ResetsAt is when a turn that did not run can: the account's plan has
	// room again, or the reached spend limit's period ends. Absent when the
	// plan did not say.
	ResetsAt *time.Time `json:"resets_at,omitempty"`
}
