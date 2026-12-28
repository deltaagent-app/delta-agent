package model

import (
	"strings"
	"time"
)

// AgentFinish is the last time an agent of Agent mode tried to finish a task
// by itself, as far as it still says something about the task: that the agent
// finished or closed it, or what keeps it from finishing it. It is read from the timeline
// and names no thread.
type AgentFinish struct {
	// State is AgentFinished or AgentFinishRefused.
	State string `json:"state"`
	// Agent is the agent's name, and Person whose agent it is.
	Agent  string `json:"agent"`
	Person string `json:"person,omitempty"`
	// Reason is the condition that was not met (the Finish constants), and
	// What names what it is about: a check, a branch, a number of criteria.
	Reason string `json:"reason,omitempty"`
	What   string `json:"what,omitempty"`
	// Merged says that the work is in Base, whatever State is.
	Merged bool `json:"merged,omitempty"`
	// Commit is the commit the checks passed on, and Base the branch it went
	// into.
	Commit string `json:"commit,omitempty"`
	Base   string `json:"base,omitempty"`
	// Checks are the checks that passed, by name, and Criteria how many
	// criteria of the definition of done a person confirmed.
	Checks   []string `json:"checks,omitempty"`
	Criteria int      `json:"criteria,omitempty"`
	// The rest is for AgentClosed. Judgement is why the agent judged the task
	// done, in its own words, Evidence what became of its work (the Closed
	// constants) and URL its merged request, if that is the evidence. Accepted
	// says that a person accepted the agent's proposal, and NotPassed names
	// the checks that had not passed: they did not hold it.
	Judgement string    `json:"judgement,omitempty"`
	Evidence  string    `json:"evidence,omitempty"`
	URL       string    `json:"url,omitempty"`
	Accepted  bool      `json:"accepted,omitempty"`
	NotPassed []string  `json:"not_passed,omitempty"`
	At        time.Time `json:"at"`
}

// States of AgentFinish.
const (
	AgentFinished      = "finished"
	AgentFinishRefused = "refused"
	// AgentClosed: an agent judged the task done and marked it so, without
	// merging anything (close_task).
	AgentClosed = "closed"
)

// What became of the work of a task that an agent closed.
const (
	// ClosedUnchanged: it changed nothing.
	ClosedUnchanged = "unchanged"
	// ClosedMerged: its commits, or the same changes, are in Base in the
	// project's own repository.
	ClosedMerged = "merged"
	// ClosedRequest: its request was merged into Base on the Git host.
	ClosedRequest = "request"
)

// The conditions an agent meets before it finishes a task by itself, by what
// is wrong when one is not met. The panel words each one.
const (
	// FinishWorking: the task is not in review with a settled turn, or has
	// background work or an open question.
	FinishWorking = "working"
	// FinishCompared: it is a contender of a bake-off, between which a person
	// chooses.
	FinishCompared = "compared"
	// FinishLimit: a usage limit ended its turn before the work was finished.
	FinishLimit = "usage_limit"
	// FinishSubtasks: a subtask has not ended.
	FinishSubtasks = "subtasks"
	// FinishNoChecks: the project has no check that is on.
	FinishNoChecks = "no_checks"
	// FinishCheckMissing: a check has no result of this turn, or its command
	// changed since.
	FinishCheckMissing = "check_missing"
	// FinishCheckFailed: a check did not pass.
	FinishCheckFailed = "check_failed"
	// FinishCheckUnproven: a check passed, but not certainly on this commit
	// with nothing uncommitted.
	FinishCheckUnproven = "check_unproven"
	// FinishRubric: a criterion is not confirmed by a person since the turn
	// settled.
	FinishRubric = "rubric"
	// FinishNoWorktree: the task has no folder and branch of its own.
	FinishNoWorktree = "no_worktree"
	// FinishUncommitted: something in the task's folder is not committed.
	FinishUncommitted = "uncommitted"
	// FinishBaseMoved: the branch the work goes into has commits that the
	// checked work does not hold.
	FinishBaseMoved = "base_moved"
	// FinishProtected: no agent merges into that branch.
	FinishProtected = "protected"
	// FinishMergeRefused: Git, or a task that works in the folder of the
	// branch, did not let the merge happen.
	FinishMergeRefused = "merge_refused"
	// FinishChanged: something changed while the agent was finishing it.
	FinishChanged = "changed"
	// FinishStopped: Delta Agent stopped after the merge.
	FinishStopped = "stopped"
	// FinishUnreadable: the task's machine or its repository did not answer.
	FinishUnreadable = "unreadable"
)

// BranchProtected reports whether no agent merges into branch: one of names
// is it, where * stands for any text, / too. Case does not count: some file
// systems open a branch under either spelling.
func BranchProtected(names []string, branch string) bool {
	branch = strings.ToLower(branch)
	for _, name := range names {
		if matchesName(strings.ToLower(name), branch) {
			return true
		}
	}
	return false
}

func matchesName(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	first, last := parts[0], parts[len(parts)-1]
	if !strings.HasPrefix(s, first) {
		return false
	}
	s = s[len(first):]
	for _, part := range parts[1 : len(parts)-1] {
		i := strings.Index(s, part)
		if i < 0 {
			return false
		}
		s = s[i+len(part):]
	}
	return strings.HasSuffix(s, last)
}
