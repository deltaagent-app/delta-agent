package model

// PermissionMode is the named level of autonomy a task's agent runs with.
// Delta Agent maps each level onto the agent CLI's own permission and sandbox
// flags at launch (orchestrator/permissions.go holds the mapping); the CLI
// still enforces it. The ids are stable API and database values.
type PermissionMode = string

const (
	// PermissionCLI adds no flags: the CLI's own configuration decides, as
	// before permission modes existed. Tasks created earlier report it.
	PermissionCLI PermissionMode = "cli"
	// PermissionReadOnly reads and runs read-only commands; it never edits
	// and never stops to ask (anything else is refused).
	PermissionReadOnly PermissionMode = "read_only"
	// PermissionAsk asks before editing files or running commands.
	PermissionAsk PermissionMode = "ask"
	// PermissionEdit edits files in the workspace without asking and asks
	// before running commands.
	PermissionEdit PermissionMode = "edit"
	// PermissionSandbox edits the workspace and runs commands in a sandbox
	// without network, without asking; anything beyond that is refused, never
	// asked. It is the default for schedule and trigger tasks.
	PermissionSandbox PermissionMode = "sandbox"
	// PermissionFull never asks and runs without a sandbox.
	PermissionFull PermissionMode = "full"
)

// PermissionModes lists every mode in display order, least to most
// autonomous after the CLI's own settings.
var PermissionModes = []PermissionMode{
	PermissionCLI, PermissionReadOnly, PermissionAsk, PermissionEdit, PermissionSandbox, PermissionFull,
}

// ValidPermissionMode reports whether m is a known mode id.
func ValidPermissionMode(m string) bool {
	for _, known := range PermissionModes {
		if m == known {
			return true
		}
	}
	return false
}
