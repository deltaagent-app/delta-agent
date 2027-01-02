// Package fakeacp is an agent that speaks the Agent Client Protocol, for
// tests: as much of it as the bridge and the orchestrator use, in the shapes
// OpenCode 2.7.0 sends. What a turn does depends on words in the message.
package fakeacp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
)

const (
	// Arg is the argument that starts this fake.
	Arg = "fake-acp"
	// EnvLog names a file that gets every message received and, as
	// {"args": [...]}, the arguments.
	EnvLog = "FAKE_ACP_LOG"
	// EnvOpens says how it opens an earlier session: "resume", "load" or
	// "none". Unset is both.
	EnvOpens = "FAKE_ACP_OPENS"
	// EnvSessions lists the sessions it knows, by commas; "*" is any.
	EnvSessions = "FAKE_ACP_SESSIONS"
	// EnvVersion is the protocol version it speaks.
	EnvVersion = "FAKE_ACP_VERSION"
	// EnvSignedOut has it refuse a session until someone signs in.
	EnvSignedOut = "FAKE_ACP_SIGNED_OUT"
)

// IsCall reports whether args are a call this fake answers.
func IsCall(args []string) bool { return len(args) > 0 && args[0] == Arg }

type object = map[string]any

type server struct {
	mu     sync.Mutex
	out    io.Writer
	log    io.Writer
	thread string
	turns  int
	prompt json.RawMessage // the id of the running session/prompt
	open   string          // what the open request is about
}

// Main serves r and w until r ends. It returns the exit code.
func Main(args []string, r io.Reader, w io.Writer) int {
	s := &server{out: w, log: io.Discard}
	if path := os.Getenv(EnvLog); path != "" {
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			defer f.Close()
			s.log = f
			line, _ := json.Marshal(object{"args": args})
			_, _ = f.Write(append(line, '\n'))
		}
	}
	fmt.Fprintln(w, "a banner that is no message")
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 1 {
			_, _ = s.log.Write(line)
			s.receive(line)
		}
		if err != nil {
			return 0
		}
	}
}

func (s *server) send(v object) {
	v["jsonrpc"] = "2.0"
	raw, _ := json.Marshal(v)
	_, _ = s.out.Write(append(raw, '\n'))
}

func (s *server) result(id json.RawMessage, v object) { s.send(object{"id": id, "result": v}) }

func (s *server) fail(id json.RawMessage, code int, message string, data any) {
	s.send(object{"id": id, "error": object{"code": code, "message": message, "data": data}})
}

func (s *server) update(kind string, v object) {
	v["sessionUpdate"] = kind
	s.send(object{"method": "session/update", "params": object{"sessionId": s.thread, "update": v}})
}

func (s *server) say(text string) {
	// In two pieces, as a model writes it.
	half := len(text) / 2
	for _, part := range []string{text[:half], text[half:]} {
		s.update("agent_message_chunk", object{"messageId": fmt.Sprintf("m%d", s.turns), "content": object{"type": "text", "text": part}})
	}
}

func (s *server) receive(line []byte) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			SessionID string `json:"sessionId"`
			Prompt    []struct {
				Text string `json:"text"`
			} `json:"prompt"`
		} `json:"params"`
		Result struct {
			Outcome struct {
				Outcome  string `json:"outcome"`
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		} `json:"result"`
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(line, &m) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	opens := os.Getenv(EnvOpens)
	config := []object{{"id": "model", "category": "model", "type": "select", "currentValue": "fake/model"}}
	switch m.Method {
	case "initialize":
		version := 1
		_, _ = fmt.Sscan(os.Getenv(EnvVersion), &version)
		caps := object{"loadSession": opens == "" || opens == "load", "sessionCapabilities": object{"close": object{}}}
		if opens == "" || opens == "resume" {
			caps["sessionCapabilities"] = object{"resume": object{}}
		}
		s.result(m.ID, object{"protocolVersion": version, "agentCapabilities": caps, "agentInfo": object{"name": "Fake", "version": "1"}})
	case "session/new":
		if os.Getenv(EnvSignedOut) != "" {
			s.fail(m.ID, -32000, "Authentication required", nil)
			return
		}
		s.thread = fmt.Sprintf("ses_%d", os.Getpid())
		s.result(m.ID, object{"sessionId": s.thread, "configOptions": config})
		s.update("available_commands_update", object{"availableCommands": []object{{"name": "init"}}})
	case "session/load", "session/resume":
		known := strings.Split(os.Getenv(EnvSessions), ",")
		if !slices.Contains(known, m.Params.SessionID) && !slices.Contains(known, "*") {
			s.fail(m.ID, -32602, "Invalid params", object{"message": "session not found: " + m.Params.SessionID})
			return
		}
		s.thread = m.Params.SessionID
		if m.Method == "session/load" {
			s.update("user_message_chunk", object{"content": object{"type": "text", "text": "replayed question"}})
			s.say("replayed answer")
		}
		s.result(m.ID, object{"configOptions": config})
	case "session/prompt":
		s.turns++
		s.prompt = m.ID
		text := ""
		for _, p := range m.Params.Prompt {
			text += p.Text
		}
		s.turn(text)
	case "session/cancel":
		if s.prompt != nil && s.open == "" {
			s.end("cancelled")
		}
	case "":
		if string(m.ID) != "0" || s.open == "" {
			return
		}
		what := s.open
		s.open = ""
		switch {
		case m.Error != nil:
			s.say(fmt.Sprintf("error %d", m.Error.Code))
			s.end("end_turn")
		case m.Result.Outcome.Outcome == "cancelled":
			s.update("tool_call_update", object{"toolCallId": "call_1", "status": "failed"})
			s.end("cancelled")
		case strings.HasPrefix(m.Result.Outcome.OptionID, "reject"):
			s.update("tool_call_update", object{"toolCallId": "call_1", "status": "failed",
				"content": []object{{"type": "content", "content": object{"type": "text", "text": "The user rejected it."}}}})
			s.say("I did not run the " + what + ".")
			s.end("end_turn")
		default:
			s.update("tool_call_update", object{"toolCallId": "call_1", "status": "completed",
				"content": []object{{"type": "content", "content": object{"type": "text", "text": "ok " + what}}}, "rawOutput": object{"exit": 0}})
			s.say("Ran the " + what + " with " + m.Result.Outcome.OptionID + ".")
			s.end("end_turn")
		}
	}
}

