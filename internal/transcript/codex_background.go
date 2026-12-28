package transcript

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Codex runs shell commands as unified-exec processes. A call that returns
// before its process exits reports the process's session id instead of an
// exit code ("Process running with session ID N" from a direct exec_command
// call, or {"session_id": N} without "exit_code" from a nested call inside a
// code-mode exec script). The process keeps running across turns until it
// exits; Codex then logs an item_completed CommandExecution event whose
// process_id is that session id.
//
// The command is taken from the call that started the process. A code-mode
// script can start several: results are matched to its exec_command and
// write_stdin calls in source order when the counts agree, and a script with a
// single exec_command call names every process it started.
type codexBackground struct {
	backgroundTracker
	calls map[string]codexBackgroundCall
}

type codexBackgroundCall struct {
	steps []codexExecStep
	// stdinSession is the session a direct write_stdin call addressed.
	stdinSession string
}

// codexExecStep is one exec_command (cmd set) or write_stdin (stdin) call.
type codexExecStep struct {
	cmd   string
	stdin bool
}

// codexExecResult is one exec_command/write_stdin result in an output.
type codexExecResult struct {
	running string // session id of a process still running
	exited  bool
}

var (
	codexRunningPattern = regexp.MustCompile(`Process running with session ID (\d+)`)
	codexExitedPattern  = regexp.MustCompile(`Process exited with code -?\d+`)
	codexJSCallPattern  = regexp.MustCompile(`\b(exec_command|write_stdin)\s*\(`)
	codexJSCmdPattern   = regexp.MustCompile(`(?:\bcmd|"cmd"|'cmd')\s*:\s*`)

	codexBackgroundMarkers = [][]byte{
		[]byte("exec_command"),
		[]byte("write_stdin"),
		[]byte("session_id"),
		[]byte("Process running"),
		[]byte("Process exited"),
		[]byte("CommandExecution"),
		[]byte(`"exec"`),
	}
)

// observe feeds one rollout record to the tracker.
func (b *codexBackground) observe(line []byte, fallback time.Time) {
	relevant := false
	for _, marker := range codexBackgroundMarkers {
		if bytes.Contains(line, marker) {
			relevant = true
			break
		}
	}
	if !relevant {
		return
	}
	var rec codexRecord
	if err := json.Unmarshal(line, &rec); err != nil {
		return
	}
	at := fallback
	if rec.Timestamp != "" {
		if ts, err := time.Parse(time.RFC3339Nano, rec.Timestamp); err == nil {
			at = ts
		}
	}
	switch rec.Type {
	case "event_msg":
		var ev struct {
			Type string `json:"type"`
			Item struct {
				Type      string          `json:"type"`
				ProcessID json.RawMessage `json:"process_id"`
			} `json:"item"`
		}
		if json.Unmarshal(rec.Payload, &ev) == nil && ev.Type == "item_completed" && ev.Item.Type == "CommandExecution" {
			b.end(codexID(ev.Item.ProcessID))
		}
	case "response_item":
		var p codexPayload
		if err := json.Unmarshal(rec.Payload, &p); err != nil {
			return
		}
		switch p.Type {
		case "function_call":
			b.observeFunctionCall(p)
		case "custom_tool_call":
			if p.Name == "exec" && p.CallID != "" {
				b.remember(p.CallID, codexBackgroundCall{steps: codexJSSteps(codexInputText(p.Input))})
			}
		case "function_call_output", "custom_tool_call_output":
			b.observeOutput(p, at)
		}
	}
}

func (b *codexBackground) remember(callID string, call codexBackgroundCall) {
	if b.calls == nil || len(b.calls) >= maxTrackedCalls {
		b.calls = make(map[string]codexBackgroundCall)
	}
	b.calls[callID] = call
}

func (b *codexBackground) observeFunctionCall(p codexPayload) {
	if p.CallID == "" {
		return
	}
	args, _ := decodeJSONValue(p.Arguments).(map[string]any)
	switch p.Name {
	case "exec_command":
		b.remember(p.CallID, codexBackgroundCall{steps: []codexExecStep{{cmd: codexCommand(args["cmd"])}}})
	case "write_stdin":
		b.remember(p.CallID, codexBackgroundCall{
			steps:        []codexExecStep{{stdin: true}},
			stdinSession: codexAnyID(args["session_id"]),
		})
	}
}

func (b *codexBackground) observeOutput(p codexPayload, at time.Time) {
	call, known := b.calls[p.CallID]
	if known {
		delete(b.calls, p.CallID)
	}
	results := codexExecResults(p.Output)
	if len(results) == 0 {
		return
	}
	if call.stdinSession != "" {
		for _, r := range results {
			if r.exited {
				b.end(call.stdinSession)
			}
		}
	}

	var execs []codexExecStep
	for _, step := range call.steps {
		if !step.stdin {
			execs = append(execs, step)
		}
	}
	zip := len(call.steps) == len(results)
	for i, r := range results {
		if r.running == "" || b.known(r.running) {
			continue
		}
		cmd := ""
		switch {
		case zip:
			if call.steps[i].stdin {
				// A poll of a process this source never saw start.
				break
			}
			cmd = call.steps[i].cmd
		case len(execs) == 1:
			cmd = execs[0].cmd
		}
		b.start(model.BackgroundJob{
			ID: r.running, Kind: model.BackgroundShell, Command: cmd, StartedAt: at,
		}, time.Time{})
	}
}

