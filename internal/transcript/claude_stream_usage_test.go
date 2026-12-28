package transcript

import (
	"math"
	"strings"
	"testing"
)

// A reply that is cut off was billed for the calls it made: their usage is
// added up and priced. One that finishes has Claude Code's own cost.
func TestClaudeStreamCutShortHasACost(t *testing.T) {
	const name = "claude-sonnet-4-6"
	price, ok := claudePrice(nil, "", name)
	if !ok {
		t.Fatalf("%s has no list price", name)
	}
	event := func(e string) string { return `{"type":"stream_event","event":` + e + "}\n" }
	start := func(id string) string {
		return event(`{"type":"message_start","message":{"id":"` + id + `","model":"` + name + `","usage":{"input_tokens":1000,"cache_read_input_tokens":2000,"output_tokens":1}}}`)
	}
	const tool = "mcp__delta-agent__get_issue"
	stream := `{"type":"system","subtype":"init","model":"` + name + `","tools":["` + tool + `"],"mcp_servers":[{"name":"delta-agent","status":"connected"}]}` + "\n" +
		start("one") +
		event(`{"type":"content_block_start","content_block":{"type":"tool_use","name":"`+tool+`"}}`) +
		`{"type":"assistant","message":{"id":"one","model":"` + name + `","content":[],"usage":{"input_tokens":1000,"cache_read_input_tokens":2000,"output_tokens":1}}}` + "\n" +
		event(`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":50}}`) +
		start("two") +
		event(`{"type":"content_block_delta","delta":{"type":"text_delta","text":"`+strings.Repeat("word", 300)+`"}}`)
	tools := ClaudeTools{Server: "delta-agent", Tools: []string{"get_issue"}}
	read := func(stream string) (float64, int64, int64) {
		t.Helper()
		_, u, _ := ReadClaudeTurn(strings.NewReader(stream), nil, 1<<20, tools, nil, func(string) {})
		if u == nil || u.Model != name {
			t.Fatalf("usage %+v", u)
		}
		return u.CostUSD, u.Input, u.Output
	}
	want := claudeCallCost(price, claudeTokens{input: 1000, cacheRead: 2000, output: 50}, 0) +
		claudeCallCost(price, claudeTokens{input: 1000, cacheRead: 2000, output: 300}, 0)
	if cost, in, out := read(stream); math.Abs(cost-want) > 1e-9 || in != 2000 || out != 51 {
		t.Errorf("cut short: $%v, %d in, %d out; want $%v, 2000, 51", cost, in, out, want)
	}
	done := `{"type":"result","subtype":"success","result":"word","stop_reason":"end_turn","usage":{"input_tokens":7,"output_tokens":8},"total_cost_usd":0.5}`
	if cost, in, out := read(stream + done); cost != 0.5 || in != 7 || out != 8 {
		t.Errorf("finished: $%v, %d in, %d out", cost, in, out)
	}

	search := `{"type":"system","subtype":"init","model":"` + name + `","tools":["WebSearch"],"mcp_servers":[]}` + "\n" + start("one")
	found, err := ReadClaudeSearch(strings.NewReader(search), nil, 2, func(string) {})
	if err == nil || found.Usage == nil || found.Usage.CostUSD <= 0 {
		t.Errorf("a search cut short: %+v, %v", found.Usage, err)
	}
}
