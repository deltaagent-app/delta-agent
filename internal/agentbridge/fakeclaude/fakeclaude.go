// Package fakeclaude is `claude --print` for tests: it speaks as much of
// stream-json as the bridge and the orchestrator use, in the shapes Claude
// Code 2.1.358 sends. What a turn does depends on words in the message.
package fakeclaude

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
	// EnvLog names a file that gets every message received and, as
	// {"args": [...]}, the arguments.
	EnvLog = "FAKE_CLAUDE_LOG"
	// EnvSessions lists the sessions that can be resumed, by commas; "*" is
	// any.
	EnvSessions = "FAKE_CLAUDE_SESSIONS"
	// EnvMode has it run in another permission mode than it was told.
	EnvMode = "FAKE_CLAUDE_MODE"
	// EnvPlain leaves out the events that say what became of a message.
	EnvPlain = "FAKE_CLAUDE_PLAIN"
)

// IsCall reports whether args are a call this fake answers.
func IsCall(args []string) bool { return slices.Contains(args, "--input-format") }

type object = map[string]any

type server struct {
	mu     sync.Mutex
	out    io.Writer
	log    io.Writer
	plain  bool
	mode   string
	thread string
	// turn is the message the running turn began with, and queue what waits.
	turn   string
	queue  []message
	open   map[string]object // requests without an answer, with their input
	asks   int
	resets int
}

type message struct{ id, text string }

// Main serves r and w until r ends. It returns the exit code.
func Main(args []string, r io.Reader, w io.Writer) int {
	s := &server{out: w, log: io.Discard, plain: os.Getenv(EnvPlain) != "", mode: "default", open: map[string]object{}}
	if path := os.Getenv(EnvLog); path != "" {
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			defer f.Close()
			s.log = f
			line, _ := json.Marshal(object{"args": args, "states": os.Getenv("CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS")})
			_, _ = f.Write(append(line, '\n'))
		}
	}
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--permission-mode":
			s.mode = args[i+1]
		case "--session-id":
			s.thread = args[i+1]
		case "--resume":
			s.thread = args[i+1]
			if known := strings.Split(os.Getenv(EnvSessions), ","); !slices.Contains(known, s.thread) && !slices.Contains(known, "*") {
				fmt.Fprintln(os.Stderr, "No conversation found with session ID: "+s.thread)
				return 1
			}
		}
	}
	if mode := os.Getenv(EnvMode); mode != "" {
		s.mode = mode
	}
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
	raw, _ := json.Marshal(v)
	_, _ = s.out.Write(append(raw, '\n'))
}

func (s *server) system(subtype string, v object) {
	v["type"], v["subtype"], v["session_id"] = "system", subtype, s.thread
	s.send(v)
}

func (s *server) state(name string) {
	if !s.plain {
		s.system("session_state_changed", object{"state": name})
	}
}

func (s *server) lifecycle(id, state string) {
	if !s.plain {
		s.send(object{"type": "command_lifecycle", "command_uuid": id, "state": state, "session_id": s.thread})
	}
}

