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
