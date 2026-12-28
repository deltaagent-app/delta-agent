package model

import "time"

// Pause sources: where a pause, resume or stop-all came from.
const (
	PauseSourceUI  = "ui"
	PauseSourceCLI = "cli"
	PauseSourceAPI = "api"
)

// Pause holds new agent work back in one scope: the whole instance
// (ProjectID empty) or one project. While it is on, the queue admits nothing
// in that scope, schedules and task-starting triggers skip, subtask blocks
// are refused and a manual start or retry is refused; agents already running
// finish their turn.
type Pause struct {
	// ProjectID is the paused project; empty for the whole instance.
	ProjectID string `json:"project_id,omitempty"`
	// ProjectName is the project's name, filled when the state is read.
	ProjectName string    `json:"project_name,omitempty"`
	PausedAt    time.Time `json:"paused_at"`
	Reason      string    `json:"reason,omitempty"`
	// Source is ui, cli or api.
	Source string `json:"source"`
}

// PauseState is every pause in force. Global and project pauses are
// independent: resuming a project leaves a global pause on.
type PauseState struct {
	// Global is set while the whole instance is paused.
	Global *Pause `json:"global"`
	// Projects are the projects paused on their own, by pause time.
	Projects []Pause `json:"projects"`
}
