package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
)

// What a sandboxed run asks a person in Ask first: a host that nobody listed
// (raised by its gateway, egress.Asks) and a push (sandbox_push.go). A secret
// that asks has requests of its own (secrets.go).
//
// A question is a row of its run. A yes about a host opens it in the run's
// gateway, and the rows with one are what the run got on top of its recipe,
// which is never made again: the gateway is opened with them after a restart,
// and an agent that wants to use the run is compared with them too. A yes also
// goes into the task's or the project's own list, for the next run.
//
// An answer that comes while a connection still waits needs no more. Any other
// is told to the agent as a message, at once or when its turn ends (tellAnswers).

const (
	// maxSandboxPending bounds the questions of a run that wait at once, and
	// maxSandboxQuestions all that it asks: a person is not to be worn down.
	maxSandboxPending   = 5
	maxSandboxQuestions = 20
	// maxSandboxDoing bounds what a question says the agent was doing.
	maxSandboxDoing = 300
	// sandboxAnswerTimeout bounds carrying out one answer, a push apart.
	sandboxAnswerTimeout = 30 * time.Second
)

// Answers to a question (SandboxAnswerInput.Answer).
const (
	SandboxAnswerTask    = "task"
	SandboxAnswerProject = "project"
	SandboxAnswerNo      = "no"
)

// sandboxAsks is what the questions need in memory.
type sandboxAsks struct {
	// mu makes raising a question one step with looking for it, and answering
	// one step with what the answer changes. It is never held while a
	// connection waits, nor for a push.
	mu sync.Mutex
	// tellMu guards telling, the tasks whose agent is being told an answer,
	// and pushing, the questions whose push is going on.
	tellMu  sync.Mutex
	telling map[string]bool
	pushing map[string]bool
	// hold is how long a connection waits; 0 is egress.AskHold.
	hold time.Duration
}

// SandboxAnswerInput is the POST /api/sandbox-questions/{id}/answer payload.
type SandboxAnswerInput struct {
	Answer string `json:"answer"`
	// Admin is set by the API: only an admin changes a project's list.
	Admin bool `json:"-"`
}

// SandboxAnswered is an answer with whether the agent heard it by now.
type SandboxAnswered struct {
	Question model.SandboxQuestion `json:"question"`
	Notified bool                  `json:"notified"`
}

var (
	msgSandboxAskedHost = i18n.Define("server.status.sandboxAskedHost",
		"Waiting for a person: this task wants to reach {destination}.",
		"Status line in a task's conversation. {destination} is a host and port.")
	msgSandboxAskedPush = i18n.Define("server.status.sandboxAskedPush",
		"Waiting for a person: this task wants to push {branch}, commit {commit}.",
		"Status line in a task's conversation. {branch} is a Git branch, {commit} a short commit id.")
	msgSandboxOpened = i18n.Define("server.status.sandboxOpened",
		"{destination} is open for this task.",
		"Status line in a task's conversation, after a person allowed it. {destination} is a host and port.")
	msgSandboxRefused = i18n.Define("server.status.sandboxRefused",
		"{destination} stays closed for this task.",
		"Status line in a task's conversation, after a person refused it. {destination} is a host and port.")
)

