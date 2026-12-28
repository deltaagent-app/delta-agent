package transcript

import (
	"errors"
	"strings"
	"testing"
)

func TestClaudeTurnStream(t *testing.T) {
	const init = `{"type":"system","subtype":"ui_invalidate","event":"status"}
{"type":"system","subtype":"init","model":"test","tools":[],"mcp_servers":[]}
`
	const delta = `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"private"}}}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}}
`
	const result = `{"type":"result","subtype":"success","result":"hello","stop_reason":"end_turn","usage":{"input_tokens":8,"cache_read_input_tokens":4,"cache_creation_input_tokens":3,"output_tokens":5,"output_tokens_details":{"thinking_tokens":2}},"total_cost_usd":0.2}`
	var drafts []string
	reply, u, err := ReadClaudeTurn(strings.NewReader(init+delta+result), nil, 100, ClaudeTools{}, nil, func(s string) { drafts = append(drafts, s) })
	if err != nil || len(drafts) != 1 || drafts[0] != "hello" || reply != "hello" || u == nil || u.Model != "test" || u.Input != 8 || u.CacheRead != 4 || u.CacheWrite != 3 || u.Output != 5 || u.Reasoning != 2 || u.CostUSD != 0.2 {
		t.Fatal(reply, u, err, drafts)
	}
	for _, stream := range []string{
		init + delta, delta + result, init + "invalid", strings.Replace(init, "[]", `["Read"]`, 1) + result,
		strings.Replace(init, `"mcp_servers":[]`, `"mcp_servers":[{}]`, 1) + result,
		init + `{"type":"stream_event","event":{"content_block":{"type":"tool_use"}}}` + "\n" + result,
		init + strings.Replace(result, "end_turn", "max_tokens", 1),
		init + strings.Replace(result, `"result":"hello"`, `"is_error":true,"result":"error"`, 1),
	} {
		if text, _, err := ReadClaudeTurn(strings.NewReader(stream), nil, 100, ClaudeTools{}, nil, func(string) {}); err == nil || text != "" {
			t.Errorf("accepted %s", stream)
		}
	}
	// Only a stream that ends before init says that no session began.
	start, _, _ := strings.Cut(init, "\n")
	for stream, want := range map[string]error{
		"": ErrClaudeNoInit, start + "\n": ErrClaudeNoInit,
		init: ErrClaudeStream, "not JSON": ErrClaudeStream, delta: ErrClaudeStream, result: ErrClaudeStream,
	} {
		if _, _, err := ReadClaudeTurn(strings.NewReader(stream), nil, 100, ClaudeTools{}, nil, func(string) {}); !errors.Is(err, want) {
			t.Errorf("got %v, want %v for %q", err, want, stream)
		}
	}
}

// A step with tools has exactly its own: one more, one less, another server,
// a skill or a plugin from outside ends the turn, and so does the use of a
// tool it was not given. Text before a tool call is not part of the reply.
func TestClaudeTurnTools(t *testing.T) {
	tools := ClaudeTools{Server: "delta-agent", Tools: []string{"get_issue", "create_issue"}}
	const init = `{"type":"system","subtype":"init","model":"test","tools":["mcp__delta-agent__create_issue","mcp__delta-agent__get_issue"],"mcp_servers":[{"name":"delta-agent","status":"connected"}],"skills":[],"slash_commands":[],"plugins":[{"name":"x","path":"builtin"}]}
`
	const start = `{"type":"stream_event","event":{"type":"message_start"}}
`
	text := func(s string) string {
		return `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"` + s + `"}}}` + "\n"
	}
	use := func(name string) string {
		return `{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"tool_use","name":"` + name + `"}}}` + "\n"
	}
	called := func(name string) string {
		return `{"type":"assistant","message":{"model":"test","content":[{"type":"tool_use","name":"` + name + `"}]}}` + "\n" +
			`{"type":"user","message":{"content":[{"type":"tool_result","content":"x"}]}}` + "\n"
	}
	const result = `{"type":"result","subtype":"success","result":"done","stop_reason":"end_turn"}`
	const get = "mcp__delta-agent__get_issue"

	var drafts []string
	stream := init + start + text("let me look") + use(get) + called(get) + start + text("done") + result
	reply, _, err := ReadClaudeTurn(strings.NewReader(stream), nil, 100, tools, nil, func(s string) { drafts = append(drafts, s) })
	if err != nil || reply != "done" || len(drafts) != 2 || drafts[1] != "done" {
		t.Fatalf("reply %q, err %v, drafts %q", reply, err, drafts)
	}

	for name, bad := range map[string]string{
		"an extra tool":     strings.Replace(init, `"tools":[`, `"tools":["Bash",`, 1),
		"a missing tool":    strings.Replace(init, `"mcp__delta-agent__create_issue",`, "", 1),
		"no tools":          strings.Replace(init, `"mcp__delta-agent__create_issue","mcp__delta-agent__get_issue"`, "", 1),
		"another server":    strings.Replace(init, `"mcp_servers":[`, `"mcp_servers":[{"name":"mail","status":"connected"},`, 1),
		"a failed server":   strings.Replace(init, "connected", "failed", 1),
		"a skill":           strings.Replace(init, `"skills":[`, `"skills":["deploy"`, 1),
		"a command":         strings.Replace(init, `"slash_commands":[`, `"slash_commands":["deploy"`, 1),
		"an outside plugin": strings.Replace(init, "builtin", "/home/x/plugin", 1),
	} {
		if bad == init {
			t.Fatalf("%s: the stream is unchanged", name)
		}
		if _, _, err := ReadClaudeTurn(strings.NewReader(bad+result), nil, 100, tools, nil, func(string) {}); !errors.Is(err, ErrClaudeSurface) || !errors.Is(err, ErrClaudeStream) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := ReadClaudeTurn(strings.NewReader(init+result), nil, 100, ClaudeTools{}, nil, func(string) {}); !errors.Is(err, ErrClaudeSurface) {
		t.Errorf("a step without tools took them: %v", err)
	}
	for _, bad := range []string{use("Bash"), called("Bash"), called("mcp__mail__send"),
		`{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"server_tool_use","name":"` + get + `"}}}` + "\n"} {
		if _, _, err := ReadClaudeTurn(strings.NewReader(init+bad+result), nil, 100, tools, nil, func(string) {}); !errors.Is(err, ErrClaudeStream) {
			t.Errorf("accepted %s: %v", bad, err)
		}
	}
}
