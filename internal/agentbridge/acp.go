package agentbridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"deltaagent.app/delta-agent/internal/acp"
)

// maxCalls is how many tool calls of a turn are remembered, for a permission
// request that does not repeat what the call does.
const maxCalls = 64

// acpAgent speaks the Agent Client Protocol with any agent that has it. Such
// an agent keeps its conversation in a form of its own, so what it says goes
// to a log here, which the server reads.
//
// The agent may be isolated from the bridge: it is offered no files and no
// terminal, and what it says names no path the bridge opens.
type acpAgent struct {
	*bridge
	name, logDir string
	// turnMu keeps a session/cancel from overtaking the prompt of the turn it
	// is for. It is taken before mu.
	turnMu sync.Mutex
	// The rest is guarded by mu.

	log    *acp.EventLog
	logErr bool
	// tools are the tool calls of this turn that have not ended.
	tools map[string]*acp.PermissionCall
	// waiting are the messages that came while a turn runs: ACP has no way
	// to add to one.
	waiting []UserMessage
	// cancelling is set from session/cancel until the turn ends.
	cancelling bool
}

func newACP(b *bridge, spec Spec) (dialect, error) {
	if spec.LogDir == "" {
		return nil, errors.New("an ACP agent needs a folder for the log of its session")
	}
	return &acpAgent{bridge: b, name: firstText(spec.Name, "the agent"), logDir: spec.LogDir, tools: map[string]*acp.PermissionCall{}}, nil
}

func (a *acpAgent) names() (string, string) { return a.name, a.name }

func (a *acpAgent) begin(spec Spec) {
	params, _ := json.Marshal(acp.InitializeParams{
		ProtocolVersion: acp.ProtocolVersion,
		ClientInfo:      acp.Implementation{Name: spec.ClientName, Title: spec.ClientTitle, Version: spec.ClientVersion},
	})
	a.call(acp.MethodInitialize, params, func(m rpcMessage) {
		var r acp.InitializeResult
		switch {
		case m.Error != nil && m.Error.Code == CodeExited:
		case m.Error != nil:
			a.giveUp("%s refused the connection: %s", a.name, m.Error.Message)
		case json.Unmarshal(m.Result, &r) != nil:
			a.giveUp("%s answered the connection with something other than ACP", a.name)
		case r.ProtocolVersion != acp.ProtocolVersion:
			a.giveUp("%s speaks version %d of the Agent Client Protocol; Delta Agent speaks version %d", a.name, r.ProtocolVersion, acp.ProtocolVersion)
		default:
			a.change(func(s *State) { s.Ready, s.Info = true, m.Result })
		}
	})
}

// giveUp ends the agent, with why in State.Exit.
func (a *acpAgent) giveUp(format string, args ...any) {
	why := fmt.Sprintf(format, args...)
	a.say("%s", why)
	_, _ = stderrTail{a.bridge}.Write([]byte("\n" + why))
	_ = a.stdin.Close()
}

func (a *acpAgent) request(id int64, method string, params json.RawMessage) any {
	return acp.RPCMessage{JSONRPC: "2.0", ID: strconv.AppendInt(nil, id, 10), Method: method, Params: params}
}

func (a *acpAgent) reply(cmd Command) any {
	m := acp.RPCMessage{JSONRPC: "2.0", ID: cmd.Answer, Result: cmd.Result}
	if cmd.Error != nil {
		m.Result, m.Error = nil, &acp.RPCError{Code: cmd.Error.Code, Message: cmd.Error.Message}
	}
	return m
}

// answered logs a changed setting, as the model of the session may be one: an
// agent need not report what it was asked to change.
func (a *acpAgent) answered(method string, m rpcMessage) {
	var r acp.SessionResult
	if method != acp.MethodSessionSetOption || m.Error != nil || json.Unmarshal(m.Result, &r) != nil || len(r.ConfigOptions) == 0 {
		return
	}
	u := acp.SessionUpdate{Type: acp.UpdateConfig, ConfigOptions: r.ConfigOptions}
	a.write(acp.LogEntry{Type: acp.LogUpdate, Update: u.ForLog()})
}

func (a *acpAgent) ended() {
	a.write(acp.LogEntry{Type: acp.LogEnd})
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.log != nil {
		_ = a.log.Close()
	}
}

