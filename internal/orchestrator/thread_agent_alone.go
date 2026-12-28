package orchestrator

import "deltaagent.app/delta-agent/internal/model"

// What an agent does without asking, as facts for the person who decides about
// its level (thread_agent_rules_action.go).
//
// Each entry names one thing an agent can do and the reason its real action
// gives to wait (actionPlan.asks), so that approvalFor answers and no second
// set of rules exists. The words are the web app's, one per key
// (agentRules.alone.<key> in web/src/i18n/messages/en.json).
// TestAloneMatchesTheTools has the real tools make each of them on every level
// and with every permission, and TestAloneHasWords wants the words.

type aloneItem struct {
	key string
	// asks is the reason to wait that the action's plan gives.
	asks func(r turnReach) string
	// starts: it sets a task to work, so the limits hold it too.
	starts bool
}

func alwaysAsks(reason string) func(turnReach) string {
	return func(turnReach) string { return reason }
}

// allowedElse is allowedByOwner where the person gave the permission.
func allowedElse(given func(turnReach) bool, reason string) func(turnReach) string {
	return func(r turnReach) string {
		if given(r) {
			return allowedByOwner
		}
		return reason
	}
}

const (
	aloneIssues     = "issues"
	aloneTasks      = "tasks"
	aloneTracker    = "tracker"
	aloneSecondTask = "second_task"
	aloneNewProject = "new_project"
	aloneStopAll    = "stop_all"
	aloneFinish     = "finish"
	aloneCloseTask  = "close_task"
	aloneCloseIssue = "close_issue"
	alonePush       = "push"
	alonePull       = "pull"
	aloneGoOn       = "go_on"
)

var aloneItems = []aloneItem{
	{key: aloneIssues, asks: alwaysAsks("")},
	{key: aloneTasks, asks: alwaysAsks(""), starts: true},
	{key: aloneTracker, asks: alwaysAsks(model.ApprovalExternal)},
	{key: aloneSecondTask, asks: alwaysAsks(model.ApprovalOpenTask), starts: true},
	{key: aloneNewProject, asks: alwaysAsks(model.ApprovalNewProject)},
	{key: aloneStopAll, asks: alwaysAsks(model.ApprovalStopAll)},
	{key: aloneCloseTask, asks: allowedElse(func(r turnReach) bool { return r.closes }, model.ApprovalClosing)},
	{key: aloneCloseIssue, asks: allowedElse(func(r turnReach) bool { return r.closesIssues }, model.ApprovalClosing)},
	{key: alonePush, asks: func(r turnReach) string {
		switch { // as in planPushTask
		case !r.pushes:
			return model.ApprovalPushing
		case r.level != model.AutonomyAsk:
			return allowedByOwner
		}
		return ""
	}},
	{key: alonePull, asks: allowedElse(func(r turnReach) bool { return r.pulls }, model.ApprovalPulling)},
}

// alone lists what an agent with this reach does without asking, in a
// conversation that holds nothing it has to ask about. A paused one does
// nothing.
func (r turnReach) alone(paused bool) []string {
	out := []string{}
	if paused {
		return out
	}
	for _, item := range aloneItems {
		limit := ""
		if item.starts {
			limit = r.limitAtZero()
		}
		if approvalFor(r.level, turnTaint{}, item.asks(r), limit) == "" {
			out = append(out, item.key)
		}
	}
	if r.level == model.AutonomyAutopilot { // finishTaskAction.autopilot
		out = append(out, aloneFinish)
	}
	if r.limits.TurnsUnlimited || r.limits.TurnsPerDay > 0 { // agentMayGoOn
		out = append(out, aloneGoOn)
	}
	return out
}

// limitAtZero is limitReachedFor before the agent started anything: a limit of
// nothing holds the first start.
func (r turnReach) limitAtZero() string {
	switch {
	case r.limits.TasksBeforeAsking == 0:
		return model.ApprovalManyTasks
	case r.limits.TasksPerDay == 0:
		return model.ApprovalTasksToday
	case reachedLimit(0, &r.limits.SpendPerDayCents):
		return model.ApprovalSpentToday
	}
	return ""
}
