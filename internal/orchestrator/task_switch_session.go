package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// A switch between two accounts of Claude Code can keep the agent's session
// when the person asks for that (SwitchTaskInput.KeepSession). The session is
// its log under the account's config folder, so the log is copied to the new
// account's folder, and the new run resumes it as a copy with an id of its own
// (--fork-session --session-id): Claude Code would give a session it copies
// for another account a new id anyway, one that nothing reports.
//
// Claude Code asks the person itself before it goes on with a session that was
// signed in to another account: the task then waits in needs_input. That
// question is theirs. Nothing here answers it, and the log's owner record is
// copied as it is. A session on a sign-in that Delta Agent holds has no owner
// record, so nothing asks there, which is why the switch names what it shares.
//
// Such a run is Resumed and has both a Handoff and no delivery marker when it
// starts: what it is sent first is keptSessionPrompt, and Handoff is what a
// fresh agent gets if the session does not continue. No other run is Resumed
// with a Handoff (keepsSession).

var (
	msgSwitchedKept = i18n.Define("server.status.switchedKept",
		"Switched from {from} to {to}. The agent's session goes on there. What it still ran in the background has ended.",
		"Status line at the start of a run switched to another account after a usage limit, when the agent keeps its session. {from} and {to} name the old and new subscription and model.")
	msgSessionNotKept = i18n.Define("server.status.sessionNotKept",
		"The agent's session could not go on after the switch. A new agent session starts; its brief carries the conversation so far.",
		"Status line at the start of a run, when the person asked to keep the agent's session in a switch to another account and that did not work.")
)

// keptSessionPrompt is the first message to an agent whose session went on
// under another account.
const keptSessionPrompt = "A usage limit stopped this task, and the person switched it to another subscription. " +
	"Your session goes on here with everything said so far. Commands and subagents that still ran in the background have ended. " +
	"Check where the work stands, then pick it up where it stopped; do not redo what is already done."

// keepsSession reports whether run goes on with an earlier run's session under
// the subscription the task was switched to.
func keepsSession(run model.Run) bool {
	return run.Resumed && strings.TrimSpace(run.Handoff) != ""
}

// sessionNotTaken reports whether run was to keep a session and never got as
// far as its first message: the person declined, or the CLI did not resume it.
func sessionNotTaken(run model.Run) bool {
	return keepsSession(run) && run.PromptDeliveryID == ""
}

// ranElsewhere reports whether run was under another subscription than task is
// now. Its session is not resumed without the person's choice to keep it: that
// would share it with the other account.
func ranElsewhere(task model.Task, run model.Run) bool {
	kind, account := usageAccount(task)
	return run.AgentKind != kind || run.AgentAccount != "" && account != "" && run.AgentAccount != account
}

// retriedSwitchHandoff is the conversation so far for the first start under
// the subscription that task was switched to, when the switch's own start was
// refused and the person retries it.
func (o *Orchestrator) retriedSwitchHandoff(ctx context.Context, task model.Task, runs []model.Run) string {
	latest := runs[len(runs)-1]
	kind, account := usageAccount(task)
	fromKind, fromAccount := o.switchLabelParts(ctx, latest.AgentKind, latest.AgentAccount)
	toKind, toAccount := o.switchLabelParts(ctx, kind, account)
	return o.renderSwitchHandoff(ctx, task, runs,
		switchDisplayLabel(fromKind, fromAccount, latest.AgentModel), switchDisplayLabel(toKind, toAccount, task.AgentModel))
}

// canKeepSession reports whether the agent's session of task can go on under
// another account of the same agent. Only Claude Code has more than one.
func (o *Orchestrator) canKeepSession(task model.Task, runs []model.Run) bool {
	if task.AgentKind != transcript.AgentClaude || task.Status == model.TaskQueued || task.IsQuestion() || len(runs) == 0 {
		return false
	}
	latest := runs[len(runs)-1]
	return latest.AgentKind == transcript.AgentClaude && latest.RunnerID == task.RunnerID &&
		claudeSessionID.MatchString(latest.AgentSessionID) &&
		sessionHasConversation(runs) && !sessionNotTaken(latest)
}

