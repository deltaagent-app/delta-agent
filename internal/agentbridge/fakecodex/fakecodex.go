// Package fakecodex plays `codex app-server` for tests: the messages of
// codex-cli 0.180.0 the structured route depends on, scripted by the text of
// each turn. It is never part of the delta-agent binary.
package fakecodex

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// EnvLog names a file that gets every line the fake receives.
const EnvLog = "FAKE_CODEX_LOG"

// EnvConfig is the JSON config/read answers with.
const EnvConfig = "FAKE_CODEX_CONFIG"

// EnvRollouts lists, separated by commas, the sessions thread/resume knows.
const EnvRollouts = "FAKE_CODEX_ROLLOUTS"

// ThreadID is the thread thread/start makes.
const ThreadID = "0198c0de-0000-7000-8000-000000000001"

type object = map[string]any

type server struct {
	mu     sync.Mutex
	out    io.Writer
	log    io.Writer
	thread string
	turns  int
	turn   string
	asks   int
	open   map[string]string // request id -> method
}

// Main runs the fake on r and w until r ends.
//
// A turn whose text holds one of these words does this; any other completes
// at once:
//
//	work      runs until it is interrupted or steered
//	command   asks to run a command
//	edit      asks to change a file
//	question  asks two questions
//	tool      asks to call an MCP tool
//	strange   sends a request no client knows
//	limit     fails on the plan's usage limit
//	crash     ends the process
func Main(r io.Reader, w io.Writer) {
	s := &server{out: w, log: io.Discard, open: map[string]string{}}
	if path := os.Getenv(EnvLog); path != "" {
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			defer f.Close()
			s.log = f
		}
	}
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 1 {
			_, _ = s.log.Write(line)
			s.receive(line)
		}
		if err != nil {
			return
		}
	}
}

func (s *server) send(v object) {
	raw, _ := json.Marshal(v)
	_, _ = s.out.Write(append(raw, '\n'))
}

func (s *server) notify(method string, params object) {
	s.send(object{"method": method, "params": params})
}

func (s *server) receive(line []byte) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(line, &m) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.Method == "" {
		s.answered(string(m.ID))
		return
	}
	var p struct {
		ThreadID  string `json:"threadId"`
		Sandbox   string `json:"sandbox"`
		Approval  string `json:"approvalPolicy"`
		Reviewer  string `json:"approvalsReviewer"`
		TurnID    string `json:"turnId"`
		Cwd       string `json:"cwd"`
		TurnInput []struct {
			Text string `json:"text"`
		} `json:"input"`
	}
	_ = json.Unmarshal(m.Params, &p)
	result := func(v object) { s.send(object{"id": m.ID, "result": v}) }
	fail := func(text string) {
		s.send(object{"id": m.ID, "error": object{"code": -32600, "message": text}})
	}
	switch m.Method {
	case "initialize":
		result(object{"userAgent": "fakecodex"})
	case "initialized":
	case "config/read":
		cfg := json.RawMessage(os.Getenv(EnvConfig))
		if len(cfg) == 0 {
			cfg = json.RawMessage(`{}`)
		}
		result(object{"config": cfg})
	case "thread/start", "thread/resume":
		if s.thread = ThreadID; m.Method == "thread/resume" {
			known := false
			for _, id := range strings.Split(os.Getenv(EnvRollouts), ",") {
				known = known || id == p.ThreadID
			}
			if !known {
				fail("no rollout found for thread id " + p.ThreadID)
				return
			}
			s.thread = p.ThreadID
		}
		sandbox := object{"type": "readOnly", "networkAccess": false}
		if p.Sandbox != "read-only" {
			sandbox = object{"type": "workspaceWrite"}
		}
		result(object{
			"thread":         object{"id": s.thread, "status": object{"type": "idle"}},
			"approvalPolicy": p.Approval, "approvalsReviewer": p.Reviewer, "sandbox": sandbox, "cwd": p.Cwd,
		})
	case "turn/start":
		if p.ThreadID != s.thread {
			fail("thread not found: " + p.ThreadID)
			return
		}
		text := ""
		for _, in := range p.TurnInput {
			text += in.Text
		}
		if s.turn != "" {
			// A running turn takes the text in.
			result(object{"turn": object{"id": s.turn, "status": "inProgress"}})
			if strings.Contains(text, "finish") {
				s.end("completed", nil)
			}
			return
		}
		s.turns++
		s.turn = fmt.Sprintf("turn-%d", s.turns)
		result(object{"turn": object{"id": s.turn, "status": "inProgress"}})
		s.status("active")
		s.notify("turn/started", object{"threadId": s.thread, "turn": object{"id": s.turn, "status": "inProgress"}})
		s.play(text)
	case "turn/interrupt":
		if s.turn == "" {
			fail("no active turn to interrupt")
			return
		}
		result(object{})
		for id := range s.open {
			s.resolve(id)
		}
		s.end("interrupted", nil)
	default:
		s.send(object{"id": m.ID, "error": object{"code": -32601, "message": "unknown method " + m.Method}})
	}
}

