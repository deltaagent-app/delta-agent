// Command launcher stands in for Delta Agent's own program in tests that
// start a real bubblewrap sandbox, and for `codex app-server`, `claude --print`
// and an ACP agent in one.
package main

import (
	"os"

	"deltaagent.app/delta-agent/internal/agentbridge/fakeacp"
	"deltaagent.app/delta-agent/internal/agentbridge/fakeclaude"
	"deltaagent.app/delta-agent/internal/agentbridge/fakecodex"
	"deltaagent.app/delta-agent/internal/sandbox"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "app-server" {
		fakecodex.Main(os.Stdin, os.Stdout)
		return
	}
	// First: it gets the agent's arguments after its own.
	if sandbox.RunCommand(os.Args[1:]) {
		return
	}
	if fakeacp.IsCall(os.Args[1:]) {
		os.Exit(fakeacp.Main(os.Args[1:], os.Stdin, os.Stdout))
	}
	if fakeclaude.IsCall(os.Args[1:]) {
		os.Exit(fakeclaude.Main(os.Args[1:], os.Stdin, os.Stdout))
	}
	os.Exit(2)
}