// write adds to the log of the session, once there is one.
func (a *acpAgent) write(e acp.LogEntry) {
	a.mu.Lock()
	log := a.log
	a.mu.Unlock()
	if log == nil {
		return
	}
	if err := log.Append(e); err != nil {
		a.mu.Lock()
		first := !a.logErr
		a.logErr = true
		a.mu.Unlock()
		if first {
			a.say("The conversation cannot be written down, so the task does not show all of it: %v", err)
		}
	}
}

func (a *acpAgent) direct(cmd Command, reply func(json.RawMessage, *RPCError)) bool {
	switch cmd.Method {
	case acp.MethodSessionNew, acp.MethodSessionLoad, acp.MethodSessionResume:
		a.open(cmd, reply)
	case MethodUser:
		a.message(cmd, reply)
	case acp.MethodSessionCancel:
		a.cancel(reply)
	default:
		return false
	}
	return true
}

// open opens the session. Until it is answered the agent's updates are not
// taken in: session/load repeats the whole conversation, which the log has.
func (a *acpAgent) open(cmd Command, reply func(json.RawMessage, *RPCError)) {
	var p acp.SessionParams
	_ = json.Unmarshal(cmd.Params, &p)
	a.call(cmd.Method, cmd.Params, func(m rpcMessage) {
		if m.Error != nil {
			reply(nil, m.Error)
			return
		}
		var r acp.SessionResult
		_ = json.Unmarshal(m.Result, &r)
		id := p.SessionID
		if cmd.Method == acp.MethodSessionNew {
			id = r.SessionID
		}
		log, err := acp.OpenEventLog(a.logDir, id)
		if err == nil {
			err = log.Append(acp.LogEntry{Type: acp.LogOpen, Model: acp.ModelOf(r.ConfigOptions)})
		}
		if err != nil {
			reply(nil, &RPCError{Code: -32603, Message: "keep a log of the session: " + err.Error()})
			return
		}
		a.change(func(s *State) {
			if a.log != nil {
				_ = a.log.Close()
			}
			a.log, s.Thread = log, id
		})
		reply(m.Result, nil)
	})
}

// message starts a turn with a message of the person, or keeps it for the
// next one.
func (a *acpAgent) message(cmd Command, reply func(json.RawMessage, *RPCError)) {
	var msg UserMessage
	if json.Unmarshal(cmd.Params, &msg) != nil || msg.ID == "" {
		reply(nil, &RPCError{Code: -32602, Message: "a message needs an id"})
		return
	}
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	var refused *RPCError
	waits := false
	a.change(func(s *State) {
		switch {
		case s.Exited:
			refused = &RPCError{Code: CodeExited, Message: a.name + " has ended"}
		case s.Thread == "":
			refused = &RPCError{Code: -32600, Message: "no session is open"}
		case s.Active:
			waits = true
			a.waiting = append(a.waiting, msg)
		default:
			s.Active, s.Turn = true, msg.ID
		}
	})
	if refused == nil && !waits {
		refused = a.prompt(msg)
	}
	reply(nil, refused)
}

// prompt gives the agent a message for which the state says already that its
// turn runs. It returns why the message could not be written. turnMu is held.
func (a *acpAgent) prompt(msg UserMessage) *RPCError {
	a.mu.Lock()
	thread := a.state.Thread
	a.mu.Unlock()
	a.write(acp.LogEntry{Type: acp.LogUser, Text: msg.Text})
	params, _ := json.Marshal(acp.PromptParams{SessionID: thread, Prompt: []acp.ContentBlock{{Type: "text", Text: msg.Text}}})
	failed := make(chan *RPCError, 1)
	a.call(acp.MethodSessionPrompt, params, func(m rpcMessage) {
		if m.Error != nil && m.Error.Code == CodeExited {
			failed <- m.Error
			a.change(func(s *State) { s.Active, s.Turn, a.waiting = false, "", nil })
			return
		}
		a.turnEnded(msg.ID, m)
	})
	select {
	case err := <-failed:
		return err
	default:
		a.say("Message sent.")
		return nil
	}
}

