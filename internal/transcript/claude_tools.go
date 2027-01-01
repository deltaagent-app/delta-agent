package transcript

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/homefs"
)

// Claude Code's MCP approval ("Tool use") names the server and a title made
// from the tool's name, never the name, and Claude writes the call's
// tool_use to its log only once the approval is answered, so the log cannot
// name the tool a dialog asks about either. Delta Agent installs a
// PreToolUse hook in each Claude run that may ask (the orchestrator's
// claude_tool_hook.go). Verified against Claude Code 2.1.346:
//
//   - Claude runs a PreToolUse hook for an MCP call and waits for it to end
//     before it checks the call's permission, so the hook's record is
//     written before the approval is drawn. (A PermissionRequest hook runs
//     alongside the dialog instead, and is told no tool_use_id.)
//   - The hook's input names the session, the call's tool_use_id, its
//     tool_name "mcp__<server>__<tool>" (both made safe: every character but
//     a letter, digit, "_" or "-" a "_") and the server as configured
//     (mcp_server.name), the name the dialog shows. A subagent's call also
//     names the subagent (agent_id).
//   - A call's tool_result is written to the log that holds the call: the
//     session's, or its subagent's <session>/subagents/agent-<id>.jsonl.
//
// The hook copies its input to a file of its own in the run's folder,
// written under another name and renamed to "<name>.json" once complete.
// ClaudePendingTools reads each record as a call that may be waiting for an
// approval until its tool_result is in one of those logs. Like the logs, the
// records are evidence the screen is checked against: a record that cannot
// be read is Unknown, and while one is open no approval is named.

// ErrNoToolRecords reports a Claude run whose MCP calls are not recorded:
// it has no record folder, or the folder holds no record at all, so its
// hook is not installed or does not run.
var ErrNoToolRecords = errors.New("transcript: no MCP calls recorded for the run")

// ClaudeToolCalls are the MCP calls recorded for a Claude run.
type ClaudeToolCalls struct {
	// Open are the calls without a tool_result yet, oldest first: an
	// approval on screen is one of them.
	Open []PendingTool
	// Done names the records of calls that ended, or of another session:
	// the caller may remove them.
	Done []string
}

const (
	// ClaudeRecordExt ends the name of a complete record.
	ClaudeRecordExt = ".json"
	// maxClaudeRecord bounds a record read: the hook's input with the call's
	// arguments, which the model wrote, is far smaller.
	maxClaudeRecord = 1 << 20
	// maxClaudeRecords bounds the records read for a run.
	maxClaudeRecords = 4096
	// maxClaudeSubagents bounds the subagent logs read for a run.
	maxClaudeSubagents = 16
)

// claudeAgentIDRE is a subagent id that can name its log.
var claudeAgentIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// claudeToolRecord is the part of a PreToolUse hook's input a record is read
// for.
type claudeToolRecord struct {
	SessionID string `json:"session_id"`
	ToolName  string `json:"tool_name"`
	ToolUseID string `json:"tool_use_id"`
	AgentID   string `json:"agent_id"`
	MCPServer *struct {
		Name string `json:"name"`
	} `json:"mcp_server"`
}

