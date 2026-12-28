package transcript

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// OpenCode names an MCP tool in its approval "<server>_<tool>", both names
// with every character but letters, digits, "_" and "-" made a "_", so the
// screen cannot tell where the server ends when either name holds a "_".
// PendingTools reads the calls that may wait for such an approval
// from the agent's own log, which names them apart. Verified against OpenCode
// 2.3.0:
//
//   - In Code Mode, an MCP server's default, the agent calls a tool from an
//     execute script, `await tools.<server>.<tool>({…})`, <server> being the
//     server's name as the approval spells it. While the approval is asked
//     the execute item is "running" with the script as its input; the calls
//     it made (metadata.toolCalls) are written only once it ends. So the
//     script is read, strictly (opencodeScriptCalls).
//   - A server configured with "codemode": false exposes its tools directly:
//     the item is named "<server>_<tool>" as the approval is, and the log
//     cannot split it either. Such a call is Direct and carries its
//     session's directory (Dir), and SplitOpenCodeTool splits it by the MCP
//     servers OpenCode has configured there, which the orchestrator asks
//     the run's own OpenCode server for.
//   - A subagent's calls are logged in its own session, under the run's, so
//     every session of that tree still at work is read.
//
// As with commands, the log is evidence the screen is checked against: a
// script whose calls the log does not name is Unknown, and while one is open
// no approval is split.

// PendingTool is a tool call of the agent's current turn whose approval may
// be on screen.
type PendingTool struct {
	// ID identifies the call's tool item in the agent's log.
	ID string
	// Name is the call as the agent's approval names it: OpenCode's
	// "<server>_<tool>", or a tool's own name when it has no server.
	Name string
	// Server and Tool are the MCP server, as the agent spells it, and the
	// tool the call names apart; both "" when the log names the call only
	// as Name.
	Server, Tool string
	// Unknown marks a script whose calls the log does not name: an approval
	// on screen may be any call it makes.
	Unknown bool
	// Direct marks a call logged as a tool item of its own, named as the
	// approval names it, not a call of a script: it asks once. Dir is the
	// directory of the session that logged it, the location whose
	// configured MCP servers may split its name (SplitOpenCodeTool).
	Direct bool
	Dir    string
}

const (
	// maxPendingSessions bounds the sessions of a run's tree PendingTools
	// reads: the run's own and its subagents' still at work.
	maxPendingSessions = 16
	// maxSessionDepth bounds how deep subagents are followed.
	maxSessionDepth = 8
)

