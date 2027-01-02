package modelstub

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// Each API gets the first step as a call of the tool it offers, and the next
// once it hands back a result; a request without tools gets plain text.
func TestStepsPerAPI(t *testing.T) {
	for _, tc := range []struct {
		name, path, first, second string
		hosted                    string
		want                      []string
	}{
		{
			name: "anthropic", path: "/v1/messages", hosted: "web_search_20250305",
			first: `{"tools":[{"name":"Bash"},{"name":"web_search","type":"web_search_20250305"}],"messages":[{"role":"user","content":"go"}]}`,
			second: `{"tools":[{"name":"Bash"}],"messages":[{"role":"user","content":"go"},
				{"role":"user","content":[{"type":"tool_result","content":[{"type":"text","text":"gave"}]}]}]}`,
			want: []string{`"name":"Bash"`, `\"command\":\"ls Bash\"`, "message_stop"},
		},
		{
			name: "openai", path: "/v1/responses", hosted: "web_search",
			first:  `{"tools":[{"type":"function","name":"exec_command"},{"type":"web_search"}],"input":[]}`,
			second: `{"tools":[{"type":"function","name":"exec_command"}],"input":[{"type":"function_call_output","output":"gave"}]}`,
			want:   []string{`"type":"function_call"`, `"name":"exec_command"`, `\"command\":\"ls exec_command\"`, "response.completed"},
		},
		{
			name: "openai, tools in the conversation", path: "/v1/responses",
			first:  `{"input":[{"type":"additional_tools","tools":[{"type":"namespace","name":"functions","tools":[{"type":"custom","name":"exec"}]}]}]}`,
			second: `{"tools":[{"type":"custom","name":"exec"}],"input":[{"type":"custom_tool_call_output","output":[{"type":"input_text","text":"gave"}]}]}`,
			want:   []string{`"type":"custom_tool_call"`, `"namespace":"functions"`, `"input":"run exec"`},
		},
		{
			name: "gemini", path: "/v1beta/models/x:streamGenerateContent", hosted: "googleSearch",
			first: `{"tools":[{"functionDeclarations":[{"name":"run_command"}]},{"googleSearch":{}}],"contents":[]}`,
			second: `{"tools":[{"functionDeclarations":[{"name":"run_command"}]}],
				"contents":[{"parts":[{"functionResponse":{"response":{"output":"gave"}}}]}]}`,
			want: []string{`"name":"run_command"`, `"command":"ls run_command"`, `"finishReason":"STOP"`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &Server{Steps: []Step{
				{Tools: []string{"Bash", "exec_command", "exec", "run_command"}, Input: func(tool string, _ []string) map[string]any {
					return map[string]any{"command": "ls " + tool, "input": "run " + tool}
				}},
				{Text: "all said"},
			}}
			srv := httptest.NewServer(stub)
			defer srv.Close()
			post := func(body string) string {
				resp, err := http.Post(srv.URL+tc.path, "application/json", strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				raw, _ := io.ReadAll(resp.Body)
				return string(raw)
			}
			got := post(tc.first)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("the first answer lacks %s:\n%s", want, got)
				}
			}
			if got := post(tc.second); !strings.Contains(got, "all said") {
				t.Errorf("the second answer:\n%s", got)
			}
			if got := post(`{}`); !strings.Contains(got, "done") {
				t.Errorf("without tools:\n%s", got)
			}
			reqs := stub.Requests()
			if len(reqs) != 2 || tc.hosted != "" && !slices.Equal(reqs[0].Hosted, []string{tc.hosted}) {
				t.Errorf("requests = %+v", reqs)
			}
			if got := stub.Results(); !slices.Equal(got, []string{"gave"}) {
				t.Errorf("results = %q", got)
			}
		})
	}
}