// ClaudePendingTools reads the MCP calls recorded in dir for the run whose
// log is path and whose session is sessionID, and the logs that close them.
// An error wrapping ErrNoToolRecords means no call is recorded at all.
func ClaudePendingTools(ctx context.Context, path, sessionID, dir string) (ClaudeToolCalls, error) {
	var out ClaudeToolCalls
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if strings.TrimSpace(dir) == "" {
		return out, fmt.Errorf("%w: no record folder", ErrNoToolRecords)
	}
	entries, err := homefs.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return out, fmt.Errorf("%w: %s does not exist", ErrNoToolRecords, dir)
		}
		return out, fmt.Errorf("transcript: read MCP call records: %w", err)
	}
	type record struct {
		file string
		at   time.Time
		call PendingTool
		// agent is the subagent whose log holds the call.
		agent string
	}
	var records []record
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ClaudeRecordExt) || !e.Type().IsRegular() {
			continue
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if len(records) == maxClaudeRecords {
			out.Open = []PendingTool{{ID: dir, Unknown: true}}
			return out, nil
		}
		r := record{file: e.Name()}
		if info, err := e.Info(); err == nil {
			r.at = info.ModTime()
		}
		rec, ok := readClaudeRecord(filepath.Join(dir, e.Name()))
		switch {
		case !ok || rec.ToolUseID == "" || rec.ToolName == "":
			r.call = PendingTool{ID: e.Name(), Unknown: true}
		case rec.SessionID != "" && sessionID != "" && rec.SessionID != sessionID,
			!strings.HasPrefix(rec.ToolName, claudeMCPPrefix):
			// A call of another session, whose log this run does not read,
			// or not an MCP call: no MCP approval of this run.
			out.Done = append(out.Done, e.Name())
			continue
		default:
			var server string
			if rec.MCPServer != nil {
				server = rec.MCPServer.Name
			}
			r.call = claudeToolCall(rec.ToolUseID, rec.ToolName, server)
			r.agent = rec.AgentID
		}
		records = append(records, r)
	}
	if len(records) == 0 {
		if len(out.Done) > 0 {
			return out, nil
		}
		return out, fmt.Errorf("%w: %s holds no record", ErrNoToolRecords, dir)
	}

	ended, err := claudeLogResults(path)
	if err != nil {
		return out, err
	}
	// A subagent's call ends in its own log.
	subagents := map[string]map[string]bool{}
	for _, r := range records {
		if r.agent == "" || r.call.Unknown || ended[r.call.ID] {
			continue
		}
		if _, seen := subagents[r.agent]; seen {
			continue
		}
		if !claudeAgentIDRE.MatchString(r.agent) || len(subagents) >= maxClaudeSubagents {
			subagents[r.agent] = nil
			continue
		}
		res, err := claudeLogResults(filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents", "agent-"+r.agent+".jsonl"))
		if err != nil {
			return out, err
		}
		subagents[r.agent] = res
	}

	slices.SortStableFunc(records, func(a, b record) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return strings.Compare(a.file, b.file)
	})
	for _, r := range records {
		switch {
		case r.call.Unknown:
		case ended[r.call.ID]:
			out.Done = append(out.Done, r.file)
			continue
		case r.agent != "":
			res, read := subagents[r.agent]
			if read && res == nil {
				// A subagent id that cannot name a log, or one too many.
				r.call = PendingTool{ID: r.call.ID, Unknown: true}
			} else if res[r.call.ID] {
				out.Done = append(out.Done, r.file)
				continue
			}
		}
		out.Open = append(out.Open, r.call)
	}
	return out, nil
}

// claudeMCPPrefix starts the name Claude gives an MCP tool.
const claudeMCPPrefix = "mcp__"

// claudeToolCall is the call a record names: the server as configured and
// the tool apart when the tool's name is "mcp__<server>__<tool>" for that
// server, else the name alone.
func claudeToolCall(id, name, server string) PendingTool {
	call := PendingTool{ID: id, Name: name}
	if server == "" {
		return call
	}
	tool, ok := strings.CutPrefix(name, ClaudeToolName(server, ""))
	if ok && tool != "" {
		call.Server, call.Tool = server, tool
	}
	return call
}

// ClaudeToolName is the start of the name Claude Code gives a tool of the
// MCP server server, "mcp__<server>__", followed by tool: both with every
// character but a letter, digit, "_" or "-" made a "_".
func ClaudeToolName(server, tool string) string {
	return claudeMCPPrefix + underscoredName(server) + "__" + underscoredName(tool)
}

// readClaudeRecord reads one record; ok is false when it is too large or
// not a JSON object.
func readClaudeRecord(path string) (claudeToolRecord, bool) {
	var rec claudeToolRecord
	f, err := homefs.Open(path)
	if err != nil {
		return rec, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxClaudeRecord+1))
	if err != nil || len(data) > maxClaudeRecord {
		return rec, false
	}
	if json.Unmarshal(data, &rec) != nil {
		return rec, false
	}
	return rec, true
}

// claudeLogResults returns the tool_use ids of the tool_results in the end
// of a Claude log (readLogTail); none for a log not written yet.
func claudeLogResults(path string) (map[string]bool, error) {
	data, err := readLogTail(path)
	if err != nil {
		if errors.Is(err, ErrNoTranscript) {
			return map[string]bool{}, nil
		}
		return nil, err
	}
	out := map[string]bool{}
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if !bytes.Contains(line, []byte(`"tool_result"`)) {
			continue
		}
		var rec struct {
			Type    string `json:"type"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.Type != "user" {
			continue
		}
		var blocks []struct {
			Type      string `json:"type"`
			ToolUseID string `json:"tool_use_id"`
		}
		if json.Unmarshal(rec.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == "tool_result" && b.ToolUseID != "" {
				out[b.ToolUseID] = true
			}
		}
	}
	return out, nil
}
