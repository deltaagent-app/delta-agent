package model

import "time"

// ThreadAgentSetup is one person's way from a project without agents to agents
// they approved: what they answered, what was proposed and what was made.
type ThreadAgentSetup struct {
	ProjectID string                  `json:"project_id"`
	Answers   ThreadAgentSetupAnswers `json:"answers"`
	// Scan lets the server read a few committed files of the project's
	// repository for the proposal.
	Scan bool `json:"scan"`
	// ScanOffered is filled on read: the project has a repository here.
	ScanOffered bool `json:"scan_offered"`
	// Files are the ones read for the last proposal, and Listed how many
	// names at the top of the repository went with them.
	Files  []ThreadAgentSetupFile `json:"files"`
	Listed int                    `json:"listed"`
	// Revision counts the proposals; 0 is before the first one. Request is
	// the change that led to this one.
	Revision int             `json:"revision"`
	Request  string          `json:"request,omitempty"`
	Summary  string          `json:"summary,omitempty"`
	Agents   []ProposedAgent `json:"agents"`
	// Made are the agents created from any proposal here.
	Made      []MadeAgent          `json:"made"`
	Job       *ThreadAgentSetupJob `json:"job,omitempty"`
	UpdatedAt *time.Time           `json:"updated_at,omitempty"`
}

// ThreadAgentSetupAnswers are the questions, every one of which can stay empty.
type ThreadAgentSetupAnswers struct {
	// Goal is the person's own words.
	Goal string `json:"goal,omitempty"`
	// Work, Stage and Style are one of ThreadAgentSetupWork, ThreadAgentSetupStages and
	// ThreadAgentSetupStyles.
	Work  string `json:"work,omitempty"`
	Stage string `json:"stage,omitempty"`
	Style string `json:"style,omitempty"`
	// Autonomy is ask or manage. Autopilot is only ever set by hand on one
	// agent.
	Autonomy Autonomy `json:"autonomy,omitempty"`
}

var (
	ThreadAgentSetupWork   = []string{"software", "research", "content", "operations", "mixed"}
	ThreadAgentSetupStages = []string{"idea", "building", "live"}
	ThreadAgentSetupStyles = []string{"options", "steps", "thorough"}
)

// ThreadAgentSetupFile is a file of the repository a proposal was sent.
type ThreadAgentSetupFile struct {
	Path      string `json:"path"`
	Truncated bool   `json:"truncated,omitempty"`
}

// ProposedAgent is an agent the person can approve. The project it is linked
// to and that it is private are not in it: neither is up to the proposal.
type ProposedAgent struct {
	// ID is the server's, and the id the agent gets when it is created.
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Purpose      string   `json:"purpose"`
	Instructions string   `json:"instructions"`
	Autonomy     Autonomy `json:"autonomy"`
	// Limits are the defaults of its level until the person changes one.
	Limits AgentLimits `json:"limits"`
	// Choice is what its threads start from; empty is no preference.
	Choice ChatChoice `json:"choice,omitzero"`
	Reason string     `json:"reason,omitempty"`
	// DroppedModel names a model that was proposed and that this person
	// cannot use, or not without paying per turn.
	DroppedModel string `json:"dropped_model,omitempty"`
	// DroppedReason is why: DroppedPerTurn, DroppedBlocked or
	// DroppedUnavailable.
	DroppedReason string `json:"dropped_reason,omitempty"`
	// State is filled on read: proposed, created, or deleted when it was
	// created and its owner deleted it since.
	State string `json:"state,omitempty"`
}

const (
	ProposedAgentOpen    = "proposed"
	ProposedAgentCreated = "created"
	ProposedAgentDeleted = "deleted"
)

const (
	DroppedPerTurn     = "per_turn"
	DroppedBlocked     = "blocked"
	DroppedUnavailable = "unavailable"
)

// MadeAgent is an agent a setup created, by the name it had then.
type MadeAgent struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Deleted is filled on read.
	Deleted bool `json:"deleted,omitempty"`
}

// ThreadAgentSetupJob is the last request for a proposal, while it runs or when it
// ended without one.
type ThreadAgentSetupJob struct {
	// State is pending, failed or cancelled.
	State string `json:"state"`
	// Request is the change that was asked for; empty for the first proposal
	// and for a new one from the answers.
	Request string `json:"request,omitempty"`
	Failure string `json:"failure,omitempty"`
	// Run is what a failed one ran on.
	Run *ChatRun `json:"run,omitempty"`
}
