package model

import (
	"encoding/json"
	"time"
)

// WebhookDeliveryState is where one outbound webhook delivery stands.
type WebhookDeliveryState string

const (
	// WebhookPending is waiting for its first attempt or a retry.
	WebhookPending WebhookDeliveryState = "pending"
	// WebhookDelivered got a 2xx response.
	WebhookDelivered WebhookDeliveryState = "delivered"
	// WebhookFailed gave up: a non-retryable response, the retries ran out,
	// or the destination is no longer configured.
	WebhookFailed WebhookDeliveryState = "failed"
)

// Valid reports whether s is a known delivery state.
func (s WebhookDeliveryState) Valid() bool {
	switch s {
	case WebhookPending, WebhookDelivered, WebhookFailed:
		return true
	}
	return false
}

// WebhookDelivery is one task event sent to one destination, with its retry
// state. The destination is referenced by name only: its URL usually carries
// the secret and is never stored or returned.
type WebhookDelivery struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id,omitempty"`
	// Destination is the configured destination's name ("default" for the
	// legacy [notifications] webhook_url).
	Destination string `json:"destination"`
	// Event is needs_input, review, done, failed, schedule_blocked, pause,
	// spend_alert, bake_off_ready, agent_schedule, agent_waiting or digest.
	Event string `json:"event"`
	// TaskID is the task the delivery is about; empty for pause, whose
	// TaskTitle is its headline.
	TaskID    string `json:"task_id"`
	RunID     string `json:"run_id,omitempty"`
	TaskTitle string `json:"task_title,omitempty"`
	// Format is the payload shape: slack or generic.
	Format string `json:"format"`
	// Payload is the exact JSON body sent on every attempt.
	Payload     json.RawMessage      `json:"payload"`
	State       WebhookDeliveryState `json:"state"`
	Attempts    int                  `json:"attempts"`
	MaxAttempts int                  `json:"max_attempts"`
	// LastStatus is the HTTP status of the last attempt; 0 when it got no
	// response (network error, timeout) or no attempt was made yet.
	LastStatus int    `json:"last_status,omitempty"`
	LastError  string `json:"last_error,omitempty"`
	// NextAttemptAt is when a pending delivery is next tried.
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
	// RedeliveryOf is the delivery a human asked to send again.
	RedeliveryOf string     `json:"redelivery_of,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	DeliveredAt  *time.Time `json:"delivered_at,omitempty"`
}
