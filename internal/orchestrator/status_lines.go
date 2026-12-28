package orchestrator

import (
	"context"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
)

// Status lines are what Delta Agent itself writes into a task's conversation
// (role system, kind status), which the task's Timeline also shows. Each is
// an i18n message (server.status.*) defined near the code that writes it:
// the row's content keeps the English, which search, exports, notifications
// and the CLI read, and its content_msg the code and values the panel words
// in its own language.

// statusLine is one status line: its English and the same line for the
// panel's catalogue. The zero value is no line.
type statusLine struct {
	text string
	msg  *i18n.Msg
}

// sayStatus is m with args as a status line.
func sayStatus(m i18n.Message, args i18n.Args) statusLine {
	text, msg := m.Say(args)
	return statusLine{text: text, msg: msg}
}

// masked is the line with every value masked like the conversation: its
// English as a whole, and each value of its Msg.
func (l statusLine) masked(m *secretMasker) statusLine {
	l.text = m.Mask(l.text)
	l.msg = m.maskMsg(l.msg)
	return l
}

// appendRunStatus records m with args as a visible status line in a run's
// conversation. Failures are logged, never fatal: the run state change still
// stands.
func (o *Orchestrator) appendRunStatus(ctx context.Context, taskID, runID string, m i18n.Message, args i18n.Args) {
	o.appendStatusLine(ctx, taskID, runID, sayStatus(m, args))
}

// appendStatusLine records a status line already worded.
func (o *Orchestrator) appendStatusLine(ctx context.Context, taskID, runID string, line statusLine) {
	if line.text == "" {
		return
	}
	seq, err := o.st.AppendMessage(ctx, model.Message{
		RunID: runID, Role: model.RoleSystem, Kind: model.KindStatus,
		Content: line.text, ContentMsg: line.msg, CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		o.log.Warn("append run status", "task", taskID, "run", runID, "err", err)
		return
	}
	o.publish(events.MessageAppended, taskID, runID, seq)
}

// maskMsg masks the text values of msg, which may quote what an agent or a
// person typed; numbers stay. It returns a copy and never changes msg.
func (m *secretMasker) maskMsg(msg *i18n.Msg) *i18n.Msg {
	if msg == nil || len(msg.Params) == 0 {
		return msg
	}
	out := &i18n.Msg{Code: msg.Code, Params: make(map[string]any, len(msg.Params))}
	for k, v := range msg.Params {
		switch x := v.(type) {
		case string:
			v = m.Mask(x)
		case *i18n.Msg:
			v = m.maskMsg(x)
		}
		out.Params[k] = v
	}
	return out
}
