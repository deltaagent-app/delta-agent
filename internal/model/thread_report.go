package model

import "time"

// A private report its owner makes from an Agent thread. It belongs to the
// thread and dies with it; no project, artifact list or task ever holds it.

// Report sections, always all of them and in this order.
const (
	ReportSummary       = "summary"
	ReportEvidence      = "evidence"
	ReportTables        = "tables"
	ReportUncertainties = "uncertainties"
	ReportActions       = "actions"
)

// ReportSectionKeys is the order a report's sections come in.
var ReportSectionKeys = []string{ReportSummary, ReportEvidence, ReportTables, ReportUncertainties, ReportActions}

// Report jobs: the model calls that write a report.
const (
	ReportJobGenerate = "generate"
	ReportJobRefine   = "refine"
)

// Revision kinds: how a revision came to be.
const (
	ReportGenerated = "generated"
	ReportRefined   = "refined"
	ReportEdited    = "edited"
	ReportRestored  = "restored"
)

// AgentReport is a report as its thread's report list shows it.
type AgentReport struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Revisions counts the saved revisions; 0 while the first is written.
	Revisions int        `json:"revisions"`
	Job       *ReportJob `json:"job,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// ReportJob is the model call running on a report, or the last one that
// did not finish (failed or cancelled). A finished one leaves no job.
type ReportJob struct {
	Kind  string `json:"kind"`
	State string `json:"state"`
	// Section and Instruction are a refine's: the section to rewrite and
	// what the person asked for.
	Section     string `json:"section,omitempty"`
	Instruction string `json:"instruction,omitempty"`
	// Failure is a failed job's code, as a turn's (credentials_unavailable,
	// provider_disabled, isolation_unavailable, usage_exhausted,
	// provider_failed, interrupted) or unreadable (no section in the answer)
	// and too_long.
	Failure string `json:"failure,omitempty"`
	// Run is what a failed job ran on, or would have: the account to sign in
	// to or whose plan is full.
	Run *ChatRun `json:"run,omitempty"`
	// Draft is the answer so far of a pending job; never stored.
	Draft     string    `json:"draft,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

// ReportSection is one section's Markdown.
type ReportSection struct {
	Key  string `json:"key"`
	Body string `json:"body"`
}

// ReportRevision is one saved revision, as the history lists it.
type ReportRevision struct {
	Number int    `json:"number"`
	Kind   string `json:"kind"`
	// Section is the one section a refine or an edit changed.
	Section string `json:"section,omitempty"`
	// RestoredFrom is the revision a restore copied.
	RestoredFrom int    `json:"restored_from,omitempty"`
	Usage        *Usage `json:"usage,omitempty"`
	// Run is the account, model and effort that wrote the revision; absent
	// on a person's edit or restore, and on one from before it was recorded.
	Run       *ChatRun  `json:"run,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ReportContent is a revision with its sections and basis.
type ReportContent struct {
	ReportRevision
	Sections []ReportSection `json:"sections"`
	Basis    ReportBasis     `json:"basis"`
}

// ReportBasis is what a revision was made from: the part of the
// conversation its jobs read, the thread's files they read and the Work
// sources they were given. An edit or a restore keeps the basis of the
// revision it starts from; a refine adds what it read.
type ReportBasis struct {
	// Turns counts the answered exchanges read; Omitted those left out
	// to fit the input, the oldest.
	Turns   int `json:"turns"`
	Omitted int `json:"omitted,omitempty"`
	// From and To are the times of the first and last message read.
	From  *time.Time        `json:"from,omitempty"`
	To    *time.Time        `json:"to,omitempty"`
	Files []ReportBasisFile `json:"files,omitempty"`
	// Work are the Work sources records the jobs read, oldest first. Each
	// read re-checks access, as a turn's record.
	Work []*TurnSources `json:"work,omitempty"`
	// Notes counts the notes the newest job was sent.
	Notes *NotesUsed `json:"notes,omitempty"`
}

// ReportBasisFile is a thread file a job read.
type ReportBasisFile struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Included  string `json:"included"`
	Truncated bool   `json:"truncated,omitempty"`
}

// AgentReportView is a report with one revision's content (the latest
// unless another was asked for) and its history, newest first.
type AgentReportView struct {
	AgentReport
	Revision *ReportContent   `json:"revision,omitempty"`
	History  []ReportRevision `json:"history"`
}