// raiseHost is the question of a run's gateway about a host nobody listed: the
// answer when there is one, nil while a person is asked. An error refuses the
// connection, and the agent reads it.
func (o *Orchestrator) raiseHost(ctx context.Context, runID string, q egress.Question) (*egress.Answer, error) {
	o.asks.mu.Lock()
	defer o.asks.mu.Unlock()
	run, err := o.st.GetRun(ctx, runID)
	if err != nil {
		o.log.Warn("sandbox question: read the run", "run", runID, "err", err)
		return nil, errSandboxNotAsked
	}
	if run.EndedAt != nil || run.Sandbox == nil || run.Sandbox.Hosts.Other.Now != model.SandboxAsk {
		return nil, errors.New("nobody can be asked about it")
	}
	asked, err := o.st.ListRunSandboxQuestions(ctx, runID)
	if err != nil {
		o.log.Warn("sandbox question: read the questions", "run", runID, "err", err)
		return nil, errSandboxNotAsked
	}
	for _, a := range asked {
		if a.Kind != model.SandboxQuestionHost || a.Host != q.Host || a.Port != q.Port {
			continue
		}
		switch {
		case a.Status == model.SandboxQuestionDenied:
			return &egress.Answer{}, nil
		case a.Status == model.SandboxQuestionAllowed && (a.Private || !q.Private):
			return &egress.Answer{Open: true, Private: a.Private}, nil
		case a.Status == model.SandboxQuestionPending && a.Private == q.Private:
			return nil, nil
		}
	}
	if err := tooManyQuestions(asked); err != nil {
		return nil, err
	}
	task, err := o.st.GetTask(ctx, run.TaskID)
	if err != nil || task == nil {
		return nil, errSandboxNotAsked
	}
	_, err = o.createQuestion(ctx, *task, model.SandboxQuestion{
		RunID: runID, Kind: model.SandboxQuestionHost,
		Host: q.Host, Port: q.Port, Private: q.Private, Own: q.Own, Address: q.Address,
	})
	return nil, err
}

// errSandboxNotAsked refuses what could not be asked.
var errSandboxNotAsked = errors.New("Delta Agent could not ask a person about it; try again in a moment")

// tooManyQuestions refuses one more question than a run may ask.
func tooManyQuestions(asked []model.SandboxQuestion) error {
	pending := 0
	for _, a := range asked {
		if a.Status == model.SandboxQuestionPending {
			pending++
		}
	}
	switch {
	case pending >= maxSandboxPending:
		return fmt.Errorf("this task already has %d questions that wait for a person; wait for those answers", pending)
	case len(asked) >= maxSandboxQuestions:
		return fmt.Errorf("this task has asked %d questions, which is all it may; tell the person in your reply what you still need", len(asked))
	}
	return nil
}

// createQuestion stores a question of a task's run and shows it. The caller
// holds o.asks.mu.
func (o *Orchestrator) createQuestion(ctx context.Context, task model.Task, q model.SandboxQuestion) (*model.SandboxQuestion, error) {
	q.TaskID, q.ProjectID = task.ID, task.ProjectID
	q.Doing = o.sandboxDoing(ctx, task, q.RunID)
	stored, err := o.st.CreateSandboxQuestion(ctx, q)
	if err != nil {
		o.log.Warn("sandbox question: store", "task", task.ID, "err", err)
		return nil, errSandboxNotAsked
	}
	event := map[string]any{"question": stored.ID, "kind": string(stored.Kind)}
	if aboutConnection(*stored) {
		o.askedConnection(ctx, *stored, event)
	} else if stored.Kind == model.SandboxQuestionPush {
		event["branch"], event["commit"] = stored.Branch, stored.Commit
		o.appendRunStatus(ctx, task.ID, stored.RunID, msgSandboxAskedPush, i18n.Args{"branch": stored.Branch, "commit": shortCommit(stored.Commit)})
	} else {
		event["host"], event["port"], event["private"] = stored.Host, stored.Port, stored.Private
		o.appendRunStatus(ctx, task.ID, stored.RunID, msgSandboxAskedHost, i18n.Args{"destination": hostPortOf(*stored)})
	}
	o.timeline(ctx, task.ID, stored.RunID, "sandbox.asked", event)
	o.publish(events.TaskUpdated, task.ID, stored.RunID, 0)
	o.notifyNewDialog(task.ID, stored.RunID, task.Title, questionDialog(*stored))
	return stored, nil
}

// questionDialog is q as notifications word it.
func questionDialog(q model.SandboxQuestion) *model.Dialog {
	d := &model.Dialog{ID: q.ID}
	switch q.Kind {
	case model.SandboxQuestionTool:
		d.Title, d.Context, d.Question = "Tool", connectionQuestionSubject(q), "May this task call it?"
	case model.SandboxQuestionConnection:
		d.Title, d.Context, d.Question = "Connection", connectionQuestionSubject(q), "May this task use it?"
	case model.SandboxQuestionPush:
		d.Title, d.Context, d.Question = "Push", q.Branch, "May this task push its branch?"
	default:
		d.Title, d.Context, d.Question = "New host", hostPortOf(q), "May this task reach it?"
		if q.Private {
			d.Question = "It is on a private network. May this task reach it?"
		}
	}
	return d
}