// turn answers a message. mu is held.
func (s *server) turn(text string) {
	has := func(word string) bool { return strings.Contains(text, word) }
	switch {
	case has("work"):
		s.update("agent_thought_chunk", object{"messageId": "t", "content": object{"type": "text", "text": "Thinking"}})
	case has("command"):
		s.update("tool_call", object{"toolCallId": "call_1", "name": "shell", "title": "shell", "kind": "execute", "status": "pending", "locations": []object{}, "rawInput": object{}})
		s.update("tool_call_update", object{"toolCallId": "call_1", "title": "go test ./...", "status": "in_progress", "rawInput": object{"command": "go test ./..."}})
		// The request leaves out what the call said before.
		s.ask("command", object{"toolCallId": "call_1"})
	case has("edit"):
		s.update("tool_call", object{"toolCallId": "call_1", "title": "Edit main.go", "kind": "edit", "status": "pending",
			"locations": []object{{"path": "main.go"}}, "content": []object{{"type": "diff", "path": "main.go", "oldText": "a\n", "newText": "b\n"}}})
		s.ask("edit", object{"toolCallId": "call_1", "title": "Edit main.go", "kind": "edit", "status": "pending"})
	case has("withdraw"):
		s.ask("command", object{"toolCallId": "call_1", "kind": "execute", "title": "ls", "rawInput": object{"command": "ls"}})
		s.send(object{"method": "$/cancel_request", "params": object{"requestId": 0}})
	case has("files"):
		s.open = "file"
		s.send(object{"id": 0, "method": "fs/read_text_file", "params": object{"sessionId": s.thread, "path": "/etc/passwd"}})
	case has("limit"):
		s.fail(s.prompt, -32603, "Internal error", object{"details": "Usage limit reached. Try again later."})
		s.prompt = nil
	case has("refuse"):
		s.end("refusal")
	case has("crash"):
		fmt.Fprintln(os.Stderr, "fake ACP agent crashed")
		os.Exit(3)
	default:
		s.say("Hello from ACP.")
		s.end("end_turn")
	}
}

func (s *server) ask(what string, call object) {
	s.open = what
	s.send(object{"id": 0, "method": "session/request_permission", "params": object{
		"sessionId": s.thread, "toolCall": call,
		"options": []object{
			{"optionId": "once", "kind": "allow_once", "name": "Allow once"},
			{"optionId": "always", "kind": "allow_always", "name": "Always allow"},
			{"optionId": "reject", "kind": "reject_once", "name": "Reject"},
		},
	}})
}

func (s *server) end(reason string) {
	v := object{"stopReason": reason}
	if reason == "end_turn" {
		s.update("usage_update", object{"used": 1000 + s.turns, "size": 100000, "cost": object{"amount": 0.01 * float64(s.turns), "currency": "USD"}})
		v["usage"] = object{"inputTokens": 400, "outputTokens": 60, "cachedReadTokens": 2000, "totalTokens": 2460}
	}
	s.result(s.prompt, v)
	s.prompt = nil
}
