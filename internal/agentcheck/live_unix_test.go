//go:build unix

package agentcheck

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestLiveAgentCLIs asks the agent CLIs installed on this machine, the way
// first-run setup does, so a CLI release that changes its output shows up
// here. It runs only with AGENTCHECK_LIVE=1:
//
//	AGENTCHECK_LIVE=1 go test -v -run TestLiveAgentCLIs ./internal/agentcheck
//
// The scheduled compatibility job (scripts/agent-compat.sh) runs it
// on each CLI's latest release. Each CLI logs one "agent-version <kind>
// <version> <compat>" line, which that script reads to report a release
// outside the range Delta Agent was tested with; AGENTCHECK_KINDS="claude codex"
// asks only those.
func TestLiveAgentCLIs(t *testing.T) {
	if os.Getenv("AGENTCHECK_LIVE") == "" {
		t.Skip("set AGENTCHECK_LIVE=1 to ask the installed agent CLIs")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	run := ExecRunner(home)
	asked := 0
	kinds := Kinds()
	if only := strings.Fields(os.Getenv("AGENTCHECK_KINDS")); len(only) > 0 {
		kinds = only
	}
	for _, kind := range kinds {
		path, err := exec.LookPath(kind)
		if err != nil {
			t.Logf("%s: not on PATH", kind)
			continue
		}
		asked++
		ctx, cancel := context.WithTimeout(context.Background(), VersionTimeout+SignInTimeout)
		version, verr := Version(ctx, run, path)
		signIn := CheckSignIn(ctx, run, kind, path)
		cancel()
		if verr != nil || version == "" {
			t.Errorf("%s: version %q, %v", kind, version, verr)
		}
		switch signIn.State {
		case SignedIn, SignedOut:
		default:
			// Unknown is an answer, but on a machine where the CLI runs it
			// usually means its output changed.
			t.Errorf("%s: sign-in state %q (%s)", kind, signIn.State, signIn.Detail)
		}
		for _, text := range []string{signIn.Method, signIn.Detail} {
			if strings.Contains(text, "@") || strings.Contains(text, "sk-") {
				t.Errorf("%s: sign-in text carries account details: %q", kind, text)
			}
		}
		compat := Compatibility(kind, version)
		t.Logf("%s %s (%s): %s %s", kind, version, compat, signIn.State, signIn.Method)
		t.Logf("agent-version %s %s %s", kind, version, compat)
	}
	if asked == 0 {
		t.Skip("no agent CLI on PATH")
	}
}
