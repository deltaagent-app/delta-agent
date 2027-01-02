// Package events is the in-process fan-out between the orchestrator and
// streaming API clients. It is deliberately small: thin notifications only,
// so a slow reader can never block agent state transitions.
package events

import (
	"sync"
	"sync/atomic"
)

// Type is the notification kind sent over SSE. A new constant must also be
// listed in SERVER_EVENT_TYPES in web/src/lib/api.ts, or the browser drops the
// frame; TestServerEventTypesMatchBrowser in internal/api enforces that.
type Type string

const (
	// ThreadUpdated invalidates the owner's list and thread, including on deletion.
	ThreadUpdated Type = "thread.updated"
	TaskCreated   Type = "task.created"
	TaskUpdated   Type = "task.updated"
	// TaskDeleted fires after DELETE /api/tasks/{id} or retention removed a
	// task. It carries the task id; the row no longer exists.
	TaskDeleted Type = "task.deleted"
	// QueueUpdated fires after the queue was reordered. It carries no ids:
	// queue positions changed for every queued task, so clients refetch.
	QueueUpdated     Type = "queue.updated"
	RunUpdated       Type = "run.updated"
	MessageAppended  Type = "message.appended"
	TaskNeedsInput   Type = "task.needs_input"
	HerdrStatus      Type = "herdr.status"
	LearningProposed Type = "learning.proposed"
	LearningUpdated  Type = "learning.updated"
	ArtifactCreated  Type = "artifact.created"
	ArtifactUpdated  Type = "artifact.updated"
	// TaskQuestion fires once per question of a blocked task's run, when the
	// desktop alerts about it: the same moment herdr's popup is raised. An
	// open Delta Agent tab raises its browser alert on it. It carries the task
	// and run ids.
	TaskQuestion Type = "task.question"
	// TaskAlert fires when a task came into review or failed and that is news:
	// once per settled turn that said something, and not for a task about to
	// close itself. The desktop popup is raised at the same moment, and an open
	// Delta Agent tab raises its browser alert on it. It carries the task and
	// run ids.
	TaskAlert Type = "task.alert"
	// AgentSetupUpdated fires when a project-setup session changes: a scan
	// starts, a proposal arrives, or it is applied or discarded.
	AgentSetupUpdated Type = "agent_setup.updated"
	// CheckUpdated fires when a task's check result changes: checks are
	// queued, one starts, or one finishes. It carries the task id.
	CheckUpdated Type = "check.updated"
	// IssueCreated, IssueUpdated and IssueDeleted carry the issue id. A task
	// status change that moves its issue publishes IssueUpdated too.
	IssueCreated Type = "issue.created"
	IssueUpdated Type = "issue.updated"
	IssueDeleted Type = "issue.deleted"
	// SettingsUpdated fires after a runtime setting changes or is reset, and
	// after an agent account's billing mode changes. It carries no ids:
	// clients refetch GET /api/settings (and GET /api/agent-billing).
	SettingsUpdated Type = "settings.updated"
	// UpdatesUpdated fires after a release check finishes or the running
	// version's What's new notes are marked seen. No ids: clients refetch
	// GET /api/updates (and the dashboard's update status).
	UpdatesUpdated Type = "updates.updated"
	// ConnectionUpdated fires after a connection is created, changed or
	// deleted, or a project opts in or out of one. No ids: clients refetch
	// GET /api/connections.
	ConnectionUpdated Type = "connection.updated"
	// SecretUpdated fires after a project secret is created, changed or
	// deleted. No ids: clients refetch GET /api/secrets.
	SecretUpdated Type = "secret.updated"
	// RegistryLoginUpdated fires after a registry login is created, changed
	// or deleted. No ids: clients refetch GET /api/registry-logins.
	RegistryLoginUpdated Type = "registry_login.updated"
	// AgentLoginUpdated fires after a sign-in Delta Agent holds for an agent
	// account is stored or removed. No ids: clients refetch
	// GET /api/agent-logins.
	AgentLoginUpdated Type = "agent_login.updated"
	// UsersUpdated fires after a user account is created, changed or
	// deleted. No ids: clients refetch GET /api/users (and GET
	// /api/auth/status, whose user may be the one that changed).
	UsersUpdated Type = "users.updated"
	// PauseUpdated fires after a pause, a resume or a stop-all. No ids:
	// clients refetch GET /api/pause.
	PauseUpdated Type = "pause.updated"
	// HealthUpdated fires when a run of the system checks finished. No ids:
	// clients refetch GET /api/dashboard (its health summary) or GET
	// /api/health/checks.
	HealthUpdated Type = "health.updated"
	// RunnerUpdated fires when a remote runner is added, changed, removed,
	// connects or goes away. No ids: the client refetches the runners.
	RunnerUpdated Type = "runner.updated"
	// BakeOffReady fires once per bake-off, when every contender has left the
	// active states: the moment its notification goes out. An open Delta Agent
	// tab raises its browser alert on it. It carries the bake-off id and the
	// id of a contender, whose project and owner are the bake-off's.
	BakeOffReady Type = "bake_off.ready"
	// AgentScheduleRun fires once per run of a private thread's schedule that
	// ended or was skipped, when its owner wants to hear about it. It carries
	// the thread id and the turn as seq, and reaches the thread's owner only.
	AgentScheduleRun Type = "agent_schedule.run"
	// AgentWaiting fires when a private thread that went on by itself waits
	// for its owner (the agent_waiting notification). It carries the thread
	// id and reaches the thread's owner only.
	AgentWaiting Type = "agent.waiting"
	// Resync tells clients to refetch everything. The stream sends it on a
	// reconnect; the server publishes it when the database changed outside
	// it, since such a write carried no notification of its own.
	Resync Type = "resync"
)