// PendingTools returns the tool calls of the current turn of a run's native
// log that may still wait for an approval, oldest first. Only OpenCode's
// approvals need it: path is its database and sessionID the run's session.
// An error wrapping ErrNoTranscript means there is no log to read (yet).
func PendingTools(ctx context.Context, kind, path, sessionID string) ([]PendingTool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: no transcript recorded for the run", ErrNoTranscript)
	}
	if kind != AgentOpenCode {
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedAgent, kind)
	}
	var out []PendingTool
	err := readOpenCodeSession(ctx, path, sessionID, func(tx *sql.Tx, parts bool) error {
		sessions, err := opencodeWorkingSessions(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		if sessions == nil {
			// More subagents at work than are read: any of them may ask.
			out = []PendingTool{{ID: sessionID, Unknown: true}}
			return nil
		}
		for _, s := range sessions {
			items, err := opencodeOpenItems(ctx, tx, s.id, parts)
			if err != nil {
				return err
			}
			for _, item := range items {
				out = append(out, opencodePendingTools(item, s.dir)...)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// opencodeSession is a session of a run's tree and its directory.
type opencodeSession struct {
	id, dir string
}

// opencodeWorkingSessions returns sessionID and every session under it, at
// any depth, whose last row is not "idle" (a subagent that ended writes
// one), or nil when there are more than maxPendingSessions or the tree is
// deeper than maxSessionDepth.
func opencodeWorkingSessions(ctx context.Context, tx *sql.Tx, sessionID string) ([]opencodeSession, error) {
	rows, err := tx.QueryContext(ctx, `
		WITH RECURSIVE tree(id, depth) AS (
			SELECT ?, 0
			UNION ALL
			SELECT s.id, tree.depth + 1 FROM session_v2 s JOIN tree ON s.parent_id = tree.id
			WHERE tree.depth < ?
		)
		SELECT tree.id, tree.depth, COALESCE(v.directory, '') FROM tree
		LEFT JOIN session_v2 v ON v.id = tree.id
		WHERE tree.depth = 0 OR tree.depth = ? OR COALESCE((
			SELECT m.type FROM session_message m WHERE m.session_id = tree.id
			ORDER BY m.seq DESC LIMIT 1), '') <> 'idle'
		ORDER BY tree.depth
		LIMIT ?`, sessionID, maxSessionDepth, maxSessionDepth, maxPendingSessions+1)
	if err != nil {
		return nil, fmt.Errorf("transcript: query opencode subagents: %w", err)
	}
	defer rows.Close()
	var out []opencodeSession
	for rows.Next() {
		var s opencodeSession
		var depth int
		if err := rows.Scan(&s.id, &depth, &s.dir); err != nil {
			return nil, fmt.Errorf("transcript: scan opencode session: %w", err)
		}
		if depth >= maxSessionDepth {
			return nil, nil
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("transcript: read opencode sessions: %w", err)
	}
	if len(out) > maxPendingSessions {
		return nil, nil
	}
	return out, nil
}

// opencodePendingTools reads the calls an open tool item of a session in dir
// may ask about: the tools an execute script calls, or the item itself.
func opencodePendingTools(item opencodeOpenItem, dir string) []PendingTool {
	if item.Name != "execute" {
		return []PendingTool{{ID: item.ID, Name: item.Name, Direct: true, Dir: dir}}
	}
	var in struct {
		Code *string `json:"code"`
	}
	if json.Unmarshal(item.Input, &in) != nil || in.Code == nil {
		return []PendingTool{{ID: item.ID, Unknown: true}}
	}
	calls, ok := opencodeScriptCalls(*in.Code)
	if !ok {
		return []PendingTool{{ID: item.ID, Unknown: true}}
	}
	out := make([]PendingTool, 0, len(calls))
	for _, c := range calls {
		c.ID = item.ID
		out = append(out, c)
	}
	return out
}

// opencodeScriptGlobal matches the names through which a script could reach
// the global object or run code built at run time, and so call a tool
// without naming the tools root. OpenCode 2.3.0's Code Mode has none of
// them (globalThis, this and eval are undefined, and the Function
// constructor is refused however it is reached); a script naming one is
// refused in case a later version adds it.
var opencodeScriptGlobal = regexp.MustCompile(`(^|[^A-Za-z0-9_$])(globalThis|eval|Function)([^A-Za-z0-9_$]|$)`)

// opencodeScriptCalls reads the tool calls of an OpenCode Code Mode script.
// ok only when every use of the tools root calls one tool there and then:
// tools.<tool>(…) or tools.<server>.<tool>(…), each name an identifier or a
// plain string literal in brackets (tools.context7["query-docs"](…)). The
// root aliased, destructured or passed on, a name computed at run time
// (tools[name]), optional chaining, a method of a tool (.call), a third
// name, an escape in an identifier or a way to the global object all leave
// the script unread: it may call a tool its text does not name.
//
// The text is scanned whole, strings and comments too: a "tools" inside a
// string either adds a call that is not made, which can only make a name
// ambiguous, or leaves the script unread. It never hides a call.
func opencodeScriptCalls(js string) ([]PendingTool, bool) {
	if strings.Contains(js, `\u`) || opencodeScriptGlobal.MatchString(js) {
		return nil, false
	}
	const root = "tools"
	var calls []PendingTool
	for i := 0; ; {
		j := strings.Index(js[i:], root)
		if j < 0 {
			return calls, true
		}
		at := i + j
		i = at + len(root)
		// A name that only ends or starts with "tools", or a property of
		// another object.
		if at > 0 && (jsNameByte(js[at-1]) || js[at-1] == '.') || i < len(js) && jsNameByte(js[i]) {
			continue
		}
		call, rest, ok := parseToolsCall(js[i:])
		if !ok {
			return nil, false
		}
		calls = append(calls, call)
		i = len(js) - len(rest)
	}
}

// parseToolsCall reads what follows the tools root: one or two names, then
// the call's "(". It returns the call and the text after the "(".
func parseToolsCall(s string) (PendingTool, string, bool) {
	var names []string
	for {
		s = trimJSSpace(s)
		switch {
		case strings.HasPrefix(s, "."):
			s = trimJSSpace(s[1:])
			n := jsIdentLen(s)
			if n == 0 {
				return PendingTool{}, "", false
			}
			names, s = append(names, s[:n]), s[n:]
		case strings.HasPrefix(s, "["):
			s = trimJSSpace(s[1:])
			if s == "" || s[0] != '"' && s[0] != '\'' {
				return PendingTool{}, "", false
			}
			name, rest, ok := jsPlainString(s)
			rest = trimJSSpace(rest)
			if !ok || name == "" || !strings.HasPrefix(rest, "]") {
				return PendingTool{}, "", false
			}
			names, s = append(names, name), rest[1:]
		case strings.HasPrefix(s, "("):
			switch len(names) {
			case 1:
				return PendingTool{Name: underscoredName(names[0])}, s[1:], true
			case 2:
				server, tool := names[0], names[1]
				// The server as OpenCode spells it, and the tool itself,
				// not one of its function's methods.
				if !opencodeNameRE.MatchString(server) || tool == "call" || tool == "apply" || tool == "bind" {
					return PendingTool{}, "", false
				}
				return PendingTool{Name: server + "_" + underscoredName(tool), Server: server, Tool: tool}, s[1:], true
			}
			return PendingTool{}, "", false
		default:
			return PendingTool{}, "", false
		}
	}
}

// SplitOpenCodeTool splits name, OpenCode's "<server>_<tool>" for a call
// named only so, by servers, the MCP servers OpenCode has configured for the
// call's session, named as its server API lists them. OpenCode writes a
// server's name into the joined name as it writes a tool's
// (underscoredName: "my.dot" becomes "my_dot"), so the split holds only
// when exactly one configured server, so written and followed by "_", starts
// name with a tool after it. When two do (my and my_probe for
// my_probe_read_note, or my.dot and my_dot for my_dot_echo), either may be
// the one asking, and name stays whole. The server is returned as OpenCode
// writes it, as a Code Mode script names it, and the tool as name holds it.
func SplitOpenCodeTool(name string, servers []string) (server, tool string, ok bool) {
	fits := 0
	for _, s := range servers {
		prefix := underscoredName(s) + "_"
		if len(name) > len(prefix) && strings.HasPrefix(name, prefix) {
			server, tool = prefix[:len(prefix)-1], name[len(prefix):]
			fits++
		}
	}
	if fits != 1 {
		return "", "", false
	}
	return server, tool, true
}

// opencodeNameRE is a name as OpenCode writes it into a tool's permission
// name.
var opencodeNameRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// underscoredName is a name as OpenCode writes a tool's into its permission
// name, and Claude Code an MCP server's or tool's into the tool's name:
// every character but a letter, digit, "_" or "-" made a "_", per UTF-16
// code unit as JavaScript's replace does.
func underscoredName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '_' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9':
			b.WriteRune(r)
		case r > 0xFFFF:
			b.WriteString("__")
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// jsNameByte reports whether c continues an ASCII identifier. Any other
// byte, a multi-byte character's included, ends one: a "tools" next to it
// is read as the root, which can only refuse more.
func jsNameByte(c byte) bool {
	return c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// jsIdentLen is the length of the ASCII identifier s starts with, 0 for none.
func jsIdentLen(s string) int {
	if s == "" || s[0] >= '0' && s[0] <= '9' {
		return 0
	}
	n := 0
	for n < len(s) && jsNameByte(s[n]) {
		n++
	}
	return n
}

// trimJSSpace drops the ASCII whitespace s starts with. Any other space, or
// a comment, is left to refuse the script.
func trimJSSpace(s string) string {
	return strings.TrimLeft(s, " \t\r\n")
}
