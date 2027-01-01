package transcript

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/homefs"
)

// A permission dialog that draws a command on several lines cannot say on
// screen whether a line break is a wrap or a newline of the command, so the
// orchestrator names the command only when the agent's own log holds a shell
// call the dialog shows (prompt.ShowsCommand). PendingCommands reads those
// calls: the shell calls of the current turn that may still wait for an
// approval. Each agent logs the call before it asks (verified against Claude
// Code 2.1.341, codex-cli 0.174.0 and OpenCode 2.3.0):
//
//   - Claude Code writes the assistant record with the Bash tool_use, and the
//     tool_result only once the call ran or was refused.
//   - Codex writes the function_call (exec_command) or, in code mode, the
//     custom_tool_call whose JavaScript runs tools.exec_command({cmd: …}).
//     A script that yields ("Script running with cell ID N") may still ask
//     until the output of a wait on its cell reports it done.
//   - OpenCode updates the assistant row in place: the shell tool item is
//     "running" while its permission is asked.
//
// The log is evidence the orchestrator checks the screen against, never the
// other way round: a call whose command the log does not hold as plain text
// (a script that builds it at run time or runs several) is Unknown, and
// while one is open nothing is confirmed.

// PendingCall is a shell call of the agent's current turn that may still wait
// for an approval.
type PendingCall struct {
	// ID identifies the call in the agent's log: Claude's tool_use id,
	// Codex's call_id, OpenCode's tool item id.
	ID string
	// Command is the command the call runs, exactly as the agent logged it.
	Command string
	// Unknown marks a call whose command the log does not hold as plain
	// text, so the dialog on screen could be asking about anything.
	Unknown bool
}

// maxPendingScan bounds how much of a JSONL log's end PendingCommands reads.
// A call waiting for an approval is among the last records written.
const maxPendingScan = 4 << 20

// maxPendingRows bounds the OpenCode rows PendingCommands reads back from
// the end of a session.
const maxPendingRows = 64

// PendingCommands returns the shell calls of the current turn of a run's
// native log that may still wait for an approval, oldest first. path is the
// transcript the run recorded (Claude's or Codex's JSONL log, OpenCode's
// database) and sessionID the agent session, which OpenCode needs. An error
// wrapping ErrNoTranscript means there is no log to read (yet).
func PendingCommands(ctx context.Context, kind, path, sessionID string) ([]PendingCall, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: no transcript recorded for the run", ErrNoTranscript)
	}
	switch kind {
	case AgentClaude:
		data, err := readLogTail(path)
		if err != nil {
			return nil, err
		}
		return claudePendingCommands(data), nil
	case AgentCodex:
		data, err := readLogTail(path)
		if err != nil {
			return nil, err
		}
		return codexPendingCommands(data), nil
	case AgentOpenCode:
		return opencodePendingCommands(ctx, path, sessionID)
	}
	return nil, fmt.Errorf("%w: %q", ErrUnsupportedAgent, kind)
}

// readLogTail returns the complete records in the last maxPendingScan bytes
// of a JSONL log.
func readLogTail(path string) ([]byte, error) {
	f, err := homefs.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s does not exist", ErrNoTranscript, path)
		}
		return nil, fmt.Errorf("transcript: open log: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("transcript: stat log: %w", err)
	}
	start := max(info.Size()-maxPendingScan, 0)
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, fmt.Errorf("transcript: seek log: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPendingScan))
	if err != nil {
		return nil, fmt.Errorf("transcript: read log: %w", err)
	}
	if start > 0 {
		// The first line read is the end of a record cut in two.
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			return nil, nil
		}
		data = data[i+1:]
	}
	// A record still being written is left for the next read.
	if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
		data = data[:i+1]
	} else {
		data = nil
	}
	return data, nil
}

// pendingSet keeps the open calls of a turn in the order they were made.
type pendingSet struct {
	order []string
	calls map[string]PendingCall
}

