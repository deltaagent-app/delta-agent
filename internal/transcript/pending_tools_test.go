package transcript

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestOpenCodeScriptCalls(t *testing.T) {
	call := func(name, server, tool string) PendingTool {
		return PendingTool{Name: name, Server: server, Tool: tool}
	}
	read := []struct {
		name, js string
		want     []PendingTool
	}{
		// The scripts OpenCode 2.3.0 ran while their approvals were asked.
		{"one call", "return await tools.probe.echo({ text: \"hello from the probe\" })",
			[]PendingTool{call("probe_echo", "probe", "echo")}},
		{"a server with an underscore", "return await tools.my_probe.read_note({ text: \"n2\" })",
			[]PendingTool{call("my_probe_read_note", "my_probe", "read_note")}},
		{"two calls", "const note = await tools.my_probe.read_note({ text: \"a\" });\nconst echoed = await tools.probe.echo({ text: \"b\" });\nreturn { note, echoed };",
			[]PendingTool{call("my_probe_read_note", "my_probe", "read_note"), call("probe_echo", "probe", "echo")}},
		// As agents call a tool whose name is not an identifier.
		{"a name in brackets", "const d = await tools.context7[\"query-docs\"]({\n  libraryId: \"/vercel/next.js\",\n  query: \"cache\",\n});\nreturn d;",
			[]PendingTool{call("context7_query-docs", "context7", "query-docs")}},
		{"calls in Promise.all", "const [a, b] = await Promise.all([\n  tools.context7[\"resolve-library-id\"]({ libraryName: \"x\" }),\n  tools.context7['query-docs']({ libraryId: \"/x\" }),\n]);\nreturn { a, b };",
			[]PendingTool{call("context7_resolve-library-id", "context7", "resolve-library-id"), call("context7_query-docs", "context7", "query-docs")}},
		{"both names in brackets", "await tools[\"my_probe\"]['read_note']({})",
			[]PendingTool{call("my_probe_read_note", "my_probe", "read_note")}},
		{"spaces and line breaks", "await tools . probe\n  .echo\n  ({ text: 'x' })",
			[]PendingTool{call("probe_echo", "probe", "echo")}},
		{"a call in a loop", "for (const t of ['a', 'b']) await tools.probe.echo({ text: t })",
			[]PendingTool{call("probe_echo", "probe", "echo")}},
		// A tool of no server is named, not split.
		{"a tool of no server", "const r = await tools.google_search({query: \"pools\", thinking: false});\nreturn r?.slice(0, 2000);",
			[]PendingTool{call("google_search", "", "")}},
		// The tool's own name in the call, the permission's spelling in Name.
		{"a tool name OpenCode rewrites", "await tools.files['read.note']({})",
			[]PendingTool{call("files_read_note", "files", "read.note")}},
		{"no tool", "const r = await search({ limit: 100 });\nreturn r;", nil},
		{"other names", "const mytools = 1; const tools_x = 2; const $tools = 3; return x.tools.length", nil},
		// A call written in a string is read as one: it can only make a name
		// ambiguous, never hide a call.
		{"a call in a string", "console.log('tools.probe.echo(x)')", []PendingTool{call("probe_echo", "probe", "echo")}},
	}
	for _, c := range read {
		got, ok := opencodeScriptCalls(c.js)
		if !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: = %+v, %v; want %+v", c.name, got, ok, c.want)
		}
	}

	refused := map[string]string{
		"a computed name":                "await tools[name]({})",
		"a computed tool":                "await tools.probe[t]({})",
		"a name built at run time":       "await tools.probe['ec' + 'ho']({})",
		"a template literal":             "await tools.probe[`echo`]({})",
		"an alias":                       "const t = tools; await t.probe.echo({})",
		"an aliased server":              "const p = tools.probe; await p.echo({})",
		"destructuring":                  "const { probe } = tools; await probe.echo({})",
		"passed on":                      "await run(tools, 'probe')",
		"listed":                         "return Object.keys(tools)",
		"optional chaining":              "await tools.probe?.echo({})",
		"an optional call":               "await tools.probe.echo?.({})",
		"three names":                    "await tools.a.b.c({})",
		"a method of the tool":           "await tools.probe.echo.call(null, {})",
		"apply":                          "await tools.probe.echo.apply(null, [{}])",
		"bind":                           "const f = tools.probe.echo.bind(null); await f({})",
		"no call":                        "const f = tools.probe.echo; await f({})",
		"parenthesised":                  "await (tools.probe.echo)({})",
		"a server OpenCode never spells": "await tools['my.probe'].echo({})",
		"an empty name":                  "await tools.probe['']({})",
		"a comment in the chain":         "await tools /* c */ .probe.echo({})",
		"the word in a string":           "console.log('tools'); await tools.probe.echo({})",
		"an escaped identifier":          "await \\u0074ools.probe.echo({})",
		"the global object":              "await globalThis.tools.probe.echo({})",
		"eval":                           "await eval('tools.probe.echo')({})",
		"the Function constructor":       "await Function('return t' + 'ools')().probe.echo({})",
		"the root alone":                 "return tools",
		"shadowed":                       "const tools = {}; return 1",
	}
	for name, js := range refused {
		if got, ok := opencodeScriptCalls(js); ok {
			t.Errorf("%s: read %+v", name, got)
		}
	}
}