// claudeSessionID is what a session id may look like before it becomes part of
// a path.
var claudeSessionID = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z_-]*$`)

// forkArgs makes a launch that resumes a session go on in a copy of it named
// id.
func forkArgs(args []string, id string) []string {
	return append(args, "--fork-session", "--session-id", id)
}

// claudeLogHome is the config folder the sessions of a Claude run of task are
// in on h.
func (o *Orchestrator) claudeLogHome(ctx context.Context, h *host, task model.Task) (string, error) {
	if h.remote() {
		dir, err := o.runnerClaudeConfigDir(ctx, h, task, model.Run{AgentKind: transcript.AgentClaude})
		if err != nil || dir != "" {
			return dir, err
		}
		home, err := h.homeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".claude"), nil
	}
	return selectedClaudeDir(transcript.RunRef{ConfigDir: task.AgentConfigDir}), nil
}

// takeSessionAlong brings the session of latest, the last run of from, where the
// next run of to looks for it: the task before and after the switch.
func (o *Orchestrator) takeSessionAlong(ctx context.Context, from, to model.Task, latest model.Run) error {
	if o.runHomeChanges(ctx, to, latest) {
		return errors.New("the task gets another home with this account, without the session")
	}
	if latest.Sandbox != nil {
		// It is in the home that the next run has too.
		return nil
	}
	return o.shareClaudeSession(ctx, from, to, latest.AgentSessionID)
}

// onClaudeAccount is task as a switch to acct would leave it, for what only
// depends on the account.
func onClaudeAccount(task model.Task, acct model.ClaudeAccount) model.Task {
	task.AgentKind, task.AgentAccount, task.AgentConfigDir = transcript.AgentClaude, normalizeAgentAccountID(acct.ID), acct.ConfigDir
	return task
}

// shareClaudeSession puts the log of session where the account of to looks for
// it, next to the files Claude Code keeps with it. from and to are the task
// before and after the switch.
func (o *Orchestrator) shareClaudeSession(ctx context.Context, from, to model.Task, session string) error {
	if o.agentReadHome() != "" {
		// A separate agent user or a container keeps every account's sessions
		// in one place (claude_home_accounts.go).
		return nil
	}
	if !claudeSessionID.MatchString(session) {
		return fmt.Errorf("session id %q cannot name a file", session)
	}
	h, legacy, err := o.launchHost(to)
	if err != nil {
		return err
	}
	if legacy {
		return errors.New("the runner's build cannot copy the session")
	}
	src, err := o.claudeLogHome(ctx, h, from)
	if err != nil {
		return err
	}
	dst, err := o.claudeLogHome(ctx, h, to)
	if err != nil {
		return err
	}
	if src == dst {
		return nil
	}
	if _, stderr, err := h.run(ctx, hostCmd{
		argv:    []string{"/bin/sh", "-c", copySessionScript, "delta-agent-copy-session", src, dst, session},
		timeout: time.Minute,
	}); err != nil {
		return fmt.Errorf("copy the session's log: %w: %s", err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// copySessionScript copies session $3 from config folder $1 to $2. A session's
// project folder has the same name in both, since the agent stays in the same
// folder. A log that is there already is replaced only by one that goes on
// from it. The log comes last and under another name first, so that a copy cut
// short is never taken for a session.
const copySessionScript = `set -eu
umask 077
PATH=/usr/bin:/bin:$PATH
for log in "$1"/projects/*/"$3".jsonl; do
  [ -f "$log" ] || continue
  dir=${log%/*}
  to=$2/projects/${dir##*/}
  mkdir -p "$to"
  if [ -e "$to/$3.jsonl" ]; then
    size=$(($(wc -c < "$to/$3.jsonl")))
    if ! head -c "$size" "$log" | cmp -s - "$to/$3.jsonl"; then
      echo "another log of this session is there" >&2
      exit 3
    fi
  fi
  if [ -d "$dir/$3" ]; then
    cp -R -P "$dir/$3" "$to/"
  fi
  trap 'rm -f "$to/.$3.$$"' EXIT
  cp "$log" "$to/.$3.$$"
  mv -f "$to/.$3.$$" "$to/$3.jsonl"
  exit 0
done
echo "no log of this session" >&2
exit 4
`
