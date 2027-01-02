// Package mcp speaks the Model Context Protocol in both directions, as far as
// tools go: Serve answers an agent, and a Client asks a server. Delta Agent
// stands between the two (orchestrator/tool_gateway.go), so that the agent
// never holds a server's token and each call is checked first.
//
// Nothing is passed on as it came. Both sides' messages are read and written
// anew, which leaves out what this package does not know: resources, prompts,
// sampling, questions to the person and batches.
package mcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// Bounds on what either side sends.
const (
	// MaxRequest is the largest message of an agent, MaxMessage of a server.
	MaxRequest = 1 << 20
	MaxMessage = 8 << 20
	// MaxTools is how many tools of a server count, and maxToolSize how large
	// one of them may be.
	MaxTools    = 256
	maxToolSize = 64 << 10
	maxPages    = 20
	// maxInstructions bounds what a server tells the model about itself.
	maxInstructions = 4 << 10
)

// version is the protocol version this package asks for. A server answers
// with the one it speaks.
const version = "2025-11-25"

// versions are those Serve answers in: the calls for tools are the same.
var versions = []string{version, "2025-06-18", "2025-03-26", "2024-11-05"}

var (
	// ErrSignIn: the server wants a sign-in that the connection does not have,
	// such as one through a browser.
	ErrSignIn = errors.New("the MCP server asks for a sign-in")
	// ErrRedirect: the server sent the request on to another address, which
	// would get the connection's token.
	ErrRedirect = errors.New("the MCP server redirects to another address, which is not followed")
	// ErrClosed: the connection with the server has ended.
	ErrClosed = errors.New("the MCP server closed the connection")
	// ErrTooLarge: a message over MaxMessage.
	ErrTooLarge = errors.New("the MCP server sent more than one message may hold")
)

// RPCError is an error that the other side answered with.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("the MCP server answered: %s", e.Message) }

// The codes of JSON-RPC that are used here.
const (
	codeParse    = -32700
	codeRequest  = -32600
	codeMethod   = -32601
	codeParams   = -32602
	codeInternal = -32603
)

// message is any JSON-RPC message.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

func (m message) hasID() bool { return len(m.ID) > 0 && string(m.ID) != "null" }

// Tool is a tool as its server describes it. Every part is the server's word.
type Tool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations json.RawMessage `json:"annotations,omitempty"`
}

// toolName is what a tool may be called: what every agent takes, and nothing
// that reads as another name.
var toolName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]{0,127}$`)

// ReadOnly is the server's own claim that the tool changes nothing.
func (t Tool) ReadOnly() bool {
	var a struct {
		ReadOnlyHint    bool  `json:"readOnlyHint"`
		DestructiveHint *bool `json:"destructiveHint"`
	}
	return json.Unmarshal(t.Annotations, &a) == nil && a.ReadOnlyHint && (a.DestructiveHint == nil || !*a.DestructiveHint)
}

// Fingerprint tells one form of a tool from another: it changes with the
// name, the title, the description, the input and the server's claims.
func (t Tool) Fingerprint() string {
	h := sha256.New()
	for _, part := range [][]byte{[]byte(t.Name), []byte(t.Title), []byte(t.Description), canonical(t.InputSchema), canonical(t.Annotations)} {
		fmt.Fprintf(h, "%d:", len(part))
		h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// canonical is raw with its keys in order and without space, so that a server
// that only writes the same thing differently changes nothing.
func canonical(raw json.RawMessage) []byte {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	v, err := decode(raw)
	if err != nil {
		return raw
	}
	out, err := encode(v)
	if err != nil {
		return raw
	}
	return out
}

// decode reads one JSON value and keeps its numbers as they are written.
func decode(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more than one JSON value")
	}
	return v, nil
}

// encode is v without the escapes for HTML.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// Arguments are a call's arguments written anew: an object with each key once,
// so that what a person is shown is what the server reads.
func Arguments(raw json.RawMessage) (json.RawMessage, error) {
	if t := bytes.TrimSpace(raw); len(t) == 0 || string(t) == "null" {
		return json.RawMessage("{}"), nil
	}
	v, err := decode(raw)
	if err != nil {
		return nil, err
	}
	if _, ok := v.(map[string]any); !ok {
		return nil, errors.New("the arguments of a tool are an object")
	}
	return encode(v)
}

// ErrorResult is a tool's result that tells the model what went wrong.
func ErrorResult(text string) json.RawMessage {
	out, _ := encode(map[string]any{
		"isError": true, "content": []any{map[string]any{"type": "text", "text": text}},
	})
	return out
}

// cut is s with at most max bytes, and no half character at the end.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return strings.ToValidUTF8(s[:max], "") + "…"
}
