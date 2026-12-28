package transcript

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// An agent that waits on a question has not finished its turn, whatever the
// status detector makes of its screen. Its own log tells the two apart: the
// call that asks is written before the question is drawn and gets its result
// only once it was answered or dismissed. OpenCalls reads the calls of the
// current turn that have no result yet, so that the orchestrator can keep a
// task out of review while one is open (verified with Claude Code 2.1.358,
// codex-cli 0.180.0, OpenCode 2.3.0 and Antigravity CLI 1.6.4):
//
//   - Claude Code writes the assistant record with the tool_use, and the
//     tool_result once the call ended, was refused or interrupted. A later
//     response (another message id) means every call before it has ended.
//   - Codex writes the function_call or custom_tool_call and its output. A
//     code-mode script that yielded is open until a wait on its cell reports
//     it done.
//   - OpenCode keeps the tool item "running" in the assistant row.
//   - Antigravity CLI lists the calls in a PLANNER_RESPONSE, and the GENERIC
//     records after it answer them in order, a dismissed question included.
//
// Codex's request_user_input_async returns at once and never holds the turn:
// it is no open call.

// OpenCall is a tool call of the agent's current turn without a result.
type OpenCall struct {
	// ID identifies the call in the agent's log.
	ID string `json:"id"`
	// Tool is the tool's name as the agent logged it.
	Tool string `json:"tool"`
	// Question is set for a tool that does nothing but ask the person
	// something: while it is open, the agent waits for an answer.
	Question bool `json:"question,omitempty"`
	// At is when the call was logged, zero when the log does not say.
	At time.Time `json:"at,omitzero"`
}

// questionTools are the tools of each agent that ask the person something
// and hold the turn until they are answered.
var questionTools = map[string]map[string]bool{
	AgentClaude:   {"AskUserQuestion": true, "ExitPlanMode": true},
	AgentCodex:    {"request_user_input": true},
	AgentOpenCode: {"question": true},
	AgentAgy:      {"ask_question": true},
}

// AsksPerson reports whether tool, as kind's transcript names it, asks the
// person something and holds the turn until it is answered.
func AsksPerson(kind, tool string) bool { return questionTools[kind][tool] }

// OpenCalls returns the tool calls of the current turn of a run's native log
// that have no result yet, oldest first. path is the transcript the run
// recorded and sessionID the agent session, which OpenCode needs. An error
// wrapping ErrNoTranscript means there is no log to read (yet), and
// ErrUnsupportedAgent that kind's log does not tell.
func OpenCalls(ctx context.Context, kind, path, sessionID string) ([]OpenCall, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if questionTools[kind] == nil {
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedAgent, kind)
	}
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: no transcript recorded for the run", ErrNoTranscript)
	}
	if kind == AgentOpenCode {
		return opencodeOpenCalls(ctx, path, sessionID)
	}
	data, err := readLogTail(path)
	if err != nil {
		return nil, err
	}
	switch kind {
	case AgentClaude:
		return claudeOpenCalls(data), nil
	case AgentCodex:
		return codexOpenCalls(data), nil
	default:
		return agyOpenCalls(data), nil
	}
}

// openCallSet keeps the open calls of a turn in the order they were made.
type openCallSet struct {
	kind  string
	calls []OpenCall
}

func (s *openCallSet) open(id, tool string, at time.Time) {
	if id == "" {
		return
	}
	s.close(id)
	s.calls = append(s.calls, OpenCall{ID: id, Tool: tool, Question: AsksPerson(s.kind, tool), At: at})
}

func (s *openCallSet) close(id string) {
	for i, c := range s.calls {
		if c.ID == id {
			s.calls = append(s.calls[:i:i], s.calls[i+1:]...)
			return
		}
	}
}

func (s *openCallSet) reset() { s.calls = nil }

func logTime(raw string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return at
}