func (b *codexBackground) resetAll() {
	b.reset()
	b.calls = nil
}

// codexExecResults lists the exec results an output carries, in order. Each
// output part is either the direct tool's text or a value a code-mode script
// printed, often JSON.
func codexExecResults(raw json.RawMessage) []codexExecResult {
	var out []codexExecResult
	for _, part := range codexOutputParts(raw) {
		if m := codexRunningPattern.FindStringSubmatch(part); m != nil {
			out = append(out, codexExecResult{running: m[1]})
			continue
		}
		if codexExitedPattern.MatchString(part) {
			out = append(out, codexExecResult{exited: true})
			continue
		}
		trimmed := strings.TrimSpace(part)
		if trimmed == "" || (trimmed[0] != '{' && trimmed[0] != '[') {
			continue
		}
		var v any
		if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
			continue
		}
		out = codexWalkResults(v, out)
	}
	return out
}

// codexWalkResults collects exec result objects from a decoded JSON value.
func codexWalkResults(v any, out []codexExecResult) []codexExecResult {
	switch t := v.(type) {
	case []any:
		for _, item := range t {
			out = codexWalkResults(item, out)
		}
	case map[string]any:
		_, hasExit := t["exit_code"]
		sid, hasSession := t["session_id"]
		_, hasChunk := t["chunk_id"]
		_, hasWall := t["wall_time_seconds"]
		if (hasExit || hasSession) && (hasChunk || hasWall) {
			if hasExit {
				return append(out, codexExecResult{exited: true})
			}
			if id := codexAnyID(sid); id != "" {
				return append(out, codexExecResult{running: id})
			}
			return out
		}
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = codexWalkResults(t[k], out)
		}
	}
	return out
}

// codexOutputParts returns the text parts of a tool output.
func codexOutputParts(raw json.RawMessage) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '"' {
		if s := jsonString(trimmed); s != "" {
			return []string{s}
		}
		return nil
	}
	var parts []codexContent
	if err := json.Unmarshal(trimmed, &parts); err != nil {
		return nil
	}
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part.Text != "" {
			out = append(out, part.Text)
		}
	}
	return out
}

// codexInputText returns a custom tool call's input as text.
func codexInputText(raw json.RawMessage) string {
	if s := jsonString(raw); s != "" {
		return s
	}
	return string(bytes.TrimSpace(raw))
}

// codexJSSteps lists the exec_command and write_stdin calls in a code-mode
// script in source order, with the literal cmd of each exec_command call. A
// cmd built at run time (a variable, a call) is left empty; a template
// literal keeps its ${…} placeholders.
func codexJSSteps(js string) []codexExecStep {
	locs := codexJSCallPattern.FindAllStringSubmatchIndex(js, -1)
	steps := make([]codexExecStep, 0, len(locs))
	for i, loc := range locs {
		name := js[loc[2]:loc[3]]
		if name == "write_stdin" {
			steps = append(steps, codexExecStep{stdin: true})
			continue
		}
		end := len(js)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		steps = append(steps, codexExecStep{cmd: codexJSCmd(js[loc[1]:end])})
	}
	return steps
}

// codexJSCmd reads the cmd of one exec_command call from the text after its
// opening parenthesis: a string argument or a cmd property.
func codexJSCmd(args string) string {
	rest := strings.TrimLeft(args, " \t\r\n")
	if rest != "" && strings.ContainsRune("'\"`", rune(rest[0])) {
		lit, ok := jsStringLiteral(rest)
		if !ok {
			return ""
		}
		// The string form may itself be the JSON arguments object.
		var obj map[string]any
		if json.Unmarshal([]byte(lit), &obj) == nil {
			return codexCommand(obj["cmd"])
		}
		return strings.TrimSpace(lit)
	}
	loc := codexJSCmdPattern.FindStringIndex(rest)
	if loc == nil {
		return ""
	}
	lit, ok := jsStringLiteral(rest[loc[1]:])
	if !ok {
		return ""
	}
	return strings.TrimSpace(lit)
}

// jsStringLiteral decodes the JavaScript string literal s starts with. Common
// escapes are decoded; a template literal's ${…} placeholders are kept as
// written.
func jsStringLiteral(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	quote := s[0]
	if quote != '\'' && quote != '"' && quote != '`' {
		return "", false
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch {
		case c == quote:
			return b.String(), true
		case c == '\\' && i+1 < len(s):
			i++
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			default:
				b.WriteByte(s[i])
			}
		case c == '\n' && quote != '`':
			return "", false
		default:
			b.WriteByte(c)
		}
	}
	return "", false
}

// codexCommand renders a cmd argument, a string or an argv list.
func codexCommand(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case []any:
		parts := make([]string, 0, len(t))
		for _, p := range t {
			if s, ok := p.(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.TrimSpace(strings.Join(parts, " "))
	}
	return ""
}

// codexAnyID renders a session or process id that may be a JSON number or a
// string.
func codexAnyID(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatInt(int64(t), 10)
	case json.Number:
		return t.String()
	}
	return ""
}

// codexID renders a raw JSON id (number or string).
func codexID(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return ""
	}
	return codexAnyID(v)
}
