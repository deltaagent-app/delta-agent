package model

import "time"

// PushDevice is one browser that receives Web Push notifications: a phone's
// home-screen app or a desktop browser. Endpoint, P256DH and Auth are its
// subscription; they are secrets in practice and never leave the server, so
// they carry no JSON name. The API returns PushDeviceView.
type PushDevice struct {
	ID string
	// UserID is the account that registered the device; empty
	// for a shared device, registered before accounts or with the operator
	// token, which receives everything its routing asks for.
	UserID   string
	Endpoint string
	P256DH   string
	Auth     string
	Label    string
	// Origin is the page origin it subscribed from.
	Origin string
	// Events it receives; Projects it is limited to (empty: every project).
	Events   []string
	Projects []string
	// Digest is "" (send at once) or an interval such as "1h".
	Digest           string
	IgnoreQuietHours bool
	CreatedAt        time.Time
	UpdatedAt        time.Time
	LastSuccessAt    *time.Time
	LastError        string
	LastErrorAt      *time.Time
}

// PushKey is the VAPID key pair (RFC 8292) the server signs pushes with, both
// halves base64url: the P-256 private scalar and the uncompressed public
// point a browser subscribes with.
type PushKey struct {
	PrivateKey string
	PublicKey  string
	CreatedAt  time.Time
}

// Hold reasons: why a notification waits.
const (
	HoldQuietHours = "quiet_hours"
	HoldDigest     = "digest"
)

// NotificationHold is one notification held back from one channel by quiet
// hours or a digest. Channel is a webhook destination name or a push device
// id. Title, Summary and Path were masked when it was held; Path is relative
// to Delta Agent's origin.
type NotificationHold struct {
	ID        string    `json:"id"`
	Channel   string    `json:"channel"`
	ProjectID string    `json:"project_id,omitempty"`
	Event     string    `json:"event"`
	TaskID    string    `json:"task_id,omitempty"`
	RunID     string    `json:"run_id,omitempty"`
	Title     string    `json:"title"`
	Summary   string    `json:"summary"`
	Path      string    `json:"path"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
}

// HeldChannel sums up one channel's held notifications.
type HeldChannel struct {
	Channel string
	Count   int
	// Oldest is when the oldest held notification arrived.
	Oldest time.Time
	// Quiet reports whether any of them was held by quiet hours.
	Quiet bool
}

// Whose task alerts reach a person (NotifyPrefs.Tasks).
const (
	// NotifyTasksMine is the tasks the person briefed (or an agent of
	// theirs created) and the tasks they watch.
	NotifyTasksMine = "mine"
	// NotifyTasksUnowned adds the tasks no person briefed: a schedule's, a
	// trigger's, or one from before accounts. It is the default, so such a
	// task's question still reaches someone.
	NotifyTasksUnowned = "unowned"
	// NotifyTasksAll is every task, as before accounts.
	NotifyTasksAll = "all"
)

// NotifyPrefs is one person's notification preferences. A person
// who never saved any has DefaultNotifyPrefs.
type NotifyPrefs struct {
	UserID string `json:"-"`
	// Tasks is mine, unowned or all: whose task alerts reach them.
	Tasks string `json:"tasks"`
	// Events are the events they want at all; each of their push devices
	// narrows it further with its own list.
	Events []string `json:"events"`
	// Push and Desktop switch their push devices and their open Delta Agent
	// tabs' browser alerts on or off.
	Push    bool `json:"push"`
	Desktop bool `json:"desktop"`
	// QuietHours is their own quiet hours as stored JSON, or empty to
	// follow the server's. The orchestrator parses and validates it.
	QuietHours string    `json:"-"`
	UpdatedAt  time.Time `json:"updated_at,omitzero"`
}

// TaskWatch is a person watching a task.
type TaskWatch struct {
	TaskID    string    `json:"task_id"`
	UserID    string    `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
}
