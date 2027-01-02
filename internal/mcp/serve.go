package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
)

// Backend is what Serve answers an agent from.
type Backend interface {
	// Tools are those the agent may see, and what it is told about the server.
	Tools(ctx context.Context) (tools []Tool, err error)
	// Call is one call, with arguments that Arguments made. A refusal is a
	// result (ErrorResult), so that the model reads it.
	Call(ctx context.Context, tool string, arguments json.RawMessage) (json.RawMessage, error)
	// Instructions are what the server tells the model about itself.
	Instructions(ctx context.Context) string
}

// Serve answers one HTTP request of an agent's MCP client. It keeps no
// session and opens no stream: each request gets one JSON answer.
func Serve(w http.ResponseWriter, r *http.Request, name string, b Backend) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "this MCP server answers POST only", http.StatusMethodNotAllowed)
		return
	}
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/json" {
		http.Error(w, "send application/json", http.StatusUnsupportedMediaType)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxRequest))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			reply(w, http.StatusRequestEntityTooLarge, message{Error: &RPCError{codeRequest, "the request is too large"}})
		}
		return
	}
	// A batch could hide a call behind another; no agent needs one.
	if bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")) {
		reply(w, http.StatusBadRequest, message{Error: &RPCError{codeRequest, "send one request at a time: batches are not taken"}})
		return
	}
	var m message
	if _, err := decode(body); err != nil || json.Unmarshal(body, &m) != nil {
		reply(w, http.StatusBadRequest, message{Error: &RPCError{codeParse, "this is no JSON-RPC request"}})
		return
	}
	if !m.hasID() || m.Method == "" {
		// A notification, or an answer to what was never asked.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if c := m.ID[0]; c == '{' || c == '[' || len(m.ID) > 256 {
		reply(w, http.StatusBadRequest, message{Error: &RPCError{codeRequest, "the id is a string or a number"}})
		return
	}
	out := message{ID: m.ID}
	result, err := answer(r.Context(), name, b, m)
	if err == nil {
		out.Result, err = encode(result)
	}
	if err != nil {
		var rpc *RPCError
		if !errors.As(err, &rpc) {
			rpc = &RPCError{codeInternal, err.Error()}
		}
		out.Result, out.Error = nil, rpc
	}
	if r.Context().Err() != nil {
		return // nobody listens any more
	}
	reply(w, http.StatusOK, out)
}

func reply(w http.ResponseWriter, status int, m message) {
	m.JSONRPC = "2.0"
	if len(m.ID) == 0 {
		m.ID = json.RawMessage("null")
	}
	raw, err := encode(m)
	if err != nil {
		http.Error(w, "the answer cannot be written", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func answer(ctx context.Context, name string, b Backend, m message) (any, error) {
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Params, &p)
		speak := version
		if slices.Contains(versions, p.ProtocolVersion) {
			speak = p.ProtocolVersion
		}
		out := map[string]any{
			"protocolVersion": speak,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": name, "version": "1"},
		}
		if said := b.Instructions(ctx); said != "" {
			out["instructions"] = said
		}
		return out, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		tools, err := b.Tools(ctx)
		if err != nil {
			return nil, err
		}
		if tools == nil {
			tools = []Tool{}
		}
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(m.Params, &p) != nil || !toolName.MatchString(p.Name) {
			return nil, &RPCError{codeParams, "the call names no tool"}
		}
		args, err := Arguments(p.Arguments)
		if err != nil {
			return nil, &RPCError{codeParams, err.Error()}
		}
		return b.Call(ctx, p.Name, args)
	}
	return nil, &RPCError{codeMethod, "this server has tools only"}
}
