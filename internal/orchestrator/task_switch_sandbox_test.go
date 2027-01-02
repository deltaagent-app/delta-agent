//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// In the sandbox the session is in the task's home. A switch keeps it while the
// other account leaves the task that home, and nothing is copied out of it.
func TestSwitchKeepsTheSessionInTheSandbox(t *testing.T) {
	for name, held := range map[string]bool{"the same home": true, "another home": false} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var work model.ClaudeAccount
			l := launchPrepared(t, true, SandboxProjectInput{}, "claude", model.PermissionAsk, nil, func(l *sandboxLaunch, task *model.Task) {
				work = addTestClaudeAccount(t, l.o, "Work")
				if _, err := l.o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Account: work.ID, Method: model.LoginOAuthToken, Value: heldClaudeToken}); err != nil {
					t.Fatal(err)
				}
				if held {
					holdClaude(t)(l)
				}
				task.AgentAccount, task.AgentConfigDir = work.ID, work.ConfigDir
			})
			id := l.task.ID
			waitTaskStatus(t, l.st, id, model.TaskReview)
			if !l.o.markUsageLimited(ctx, id, "screen", "You've hit your limit") {
				t.Fatal("could not mark the task usage limited")
			}
			opts, err := l.o.TaskSwitchOptions(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if got := findSwitchSub(t, opts, "claude", "default").KeepsSession; got != held {
				t.Errorf("keeps_session = %v, want %v", got, held)
			}
			if _, err := l.o.SwitchTask(ctx, id, SwitchTaskInput{AgentKind: "claude", AgentAccount: "default", KeepSession: true}); err != nil {
				t.Fatalf("SwitchTask: %v", err)
			}
			waitTaskStatus(t, l.st, id, model.TaskReview)
			run, err := l.st.LatestRun(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			starts := l.fake.startArgs()
			if forked := strings.Contains(strings.Join(starts[len(starts)-1], " "), "--fork-session"); run.Resumed != held || forked != held {
				t.Errorf("resumed %v, args %q", run.Resumed, starts[len(starts)-1])
			}
			line := map[bool]string{true: "server.status.switchedKept", false: "server.status.sessionNotKept"}[held]
			if codes := statusCodes(t, l.st, run.ID); !slices.Contains(codes, line) || slices.Contains(codes, "server.status.sandboxHomeChanged") {
				t.Errorf("status lines = %v, want %s", codes, line)
			}
			home, _ := os.UserHomeDir()
			if _, err := os.Stat(filepath.Join(home, ".claude", "projects")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a log is in the operator's folder: %v", err)
			}
		})
	}
}