// turnEnded takes in the answer to session/prompt, which ends its turn.
func (a *acpAgent) turnEnded(id string, m rpcMessage) {
	var r acp.PromptResult
	if m.Error == nil {
		_ = json.Unmarshal(m.Result, &r)
	}
	a.write(acp.LogEntry{Type: acp.LogTurn, Usage: r.Usage})
	last := &Turn{ID: id, Status: "completed"}
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	var next *UserMessage
	a.change(func(s *State) {
		switch {
		case r.StopReason == acp.StopEndTurn:
		case r.StopReason == acp.StopCancelled, m.Error != nil && (a.cancelling || m.Error.Code == acp.ErrCodeRequestCancelled):
			last.Status = "interrupted"
		case m.Error != nil:
			last.Status, last.Error = "failed", firstText(m.Error.Message, "the turn failed")
			if m.Error.Code == acp.ErrCodeAuthRequired {
				last.ErrorKind = "auth_required"
			}
		default:
			last.Status, last.ErrorKind, last.Error = "failed", r.StopReason, stopped(a.name, r.StopReason)
		}
		s.Last, s.Requests = last, nil
		a.cancelling = false
		clear(a.tools)
		if len(a.waiting) > 0 {
			next, a.waiting = &a.waiting[0], a.waiting[1:]
			s.Turn = next.ID
			return
		}
		s.Active, s.Turn = false, ""
	})
	a.say("Turn %s.", last.Status)
	if next != nil {
		_ = a.prompt(*next)
	}
}

// stopped says why a turn stopped short.
func stopped(name, reason string) string {
	switch reason {
	case acp.StopRefusal:
		return name + " refused to go on."
	case "max_tokens":
		return name + " reached the most tokens a turn may use."
	case "max_turn_requests":
		return name + " reached the most model calls a turn may make."
	case "":
		return name + " ended the turn without saying why."
	}
	return name + " stopped: " + reason
}

// cancel ends the running turn. The agent waits for an answer to what it
// asked, and may ask more before it reads this.
func (a *acpAgent) cancel(reply func(json.RawMessage, *RPCError)) {
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	var open []Request
	var thread string
	a.change(func(s *State) {
		if !s.Active {
			return
		}
		a.cancelling, thread = true, s.Thread
		open, s.Requests = s.Requests, nil
	})
	if thread == "" {
		reply(nil, nil)
		return
	}
	params, _ := json.Marshal(acp.SessionCancelParams{SessionID: thread})
	err := a.send(acp.RPCMessage{JSONRPC: "2.0", Method: acp.MethodSessionCancel, Params: params})
	for _, req := range open {
		if err == nil {
			err = a.withdraw(req.ID)
		}
	}
	if err != nil {
		reply(nil, &RPCError{Code: CodeExited, Message: "write to " + a.name + ": " + err.Error()})
		return
	}
	reply(nil, nil)
}

// withdraw answers a permission request of a turn that is cancelled.
func (a *acpAgent) withdraw(id json.RawMessage) error {
	result, _ := json.Marshal(acp.PermissionResult{Outcome: acp.PermissionOutcome{Outcome: acp.OutcomeCancelled}})
	return a.send(acp.RPCMessage{JSONRPC: "2.0", ID: id, Result: result})
}

func (a *acpAgent) receive(line []byte) {
	var m acp.RPCMessage
	if json.Unmarshal(line, &m) != nil {
		return
	}
	asks := len(m.ID) > 0 && !bytes.Equal(m.ID, []byte("null"))
	switch {
	case m.Method == acp.MethodRequestPermission && asks:
		a.asked(m)
	case m.Method != "" && asks:
		_ = a.send(acp.RPCMessage{JSONRPC: "2.0", ID: m.ID, Error: &acp.RPCError{
			Code: acp.ErrCodeMethodNotFound, Message: "Delta Agent does not offer " + m.Method,
		}})
	case m.Method == acp.MethodSessionUpdate:
		a.update(m.Params)
	case m.Method == acp.MethodCancelRequest:
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(m.Params, &p) != nil || len(p.RequestID) == 0 {
			return
		}
		id, gone := requestID(p.RequestID), false
		a.change(func(s *State) { gone = removeRequest(s, id) })
		if gone {
			_ = a.send(acp.RPCMessage{JSONRPC: "2.0", ID: id, Error: &acp.RPCError{
				Code: acp.ErrCodeRequestCancelled, Message: "cancelled",
			}})
		}
	case m.Method != "":
	case asks:
		id, err := strconv.ParseInt(string(m.ID), 10, 64)
		if err != nil {
			return
		}
		out := rpcMessage{Result: m.Result}
		if m.Error != nil {
			out = rpcMessage{Error: &RPCError{Code: m.Error.Code, Message: errorText(m.Error)}}
		}
		a.answer(id, out)
	}
}

