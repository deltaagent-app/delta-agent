package agentbridge

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// claude speaks `claude --print` with --input-format and --output-format
// stream-json and --permission-prompt-tool stdio. Besides the conversation,
// which the server reads from Claude's own log, both sides send
// control_request messages and answer them with control_response.
type claude struct {
	*bridge
	// The rest is guarded by mu.

	// written holds the messages Claude has not finished, with true for one
	// it took up. Claude names them by the UUID they were sent with.
	written map[string]bool
	// lifecycle and states tell that this Claude reports what becomes of a
	// message (command_lifecycle), and whether it works
	// (session_state_changed, with CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS).
	lifecycle, states bool
	// resting is the last state reported.
	resting bool
	// own counts the turns Claude started by itself.
	own int
	// errorKind is the error of a model call since the last turn ended.
	errorKind string
}

func (c *claude) names() (string, string) { return "Claude Code", "claude" }

// claudeMessage is the part of a line from Claude the state depends on.
type claudeMessage struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	UUID      string `json:"uuid"`
	SessionID string `json:"session_id"`
	// ParentToolUseID marks what a subagent says.
	ParentToolUseID string `json:"parent_tool_use_id"`

	// init and status
	PermissionMode string `json:"permissionMode"`
	// session_state_changed and command_lifecycle
	State       string `json:"state"`
	CommandUUID string `json:"command_uuid"`
	// assistant
	Error string `json:"error"`
	// result
	IsError        bool            `json:"is_error"`
	TerminalReason string          `json:"terminal_reason"`
	Result         json.RawMessage `json:"result"`
	Errors         []string        `json:"errors"`
	// rate_limit_event
	RateLimit json.RawMessage `json:"rate_limit_info"`
	// control_request and control_cancel_request
	RequestID string          `json:"request_id"`
	Request   json.RawMessage `json:"request"`
	// control_response
	Response struct {
		Subtype   string          `json:"subtype"`
		RequestID string          `json:"request_id"`
		Error     string          `json:"error"`
		Response  json.RawMessage `json:"response"`
	} `json:"response"`
}

func (c *claude) begin(Spec) {
	c.call("initialize", nil, func(m rpcMessage) {
		if m.Error != nil {
			c.say("Claude Code refused the connection: %s", m.Error.Message)
			_ = c.stdin.Close()
			return
		}
		var r struct {
			Mode string `json:"current_permission_mode"`
		}
		_ = json.Unmarshal(m.Result, &r)
		c.change(func(s *State) { s.Ready, s.Mode = true, r.Mode })
	})
}

// request is a control_request; params are its members besides the subtype.
func (c *claude) request(id int64, method string, params json.RawMessage) any {
	var body map[string]any
	if _ = json.Unmarshal(params, &body); body == nil {
		body = map[string]any{}
	}
	body["subtype"] = method
	return map[string]any{"type": "control_request", "request_id": strconv.FormatInt(id, 10), "request": body}
}

func (c *claude) reply(cmd Command) any {
	var id string
	_ = json.Unmarshal(cmd.Answer, &id)
	r := map[string]any{"subtype": "success", "request_id": id, "response": cmd.Result}
	if cmd.Error != nil {
		r = map[string]any{"subtype": "error", "request_id": id, "error": cmd.Error.Message}
	}
	return map[string]any{"type": "control_response", "response": r}
}

func (c *claude) answered(string, rpcMessage) {}

func (c *claude) ended() {}

// direct writes a message of the person. The turn counts from here: until
// Claude says what became of the message it must not read as idle.
func (c *claude) direct(cmd Command, reply func(json.RawMessage, *RPCError)) bool {
	if cmd.Method != MethodUser {
		return false
	}
	var msg UserMessage
	if json.Unmarshal(cmd.Params, &msg) != nil || msg.ID == "" {
		reply(nil, &RPCError{Code: -32602, Message: "a message needs an id"})
		return true
	}
	ended := false
	c.change(func(s *State) {
		if ended = s.Exited; ended {
			return
		}
		c.written[msg.ID] = false
		s.Active = true
		if s.Turn == "" {
			s.Turn = msg.ID
		}
	})
	if ended {
		reply(nil, &RPCError{Code: CodeExited, Message: "claude has ended"})
		return true
	}
	if err := c.send(map[string]any{
		"type": "user", "uuid": msg.ID,
		"message": map[string]any{"role": "user", "content": msg.Text},
	}); err != nil {
		c.change(func(s *State) {
			delete(c.written, msg.ID)
			c.settle(s)
		})
		reply(nil, &RPCError{Code: CodeExited, Message: "write to claude: " + err.Error()})
		return true
	}
	c.say("Message sent.")
	reply(nil, nil)
	return true
}

