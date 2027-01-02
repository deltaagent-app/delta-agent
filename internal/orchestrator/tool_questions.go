package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/mcp"
	"deltaagent.app/delta-agent/internal/model"
)

// Questions about a tool of a connection, and about an API connection
// (sandbox_connections.go). They are sandbox questions like those about a host
// (sandbox_questions.go): a yes for the task holds for this form of the tool
// and for the task's later runs too, one for the project goes into the
// project's settings, and a no holds for the run.

// maxToolInput bounds what a question shows of a call's arguments.
const maxToolInput = 4000

var (
	msgSandboxAskedTool = i18n.Define("server.status.sandboxAskedTool",
		"Waiting for a person: this task wants to call {tool} of {connection}.",
		"Status line in a task's conversation. {tool} is the name of an MCP server's tool, {connection} the name of the connection.")
	msgSandboxAskedConnection = i18n.Define("server.status.sandboxAskedConnection",
		"Waiting for a person: this task wants to use {connection}.",
		"Status line in a task's conversation. {connection} is the name of an API connection.")
	msgSandboxGranted = i18n.Define("server.status.sandboxGranted",
		"{what} is allowed for this task.",
		"Status line in a task's conversation, after a person allowed it. {what} is a connection, or a tool of one.")
	msgSandboxWithheld = i18n.Define("server.status.sandboxWithheld",
		"{what} is not allowed for this task.",
		"Status line in a task's conversation, after a person refused it. {what} is a connection, or a tool of one.")
)

// callWait are the calls that wait for the answer to one question.
type callWait struct {
	done     chan struct{}
	waiters  int
	answered bool
}

// answeredFor is what people answered about a connection or a form of its tool:
// a no in this run, else a yes in any run of the task, else nothing.
func answeredFor(asked []model.SandboxQuestion, runID string, kind model.SandboxQuestionKind, connectionID, tool, form string) toolVerdict {
	out := verdictAsk
	for _, q := range asked {
		if q.Kind != kind || q.ConnectionID != connectionID || q.Tool != tool || q.Fingerprint != form {
			continue
		}
		if q.Status == model.SandboxQuestionDenied && q.RunID == runID {
			return verdictRefuse
		}
		if q.Status == model.SandboxQuestionAllowed {
			out = verdictAllow
		}
	}
	return out
}

// ask asks a person about a call and waits for the answer. It returns "" once
// there is a yes, else what the model reads.
func (b *toolBackend) ask(ctx context.Context, tool mcp.Tool, form string, args json.RawMessage) string {
	o := b.o
	mask, err := o.maskerForWrite(ctx, b.task.ProjectID)
	if err != nil {
		return "Delta Agent cannot show this call to a person right now, so it is refused. Try again later."
	}
	input := mask.MaskJSON(string(args))
	shown := plainLine(input, maxToolInput)
	// Storing the question does not stop halfway because the agent went away.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sandboxAnswerTimeout)
	defer cancel()
	id, wait, verdict, err := o.raiseConnection(sctx, b.task, b.run.ID, model.SandboxQuestion{
		Kind: model.SandboxQuestionTool, ConnectionID: b.conn.ID, Connection: b.conn.Name,
		Tool: tool.Name, Fingerprint: form, Input: shown, InputCut: len([]rune(input)) > maxToolInput,
	}, true)
	switch {
	case err != nil:
		return "This call needs a person's yes, and nobody can be asked: " + err.Error() + "."
	case verdict == verdictAllow:
		return ""
	case verdict == verdictRefuse:
		return b.refusal(tool.Name)
	}
	hold := o.asks.hold
	if hold <= 0 {
		hold = egress.AskHold
	}
	timer := time.NewTimer(hold)
	defer timer.Stop()
	select {
	case <-wait.done:
	case <-timer.C:
	case <-ctx.Done():
	}
	if !o.leaveWait(id, wait) {
		return fmt.Sprintf("A person is asked whether this task may call %s, and has not answered yet. "+
			"You get a message when they do: go on with other work or end your turn, and do not keep trying.", tool.Name)
	}
	q, err := o.st.GetSandboxQuestion(sctx, id)
	if err != nil || q.Status != model.SandboxQuestionAllowed {
		return fmt.Sprintf("The person did not allow this task to call %s. Go on without it.", tool.Name)
	}
	return ""
}

