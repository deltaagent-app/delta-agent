// Command launcher stands in for Delta Agent's own program in tests that
// start a real bubblewrap sandbox, and for `codex app-server` in one.
package main

import (
	"os"

	"deltaagent.app/delta-agent/internal/codexbridge/fakecodex"
	"deltaagent.app/delta-agent/internal/sandbox"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "app-server" {
		fakecodex.Main(os.Stdin, os.Stdout)
		return
	}
	if !sandbox.RunCommand(os.Args[1:]) {
		os.Exit(2)
	}
}
