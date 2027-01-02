package model

import "time"

// ToolSetting is what a project decided about a tool of a connection, for its
// tasks in the sandbox. ToolUnset is a tool nobody decided about.
type ToolSetting string

const (
	ToolUnset  ToolSetting = ""
	ToolAllow  ToolSetting = "allow"
	ToolAsk    ToolSetting = "ask"
	ToolRefuse ToolSetting = "refuse"
)

// Valid reports whether s is one of the settings.
func (s ToolSetting) Valid() bool {
	switch s {
	case ToolUnset, ToolAllow, ToolAsk, ToolRefuse:
		return true
	}
	return false
}

// ConnectionTool is a tool of a connection in one project. Tool, Title,
// Description and Inputs are the MCP server's words: nobody checked them, and
// they are shown as they are and never as markup. An API connection has one,
// with an empty Tool: itself.
type ConnectionTool struct {
	ProjectID    string `json:"-"`
	ConnectionID string `json:"-"`
	Tool         string `json:"tool"`

	Setting ToolSetting `json:"setting"`
	// Reads is a person's word that the tool only reads, which is what Read
	// only goes by. SaysReads is the server's, and only a suggestion.
	Reads     bool `json:"reads"`
	SaysReads bool `json:"says_reads"`

	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	// Inputs names what the tool is called with, separated by commas.
	Inputs string `json:"inputs,omitempty"`

	// Seen is the form in which the server last described the tool, and
	// Decided the one a person decided about.
	Seen    string `json:"fingerprint,omitempty"`
	Decided string `json:"-"`
	// Changed is set when those two differ, and Gone when the server no longer
	// has the tool.
	Changed bool `json:"changed,omitempty"`
	Gone    bool `json:"gone,omitempty"`

	// DecidedBy is the account that decided, empty for the operator.
	DecidedBy string     `json:"decided_by,omitempty"`
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	SeenAt    *time.Time `json:"seen_at,omitempty"`
}
