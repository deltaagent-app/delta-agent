package model

import "time"

// LimitStop is a task that a plan's usage limit keeps from going on: it is
// queued on a used-up subscription, or its agent's turn ended on the limit.
type LimitStop struct {
	// Kind and Account are the subscription, as a UsagePlan; Label names it.
	Kind    string `json:"kind"`
	Account string `json:"account"`
	Label   string `json:"label"`
	// Runner is the remote machine whose sign-in is used up, empty for this
	// server's.
	Runner string `json:"runner,omitempty"`
	// Window names the limit ("5-hour", "Weekly · Opus") and ResetsAt when it
	// resets. Both are empty when no reading says so.
	Window   string     `json:"window,omitempty"`
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	// Queued: the task waits in the queue, which starts it after the reset.
	// One that is not queued goes on only when a person says so.
	Queued bool `json:"queued,omitempty"`
	// Reset: the limit has reset since, so the task can go on where it is.
	Reset bool `json:"reset,omitempty"`
	// Since is when the limit stopped it.
	Since time.Time `json:"since"`
}