func pendingTools(t *testing.T, path, session string) []PendingTool {
	t.Helper()
	calls, err := PendingTools(context.Background(), AgentOpenCode, path, session)
	if err != nil {
		t.Fatalf("PendingTools: %v", err)
	}
	return calls
}

// The rows OpenCode 2.3.0 wrote while an MCP tool's approval was asked: an
// execute item running with its script, or a direct tool item running.
func TestPendingToolsOpenCode(t *testing.T) {
	home := t.TempDir()
	db := installOpenCodeV2Fixture(t, home, "/repo", time.UnixMilli(1_000_000))
	path := openCodeDBPath(home)
	add := func(id, session, typ string, seq int, data string) {
		mustExec(t, db, `INSERT INTO session_message VALUES (?, ?, ?, ?, 1, 1, ?)`, id, session, typ, seq, data)
	}
	if got := pendingTools(t, path, openCodeV2Session); got != nil {
		t.Fatalf("pending before the turn = %+v", got)
	}
	add("msg_a5", openCodeV2Session, "assistant", 20, `{"time":{"created":1},"content":[
		{"type":"tool","id":"call_done","name":"execute","state":{"status":"completed","input":{"code":"return await tools.other.thing({})"}}},
		{"type":"tool","id":"call_aaacb20e","name":"execute","executed":false,"native":{"itemId":"fc_7185"},"state":{"status":"running","input":{"code":"const note = await tools.my_probe.read_note({ text: \"a\" });\nconst echoed = await tools.probe.echo({ text: \"b\" });\nreturn { note, echoed };"},"metadata":{}},"time":{"created":1796850259220,"ran":1796850259470}},
		{"type":"tool","id":"call_e45c9bab","name":"my_probe_read_note","executed":false,"state":{"status":"running","input":{"text":"n1"},"metadata":{}}},
		{"type":"tool","id":"call_odd","name":"execute","state":{"status":"running","input":{}}}]}`)
	want := []PendingTool{
		{ID: "call_aaacb20e", Name: "my_probe_read_note", Server: "my_probe", Tool: "read_note"},
		{ID: "call_aaacb20e", Name: "probe_echo", Server: "probe", Tool: "echo"},
		{ID: "call_e45c9bab", Name: "my_probe_read_note", Direct: true, Dir: "/repo"},
		{ID: "call_odd", Unknown: true},
	}
	if got := pendingTools(t, path, openCodeV2Session); !reflect.DeepEqual(got, want) {
		t.Fatalf("pending = %+v, want %+v", got, want)
	}

	// A subagent at work asks for its own calls; one that ended does not.
	// A direct call carries the directory of the session that logged it.
	add("msg_ca1", "ses_child", "assistant", 2, `{"time":{"created":1},"content":[
		{"type":"tool","id":"call_child","name":"execute","state":{"status":"running","input":{"code":"await tools.a_b.c({})"}}}]}`)
	mustExec(t, db, `INSERT INTO session_v2 VALUES ('ses_grandchild', 'ses_child', '/repo/sub', 0, 0, 0, 0, 0, 0, NULL, 1)`)
	add("msg_gc1", "ses_grandchild", "user", 1, `{"text":"go"}`)
	add("msg_gc2", "ses_grandchild", "assistant", 2, `{"time":{"created":1},"content":[
		{"type":"tool","id":"call_grandchild","name":"execute","state":{"status":"running","input":{"code":"tools[x]()"}}},
		{"type":"tool","id":"call_gc_direct","name":"a_b_c","state":{"status":"pending","input":{}}}]}`)
	got := pendingTools(t, path, openCodeV2Session)
	if len(got) != len(want)+3 || got[len(want)] != (PendingTool{ID: "call_child", Name: "a_b_c", Server: "a_b", Tool: "c"}) ||
		got[len(want)+1] != (PendingTool{ID: "call_grandchild", Unknown: true}) ||
		got[len(want)+2] != (PendingTool{ID: "call_gc_direct", Name: "a_b_c", Direct: true, Dir: "/repo/sub"}) {
		t.Fatalf("pending with subagents = %+v", got)
	}
	add("msg_cidle", "ses_child", "idle", 3, `{"outcome":"succeeded"}`)
	add("msg_gcidle", "ses_grandchild", "idle", 3, `{"outcome":"succeeded"}`)
	if got := pendingTools(t, path, openCodeV2Session); !reflect.DeepEqual(got, want) {
		t.Fatalf("pending once the subagents ended = %+v, want %+v", got, want)
	}

	add("msg_u3", openCodeV2Session, "user", 22, `{"text":"stop that"}`)
	if got := pendingTools(t, path, openCodeV2Session); got != nil {
		t.Fatalf("pending after a new prompt = %+v", got)
	}
}

