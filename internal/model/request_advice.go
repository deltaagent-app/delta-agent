package model

import "time"

// States of a RequestAdvice.
const (
	AdviceOpen     = "open"
	AdviceAnswered = "answered"
	// AdviceClosed: the request is gone without an answer in Delta Agent. It was
	// answered in the terminal, or the task went on or stopped.
	AdviceClosed = "closed"
)

// RequestAdvice is what an agent of Agent mode recommends for one permission
// request of a task it started. It answers nothing: the person does, with the
// request itself.
type RequestAdvice struct {
	ID     string `json:"id"`
	Turn   int64  `json:"-"`
	TaskID string `json:"task_id"`
	RunID  string `json:"-"`
	// Request is the request_id of the dialog it is for (Dialog.RequestID).
	// It counts for a dialog with that id and for no other.
	Request string `json:"request_id"`
	// Option is the index of the option it recommends, and Label what that
	// option said.
	Option int    `json:"option"`
	Label  string `json:"label"`
	// Reason is in the agent's own words.
	Reason string `json:"reason"`
	// State is AdviceOpen, AdviceAnswered or AdviceClosed, as it is now. Answer is
	// what an answered one was answered with, and ByRule that a rule did that.
	State     string    `json:"state"`
	Answer    string    `json:"answer,omitempty"`
	ByRule    bool      `json:"by_rule,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}
