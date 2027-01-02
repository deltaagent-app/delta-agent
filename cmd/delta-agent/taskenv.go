package main

import (
	"os"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// startedInTask reports that this command runs in a task's pane: an agent
// started it, not a person.
var startedInTask bool

// invokingTask is the task whose pane this command was started in, kept for
// serve after clearTaskEnv took it out of the environment.
var invokingTask orchestrator.InvokingTask

// clearTaskEnv removes the invoking task's environment before any subprocess
// starts. The CLI keeps the identity only for commands which consume it.
func clearTaskEnv() {
	if id := os.Getenv("DELTA_AGENT_TASK_ID"); id != "" {
		startedInTask = true
		invokingTask = orchestrator.InvokingTask{ID: id, Scope: os.Getenv("DELTA_AGENT_TASK_SCOPE")}
	}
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