func (s *server) status(kind string, flags ...string) {
	if flags == nil {
		flags = []string{}
	}
	s.notify("thread/status/changed", object{"threadId": s.thread, "status": object{"type": kind, "activeFlags": flags}})
}

func (s *server) end(status string, err object) {
	turn := object{"id": s.turn, "status": status, "error": err}
	s.turn = ""
	s.status("idle")
	s.notify("turn/completed", object{"threadId": s.thread, "turn": turn})
}

// ask sends a request. Its id is a number, as Codex's are.
func (s *server) ask(method, flag string, params object) {
	id := fmt.Sprint(s.asks)
	s.asks++
	params["threadId"], params["turnId"], params["startedAtMs"] = s.thread, s.turn, 1
	s.open[id] = method
	s.status("active", flag)
	s.send(object{"id": json.RawMessage(id), "method": method, "params": params})
}

func (s *server) resolve(id string) {
	delete(s.open, id)
	s.notify("serverRequest/resolved", object{"threadId": s.thread, "requestId": json.RawMessage(id)})
}

func (s *server) answered(id string) {
	if _, ok := s.open[id]; !ok {
		return
	}
	s.resolve(id)
	if len(s.open) == 0 && s.turn != "" {
		s.end("completed", nil)
	}
}

func (s *server) play(text string) {
	has := func(word string) bool { return strings.Contains(text, word) }
	switch {
	case has("crash"):
		fmt.Fprintln(os.Stderr, "fake codex: crashed")
		os.Exit(7)
	case has("work"):
	case has("command"):
		s.ask("item/commandExecution/requestApproval", "waitingOnApproval", object{
			"itemId": "call_1", "command": "/usr/bin/zsh -lc 'go test ./...'", "cwd": "/work", "reason": "Run the tests?",
			"proposedExecpolicyAmendment": []string{"go", "test"},
			"availableDecisions": []any{"accept", object{"acceptWithExecpolicyAmendment": object{
				"execpolicy_amendment": []string{"go", "test"}}}, "cancel"},
		})
	case has("edit"):
		s.notify("item/started", object{"threadId": s.thread, "turnId": s.turn, "item": object{
			"type": "fileChange", "id": "call_2", "status": "inProgress",
			"changes": []object{{"path": "/work/notes.txt", "kind": object{"type": "add"}, "diff": "one\ntwo\n"}},
		}})
		s.ask("item/fileChange/requestApproval", "waitingOnApproval", object{"itemId": "call_2", "reason": nil, "grantRoot": nil})
	case has("question"):
		s.ask("item/tool/requestUserInput", "waitingOnUserInput", object{
			"itemId": "call_3", "isBlocking": false,
			"questions": []object{
				{"id": "q1", "header": "Colour", "question": "Which colour?", "isOther": true, "isSecret": false,
					"options": []object{{"label": "Blue", "description": "Calm"}, {"label": "Red", "description": "Loud"}}},
				{"id": "q2", "header": "Size", "question": "Which size?", "isOther": false, "isSecret": false,
					"options": []object{{"label": "S", "description": ""}, {"label": "L", "description": ""}}},
			},
		})
	case has("tool"):
		s.ask("mcpServer/elicitation/request", "waitingOnApproval", object{
			"serverName": "notes", "mode": "form", "message": `Allow the notes MCP server to run tool "echo"?`,
			"requestedSchema": object{"type": "object", "properties": object{}},
			"_meta": object{"codex_approval_kind": "mcp_tool_call", "persist": []string{"session", "always"},
				"tool_name": "echo", "tool_params": object{"text": "hello"}},
		})
	case has("strange"):
		s.ask("item/tool/call", "waitingOnApproval", object{"tool": "x"})
	case has("limit"):
		s.end("failed", object{"message": "You've hit your usage limit.", "codexErrorInfo": "usageLimitExceeded"})
	default:
		s.end("completed", nil)
	}
}