func (s *pendingSet) open(c PendingCall) {
	if c.ID == "" {
		return
	}
	if s.calls == nil {
		s.calls = map[string]PendingCall{}
	}
	if _, ok := s.calls[c.ID]; !ok {
		s.order = append(s.order, c.ID)
	}
	s.calls[c.ID] = c
}

func (s *pendingSet) close(id string) { delete(s.calls, id) }

func (s *pendingSet) reset() { *s = pendingSet{} }

func (s *pendingSet) list() []PendingCall {
	var out []PendingCall
	for _, id := range s.order {
		if c, ok := s.calls[id]; ok {
			out = append(out, c)
		}
	}
	return out
}

// claudePendingCommands reads the Bash calls of a Claude log's current turn
// that have no tool_result, and a subagent call still running as Unknown. A
// prompt of the person's (a user record with text that is not Claude's own
// meta note) starts a new turn: a call still open then was abandoned.
func claudePendingCommands(data []byte) []PendingCall {
	var set pendingSet
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var rec struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			IsMeta      bool   `json:"isMeta"`
			Message     struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.IsSidechain {
			continue
		}
		content := bytes.TrimSpace(rec.Message.Content)
		switch rec.Type {
		case "assistant":
			var blocks []struct {
				Type  string          `json:"type"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			}
			if json.Unmarshal(content, &blocks) != nil {
				continue
			}
			for _, b := range blocks {
				if b.Type != "tool_use" {
					continue
				}
				if b.Name == "Agent" || b.Name == "Task" {
					// A subagent's own Bash calls are logged elsewhere: while
					// it runs, a command on screen may be one of them.
					set.open(PendingCall{ID: b.ID, Unknown: true})
					continue
				}
				if b.Name != "Bash" {
					continue
				}
				var in struct {
					Command *string `json:"command"`
				}
				if json.Unmarshal(b.Input, &in) != nil || in.Command == nil {
					set.open(PendingCall{ID: b.ID, Unknown: true})
					continue
				}
				set.open(PendingCall{ID: b.ID, Command: *in.Command})
			}
		case "user":
			if len(content) > 0 && content[0] == '"' {
				if !rec.IsMeta {
					set.reset()
				}
				continue
			}
			var blocks []struct {
				Type      string `json:"type"`
				ToolUseID string `json:"tool_use_id"`
			}
			if json.Unmarshal(content, &blocks) != nil {
				continue
			}
			for _, b := range blocks {
				switch {
				case b.Type == "tool_result":
					set.close(b.ToolUseID)
				case b.Type == "text" && !rec.IsMeta:
					set.reset()
				}
			}
		}
	}
	return set.list()
}

// codexPendingCommands reads the shell calls of a Codex rollout's current
// turn that may still wait: a direct exec_command call without an output, or
// a code-mode script that has not finished. task_started starts a new turn;
// a user message does not, as one typed while the agent works joins its
// turn (captured with codex-cli 0.174.0) and its calls run on.
func codexPendingCommands(data []byte) []PendingCall {
	var set pendingSet
	// cells maps a yielded script's cell id to its call, and waits a wait
	// call to the cell it polls.
	cells := map[string]string{}
	waits := map[string]string{}
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var rec codexRecord
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		var p codexPayload
		if json.Unmarshal(rec.Payload, &p) != nil {
			continue
		}
		if rec.Type == "event_msg" {
			if p.Type == "task_started" {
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
		case "function_call":
			switch p.Name {
			case "exec_command":
				cmd, ok := codexArgsCommand(p.Arguments, "cmd")
				set.open(PendingCall{ID: p.CallID, Command: cmd, Unknown: !ok})
			case "shell_command":
				cmd, ok := codexArgsCommand(p.Arguments, "command")
				set.open(PendingCall{ID: p.CallID, Command: cmd, Unknown: !ok})
			case "shell", "container.exec", "local_shell":
				// An argv list: the command Codex shows is a rendering of it.
				set.open(PendingCall{ID: p.CallID, Unknown: true})
			case "wait":
				if args, ok := decodeJSONValue(p.Arguments).(map[string]any); ok {
					if cell := codexAnyID(args["cell_id"]); cell != "" {
						waits[p.CallID] = cell
					}
				}
			}
		case "local_shell_call":
			set.open(PendingCall{ID: p.CallID, Unknown: true})
		case "custom_tool_call":
			if p.Name != "exec" {
				continue
			}
			// Every open script may be what asks: one whose command is not
			// read is Unknown.
			cmd, ok := codexScriptCommand(codexInputText(p.Input))
			set.open(PendingCall{ID: p.CallID, Command: cmd, Unknown: !ok})
		case "function_call_output":
			if cell, ok := waits[p.CallID]; ok {
				delete(waits, p.CallID)
				if !codexScriptRunning(p.Output) {
					set.close(cells[cell])
					delete(cells, cell)
				}
				continue
			}
			set.close(p.CallID)
		case "custom_tool_call_output":
			if cell := codexYieldedCell(p.Output); cell != "" {
				cells[cell] = p.CallID
				continue
			}
			set.close(p.CallID)
		}
	}
	return set.list()
}

// codexArgsCommand reads the command from a direct call's JSON arguments:
// the string under key, which the object holds once.
func codexArgsCommand(raw json.RawMessage, key string) (string, bool) {
	text := codexInputText(raw)
	dec := json.NewDecoder(strings.NewReader(text))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return "", false
	}
	var cmd string
	found := false
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return "", false
		}
		name, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return "", false
		}
		if name != key {
			continue
		}
		if found || json.Unmarshal(v, &cmd) != nil {
			return "", false
		}
		found = true
	}
	return cmd, found
}

// codexScriptRunning reports whether a code-mode output says the script is
// still running.
func codexScriptRunning(raw json.RawMessage) bool {
	return codexYieldedCell(raw) != ""
}

// codexYieldedCell returns the cell id of a code-mode output that reports
// its script still running ("Script running with cell ID N"), or "".
func codexYieldedCell(raw json.RawMessage) string {
	const running = "Script running with cell ID "
	for _, part := range codexOutputParts(raw) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(part), running)
		if !ok {
			continue
		}
		end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
		if end < 0 {
			end = len(rest)
		}
		if end > 0 {
			return rest[:end]
		}
	}
	return ""
}

// codexScriptCommand reads the command a code-mode script runs: ok when it
// calls tools.exec_command once, with an object of plain literals holding
// one string cmd, which is then the command. Anything else (a cmd held in a
// variable or built by a call, several calls, a template literal, a spread,
// another tool that may run a command) is not read: JavaScript decides it at
// run time.
func codexScriptCommand(js string) (string, bool) {
	const call = "tools.exec_command"
	if strings.Count(js, "exec_command") != 1 {
		return "", false
	}
	i := strings.Index(js, call)
	if i < 0 {
		return "", false
	}
	rest, ok := strings.CutPrefix(strings.TrimLeft(js[i+len(call):], " \t\r\n"), "(")
	if !ok {
		return "", false
	}
	obj, rest, ok := parseJSObject(rest)
	if !ok || !strings.HasPrefix(strings.TrimLeft(rest, " \t\r\n"), ")") {
		return "", false
	}
	v, found := obj["cmd"]
	if !found || v.str == nil {
		return "", false
	}
	return *v.str, true
}

// jsValue is a literal in an object parseJSObject read: a string, or any
// other plain literal (a number, true, false, null).
type jsValue struct {
	str *string
}

// parseJSObject reads an object literal of plain literals at the start of s
// (after whitespace): identifier or quoted keys, each at most once, and
// string, number, true, false or null values. It returns the object and the
// text after it.
func parseJSObject(s string) (map[string]jsValue, string, bool) {
	s = strings.TrimLeft(s, " \t\r\n")
	if !strings.HasPrefix(s, "{") {
		return nil, "", false
	}
	s = s[1:]
	obj := map[string]jsValue{}
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		if strings.HasPrefix(s, "}") {
			return obj, s[1:], true
		}
		var key string
		switch {
		case s != "" && (s[0] == '"' || s[0] == '\''):
			k, rest, ok := jsPlainString(s)
			if !ok {
				return nil, "", false
			}
			key, s = k, rest
		default:
			end := strings.IndexFunc(s, func(r rune) bool {
				return !(r == '_' || r == '$' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
			})
			if end <= 0 {
				return nil, "", false
			}
			key, s = s[:end], s[end:]
		}
		if _, dup := obj[key]; dup {
			return nil, "", false
		}
		s = strings.TrimLeft(s, " \t\r\n")
		if !strings.HasPrefix(s, ":") {
			return nil, "", false
		}
		s = strings.TrimLeft(s[1:], " \t\r\n")
		var v jsValue
		switch {
		case s != "" && (s[0] == '"' || s[0] == '\''):
			str, rest, ok := jsPlainString(s)
			if !ok {
				return nil, "", false
			}
			v.str, s = &str, rest
		default:
			end := strings.IndexAny(s, ",} \t\r\n")
			if end <= 0 || !jsPlainLiteral(s[:end]) {
				return nil, "", false
			}
			s = s[end:]
		}
		obj[key] = v
		s = strings.TrimLeft(s, " \t\r\n")
		switch {
		case strings.HasPrefix(s, ","):
			s = s[1:]
		case strings.HasPrefix(s, "}"):
		default:
			return nil, "", false
		}
	}
}

// jsPlainLiteral reports whether s is a number, true, false or null.
func jsPlainLiteral(s string) bool {
	switch s {
	case "true", "false", "null":
		return true
	}
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

// jsPlainString decodes the single- or double-quoted string literal s starts
// with and returns the text after it. It takes only the escapes whose
// meaning is beyond doubt (\n \t \r \\ \" \' \/ and \uXXXX outside the
// surrogates); any other escape, a raw line break or an unclosed literal is
// refused.
func jsPlainString(s string) (string, string, bool) {
	quote := s[0]
	var b strings.Builder
	for i := 1; i < len(s); {
		c := s[i]
		switch {
		case c == quote:
			return b.String(), s[i+1:], true
		case c == '\n' || c == '\r':
			return "", "", false
		case c == '\\':
			if i+1 >= len(s) {
				return "", "", false
			}
			switch e := s[i+1]; e {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case '\\', '"', '\'', '/':
				b.WriteByte(e)
			case 'u':
				if i+6 > len(s) {
					return "", "", false
				}
				n, err := strconv.ParseUint(s[i+2:i+6], 16, 32)
				if err != nil || (n >= 0xD800 && n <= 0xDFFF) {
					return "", "", false
				}
				b.WriteRune(rune(n))
				i += 6
				continue
			default:
				return "", "", false
			}
			i += 2
		default:
			r, size := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && size == 1 {
				return "", "", false
			}
			b.WriteString(s[i : i+size])
			i += size
		}
	}
	return "", "", false
}

// opencodePendingCommands reads the shell tool items of an OpenCode
// session's current turn that are pending or running.
func opencodePendingCommands(ctx context.Context, path, sessionID string) ([]PendingCall, error) {
	var set pendingSet
	err := readOpenCodeSession(ctx, path, sessionID, func(tx *sql.Tx, parts bool) error {
		items, err := opencodeOpenItems(ctx, tx, sessionID, parts)
		if err != nil {
			return err
		}
		for _, item := range items {
			if item.Name != "shell" && item.Name != "bash" {
				continue
			}
			var in struct {
				Command *string `json:"command"`
			}
			if json.Unmarshal(item.Input, &in) != nil || in.Command == nil {
				set.open(PendingCall{ID: item.ID, Unknown: true})
				continue
			}
			set.open(PendingCall{ID: item.ID, Command: *in.Command})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return set.list(), nil
}

// readOpenCodeSession runs read in one read-only transaction on the
// OpenCode database at path, once sessionID is known to live in its v2
// tables. parts is set when the database has OpenCode 2.4's session_part
// table.
func readOpenCodeSession(ctx context.Context, path, sessionID string, read func(tx *sql.Tx, parts bool) error) error {
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("%w: no opencode session for the run", ErrNoTranscript)
	}
	db, err := openOpenCodeDB(ctx, path)
	if err != nil {
		return err
	}
	defer db.Close()
	if v2, err := opencodeHasV2(ctx, db, sessionID); err != nil || !v2 {
		return fmt.Errorf("%w: opencode session %s is not in the session_message table", ErrNoTranscript, sessionID)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("transcript: read opencode messages: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var parts bool
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) > 0 FROM sqlite_master WHERE type = 'table' AND name = 'session_part'`).Scan(&parts); err != nil {
		return fmt.Errorf("transcript: opencode schema probe: %w", err)
	}
	return read(tx, parts)
}

// opencodeOpenItem is a tool item of an OpenCode session's current turn
// that is pending or running.
type opencodeOpenItem struct {
	ID    string
	Name  string
	Input json.RawMessage
}

// opencodeOpenItems returns the pending and running tool items of a
// session's current turn, oldest first: the items of the assistant rows
// after the last user row, written into the row (OpenCode 2.3) or as its
// session_part rows (OpenCode 2.4).
func opencodeOpenItems(ctx context.Context, tx *sql.Tx, sessionID string, parts bool) ([]opencodeOpenItem, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, type, data FROM session_message
		WHERE session_id = ? ORDER BY seq DESC LIMIT ?`, sessionID, maxPendingRows)
	if err != nil {
		return nil, fmt.Errorf("transcript: query opencode messages: %w", err)
	}
	type row struct{ id, typ, data string }
	var turn []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.typ, &r.data); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("transcript: scan opencode row: %w", err)
		}
		if r.typ == "user" {
			break
		}
		if r.typ == "assistant" {
			turn = append(turn, r)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("transcript: read opencode rows: %w", err)
	}
	_ = rows.Close()

	var out []opencodeOpenItem
	// Oldest first, as the rows were written.
	for i := len(turn) - 1; i >= 0; i-- {
		items := opencodeRowItems(turn[i].data)
		if parts {
			more, err := opencodePartItems(ctx, tx, sessionID, turn[i].id)
			if err != nil {
				return nil, err
			}
			if len(items) == 0 {
				items = more
			}
		}
		for _, raw := range items {
			var item struct {
				Type  string `json:"type"`
				ID    string `json:"id"`
				Name  string `json:"name"`
				State struct {
					Status string          `json:"status"`
					Input  json.RawMessage `json:"input"`
				} `json:"state"`
			}
			if json.Unmarshal(raw, &item) != nil || item.Type != "tool" {
				continue
			}
			if item.State.Status != "pending" && item.State.Status != "running" {
				continue
			}
			out = append(out, opencodeOpenItem{ID: item.ID, Name: item.Name, Input: item.State.Input})
		}
	}
	return out, nil
}

// opencodeRowItems returns the content items written into a row's data.
func opencodeRowItems(data string) []json.RawMessage {
	var row struct {
		Content []json.RawMessage `json:"content"`
	}
	if json.Unmarshal([]byte(data), &row) != nil {
		return nil
	}
	return row.Content
}

// opencodePartItems returns a message's session_part items in order.
func opencodePartItems(ctx context.Context, tx *sql.Tx, sessionID, messageID string) ([]json.RawMessage, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT data FROM session_part WHERE session_id = ? AND message_id = ?
		ORDER BY ordinal`, sessionID, messageID)
	if err != nil {
		return nil, fmt.Errorf("transcript: query opencode parts: %w", err)
	}
	defer rows.Close()
	var out []json.RawMessage
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, fmt.Errorf("transcript: scan opencode part: %w", err)
		}
		out = append(out, json.RawMessage(data))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("transcript: read opencode parts: %w", err)
	}
	return out, nil
}
