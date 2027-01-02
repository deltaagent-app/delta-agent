package main

import "os"

// startedInTask reports that this command runs in a task's pane: an agent
// started it, not a person.
var startedInTask bool

// clearTaskEnv removes the invoking task's environment before any subprocess
// starts. The CLI keeps the identity only for commands which consume it.
func clearTaskEnv() {
	startedInTask = startedInTask || os.Getenv("DELTA_AGENT_TASK_ID") != ""
	for _, key := range []string{"URL", "TOKEN", "PROJECT_ID", "TASK_ID", "TASK_SCOPE", "TASK_WRAPPED", "AGENT_ENV", "CLAUDE_API_KEY", "OPENCODE_GO_KEY", "RUNNER_TOKEN"} {
		_ = os.Unsetenv("DELTA_AGENT_" + key)
	}
}

// callsAsTask reports whether a command calls the API as the task it runs in.
// Without that task's token the call would be made as the operator, past the
// limits of the agent that made it.
func callsAsTask(command string) bool {
	switch command {
	case "task", "issue", "project", "mcp":
		return true
	}
	return false
}
