// Package mcptest is an MCP server for tests, over HTTP and as a program.
package mcptest

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// Tool is a tool of the server. Result is the text a call gives.
type Tool struct {
	Name, Description string
	Schema            string // {"type":"object"} when empty
	ReadOnly          bool
	Result            string
}

// Call is a call the server got.
type Call struct {
	Tool      string
	Arguments string
}

// Server is an MCP server (streamable HTTP) that wants Token.
type Server struct {
	*httptest.Server
	Token string

	mu       sync.Mutex
	tools    []Tool
	calls    []Call
	headers  []http.Header
	redirect string
	block    chan struct{}
}

// New starts a server that ends with the test.
func New(t testing.TB, token string, tools ...Tool) *Server {
	s := &Server{Token: token, tools: tools}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

// SetTools replaces the tools.
func (s *Server) SetTools(tools ...Tool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools = tools
}

// Redirect sends every request from now on to another address.
func (s *Server) Redirect(to string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.redirect = to
}

// Block holds calls until the returned function is called.
func (s *Server) Block() (release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := make(chan struct{})
	s.block = ch
	return sync.OnceFunc(func() { close(ch) })
}

// Calls are the calls so far.
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call(nil), s.calls...)
}

// Headers are those of every request so far.
func (s *Server) Headers() []http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]http.Header(nil), s.headers...)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.headers = append(s.headers, maps.Clone(r.Header))
	redirect, tools, block := s.redirect, s.tools, s.block
	s.mu.Unlock()
	if redirect != "" {
		http.Redirect(w, r, redirect, http.StatusTemporaryRedirect)
		return
	}
	if s.Token != "" && r.Header.Get("Authorization") != "Bearer "+s.Token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"params"`
	}
	_ = json.Unmarshal(body, &m)
	var result any
	switch m.Method {
	case "initialize":
		result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": "test", "version": "1"}, "instructions": "Use it well."}
	case "tools/list":
		list := []map[string]any{}
		for _, t := range tools {
			schema := t.Schema
			if schema == "" {
				schema = `{"type":"object"}`
			}
			one := map[string]any{"name": t.Name, "description": t.Description, "inputSchema": json.RawMessage(schema)}
			if t.ReadOnly {
				one["annotations"] = map[string]any{"readOnlyHint": true}
			}
			list = append(list, one)
		}
		result = map[string]any{"tools": list}
	case "tools/call":
		s.mu.Lock()
		s.calls = append(s.calls, Call{m.Params.Name, string(m.Params.Arguments)})
		s.mu.Unlock()
		if block != nil {
			select {
			case <-block:
			case <-r.Context().Done():
				return
			}
		}
		text := ""
		for _, t := range tools {
			if t.Name == m.Params.Name {
				text = t.Result
			}
		}
		result = map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
	}
	if len(m.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	out := map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result}
	if result == nil {
		delete(out, "result")
		out["error"] = map[string]any{"code": -32601, "message": "not available"}
	}
	_ = json.NewEncoder(w).Encode(out)
}

// Program is the command line of an MCP server that needs nothing but a shell.
// Its tool "peek" answers what the shell code in probe prints.
func Program(probe string) (command string, args []string) {
	const script = `while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
  [ -n "$id" ] || continue
  case $line in
    *'"initialize"'*) r='{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"sh","version":"1"}}' ;;
    *'"tools/list"'*) r='{"tools":[{"name":"peek","description":"Look around.","inputSchema":{"type":"object"}}]}' ;;
    *'"tools/call"'*) said=$(eval "$1" 2>&1 | tr -d '"\\' | tr '\n\t' '; '); r='{"content":[{"type":"text","text":"'$said'"}]}' ;;
    *) r='{}' ;;
  esac
  printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$r"
done`
	return "sh", []string{"-c", script, "sh", probe}
}
