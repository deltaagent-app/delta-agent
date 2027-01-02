package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
)

// ErrHumanGate refuses an action that only the human may take to an agent's
// run token. The API answers it with 403 human_gate.
var ErrHumanGate = errors.New("human gate")

// Caller is who asks the orchestrator for a change. The zero value is the
// human (the operator's token, or anyone with auth off who presented no run
// token); internal callers such as the scheduler use it too.
//
// The API refuses the unconditional human gates by route. The gates that
// depend on the request body or on who created a row are decided here, by the
// methods that take a Caller.
type Caller struct {
	// Agent is set when the request carried a run token. Such a caller never
	// passes a human gate.
	Agent bool
	// TaskID is the task the run token was issued for; empty when the token
	// is unknown or its run has ended (possible only with auth off).
	TaskID string
	// projects, when non-nil, holds the project ids a signed-in person
	// limited by an admin reaches. Nil means unrestricted. An agent
	// is always limited to its task's project.
	projects map[string]bool
	// thread marks an agent of Agent mode, which acts for a person (forThread)
	// and has no task of its own. It meets every gate an agent meets, but
	// reaches the person's projects and may steer any task in them: what its
	// own links allow is checked by the action that asks (actionPerson).
	thread bool
	// permission is the most permissive mode of a task that agent may start,
	// retry or instruct: its project's default. sandboxed is set when that
	// project runs its tasks in the sandbox (modeWithin).
	permission string
	sandboxed  bool
}

// Human is the operator's identity.
var Human = Caller{}

// AgentCaller is the identity of a request made with taskID's run token.
func AgentCaller(taskID string) Caller { return Caller{Agent: true, TaskID: taskID} }

// AccountCaller is the identity of a signed-in person for the checks the
// orchestrator makes on what a request body names. A person an admin limited
// to some projects reaches only those; everyone else is unrestricted.
func AccountCaller(u model.User) Caller {
	if !limitedAccount(u) {
		return Human
	}
	c := Caller{projects: make(map[string]bool, len(u.Projects))}
	for _, g := range u.Projects {
		c.projects[strings.TrimSpace(g.ProjectID)] = true
	}
	return c
}

// forThread is an agent of Agent mode that acts for c, a person, in a
// project whose tasks run in permission by default.
func (c Caller) forThread(permission string) Caller {
	c.Agent, c.thread, c.permission = true, true, permission
	return c
}

// inSandbox is c in a project that runs its tasks in the sandbox when on is
// set.
func (c Caller) inSandbox(on bool) Caller {
	c.sandboxed = on
	return c
}

// limited reports whether c reaches only some projects: the agent of a task
// always, and a person an admin limited or an agent that acts for them.
func (c Caller) limited() bool { return c.Agent && !c.thread || c.projects != nil }

func humanGate(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrHumanGate, fmt.Sprintf(format, args...))
}

// Task actions an agent's token is limited on.
const (
	taskActionStop    = "stop"
	taskActionRetry   = "retry"
	taskActionDelete  = "delete"
	taskActionMessage = "message"
	taskActionSwitch  = "switch"
)

// authorizeTaskAction applies an agent's limits on another task's lifecycle.
// It never stops, retries, deletes or messages its own task: those are the
// human's controls over the agent. It stops, retries and deletes only the
// tasks its own task created. It messages any other task that runs at most
// in its own task's permission mode (authorizeAgentMessage). An agent of
// Agent mode stops any task, and retries and messages one that runs at most
// in its project's default mode. The human passes unchecked.
func (o *Orchestrator) authorizeTaskAction(ctx context.Context, c Caller, taskID, action string) error {
	if !c.Agent {
		return nil
	}
	if action == taskActionSwitch {
		return humanGate("an agent cannot switch a task to another subscription; the human does that")
	}
	if c.TaskID != "" && taskID == c.TaskID {
		return humanGate("an agent cannot %s its own task; the human does that", action)
	}
	if action == taskActionMessage {
		return o.authorizeAgentMessage(ctx, c, taskID)
	}
	if c.thread && action == taskActionDelete {
		return humanGate("an agent cannot delete a task; the human does that")
	}
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if task == nil {
		return fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	if action == taskActionRetry {
		if err := o.authorizeSandboxReach(ctx, c, *task, nil); err != nil {
			return err
		}
	}
	if c.thread {
		if mode := permissionModeOf(*task); action == taskActionRetry && !modeWithin(c.sandboxed, mode, c.permission) {
			return beyondProjectDefault(*task, mode, ownPermission{c.permission, c.sandboxed})
		}
		return nil
	}
	if c.TaskID == "" || task.CreatedByTaskID != c.TaskID {
		return humanGate("an agent may %s only the tasks its own task created", action)
	}
	return nil
}

// authorizeIssueStatus applies an agent's limits on an issue's status: it
// never closes an issue (done or cancelled), reopens a closed one, or moves
// one out of triage or deferred, which is the human's accept or dismiss. from is the
// current status, empty when the issue is being created.
func authorizeIssueStatus(c Caller, from, to model.IssueStatus) error {
	if !c.Agent || from == to {
		return nil
	}
	switch {
	case to.Closed():
		return humanGate("an agent cannot set an issue to %s; the human closes issues", to)
	case from.Closed():
		return humanGate("an agent cannot reopen a %s issue; the human does that", from)
	case from.Parked():
		return humanGate("an agent cannot move an issue out of %s; the human accepts or dismisses it", from)
	}
	return nil
}

// authorizeIssueStart applies an agent's limits on starting an issue. The
// start would reopen a closed issue or accept a triage or deferred one, all
// the human's call.
// Whether the human asked for the start at all stays with the skill: the
// server cannot see that.
func authorizeIssueStart(c Caller, iss *model.Issue) error {
	if !c.Agent {
		return nil
	}
	switch {
	case iss.Status.Closed():
		return humanGate("an agent cannot start %s: it is %s, and starting would reopen it", iss.Identifier, iss.Status)
	case iss.Status.Parked():
		return humanGate("an agent cannot start %s: it is in %s, which the human accepts or dismisses", iss.Identifier, iss.Status)
	}
	return nil
}

// authorizeIssueLink applies an agent's limits on filing a task under an
// issue (a create with issue_id, a link, a bake-off): never a triage or
// deferred one, for the same reason it cannot start one. The link would put work on an issue
// the human has not accepted.
func authorizeIssueLink(c Caller, iss *model.Issue) error {
	if c.Agent && iss.Status.Parked() {
		return humanGate("an agent cannot file a task under %s: it is in %s, which the human accepts or dismisses", iss.Identifier, iss.Status)
	}
	return nil
}

// createdBy is the task id an agent caller stamps on the rows it creates.
func (c Caller) createdBy() string {
	if c.Agent {
		return c.TaskID
	}
	return ""
}

// createdByUser is the signed-in user a human caller's request carries, for
// the rows it creates, also when an agent of Agent mode acts for them: never
// for the agent of a task, and never the shared operator token, which names
// no person.
func createdByUser(ctx context.Context, c Caller) string {
	if c.Agent && !c.thread {
		return ""
	}
	if a, ok := model.ActorFrom(ctx); ok && a.ID != model.ActorOperator {
		return a.ID
	}
	return ""
}

// actor names c on an issue timeline's "by".
func (c Caller) actor() string {
	if c.Agent {
		return "agent"
	}
	return "human"
}
