package orchestrator

import "deltaagent.app/delta-agent/internal/model"

// When a changed level counts.
//
// Every call of a turn reads the agent again: its level, its limits, what it
// may close, push and pull, and whether it is paused. What makes it more
// restricted counts from the next call on. What gives it more room counts from
// the next turn on: a reply that is being written began under other rules, may
// have proposed the change itself, and was not what the person had in mind when
// they allowed more. So a call does at most what both allow: the agent as it
// was when the turn began, and as it is now.
//
// Lifting a pause is no part of this. It gives back what the agent had, and a
// paused agent proposes nothing.

// turnReach is what an agent may do by itself at one moment. The zero value
// allows nothing: that is what holds when the start could not be read.
type turnReach struct {
	level                               model.Autonomy
	limits                              model.AgentLimitValues
	closes, closesIssues, pushes, pulls bool
}

func (p *actionPerson) reach() turnReach {
	return turnReach{p.level, p.limits, p.closes, p.closesIssues, p.pushes, p.pulls}
}

// within takes from p what began did not have.
func (p *actionPerson) within(began turnReach) {
	if !began.level.Valid() {
		began.level, began.limits = model.AutonomyAsk, model.AgentLimitValues{KeptFreePercent: 100}
	}
	if began.level.Below(p.level) {
		p.level = began.level
	}
	l, b := &p.limits, began.limits
	l.TasksBeforeAsking = min(l.TasksBeforeAsking, b.TasksBeforeAsking)
	l.TasksPerDay = min(l.TasksPerDay, b.TasksPerDay)
	l.SpendPerDayCents = min(l.SpendPerDayCents, b.SpendPerDayCents)
	l.TurnsPerDay = min(l.TurnsPerDay, b.TurnsPerDay)
	l.TurnsUnlimited = l.TurnsUnlimited && b.TurnsUnlimited
	l.KeptFreePercent = max(l.KeptFreePercent, b.KeptFreePercent)
	p.closes, p.closesIssues = p.closes && began.closes, p.closesIssues && began.closesIssues
	p.pushes, p.pulls = p.pushes && began.pushes, p.pulls && began.pulls
}