// More subagents at work than are read, or a tree deeper than is followed,
// leaves every approval unsplit.
func TestPendingToolsTooManySubagents(t *testing.T) {
	home := t.TempDir()
	db := installOpenCodeV2Fixture(t, home, "/repo", time.UnixMilli(1_000_000))
	path := openCodeDBPath(home)
	unknown := []PendingTool{{ID: openCodeV2Session, Unknown: true}}
	// The fixture's ses_child is one: with these, the root and its
	// subagents are maxPendingSessions sessions.
	for i := range maxPendingSessions - 2 {
		mustExec(t, db, `INSERT INTO session_v2 VALUES (?, ?, '/repo', 0, 0, 0, 0, 0, 0, NULL, 1)`, fmt.Sprintf("ses_sub%02d", i), openCodeV2Session)
	}
	if got := pendingTools(t, path, openCodeV2Session); got != nil {
		t.Fatalf("pending with %d sessions = %+v", maxPendingSessions, got)
	}
	mustExec(t, db, `INSERT INTO session_v2 VALUES ('ses_sub99', ?, '/repo', 0, 0, 0, 0, 0, 0, NULL, 1)`, openCodeV2Session)
	if got := pendingTools(t, path, openCodeV2Session); !reflect.DeepEqual(got, unknown) {
		t.Fatalf("pending with one subagent more = %+v", got)
	}

	home = t.TempDir()
	db = installOpenCodeV2Fixture(t, home, "/repo", time.UnixMilli(1_000_000))
	path = openCodeDBPath(home)
	parent := "ses_child"
	for i := range maxSessionDepth {
		id := fmt.Sprintf("ses_deep%d", i)
		mustExec(t, db, `INSERT INTO session_v2 VALUES (?, ?, '/repo', 0, 0, 0, 0, 0, 0, NULL, 1)`, id, parent)
		mustExec(t, db, `INSERT INTO session_message VALUES (?, ?, 'idle', 1, 1, 1, '{}')`, "msg_"+id, id)
		parent = id
	}
	if got := pendingTools(t, path, openCodeV2Session); !reflect.DeepEqual(got, unknown) {
		t.Fatalf("pending under a tree deeper than %d = %+v", maxSessionDepth, got)
	}
}

// A call named only "<server>_<tool>" is split by the MCP servers OpenCode
// has configured for it only when exactly one of them, written as OpenCode
// writes it, starts the name.
func TestSplitOpenCodeTool(t *testing.T) {
	cases := []struct {
		name         string
		servers      []string
		server, tool string
		ok           bool
	}{
		// The servers OpenCode 2.3.0 listed for the probe project.
		{"my_probe_read_note", []string{"context7", "my_probe", "my.dot", "probe", "treg"}, "my_probe", "read_note", true},
		{"probe_echo", []string{"context7", "my_probe", "my.dot", "probe", "treg"}, "probe", "echo", true},
		// OpenCode writes my.dot's tools as my_dot_<tool>.
		{"my_dot_echo", []string{"context7", "my_probe", "my.dot", "probe", "treg"}, "my_dot", "echo", true},
		{"context7_query-docs", []string{"context7"}, "context7", "query-docs", true},
		// A tool of its own server that holds a "_".
		{"my_probe_read_note", []string{"my_probe", "probe_read"}, "my_probe", "read_note", true},
		// Two configured servers start the name: either may be asking.
		{"my_probe_read_note", []string{"my", "my_probe"}, "", "", false},
		{"my_dot_echo", []string{"my.dot", "my_dot"}, "", "", false},
		{"my_probe_read_note", []string{"my_probe", "my_probe"}, "", "", false},
		// No configured server starts it, or nothing follows the server.
		{"my_probe_read_note", []string{"probe", "context7"}, "", "", false},
		{"my_probe_read_note", nil, "", "", false},
		{"my_probe_", []string{"my_probe"}, "", "", false},
		{"my_probe", []string{"my_probe"}, "", "", false},
		{"my_probeecho", []string{"my_probe"}, "", "", false},
		// A server's name is not read as a pattern.
		{"ab_echo", []string{"a.", "a*"}, "", "", false},
		// A character outside the BMP is two UTF-16 units, so two "_".
		{"s__x_echo", []string{"s\U0001F600x"}, "s__x", "echo", true},
	}
	for _, c := range cases {
		server, tool, ok := SplitOpenCodeTool(c.name, c.servers)
		if server != c.server || tool != c.tool || ok != c.ok {
			t.Errorf("SplitOpenCodeTool(%q, %q) = %q, %q, %v; want %q, %q, %v",
				c.name, c.servers, server, tool, ok, c.server, c.tool, c.ok)
		}
	}
}

func TestPendingToolsWithoutALog(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ kind, path, session string }{
		{AgentOpenCode, "", "ses_x"},
		{AgentOpenCode, filepath.Join(t.TempDir(), "opencode.db"), "ses_x"},
	} {
		if _, err := PendingTools(ctx, c.kind, c.path, c.session); !isNoTranscript(err) {
			t.Errorf("%s %q: err = %v, want ErrNoTranscript", c.kind, c.path, err)
		}
	}
	if _, err := PendingTools(ctx, AgentClaude, "/x.jsonl", ""); err == nil {
		t.Error("PendingTools read a Claude log")
	}
}
