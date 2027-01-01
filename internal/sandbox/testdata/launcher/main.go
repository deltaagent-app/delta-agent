// Command launcher stands in for Delta Agent's own program in tests that
// start a real bubblewrap sandbox.
package main

import (
	"os"

	"deltaagent.app/delta-agent/internal/sandbox"
)

func main() {
	if !sandbox.RunCommand(os.Args[1:]) {
		os.Exit(2)
	}
}