func hostPortOf(q model.SandboxQuestion) string {
	return net.JoinHostPort(q.Host, strconv.Itoa(q.Port))
}

// sandboxDoing is what the agent of a run was busy with, in one line: its last
// tool call. It is empty when that is unknown or cannot be masked now.
func (o *Orchestrator) sandboxDoing(ctx context.Context, task model.Task, runID string) string {
	call, err := o.st.LastToolCall(ctx, runID)
	if err != nil || call == nil {
		return ""
	}
	mask, err := o.maskerForWrite(ctx, task.ProjectID)
	if err != nil {
		return ""
	}
	return plainLine(mask.Mask(toolCallLine(*call)), maxSandboxDoing)
}

// toolCallLine is a tool call as one line: the tool and the part of its input
// that says most.
func toolCallLine(call model.Message) string {
	said := call.Content
	var input map[string]any
	if json.Unmarshal([]byte(said), &input) == nil {
		for _, key := range []string{"command", "cmd", "url", "query", "file_path", "path", "description"} {
			switch v := input[key].(type) {
			case string:
				said = v
			case []any:
				words := make([]string, 0, len(v))
				for _, w := range v {
					words = append(words, fmt.Sprint(w))
				}
				said = strings.Join(words, " ")
			default:
				continue
			}
			break
		}
	}
	return strings.TrimSpace(call.ToolName + ": " + said)
}

