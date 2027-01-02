package mcp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/mcp"
	"deltaagent.app/delta-agent/internal/mcp/mcptest"
)

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func connect(t *testing.T, s *mcptest.Server) (*mcp.Client, error) {
	c, err := mcp.Connect(testContext(t), mcp.Remote{URL: s.URL, Headers: map[string]string{"Authorization": "Bearer " + s.Token}})
	if err == nil {
		t.Cleanup(func() { _ = c.Close() })
	}
	return c, err
}

func TestClientListsAndCalls(t *testing.T) {
	s := mcptest.New(t, "tok", mcptest.Tool{Name: "read", Description: "Reads.", ReadOnly: true, Result: "hello"},
		mcptest.Tool{Name: "twice"}, mcptest.Tool{Name: "twice"},
		mcptest.Tool{Name: "bad name\n"}, mcptest.Tool{Name: "no_object", Schema: `"text"`})
	c, err := connect(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if c.Instructions != "Use it well." {
		t.Errorf("instructions = %q", c.Instructions)
	}
	tools, dropped, err := c.Tools(testContext(t))
	if err != nil || len(tools) != 1 || tools[0].Name != "read" || !tools[0].ReadOnly() || dropped != 4 {
		t.Fatalf("tools = %+v, dropped %d, %v", tools, dropped, err)
	}
	args, err := mcp.Arguments(json.RawMessage(`{"a": 1}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := c.Call(testContext(t), "read", args)
	if err != nil || !strings.Contains(string(raw), "hello") {
		t.Fatalf("call = %s, %v", raw, err)
	}
	if calls := s.Calls(); len(calls) != 1 || calls[0].Arguments != `{"a":1}` {
		t.Errorf("calls = %+v", calls)
	}
}

// The next address of a redirect would get the token.
func TestClientFollowsNoRedirect(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		hits++
	}))
	defer other.Close()
	s := mcptest.New(t, "tok")
	c, err := connect(t, s)
	if err != nil {
		t.Fatal(err)
	}
	s.Redirect(other.URL)
	if _, _, err := c.Tools(testContext(t)); !errors.Is(err, mcp.ErrRedirect) {
		t.Errorf("list: %v", err)
	}
	if _, err := connect(t, s); !errors.Is(err, mcp.ErrRedirect) {
		t.Errorf("connect: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Errorf("the other host got %d requests", hits)
	}
}

func TestClientSignIn(t *testing.T) {
	s := mcptest.New(t, "tok")
	if _, err := mcp.Connect(testContext(t), mcp.Remote{URL: s.URL}); !errors.Is(err, mcp.ErrSignIn) {
		t.Errorf("without the token: %v", err)
	}
}

// An error names no address: one can hold a key.
func TestClientErrorsNameNoAddress(t *testing.T) {
	s := httptest.NewServer(http.NotFoundHandler())
	s.Close()
	_, err := mcp.Connect(testContext(t), mcp.Remote{URL: s.URL + "/?key=s3cr3t"})
	if err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("err = %v", err)
	}
}

func TestClientReadsNoEndlessAnswer(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.CopyN(w, zeros{}, mcp.MaxMessage+1024)
	}))
	defer s.Close()
	if _, err := mcp.Connect(testContext(t), mcp.Remote{URL: s.URL}); !errors.Is(err, mcp.ErrTooLarge) {
		t.Errorf("err = %v", err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

// The older transport: one stream for the answers, an address for the
// requests.
func TestClientOlderTransport(t *testing.T) {
	out := make(chan string, 8)
	named := "/messages?session=1"
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: endpoint\ndata: %s\n\n", named)
			w.(http.Flusher).Flush()
			for {
				select {
				case m := <-out:
					fmt.Fprintf(w, "event: message\ndata: %s\n\n", m)
					w.(http.Flusher).Flush()
				case <-r.Context().Done():
					return
				}
			}
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.WriteHeader(http.StatusAccepted)
		switch m.Method {
		case "initialize":
			out <- `{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"protocolVersion":"2024-11-05"}}`
		case "tools/list":
			out <- `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`
			out <- `{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"tools":[{"name":"a","inputSchema":{"type":"object"}}]}}`
		}
	}))
	defer s.Close()
	defer s.CloseClientConnections()
	remote := mcp.Remote{URL: s.URL + "/sse", Headers: map[string]string{"Authorization": "Bearer tok"}}
	c, err := mcp.ConnectSSE(testContext(t), remote)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	tools, _, err := c.Tools(testContext(t))
	if err != nil || len(tools) != 1 {
		t.Fatalf("tools = %+v, %v", tools, err)
	}
	if !c.Changed() || c.Changed() {
		t.Error("the change is not reported once")
	}
	named = "http://elsewhere.invalid/messages"
	if _, err := mcp.ConnectSSE(testContext(t), remote); !errors.Is(err, mcp.ErrRedirect) {
		t.Errorf("another host for the requests: %v", err)
	}
}

func TestProgram(t *testing.T) {
	command, args := mcptest.Program("echo here")
	cmd := exec.Command(command, args...)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	c, err := mcp.Program(testContext(t), mcp.Pipes{In: in, Out: out, Stop: cmd.Wait})
	if err != nil {
		t.Fatal(err)
	}
	if tools, _, err := c.Tools(testContext(t)); err != nil || len(tools) != 1 {
		t.Fatalf("tools = %+v, %v", tools, err)
	}
	if raw, err := c.Call(testContext(t), "peek", json.RawMessage("{}")); err != nil || !strings.Contains(string(raw), "here") {
		t.Fatalf("call = %s, %v", raw, err)
	}
	if err := c.Close(); err != nil {
		t.Error(err)
	}
	if _, err := c.Call(testContext(t), "peek", json.RawMessage("{}")); !errors.Is(err, mcp.ErrClosed) {
		t.Errorf("after the end: %v", err)
	}
}

// A program that ends does not leave a caller waiting, and is stopped.
func TestProgramThatEnds(t *testing.T) {
	r, w := io.Pipe()
	go func() {
		_, _ = bufio.NewReader(r).ReadString('\n')
	}()
	stopped := make(chan struct{})
	_, err := mcp.Program(testContext(t), mcp.Pipes{In: w, Out: strings.NewReader("hello\n"), Stop: func() error { close(stopped); return nil }})
	if !errors.Is(err, mcp.ErrClosed) {
		t.Errorf("err = %v", err)
	}
	select {
	case <-stopped:
	default:
		t.Error("the program was not stopped")
	}
}

func TestFingerprint(t *testing.T) {
	tool := func(raw string) mcp.Tool {
		var out mcp.Tool
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	base := `{"name":"a","description":"d","inputSchema":{"type":"object","properties":{"x":{},"y":{}}},"annotations":{"readOnlyHint":true}}`
	same := `{"annotations":{"readOnlyHint":true},"inputSchema":{"properties":{"y":{},"x":{}},"type":"object"},"description":"d","name":"a"}`
	if tool(base).Fingerprint() != tool(same).Fingerprint() {
		t.Error("the order of the keys makes another form")
	}
	for what, changed := range map[string]string{
		"name":        strings.Replace(base, `"a"`, `"b"`, 1),
		"description": strings.Replace(base, `"d"`, `"D"`, 1),
		"input":       strings.Replace(base, `"y":{}`, `"y":{"type":"string"}`, 1),
		"label":       strings.Replace(base, `true`, `false`, 1),
	} {
		if tool(base).Fingerprint() == tool(changed).Fingerprint() {
			t.Errorf("another %s is the same form", what)
		}
	}
}

func TestArguments(t *testing.T) {
	for raw, want := range map[string]string{"": "{}", "null": "{}", `{"b":1,"a":1.50}`: `{"a":1.50,"b":1}`,
		// One reader takes the first of a key that comes twice, another the
		// last: only one goes on, the one a person is shown.
		`{"a":1,"a":2}`: `{"a":2}`, `{"a":{"b":1,"b":2}}`: `{"a":{"b":2}}`} {
		if got, err := mcp.Arguments(json.RawMessage(raw)); err != nil || string(got) != want {
			t.Errorf("%q = %s, %v; want %s", raw, got, err, want)
		}
	}
	for _, raw := range []string{`[1]`, `"x"`, `{} {}`} {
		if got, err := mcp.Arguments(json.RawMessage(raw)); err == nil {
			t.Errorf("%s was taken as %s", raw, got)
		}
	}
}

type backend struct{ calls []string }

func (*backend) Tools(context.Context) ([]mcp.Tool, error) { return nil, nil }
func (*backend) Instructions(context.Context) string       { return "" }
func (b *backend) Call(_ context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	b.calls = append(b.calls, tool+string(args))
	return json.RawMessage(`{"content":[]}`), nil
}

func TestServe(t *testing.T) {
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"a","arguments":{}}}`
	for _, tc := range []struct {
		name, method, kind, body string
		status                   int
		want                     string
		calls                    int
	}{
		{"call", "POST", "application/json", call, 200, `"content"`, 1},
		{"batch", "POST", "application/json", "[" + call + "," + call + "]", 400, "batches", 0},
		{"stream", "GET", "", "", 405, "", 0},
		{"end", "DELETE", "", "", 405, "", 0},
		{"form", "POST", "text/plain", call, 415, "", 0},
		{"not JSON", "POST", "application/json", "{", 400, "-32700", 0},
		{"two messages", "POST", "application/json", call + call, 400, "-32700", 0},
		{"notification", "POST", "application/json", `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"a"}}`, 202, "", 0},
		{"something else", "POST", "application/json", `{"jsonrpc":"2.0","id":1,"method":"resources/list"}`, 200, "-32601", 0},
		{"no tool", "POST", "application/json", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`, 200, "-32602", 0},
		{"no tools", "POST", "application/json", `{"jsonrpc":"2.0","id":"x","method":"tools/list"}`, 200, `"tools":[]`, 0},
		{"too large", "POST", "application/json", `{"a":"` + strings.Repeat("x", mcp.MaxRequest) + `"}`, 413, "too large", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &backend{}
			r := httptest.NewRequest(tc.method, "/", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.kind)
			w := httptest.NewRecorder()
			mcp.Serve(w, r, "test", b)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) || len(b.calls) != tc.calls {
				t.Errorf("status %d, calls %v, body %s", w.Code, b.calls, w.Body)
			}
		})
	}
}
