package sandbox

import (
	"fmt"
	"os"
)

// Hidden commands of Delta Agent's own program that start a box. They are no
// one's to type: the run's wrapper and the launcher call them.
const (
	// CommandExec runs on the machine: <spec file> [arguments for the command].
	CommandExec = "sandbox-exec"
	// commandEnter is the first process in a box that has a gateway: it
	// starts the relay and becomes the command.
	commandEnter = "sandbox-enter"
	// commandRelay forwards the gateway's address in the box to its socket.
	commandRelay = "sandbox-relay"
)

// EnvListVar names the variable that lists, separated by commas, the further
// variables of its environment a box gets. Its value is set by the
// orchestrator for the run, as for an agent user.
const EnvListVar = "DELTA_AGENT_AGENT_ENV"

// RunCommand carries out one of the hidden commands and does not return from
// it. ok is false for any other argument list, which is the caller's.
func RunCommand(args []string) (ok bool) {
	if len(args) == 0 {
		return false
	}
	var err error
	switch args[0] {
	case CommandExec:
		err = launch(args[1:])
	case commandEnter:
		err = enter(args[1:])
	case commandRelay:
		err = relay()
	default:
		return false
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Delta Agent: the sandbox did not start:", err)
		os.Exit(126)
	}
	os.Exit(0)
	return true
}
