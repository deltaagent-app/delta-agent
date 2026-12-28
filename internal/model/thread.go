package model

import "time"

// AgentThread is a person's private conversation, independent of Work.
type AgentThread struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Archived bool   `json:"archived"`
	// Research lets the thread's turns search and read the public web.
	Research bool `json:"research"`
	// AgentID is the agent the thread is with (ThreadAgent), the person's own
	// or one shared with them, set when it is created; "" is the built-in
	// general one. A deleted agent's ID stays.
	AgentID string `json:"agent_id,omitempty"`
	// AgentName names an agent that is someone else's: as it is now, or once
	// AgentOff is set as the thread's person last used it.
	AgentName string `json:"agent_name,omitempty"`
	// AgentOff is why the person cannot use the agent now (AgentOff...); the
	// thread is read-only while it is set. Decided on each read, but for
	// AgentOffDeleted never stored.
	AgentOff string `json:"agent_off,omitempty"`
	// Choice is the account, model and effort chosen for this thread; absent
	// follows its agent's default.
	Choice    ChatChoice `json:"choice,omitzero"`
	CreatedAt time.Time  `json:"created_at"`
	// UpdatedAt moves with every write, a rename too. LastActivityAt moves
	// only with a new message or news of a task the thread's agent started.
	UpdatedAt      time.Time `json:"updated_at"`
	LastActivityAt time.Time `json:"last_activity_at"`
	// Unread: a reply arrived that the person has not seen, or they marked the
	// thread themselves. It says nothing about State.
	Unread bool `json:"unread"`
	// State is ThreadNeedsYou, ThreadWorking or ThreadRecent, decided on each
	// read; NeedsYou says why with the first.
	State    string       `json:"state,omitempty"`
	NeedsYou *ThreadNeeds `json:"needs_you,omitempty"`
}

type AgentThreadView struct {
	AgentThread
	Messages []AgentMessage `json:"messages"`
	// Sources is the owner's Work sources selection; absent without one.
	Sources *ThreadSourcesView `json:"sources,omitempty"`
	// NotesMade counts the notes made in this thread that still exist.
	NotesMade int `json:"notes_made,omitempty"`
	// FollowUp is news of tasks the agent started that waits for an
	// automatic turn; absent without any.
	FollowUp *ThreadFollowUp `json:"follow_up,omitempty"`
}

// AgentMessage.Turn is the opening user's Seq. Only that message carries
// the idempotency key and the current state of the turn.
type AgentMessage struct {
	Seq      int64  `json:"seq"`
	Turn     int64  `json:"turn"`
	Role     string `json:"role"`
	ClientID string `json:"client_id,omitempty"`
	Content  string `json:"content"`
	Draft    string `json:"draft,omitempty"`
	Failure  string `json:"failure,omitempty"`
	Usage    *Usage `json:"usage,omitempty"`
	// Run is the account, model and effort the turn ran on (opener only).
	// Absent on a turn from before it was recorded.
	Run       *ChatRun  `json:"run,omitempty"`
	State     string    `json:"state,omitempty"`
	CreatedAt time.Time `json:"created_at"`

	// Stopped marks the partial reply kept from a cancelled turn. Continued
	// marks that turn's opener once the person went on from it: only then do
	// later turns send the pair.
	Stopped   bool `json:"stopped,omitempty"`
	Continued bool `json:"continued,omitempty"`

	// Sources is what the turn sent of the Work sources (opener only).
	Sources *TurnSources `json:"sources,omitempty"`
	// Research is what the turn's web research did (opener only); absent
	// when it was off.
	Research *TurnResearch `json:"research,omitempty"`

	// Actions are the changes in Work the turn made or proposes, oldest
	// first (opener only).
	Actions []AgentAction `json:"actions,omitempty"`
	// Plans are the plans the turn last wrote (opener only). The actions that
	// started their work are in them, not in Actions.
	Plans []AgentPlan `json:"plans,omitempty"`
	// Advice is what the turn recommended for permission requests of its tasks
	// (opener only).
	Advice []RequestAdvice `json:"advice,omitempty"`

	// Notes counts the notes the turn was sent (opener only); absent without
	// any.
	Notes *NotesUsed `json:"notes,omitempty"`

	// Schedule marks a turn a schedule started or skipped (opener only).
	Schedule *TurnSchedule `json:"schedule,omitempty"`
	// FollowUp marks an automatic turn (opener only).
	FollowUp *TurnFollowUp `json:"follow_up,omitempty"`
}

// TurnResearch records one turn's web research: what was searched for and
// which pages were read or not, never what a page said.
type TurnResearch struct {
	// Phase is where a pending turn's research is; "" once it is over.
	Phase   string         `json:"phase,omitempty"`
	Queries []string       `json:"queries,omitempty"`
	Pages   []ResearchPage `json:"pages,omitempty"`
	// Problem is set when the search itself did not finish.
	Problem string `json:"problem,omitempty"`
}

// ResearchPage is one page a turn read or tried to read.
type ResearchPage struct {
	URL   string `json:"url"`
	State string `json:"state"`
	// Reason says why a page was refused or failed (internal/webread);
	// Status is the site's HTTP status for http_status.
	Reason    string `json:"reason,omitempty"`
	Status    int    `json:"status,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

const (
	ResearchSearching = "searching"
	ResearchReading   = "reading"

	ResearchRead    = "read"
	ResearchRefused = "refused"
	ResearchFailed  = "failed"

	ResearchSearchFailed  = "search_failed"
	ResearchSearchTimeout = "search_timeout"
	// ResearchSearchUnavailable: what the thread runs on cannot search. The
	// pages the person named are still read.
	ResearchSearchUnavailable = "search_unavailable"
)

const (
	TurnPending   = "pending"
	TurnCompleted = "completed"
	TurnFailed    = "failed"
	TurnCancelled = "cancelled"
)