func claudeOpenCalls(data []byte) []OpenCall {
	set := openCallSet{kind: AgentClaude}
	response := ""
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var rec struct {
			Type        string `json:"type"`
			Timestamp   string `json:"timestamp"`
			IsSidechain bool   `json:"isSidechain"`
			IsMeta      bool   `json:"isMeta"`
			Message     struct {
				ID      string          `json:"id"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.IsSidechain || rec.Type != "assistant" && rec.Type != "user" {
			continue
		}
		content := bytes.TrimSpace(rec.Message.Content)
		if len(content) > 0 && content[0] == '"' {
			// A prompt: the person's, or a notice that woke the agent.
			if !rec.IsMeta {
				set.reset()
			}
			continue
		}
		var blocks []struct {
			Type      string `json:"type"`
			ID        string `json:"id"`
			Name      string `json:"name"`
			ToolUseID string `json:"tool_use_id"`
		}
		if json.Unmarshal(content, &blocks) != nil {
			continue
		}
		if rec.Type == "assistant" && rec.Message.ID != response {
			// Claude answers only once every call before has its result.
			response = rec.Message.ID
			set.reset()
		}
		for _, b := range blocks {
			switch {
			case rec.Type == "assistant" && b.Type == "tool_use":
				set.open(b.ID, b.Name, logTime(rec.Timestamp))
			case rec.Type == "user" && b.Type == "tool_result":
				set.close(b.ToolUseID)
			case rec.Type == "user" && b.Type == "text" && !rec.IsMeta:
				set.reset()
			}
		}
	}
	return set.calls
}

func codexOpenCalls(data []byte) []OpenCall {
	set := openCallSet{kind: AgentCodex}
	// cells maps a yielded script's cell id to its call, and waits a wait
	// call to the cell it polls (see codexPendingCommands).
	cells, waits := map[string]string{}, map[string]string{}
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var rec codexRecord
		var p codexPayload
		if json.Unmarshal(line, &rec) != nil || json.Unmarshal(rec.Payload, &p) != nil {
			continue
		}
		if rec.Type == "event_msg" {
			switch p.Type {
			case "task_started", "task_complete", "turn_aborted":
				set.reset()
				clear(cells)
				clear(waits)
			}
			continue
		}
		if rec.Type != "response_item" {
			continue
		}
		switch p.Type {
		case "function_call", "custom_tool_call", "local_shell_call":
			if p.Name == "wait" {
				if args, ok := decodeJSONValue(p.Arguments).(map[string]any); ok {
					if cell := codexAnyID(args["cell_id"]); cell != "" {
						waits[p.CallID] = cell
						continue
					}
				}
			}
			set.open(p.CallID, p.Name, logTime(rec.Timestamp))
		case "function_call_output", "custom_tool_call_output":
			yielded := codexYieldedCell(p.Output)
			if cell, ok := waits[p.CallID]; ok {
				delete(waits, p.CallID)
				if yielded == "" {
					set.close(cells[cell])
					delete(cells, cell)
				}
				continue
			}
			if yielded != "" {
				cells[yielded] = p.CallID
				continue
			}
			set.close(p.CallID)
		}
	}
	return set.calls
}

func opencodeOpenCalls(ctx context.Context, path, sessionID string) ([]OpenCall, error) {
	set := openCallSet{kind: AgentOpenCode}
	err := readOpenCodeSession(ctx, path, sessionID, func(tx *sql.Tx, parts bool) error {
		items, err := opencodeOpenItems(ctx, tx, sessionID, parts)
		if err != nil {
			return err
		}
		for _, item := range items {
			set.open(item.ID, item.Name, time.Time{})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return set.calls, nil
}

func agyOpenCalls(data []byte) []OpenCall {
	set := openCallSet{kind: AgentAgy}
	step := -1
	for i, line := range bytes.Split(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var rec agyRecord
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		switch rec.Type {
		case "USER_INPUT":
			set.reset()
		case "PLANNER_RESPONSE":
			set.reset()
			for n, call := range rec.ToolCalls {
				// The log gives a call no id of its own.
				id := fmt.Sprintf("%d.%d", i, n)
				if rec.StepIndex != nil {
					id = fmt.Sprintf("step %d.%d", *rec.StepIndex, n)
				}
				set.open(id, call.Name, parseAgyTime(rec.CreatedAt))
			}
			step = -1
		case "GENERIC":
			// Several records of one step answer one call.
			if rec.StepIndex != nil {
				if *rec.StepIndex == step {
					continue
				}
				step = *rec.StepIndex
			}
			if len(set.calls) > 0 {
				set.calls = set.calls[1:]
			}
		}
	}
	return set.calls
}