func (s *server) receive(line []byte) {
	var m struct {
		Type    string `json:"type"`
		UUID    string `json:"uuid"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		RequestID string `json:"request_id"`
		Request   struct {
			Subtype string `json:"subtype"`
		} `json:"request"`
		Response struct {
			RequestID string `json:"request_id"`
			Subtype   string `json:"subtype"`
			Response  struct {
				Behavior  string `json:"behavior"`
				Interrupt bool   `json:"interrupt"`
			} `json:"response"`
		} `json:"response"`
	}
	if json.Unmarshal(line, &m) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch m.Type {
	case "control_request":
		answer := object{}
		switch m.Request.Subtype {
		case "initialize":
			answer = object{"current_permission_mode": s.mode, "session_state": "idle"}
		case "interrupt":
			answer = object{"still_queued": []string{}}
			defer func() {
				for id := range s.open {
					delete(s.open, id)
					s.send(object{"type": "control_cancel_request", "request_id": id})
				}
				s.end(object{"subtype": "error_during_execution", "is_error": true, "terminal_reason": "aborted_tools"})
			}()
		default:
			s.send(object{"type": "control_response", "response": object{
				"subtype": "error", "request_id": m.RequestID, "error": "Unsupported control request subtype: " + m.Request.Subtype}})
			return
		}
		s.send(object{"type": "control_response", "response": object{
			"subtype": "success", "request_id": m.RequestID, "response": answer}})
	case "control_response":
		if _, ok := s.open[m.Response.RequestID]; !ok {
			return
		}
		delete(s.open, m.Response.RequestID)
		s.state("running")
		if m.Response.Response.Interrupt {
			s.end(object{"subtype": "error_during_execution", "is_error": true, "terminal_reason": "aborted_tools"})
		} else if len(s.open) == 0 {
			s.done("done")
		}
	case "user":
		msg := message{m.UUID, m.Message.Content}
		if s.turn != "" {
			s.lifecycle(msg.id, "queued")
			if strings.Contains(msg.text, "finish") {
				// Taken into the running turn.
				s.lifecycle(msg.id, "started")
				s.lifecycle(msg.id, "completed")
				s.done("done")
				return
			}
			s.queue = append(s.queue, msg)
			return
		}
		s.state("running")
		s.lifecycle(msg.id, "queued")
		s.begin(msg)
	}
}

func (s *server) begin(msg message) {
	s.turn = msg.id
	s.lifecycle(msg.id, "started")
	if strings.HasPrefix(msg.text, "/clear") {
		s.resets++
		s.thread = fmt.Sprintf("00000000-0000-4000-8000-%012d", s.resets)
	}
	s.system("init", object{"permissionMode": s.mode})
	s.play(msg.text)
}

func (s *server) done(text string) {
	s.end(object{"subtype": "success", "is_error": false, "terminal_reason": "completed", "result": text})
}

func (s *server) end(result object) {
	if s.turn == "" {
		return
	}
	state := "completed"
	if result["terminal_reason"] == "aborted_tools" {
		state = "cancelled"
	}
	id := s.turn
	s.turn = ""
	result["type"], result["uuid"], result["session_id"] = "result", "result-of-"+id, s.thread
	s.send(result)
	s.lifecycle(id, state)
	if len(s.queue) > 0 {
		next := s.queue[0]
		s.queue = s.queue[1:]
		s.begin(next)
		return
	}
	s.state("idle")
}

// ask sends a request to use a tool.
func (s *server) ask(tool string, input, more object) {
	s.asks++
	id := fmt.Sprintf("ask-%d", s.asks)
	req := object{"subtype": "can_use_tool", "tool_name": tool, "display_name": tool, "input": input, "tool_use_id": "toolu_" + id}
	for k, v := range more {
		req[k] = v
	}
	s.open[id] = input
	s.state("requires_action")
	s.send(object{"type": "control_request", "request_id": id, "request": req})
}

func (s *server) play(text string) {
	has := func(word string) bool { return strings.Contains(text, word) }
	acceptEdits := object{"type": "setMode", "mode": "acceptEdits", "destination": "session"}
	switch {
	case has("crash"):
		fmt.Fprintln(os.Stderr, "fake claude: crashed")
		os.Exit(7)
	case has("work"):
	case has("command"):
		s.ask("Bash", object{"command": "go test ./...", "description": "Run the tests"}, object{
			"description": "Run the tests",
			"permission_suggestions": []object{{"type": "addRules", "behavior": "allow", "destination": "localSettings",
				"rules": []object{{"toolName": "Bash", "ruleContent": "go test:*"}}}},
		})
	case has("edit"):
		s.ask("Edit", object{"file_path": "/work/notes.txt", "old_string": "one", "new_string": "two", "replace_all": false},
			object{"description": "notes.txt", "permission_suggestions": []object{acceptEdits}})
	case has("question"):
		s.ask("AskUserQuestion", object{"questions": []object{
			{"header": "Colour", "question": "Which colour?", "multiSelect": false,
				"options": []object{{"label": "Blue", "description": "Calm"}, {"label": "Red", "description": "Loud"}}},
			{"header": "Extras", "question": "Which extras?", "multiSelect": true,
				"options": []object{{"label": "Shadow", "description": ""}, {"label": "Icon", "description": ""}}},
		}}, object{"requires_user_interaction": true})
	case has("plan"):
		s.ask("ExitPlanMode", object{"plan": "# Plan\n\nAdd a test.", "planFilePath": "/home/someone/.claude/plans/a.md"},
			object{"requires_user_interaction": true, "auto_mode_offered": true})
	case has("tool"):
		s.ask("mcp__notes__echo", object{"text": "hello"}, object{"mcp_server": object{"name": "notes", "source": "dynamic"},
			"permission_suggestions": []object{{"type": "addRules", "behavior": "allow", "destination": "localSettings",
				"rules": []object{{"toolName": "mcp__notes__echo"}}}}})
	case has("strange"):
		s.asks++
		id := fmt.Sprintf("ask-%d", s.asks)
		s.open[id] = nil
		s.send(object{"type": "control_request", "request_id": id, "request": object{"subtype": "mystery"}})
	case has("limit"):
		s.send(object{"type": "rate_limit_event", "rate_limit_info": object{
			"status": "rejected", "resetsAt": 4102444800, "rateLimitType": "five_hour",
			"unifiedWindows": object{
				"five_hour": object{"utilization": 1, "resetsAt": 4102444800, "status": "rejected"},
				"seven_day": object{"utilization": 0.4, "resetsAt": 4102444800, "status": "allowed"},
			}}})
		s.send(object{"type": "assistant", "error": "rate_limit", "message": object{"role": "assistant", "content": []object{}}})
		s.end(object{"subtype": "success", "is_error": true, "terminal_reason": "api_error",
			"result": "You've hit your session limit · resets 3pm"})
	default:
		s.done("OK")
	}
}