// raiseConnection stores a question about a connection or its tool, unless it
// stands or is answered already. With hold set the caller waits on wait, which
// it must leave.
func (o *Orchestrator) raiseConnection(ctx context.Context, task model.Task, runID string, q model.SandboxQuestion, hold bool) (id string, wait *callWait, v toolVerdict, err error) {
	o.asks.mu.Lock()
	defer o.asks.mu.Unlock()
	run, err := o.st.GetRun(ctx, runID)
	if err != nil {
		o.log.Warn("sandbox question: read the run", "run", runID, "err", err)
		return "", nil, verdictRefuse, errSandboxNotAsked
	}
	if run.EndedAt != nil {
		return "", nil, verdictRefuse, errors.New("the run has ended")
	}
	asked, err := o.st.ListTaskSandboxQuestions(ctx, task.ID)
	if err != nil {
		o.log.Warn("sandbox question: read the questions", "run", runID, "err", err)
		return "", nil, verdictRefuse, errSandboxNotAsked
	}
	if v := answeredFor(asked, runID, q.Kind, q.ConnectionID, q.Tool, q.Fingerprint); v != verdictAsk {
		return "", nil, v, nil
	}
	ofRun := slices.DeleteFunc(asked, func(a model.SandboxQuestion) bool { return a.RunID != runID })
	i := slices.IndexFunc(ofRun, func(a model.SandboxQuestion) bool {
		return a.Status == model.SandboxQuestionPending && a.Kind == q.Kind && a.ConnectionID == q.ConnectionID &&
			a.Tool == q.Tool && a.Fingerprint == q.Fingerprint
	})
	if i >= 0 {
		id = ofRun[i].ID
	} else {
		if err := tooManyQuestions(ofRun); err != nil {
			return "", nil, verdictRefuse, err
		}
		q.RunID = runID
		stored, err := o.createQuestion(ctx, task, q)
		if err != nil {
			return "", nil, verdictRefuse, err
		}
		id = stored.ID
	}
	if !hold {
		return id, nil, verdictAsk, nil
	}
	// Still under o.asks.mu, so that no answer comes in between.
	g := &o.tools
	g.mu.Lock()
	defer g.mu.Unlock()
	if wait = g.waits[id]; wait == nil {
		wait = &callWait{done: make(chan struct{})}
		if g.waits == nil {
			g.waits = map[string]*callWait{}
		}
		g.waits[id] = wait
	}
	wait.waiters++
	return id, wait, verdictAsk, nil
}

// leaveWait ends one call's waiting and reports whether the answer came.
// Leaving and looking are one step: whoever answers then knows who heard it.
func (o *Orchestrator) leaveWait(id string, w *callWait) bool {
	g := &o.tools
	g.mu.Lock()
	defer g.mu.Unlock()
	if w.waiters--; w.waiters == 0 && g.waits[id] == w {
		delete(g.waits, id)
	}
	return w.answered
}

// answerWait lets the calls go on that wait for question id. heard is set when
// there were any.
func (o *Orchestrator) answerWait(id string) (heard bool) {
	g := &o.tools
	g.mu.Lock()
	defer g.mu.Unlock()
	w := g.waits[id]
	if w == nil || w.answered {
		return false
	}
	w.answered = true
	close(w.done)
	delete(g.waits, id)
	return w.waiters > 0
}

// aboutConnection reports whether q is a question of this file.
func aboutConnection(q model.SandboxQuestion) bool {
	return q.Kind == model.SandboxQuestionTool || q.Kind == model.SandboxQuestionConnection
}

// connectionQuestionSubject names what q is about, for people and agents.
func connectionQuestionSubject(q model.SandboxQuestion) string {
	if q.Kind == model.SandboxQuestionTool {
		return q.Connection + ": " + q.Tool
	}
	return q.Connection
}