// requestID is id the way State carries it, to compare with.
func requestID(id json.RawMessage) json.RawMessage {
	out, err := json.Marshal(id)
	if err != nil {
		return id
	}
	return out
}

// errorText adds to an error what its data says: many agents put the reason
// there, under a message such as "Internal error".
func errorText(e *acp.RPCError) string {
	var detail string
	if json.Unmarshal(e.Data, &detail) != nil {
		var d struct {
			Details string `json:"details"`
			Message string `json:"message"`
			Error   string `json:"error"`
		}
		_ = json.Unmarshal(e.Data, &d)
		detail = firstText(d.Details, d.Message, d.Error)
	}
	if detail == "" || strings.Contains(e.Message, detail) {
		return e.Message
	}
	return strings.TrimPrefix(e.Message+": "+detail, ": ")
}

func (a *acpAgent) update(params json.RawMessage) {
	var p acp.SessionUpdateParams
	if json.Unmarshal(params, &p) != nil {
		return
	}
	a.mu.Lock()
	ours := a.log != nil && p.SessionID == a.state.Thread
	if ours && (p.Update.Type == acp.UpdateToolCall || p.Update.Type == acp.UpdateToolUpdate) {
		a.noteCall(p.Update.ToolCall, p.Update.Content)
	}
	a.mu.Unlock()
	if !ours {
		return
	}
	switch p.Update.Type {
	case acp.UpdateAgentMessage, acp.UpdateAgentThought, acp.UpdateToolCall, acp.UpdateToolUpdate,
		acp.UpdatePlan, acp.UpdateUsage, acp.UpdateConfig:
		a.write(acp.LogEntry{Type: acp.LogUpdate, Update: p.Update.ForLog()})
	}
}

// noteCall remembers what the agent tells of a tool call, until it ends. mu
// is held.
func (a *acpAgent) noteCall(call acp.ToolCall, content json.RawMessage) *acp.PermissionCall {
	call.RawOutput = nil
	known := a.tools[call.ToolCallID]
	switch {
	case call.Status == acp.ToolCompleted || call.Status == acp.ToolFailed:
		delete(a.tools, call.ToolCallID)
		return known
	case known == nil:
		known = &acp.PermissionCall{}
		if call.ToolCallID != "" && len(a.tools) < maxCalls {
			a.tools[call.ToolCallID] = known
		}
	}
	known.Merge(call)
	if acp.Given(content) {
		known.Content = content
	}
	return known
}

func (a *acpAgent) asked(m acp.RPCMessage) {
	var p acp.PermissionParams
	if json.Unmarshal(m.Params, &p) != nil {
		_ = a.send(acp.RPCMessage{JSONRPC: "2.0", ID: m.ID, Error: &acp.RPCError{Code: -32602, Message: "invalid params"}})
		return
	}
	id := requestID(m.ID)
	// A call that is asked about has not ended, whatever the request says.
	p.ToolCall.Status = acp.ToolPending
	cancelled := false
	var call acp.ToolCall
	a.change(func(s *State) {
		if cancelled = a.cancelling || !s.Active; cancelled {
			return
		}
		known := a.noteCall(p.ToolCall.ToolCall, p.ToolCall.Content)
		call = known.ToolCall
		raw, _ := json.Marshal(known)
		s.Requests = append(s.Requests, Request{ID: id, Method: m.Method, Params: m.Params, Call: raw})
	})
	if cancelled {
		_ = a.withdraw(id)
		return
	}
	a.write(acp.LogEntry{Type: acp.LogPermission, Call: &call})
	a.say("%s asks for permission (%s).", a.name, strings.TrimSpace(firstText(call.Name, call.Kind)))
}