func (c *claude) receive(line []byte) {
	// Most lines are parts of the conversation, which can be long.
	var kind struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(line, &kind) != nil {
		return
	}
	switch kind.Type {
	case "system", "assistant", "result", "rate_limit_event", "command_lifecycle",
		"control_request", "control_cancel_request", "control_response":
	default:
		return
	}
	var m claudeMessage
	if json.Unmarshal(line, &m) != nil {
		return
	}
	switch m.Type {
	case "system":
		c.system(m)
	case "command_lifecycle":
		c.change(func(s *State) { c.messageState(s, m.CommandUUID, m.State) })
	case "assistant":
		if m.Error != "" && m.ParentToolUseID == "" {
			c.mu.Lock()
			c.errorKind = m.Error
			c.mu.Unlock()
		}
	case "rate_limit_event":
		c.change(func(s *State) { s.Usage = m.RateLimit })
	case "result":
		c.result(m)
	case "control_request":
		c.asked(m)
	case "control_cancel_request":
		id, _ := json.Marshal(m.RequestID)
		c.change(func(s *State) { removeRequest(s, id) })
	case "control_response":
		id, err := strconv.ParseInt(m.Response.RequestID, 10, 64)
		if err != nil {
			return
		}
		out := rpcMessage{Result: m.Response.Response}
		if m.Response.Subtype != "success" {
			out = rpcMessage{Error: &RPCError{Code: -32000, Message: firstText(m.Response.Error, "claude refused the request")}}
		}
		c.answer(id, out)
	}
}

func (c *claude) system(m claudeMessage) {
	switch m.Subtype {
	case "init":
		// Each turn begins with one. /clear starts another conversation.
		c.change(func(s *State) {
			if m.SessionID != "" {
				s.Thread = m.SessionID
			}
			if m.PermissionMode != "" {
				s.Mode = m.PermissionMode
			}
		})
	case "status":
		if m.PermissionMode != "" {
			c.change(func(s *State) { s.Mode = m.PermissionMode })
		}
	case "session_state_changed":
		c.change(func(s *State) {
			c.states, c.resting = true, m.State == "idle"
			if c.resting {
				if !c.lifecycle {
					clear(c.written)
				}
				c.settle(s)
				return
			}
			s.Active = true
			if s.Turn == "" {
				// After work in the background Claude goes on unasked.
				c.own++
				s.Turn = fmt.Sprintf("own-%d", c.own)
			}
		})
	}
}

// messageState takes in what became of a message. mu is held.
func (c *claude) messageState(s *State, id, state string) {
	c.lifecycle = true
	if _, ours := c.written[id]; !ours {
		return
	}
	switch state {
	case "started":
		c.written[id] = true
	case "completed", "cancelled":
		delete(c.written, id)
		if c.resting {
			c.settle(s)
		}
	}
}

// settle ends the turn, unless a message still waits for one. mu is held.
func (c *claude) settle(s *State) {
	if len(c.written) == 0 {
		s.Active, s.Turn = false, ""
	}
}

func (c *claude) result(m claudeMessage) {
	last := &Turn{Status: "completed"}
	c.change(func(s *State) {
		if last.ID = m.UUID; last.ID == "" {
			last.ID = s.Turn
		}
		switch {
		case strings.HasPrefix(m.TerminalReason, "aborted"):
			last.Status = "interrupted"
		case m.IsError:
			last.Status, last.ErrorKind = "failed", c.errorKind
			var text string
			_ = json.Unmarshal(m.Result, &text)
			last.Error = firstText(text, strings.Join(m.Errors, "\n"), m.Subtype)
		}
		c.errorKind = ""
		s.Last = last
		// The messages it took up ended with it. One that came too late runs
		// next, and where Claude does not say which is which, none is left.
		for id, started := range c.written {
			if started || !c.lifecycle {
				delete(c.written, id)
			}
		}
		if !c.states {
			c.settle(s)
		}
	})
	c.say("Turn %s.", last.Status)
}

func (c *claude) asked(m claudeMessage) {
	id, _ := json.Marshal(m.RequestID)
	var what struct {
		Subtype string `json:"subtype"`
		Tool    string `json:"tool_name"`
	}
	_ = json.Unmarshal(m.Request, &what)
	c.change(func(s *State) {
		s.Requests = append(s.Requests, Request{ID: id, Method: what.Subtype, Params: m.Request})
	})
	c.say("Claude Code asks something (%s).", strings.TrimSpace(what.Subtype+" "+what.Tool))
}

func firstText(texts ...string) string {
	for _, t := range texts {
		if t != "" {
			return t
		}
	}
	return ""
}