// plainLine is text nobody checked as one line of at most max characters,
// without what changes a text and does not show.
func plainLine(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r == '\r' {
			return ' '
		}
		if hiddenRune(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	return truncateRunes(strings.Join(strings.Fields(s), " "), max)
}

// AnswerSandboxQuestion carries out a person's answer. No agent gives one, not
// for a task it started either, nor an agent of Agent mode.
func (o *Orchestrator) AnswerSandboxQuestion(ctx context.Context, c Caller, id string, in SandboxAnswerInput) (*SandboxAnswered, error) {
	if c.Agent {
		return nil, humanGate("what a sandboxed task asks is answered by a person, never by an agent")
	}
	switch in.Answer {
	case SandboxAnswerTask, SandboxAnswerProject, SandboxAnswerNo:
	default:
		return nil, fmt.Errorf("%w: answer must be %s, %s or %s", ErrInvalid, SandboxAnswerTask, SandboxAnswerProject, SandboxAnswerNo)
	}
	// What the answer changes does not stop halfway because a tab closed.
	ctx = context.WithoutCancel(ctx)
	actx, cancel := context.WithTimeout(ctx, sandboxAnswerTimeout)
	defer cancel()
	q, run, err := o.decideQuestion(actx, id, in)
	if err != nil {
		return nil, err
	}
	allowed := q.Status == model.SandboxQuestionAllowed
	heard := false
	switch {
	case q.Kind == model.SandboxQuestionPush:
		if allowed {
			o.pushAllowed(ctx, *q)
		} else {
			o.appendRunStatus(ctx, q.TaskID, run.ID, msgSandboxPushRefused, i18n.Args{"branch": q.Branch})
		}
	case aboutConnection(*q):
		heard = o.connectionAnswered(actx, *q, *run)
	default:
		answer := egress.Answer{Open: allowed, Private: q.Private}
		if heard, err = o.answerGateway(actx, *run, q.Host, q.Port, answer); err != nil {
			// The row opens it once the gateway is opened again, and a refusal
			// is there for the next attempt.
			o.log.Info("sandbox question: the gateway was not reached", "task", q.TaskID, "run", run.ID, "err", err)
		}
		line := msgSandboxRefused
		if allowed {
			line = msgSandboxOpened
		}
		o.appendRunStatus(ctx, q.TaskID, run.ID, line, i18n.Args{"destination": hostPortOf(*q)})
	}
	if heard {
		if err := o.st.MarkSandboxQuestionsTold(ctx, q.ID); err != nil {
			o.log.Warn("sandbox question: record", "task", q.TaskID, "err", err)
		}
	} else {
		heard = o.tellAnswers(ctx, q.TaskID)
	}
	if now, err := o.st.GetSandboxQuestion(ctx, id); err == nil {
		q = now
	}
	o.timeline(ctx, q.TaskID, q.RunID, "sandbox.answered", map[string]any{
		"question": q.ID, "kind": string(q.Kind), "host": q.Host, "port": q.Port, "branch": q.Branch,
		"commit": q.Commit, "connection": q.ConnectionID, "name": q.Connection, "tool": q.Tool, "answer": in.Answer, "outcome": q.Outcome, "notified": heard,
	})
	o.publish(events.TaskUpdated, q.TaskID, q.RunID, 0)
	return &SandboxAnswered{Question: *q, Notified: heard}, nil
}

// decideQuestion stores an answer, with the list that a yes goes into.
func (o *Orchestrator) decideQuestion(ctx context.Context, id string, in SandboxAnswerInput) (*model.SandboxQuestion, *model.Run, error) {
	o.asks.mu.Lock()
	defer o.asks.mu.Unlock()
	q, err := o.st.GetSandboxQuestion(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, fmt.Errorf("%w: question %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, nil, err
	}
	if q.Status != model.SandboxQuestionPending {
		return nil, nil, conflict("this question is answered already: %s", q.Status)
	}
	run, err := o.st.GetRun(ctx, q.RunID)
	if err != nil {
		return nil, nil, err
	}
	if run.EndedAt != nil {
		return nil, nil, conflict("the run that asked this has ended, so nothing waits for the answer")
	}
	status, scope, outcome := model.SandboxQuestionDenied, "", ""
	if in.Answer != SandboxAnswerNo {
		status, scope = model.SandboxQuestionAllowed, model.SandboxScopeTask
	}
	switch {
	case q.Kind == model.SandboxQuestionPush:
		if in.Answer == SandboxAnswerProject {
			return nil, nil, fmt.Errorf("%w: each push is asked for by itself; a project has no list of them", ErrInvalid)
		}
		if scope != "" {
			outcome = pushUnfinished
			o.markPushing(q.ID, true)
		}
	case scope != "":
		toProject := in.Answer == SandboxAnswerProject
		if toProject {
			if !in.Admin {
				return nil, nil, humanGate("only an admin changes what a project allows; allow it for this task instead")
			}
			scope = model.SandboxScopeProject
		}
		if aboutConnection(*q) {
			if err := o.decideConnection(ctx, *q, run, toProject); err != nil {
				return nil, nil, err
			}
			break
		}
		if err := o.listHost(ctx, *q, toProject); err != nil {
			return nil, nil, err
		}
	}
	by := ""
	if a, ok := model.ActorFrom(ctx); ok && a.ID != model.ActorOperator {
		by = a.ID
	}
	ok, err := o.st.DecideSandboxQuestion(ctx, id, status, scope, by, outcome)
	if err == nil && !ok {
		err = conflict("this question was answered meanwhile")
	}
	if err == nil {
		q, err = o.st.GetSandboxQuestion(ctx, id)
	}
	if err != nil {
		o.markPushing(id, false)
		return nil, nil, err
	}
	return q, run, nil
}

// listHost puts the host of a question in the project's list or the task's own.
// A task that an agent held down to some hosts gets it on top of those, as with
// a person's edit (setTaskHosts).
func (o *Orchestrator) listHost(ctx context.Context, q model.SandboxQuestion, toProject bool) error {
	rule, err := egress.ParseRule(hostPortOf(q))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	host := rule.String()
	task, err := o.st.GetTask(ctx, q.TaskID)
	if err != nil {
		return err
	}
	if task == nil {
		return fmt.Errorf("%w: task %s", ErrNotFound, q.TaskID)
	}
	own := task.Sandbox.Clone()
	if toProject {
		p, err := o.st.GetProject(ctx, q.ProjectID)
		if err != nil {
			return err
		}
		if coveringHost(p.SandboxSettings.Hosts, host) == "" {
			hosts := append(slices.Clone(p.SandboxSettings.Hosts), host)
			if _, err := o.UpdateProjectSandbox(ctx, q.ProjectID, SandboxProjectInput{Hosts: &hosts}); err != nil {
				return err
			}
		}
		if own.OnlyHosts == nil {
			return nil
		}
	}
	if coveringHost(own.Hosts, host) == "" {
		if own.Hosts, err = normalizeSandboxHosts(append(own.Hosts, host)); err != nil {
			return err
		}
	}
	openToTask(own, []string{host})
	if err := o.st.SetTaskSandbox(ctx, q.TaskID, own); err != nil {
		return err
	}
	o.mu.Lock()
	if ar := o.active[q.TaskID]; ar != nil {
		ar.task.Sandbox = own
	}
	o.mu.Unlock()
	return nil
}

// openedHosts are the hosts a run got on top of its recipe.
func (o *Orchestrator) openedHosts(ctx context.Context, runID string) ([]egress.Opened, error) {
	if o.st == nil || runID == "" {
		return nil, nil
	}
	asked, err := o.st.ListRunSandboxQuestions(ctx, runID)
	if err != nil {
		return nil, err
	}
	var out []egress.Opened
	for _, q := range asked {
		if q.Kind == model.SandboxQuestionHost && q.Status == model.SandboxQuestionAllowed {
			out = append(out, egress.Opened{Host: q.Host, Port: q.Port, Private: q.Private})
		}
	}
	return out, nil
}

// answerGateway hands an answer to the gateway of a run, here or on its runner.
// heard is set when a connection was still waiting for it.
func (o *Orchestrator) answerGateway(ctx context.Context, run model.Run, host string, port int, answer egress.Answer) (heard bool, err error) {
	if run.RunnerID != "" {
		rc, err := o.runnerWith(run.RunnerID, runnerapi.FeatureSandboxAsk, "an answer for a sandboxed task")
		if err != nil {
			return false, err
		}
		return rc.answerGateway(ctx, run.ID, host, port, answer)
	}
	o.ctr.mu.Lock()
	gw := o.ctr.gateways[run.ID]
	o.ctr.mu.Unlock()
	if gw == nil || gw.gate == nil {
		return false, errors.New("the run has no open gateway")
	}
	return gw.gate.Answer(host, port, answer)
}

func (rc *runnerConn) answerGateway(ctx context.Context, runID, host string, port int, answer egress.Answer) (bool, error) {
	var out runnerapi.ContainerAnswerResponse
	err := rc.call(ctx, runnerapi.PathContainerAnswer, runnerapi.ContainerAnswerRequest{
		RunID: runID, Host: host, Port: port, Answer: answer,
	}, &out)
	return out.Heard, err
}

// raiseRunnerHost is raiseHost for the gateway of a run on runner rc, which
// waits for the answer there.
func (o *Orchestrator) raiseRunnerHost(ctx context.Context, rc *runnerConn, runID string, q egress.Question) {
	// What a runner sends is checked as what a container asks.
	rule, err := egress.ParseRule(net.JoinHostPort(q.Host, strconv.Itoa(q.Port)))
	if err != nil || rule.Wildcard || rule.Host != q.Host {
		o.log.Warn("runner event: a question about no host; ignored", "runner", rc.id, "run", runID)
		return
	}
	q.Address = plainLine(q.Address, 64)
	answer, err := o.raiseHost(ctx, runID, q)
	if err != nil {
		answer = &egress.Answer{Reason: err.Error(), Again: true}
	}
	if answer == nil {
		return
	}
	if _, err := rc.answerGateway(ctx, runID, q.Host, q.Port, *answer); err != nil {
		o.log.Warn("sandbox question: answer the runner", "runner", rc.id, "run", runID, "err", err)
	}
}

// --- telling the agent ----------------------------------------------------------

// tellAnswers sends a task's agent the answers it has not heard, in one
// message: what its sandbox asked, and what was decided about secrets. An agent
// in the middle of a turn cannot be told: it hears when the turn ends
// (transitionIf), and the sweep tries again what fails. It reports whether
// everything is told.
func (o *Orchestrator) tellAnswers(ctx context.Context, taskID string) bool {
	if o.st == nil || !o.settledLive(taskID) || !o.startTelling(taskID) {
		return false
	}
	defer o.endTelling(taskID)
	runID := o.activeRunID(taskID)
	asked, err := o.st.ListRunSandboxQuestions(ctx, runID)
	if err != nil {
		o.log.Warn("sandbox question: read the answers", "task", taskID, "err", err)
		return false
	}
	secrets, err := o.st.UntoldSecretRequests(ctx, runID)
	if err != nil {
		o.log.Warn("secret request: read the answers", "task", taskID, "err", err)
		return false
	}
	var lines, ids, secretIDs []string
	for _, q := range slices.Backward(asked) {
		if q.Status == model.SandboxQuestionPending || q.ToldAt != nil || o.isPushing(q.ID) {
			continue
		}
		lines, ids = append(lines, "- "+sandboxAnswerLine(q)), append(ids, q.ID)
	}
	for _, r := range slices.Backward(secrets) {
		secretIDs = append(secretIDs, r.ID)
		if r.Status == model.SecretRequestApproved {
			lines = append(lines, "- The secret "+r.SecretName+": allowed for this task. Read it as described under Secrets in your context.")
		} else {
			lines = append(lines, "- The secret "+r.SecretName+": not allowed. Go on without it.")
		}
	}
	if len(lines) == 0 {
		return true
	}
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil || o.pausedFor(task.ProjectID) != nil {
		return false
	}
	// Not a person's reply: it lifts no pause at a spend limit.
	text := "Delta Agent: the person answered what this task asked.\n" + strings.Join(lines, "\n") + "\nCarry on with your work."
	if _, err := o.sendMessage(ctx, taskID, text, nil, nil, false, false); err != nil {
		o.log.Debug("sandbox question: agent not told yet", "task", taskID, "err", err)
		return false
	}
	if err := errors.Join(o.st.MarkSandboxQuestionsTold(ctx, ids...), o.st.MarkSecretRequestsTold(ctx, secretIDs...)); err != nil {
		o.log.Warn("sandbox question: record", "task", taskID, "err", err)
	}
	o.publish(events.TaskUpdated, taskID, runID, 0)
	return true
}

// sandboxAnswerLine is an answer as its agent reads it.
func sandboxAnswerLine(q model.SandboxQuestion) string {
	if aboutConnection(q) {
		return connectionAnswerLine(q)
	}
	allowed := q.Status == model.SandboxQuestionAllowed
	if q.Kind == model.SandboxQuestionPush {
		what := fmt.Sprintf("Pushing %s at %s: ", q.Branch, shortCommit(q.Commit))
		switch {
		case !allowed:
			return what + "not allowed. Go on without it."
		case q.Outcome != "":
			return what + "allowed, but it was not pushed: " + q.Outcome + "."
		}
		return what + "allowed, and it is pushed."
	}
	if allowed {
		return hostPortOf(q) + ": allowed. Connections to it work now."
	}
	return hostPortOf(q) + ": not allowed. Go on without it."
}

// tellUntold is tellAnswers for every task with an answer that did not get
// through, also after a restart.
func (o *Orchestrator) tellUntold(ctx context.Context) {
	if o.st == nil {
		return
	}
	tasks, err := o.st.UntoldAnswerTasks(ctx)
	if err != nil {
		o.log.Debug("sandbox question: untold answers", "err", err)
		return
	}
	for _, id := range tasks {
		o.tellAnswers(ctx, id)
	}
}

func (o *Orchestrator) activeRunID(taskID string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ar := o.active[taskID]; ar != nil {
		return ar.run.ID
	}
	return ""
}

func (o *Orchestrator) startTelling(taskID string) bool {
	o.asks.tellMu.Lock()
	defer o.asks.tellMu.Unlock()
	if o.asks.telling[taskID] {
		return false
	}
	if o.asks.telling == nil {
		o.asks.telling = map[string]bool{}
	}
	o.asks.telling[taskID] = true
	return true
}

func (o *Orchestrator) endTelling(taskID string) {
	o.asks.tellMu.Lock()
	defer o.asks.tellMu.Unlock()
	delete(o.asks.telling, taskID)
}

func (o *Orchestrator) isPushing(id string) bool {
	o.asks.tellMu.Lock()
	defer o.asks.tellMu.Unlock()
	return o.asks.pushing[id]
}

// markPushing says whether that changed anything: false for a second mark.
func (o *Orchestrator) markPushing(id string, on bool) bool {
	o.asks.tellMu.Lock()
	defer o.asks.tellMu.Unlock()
	if o.asks.pushing[id] == on {
		return false
	}
	if !on {
		delete(o.asks.pushing, id)
		return true
	}
	if o.asks.pushing == nil {
		o.asks.pushing = map[string]bool{}
	}
	o.asks.pushing[id] = true
	return true
}

// pendingQuestions counts the questions that wait for a person, per task, for
// the lists that show them. One that cannot be read is logged.
func (o *Orchestrator) pendingQuestions(ctx context.Context) map[string][]model.SandboxQuestion {
	asked, err := o.st.PendingSandboxQuestions(ctx)
	if err != nil {
		o.dashboardWarn(ctx, "sandbox questions", err)
	}
	return asked
}

// questionWaits reports whether a question of a task's live run waits for a
// person. Nothing finishes, merges or publishes such a task by itself.
func (o *Orchestrator) questionWaits(ctx context.Context, taskID string) (bool, error) {
	asked, err := o.st.PendingSandboxQuestions(ctx)
	return len(asked[taskID]) > 0, err
}

// viewQuestions puts the questions of a task's latest run in its view.
func (o *Orchestrator) viewQuestions(ctx context.Context, view *model.TaskView) {
	run, err := o.st.LatestRun(ctx, view.ID)
	if err != nil || run == nil || run.Sandbox == nil {
		return
	}
	asked, err := o.st.ListRunSandboxQuestions(ctx, run.ID)
	if err != nil {
		o.log.Debug("task sandbox questions", "task", view.ID, "err", err)
		return
	}
	view.SandboxQuestions = asked
	if run.EndedAt != nil {
		return // nobody waits for an answer any more
	}
	for _, q := range asked {
		if q.Status == model.SandboxQuestionPending {
			view.PendingSandboxQuestions++
		}
	}
}

// askedBy puts the questions that wait in a task's dashboard entry, oldest
// first: that one holds a connection the longest.
func askedBy(run *model.DashboardRun, asked []model.SandboxQuestion) {
	run.PendingSandboxQuestions = len(asked)
	run.SandboxQuestions = slices.Clone(asked)
	slices.Reverse(run.SandboxQuestions)
}

// askingTasks are the tasks of a project, or of all, with a question that waits
// while the task itself is at work. known are tasks that were read already.
func (o *Orchestrator) askingTasks(ctx context.Context, projectID string, questions map[string][]model.SandboxQuestion, known []model.Task) ([]model.Task, error) {
	var out []model.Task
	for id := range questions {
		i := slices.IndexFunc(known, func(t model.Task) bool { return t.ID == id })
		var t *model.Task
		if i >= 0 {
			t = &known[i]
		} else {
			var err error
			if t, err = o.st.GetTask(ctx, id); err != nil {
				return nil, err
			}
		}
		if t == nil || projectID != "" && t.ProjectID != projectID {
			continue
		}
		switch t.Status {
		case model.TaskStarting, model.TaskRunning, model.TaskWaiting:
			out = append(out, *t)
		}
	}
	slices.SortFunc(out, func(a, b model.Task) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}
