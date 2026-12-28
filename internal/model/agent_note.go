package model

import "time"

// AgentNote is one thing an agent of Agent mode remembers for one person
// between their threads: a decision or a preference. Nobody else ever learns
// of it, the owner of a shared agent included.
type AgentNote struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	// Project is the project it is about, as the person may see it now;
	// absent for a note about none. While Access is not "ok" no turn is sent
	// the note.
	Project *SourceProjectRef `json:"project,omitempty"`
	// ThreadID is the thread it was made in, while that exists.
	ThreadID  string    `json:"thread_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// ProjectID is the stored end of Project.
	ProjectID string `json:"-"`
}

// AgentNotes is what a person has with one agent: their notes, newest first,
// and whether it saves and uses them.
type AgentNotes struct {
	On bool `json:"on"`
	// AgentOff is why the person cannot use the agent now (AgentOff...). Its
	// notes are then not used; they can still be read and deleted.
	AgentOff string `json:"agent_off,omitempty"`
	// Limit is how many notes fit, MaxBytes how long one can be.
	Limit    int         `json:"limit"`
	MaxBytes int         `json:"max_bytes"`
	Notes    []AgentNote `json:"notes"`
}

// NotesUsed is how many notes the model was sent and how many of the
// person's did not fit.
type NotesUsed struct {
	Used    int `json:"used"`
	LeftOut int `json:"left_out,omitempty"`
}

// LostNotes are the notes a person has with an agent they cannot use now.
type LostNotes struct {
	AgentID string `json:"agent_id"`
	// AgentName is what the agent was called in the person's last thread with
	// it; absent without a thread.
	AgentName string `json:"agent_name,omitempty"`
	AgentOff  string `json:"agent_off"`
	Notes     int    `json:"notes"`
}