// askedConnection is what the timeline, the notification and the conversation
// say when q is asked.
func (o *Orchestrator) askedConnection(ctx context.Context, q model.SandboxQuestion, event map[string]any, dialog *model.Dialog) {
	event["connection"], event["name"] = q.ConnectionID, q.Connection
	dialog.Context = connectionQuestionSubject(q)
	if q.Kind == model.SandboxQuestionTool {
		event["tool"] = q.Tool
		dialog.Title, dialog.Question = "Tool", "May this task call it?"
		o.appendRunStatus(ctx, q.TaskID, q.RunID, msgSandboxAskedTool, i18n.Args{"tool": q.Tool, "connection": q.Connection})
		return
	}
	dialog.Title, dialog.Question = "Connection", "May this task use it?"
	o.appendRunStatus(ctx, q.TaskID, q.RunID, msgSandboxAskedConnection, i18n.Args{"connection": q.Connection})
}

// listConnectionAnswer puts a yes for the whole project in its settings. The
// form is the one the person was asked about.
func (o *Orchestrator) listConnectionAnswer(ctx context.Context, q model.SandboxQuestion) error {
	o.connMu.Lock()
	defer o.connMu.Unlock()
	known, err := o.st.ConnectionTools(ctx, q.ProjectID, q.ConnectionID)
	if err != nil {
		return err
	}
	row := model.ConnectionTool{Tool: q.Tool, Setting: model.ToolAllow, Decided: q.Fingerprint}
	for _, t := range known {
		// The mark for reading stays with the form it was set for.
		if t.Tool == q.Tool && t.Decided == q.Fingerprint {
			row.Reads = t.Reads
		}
	}
	if err := o.st.DecideConnectionTools(ctx, q.ProjectID, q.ConnectionID, deciderID(ctx), []model.ConnectionTool{row}); err != nil {
		return err
	}
	o.connectionChanged(ctx, "tools_set", model.Connection{ID: q.ConnectionID, Name: q.Connection}, map[string]any{
		"project": q.ProjectID, "tools": []map[string]any{{"tool": q.Tool, "setting": string(row.Setting), "reads": row.Reads}},
	})
	return nil
}

// connectionAnswered carries out an answer about a connection or its tool, and
// reports whether the agent heard it.
func (o *Orchestrator) connectionAnswered(ctx context.Context, q model.SandboxQuestion, run model.Run) (heard bool) {
	allowed := q.Status == model.SandboxQuestionAllowed
	if q.Kind == model.SandboxQuestionTool {
		heard = o.answerWait(q.ID)
	} else if allowed {
		if c, err := o.projectConnection(ctx, q.ProjectID, q.ConnectionID); err == nil {
			o.openConnectionHost(ctx, run, *c)
		}
	}
	line := msgSandboxWithheld
	if allowed {
		line = msgSandboxGranted
	}
	o.appendRunStatus(ctx, q.TaskID, run.ID, line, i18n.Args{"what": connectionQuestionSubject(q)})
	return heard
}

// connectionAnswerLine is an answer as its agent reads it.
func connectionAnswerLine(q model.SandboxQuestion) string {
	allowed := q.Status == model.SandboxQuestionAllowed
	switch {
	case q.Kind == model.SandboxQuestionTool && allowed:
		return fmt.Sprintf("The tool %s of %s: allowed. Call it again.", q.Tool, q.Connection)
	case q.Kind == model.SandboxQuestionTool:
		return fmt.Sprintf("The tool %s of %s: not allowed. Go on without it.", q.Tool, q.Connection)
	case allowed:
		return fmt.Sprintf("The connection %s: allowed. Read its values as described under Connections in your context.", q.Connection)
	}
	return fmt.Sprintf("The connection %s: not allowed. Go on without it.", q.Connection)
}

// decideConnection carries out a yes about a connection or its tool before it is
// stored. The caller holds o.asks.mu.
func (o *Orchestrator) decideConnection(ctx context.Context, q model.SandboxQuestion, run *model.Run, toProject bool) error {
	c, err := o.projectConnection(ctx, q.ProjectID, q.ConnectionID)
	if err != nil {
		return connectionGone(err)
	}
	if toProject {
		if err := o.listConnectionAnswer(ctx, q); err != nil {
			return err
		}
	}
	if q.Kind != model.SandboxQuestionConnection {
		return nil
	}
	return o.grantRecipe(ctx, run, *c)
}
