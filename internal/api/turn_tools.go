package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// The tools of a running Agent turn, as an MCP server over HTTP (the
// Streamable HTTP transport, without a session or a server stream). Only
// Claude Code in the turn's jail calls it; Codex gets the same tools over its
// standard input and output. The jail shares the host's
// network, so being local proves nothing: the turn's own credential does,
// and it opens nothing else. This file speaks the protocol; what a tool does
// and whether it may is internal/orchestrator/thread_actions.go.

// maxTurnToolBody bounds one message; a change holds at most 32 KiB of text.
const maxTurnToolBody = 256 << 10

// turnToolVersions are the protocol versions these messages are the same in,
// newest first.
var turnToolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

// turnToolsRequest reports whether a request is for the turn tools, which
// their handler authenticates by the turn's credential, sign-in on or off.
func turnToolsRequest(p string) bool { return p == orchestrator.TurnToolsPath }

type turnToolCall struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  struct {
		ProtocolVersion string          `json:"protocolVersion"`
		Name            string          `json:"name"`
		Arguments       json.RawMessage `json:"arguments"`
	} `json:"params"`
}

// handleTurnTools answers POST /api/agent-turn/mcp, one JSON-RPC message
// each. GET asks for a server stream, which there is none of.
func (s *Server) handleTurnTools(w http.ResponseWriter, r *http.Request) {
	tools, ok := s.orch.TurnTools(bearerToken(r))
	if !ok {
		s.writeErrorCode(w, http.StatusUnauthorized, "unauthorized", "no running Agent turn has this credential")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		s.writeErrorCode(w, http.StatusMethodNotAllowed, "method_not_allowed", "send each message with POST")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTurnToolBody))
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
		s.writeErrorCode(w, http.StatusRequestEntityTooLarge, "payload_too_large", "the message is too large")
		return
	}
	var msg turnToolCall
	if err != nil || json.Unmarshal(body, &msg) != nil || msg.JSONRPC != "2.0" || msg.Method == "" {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_json", "send one JSON-RPC 2.0 message")
		return
	}
	if len(msg.ID) == 0 { // a notification
		w.WriteHeader(http.StatusAccepted)
		return
	}
	answer := map[string]any{"jsonrpc": "2.0", "id": msg.ID}
	switch msg.Method {
	case "initialize":
		version := msg.Params.ProtocolVersion
		if !slices.Contains(turnToolVersions, version) {
			version = turnToolVersions[0]
		}
		answer["result"] = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "delta-agent", "version": s.version},
		}
	case "ping":
		answer["result"] = map[string]any{}
	case "tools/list":
		list := []map[string]any{}
		for _, t := range tools.List() {
			list = append(list, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.InputSchema,
				"annotations": map[string]any{"readOnlyHint": t.ReadOnly}})
		}
		answer["result"] = map[string]any{"tools": list}
	case "tools/call":
		text, failed := tools.Call(r.Context(), msg.Params.Name, msg.Params.Arguments)
		answer["result"] = map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": failed}
	default:
		answer["error"] = map[string]any{"code": -32601, "message": "method not found"}
	}
	s.writeJSON(w, http.StatusOK, answer)
}

// bearerToken is the credential in Authorization: Bearer, "" without one.
func bearerToken(r *http.Request) string {
	scheme, value, ok := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return ""
	}
	return strings.TrimSpace(value)
}

// handleDecideAgentAction answers POST /api/threads/{id}/actions/{action}:
// the owner accepts or rejects a change an Agent turn proposed. options
// replaces those of the task it starts, confirm is what the owner typed for a
// card that asks for that, leave_out what they take off a list, and runs_in
// where a project that it creates runs its tasks.
func (s *Server) handleDecideAgentAction(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Decision string          `json:"decision"`
		Options  json.RawMessage `json:"options"`
		Confirm  string          `json:"confirm"`
		// Typed are secret values: nothing here may repeat them.
		Typed    orchestrator.TypedValues `json:"typed"`
		LeaveOut []string                 `json:"leave_out"`
		RunsIn   string                   `json:"runs_in"`
	}
	if !decodeSecret(w, r, &in) {
		return
	}
	act, err := s.orch.AnswerAgentAction(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), r.PathValue("action"),
		orchestrator.AgentDecision{Decision: in.Decision, Options: in.Options, Confirm: in.Confirm, Typed: in.Typed, LeaveOut: in.LeaveOut, RunsIn: in.RunsIn}, sourceReader(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, act)
}

// handleUndoAgentAction answers POST /api/threads/{id}/actions/{action}/undo:
// the owner puts back what a change of an issue replaced.
func (s *Server) handleUndoAgentAction(w http.ResponseWriter, r *http.Request) {
	act, err := s.orch.UndoAgentAction(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), r.PathValue("action"), sourceReader(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, act)
}