// Event is a thin notification. Clients refetch by ID or seq.
type Event struct {
	Type        Type   `json:"type"`
	TaskID      string `json:"task_id,omitempty"`
	RunID       string `json:"run_id,omitempty"`
	ThreadID    string `json:"thread_id,omitempty"`
	ThreadOwner string `json:"-"` // routing only, never sent over SSE
	// IssueID is set on issue.* events.
	IssueID string `json:"issue_id,omitempty"`
	// ArtifactID is set on artifact.* events: the artifact that was created,
	// got a new version or was deleted.
	ArtifactID string `json:"artifact_id,omitempty"`
	// BakeOffID is set on bake_off.* events.
	BakeOffID string `json:"bake_off_id,omitempty"`
	Seq       int64  `json:"seq,omitempty"`
}

// Bus broadcasts events to every subscriber.
type Bus struct {
	mu      sync.RWMutex
	subs    map[uint64]chan Event
	next    uint64
	taps    []func(Event)
	dropped atomic.Uint64
}

// New returns an empty bus.
func New() *Bus {
	return &Bus{subs: make(map[uint64]chan Event)}
}

// Subscribe returns a channel and an unsubscribe function. The channel is
// closed on unsubscribe; callers must not send on it.
func (b *Bus) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 64)
	b.mu.Lock()
	id := b.next
	b.next++
	b.subs[id] = ch
	b.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			if c, ok := b.subs[id]; ok {
				delete(b.subs, id)
				close(c)
			}
			b.mu.Unlock()
		})
	}
}

// Tap calls fn with every event, for a part of the server that watches them
// and is no subscriber: it is not counted and lasts as long as the bus. fn runs
// inside Publish, so it must not block or publish.
func (b *Bus) Tap(fn func(Event)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.taps = append(b.taps, fn)
}

// Publish delivers e to every subscriber without blocking. A subscriber whose
// buffer is full misses the event; it will converge on its next fetch.
func (b *Bus) Publish(e Event) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, fn := range b.taps {
		fn(e)
	}
	for _, ch := range b.subs {
		select {
		case ch <- e:
		default:
			b.dropped.Add(1)
		}
	}
}

// Dropped reports how many deliveries were skipped under backpressure.
func (b *Bus) Dropped() uint64 { return b.dropped.Load() }

// Subscribers reports the current subscriber count (used by health output).
func (b *Bus) Subscribers() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subs)
}
