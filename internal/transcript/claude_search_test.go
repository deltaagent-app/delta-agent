package transcript

import (
	"slices"
	"strings"
	"testing"
)

func TestClaudeSearchStream(t *testing.T) {
	const init = `{"type":"system","subtype":"ui_invalidate","event":"status"}
{"type":"system","subtype":"init","model":"test","tools":["WebSearch"],"mcp_servers":[]}
`
	const call = `{"type":"assistant","message":{"id":"m1","model":"test","content":[{"type":"tool_use","id":"t1","name":"WebSearch","input":{"query":"harbour opening hours"}}],"usage":{"input_tokens":2,"output_tokens":3}}}
`
	const found = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"Links: []"}]},"tool_use_result":{"query":"q","results":[{"tool_use_id":"s1","content":[{"title":"Harbour","url":"https://harbour.example/hours"},{"title":"Odd","url":"javascript:alert(1)"}]},"Words of the search."]}}
`
	const textOnly = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"Results\n\nLinks: [{\"title\":\"Port\",\"url\":\"https://port.example/\"}]\n\nMore"}]}}
`
	const result = `{"type":"result","subtype":"success","result":"https://harbour.example/hours","usage":{"input_tokens":8,"output_tokens":5},"total_cost_usd":0.1}`
	var queries []string
	out, err := ReadClaudeSearch(strings.NewReader(init+call+found+textOnly+found+result), nil, 2, func(q string) { queries = append(queries, q) })
	if err != nil || out.Reply != "https://harbour.example/hours" || !slices.Equal(queries, []string{"harbour opening hours"}) || !slices.Equal(out.Queries, queries) {
		t.Fatalf("%+v %v %v", out, queries, err)
	}
	if !slices.Equal(out.Hits, []SearchHit{{"Harbour", "https://harbour.example/hours"}, {"Port", "https://port.example/"}}) {
		t.Fatalf("hits %+v", out.Hits)
	}
	if out.Usage == nil || out.Usage.Input != 8 || out.Usage.CostUSD != 0.1 {
		t.Fatalf("usage %+v", out.Usage)
	}
	// What a step found before it was cut off still counts.
	if out, err = ReadClaudeSearch(strings.NewReader(init+call+found), nil, 2, func(string) {}); err == nil || len(out.Hits) != 1 || out.Reply != "" || out.Usage == nil {
		t.Fatalf("%+v %v", out, err)
	}
	for name, stream := range map[string]string{
		"no tools":     strings.Replace(init, `["WebSearch"]`, `[]`, 1) + result,
		"another tool": strings.Replace(init, `["WebSearch"]`, `["WebSearch","WebFetch"]`, 1) + result,
		"mcp server":   strings.Replace(init, `"mcp_servers":[]`, `"mcp_servers":[{}]`, 1) + result,
		"no init":      call + result,
		"tool used":    init + strings.Replace(call, `"name":"WebSearch"`, `"name":"Bash"`, 1) + result,
		"too many":     init + call + call + call + result,
		"error":        init + strings.Replace(result, `"subtype"`, `"is_error":true,"subtype"`, 1),
		"not json":     init + "oops",
	} {
		if out, err := ReadClaudeSearch(strings.NewReader(stream), nil, 2, func(string) {}); err == nil || out.Reply != "" {
			t.Errorf("%s accepted: %+v", name, out)
		}
	}
	// Only a stream that ends before init says that no session began.
	if _, err := ReadClaudeSearch(strings.NewReader(""), nil, 2, func(string) {}); err != ErrClaudeNoInit {
		t.Errorf("empty stream: %v", err)
	}
	if _, err := ReadClaudeSearch(strings.NewReader(init), nil, 2, func(string) {}); err != ErrClaudeStream {
		t.Errorf("stream cut after init: %v", err)
	}
}
