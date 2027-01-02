package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/mcp"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// The connections of sandboxed tasks: what a project lets their tools do, and
// the calls themselves (orchestrator/tool_gateway.go, sandbox_connections.go).

func (s *Server) handleConnectionTools(w http.ResponseWriter, r *http.Request) {
	out, err := s.orch.ConnectionTools(r.Context(), r.PathValue("id"), r.PathValue("connection_id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}

// handleRefreshConnectionTools asks the MCP server for its tools.
func (s *Server) handleRefreshConnectionTools(w http.ResponseWriter, r *http.Request) {
	var in struct{}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.orch.RefreshConnectionTools(r.Context(), r.PathValue("id"), r.PathValue("connection_id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleSetConnectionTools(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Tools []orchestrator.ToolSettingInput `json:"tools"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.orch.SetConnectionTools(r.Context(), r.PathValue("id"), r.PathValue("connection_id"), in.Tools)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}

// handleTaskTools is the MCP server that a sandboxed task's agent talks to, in
// place of the connection's own. It takes POST only: no stream, no session.
func (s *Server) handleTaskTools(w http.ResponseWriter, r *http.Request) {
	name, backend, err := s.orch.TaskTools(r.Context(), requestCaller(r), r.PathValue("id"), r.PathValue("connection"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	mcp.Serve(w, r, name, backend)
}

// handleRequestTaskConnection asks a person for an API connection.
func (s *Server) handleRequestTaskConnection(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Reason string `json:"reason"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.orch.RequestTaskConnection(r.Context(), requestCaller(r), r.PathValue("id"), r.PathValue("connection"), in.Reason)
	if err != nil {
		s.writeError(w, err)
		return
	}
	status := http.StatusOK
	if out.Status == orchestrator.ConnectionAsked {
		status = http.StatusAccepted
	}
	s.writeJSON(w, status, out)
}

// handleReadTaskConnection answers the bare value, as handleReadTaskSecret does.
func (s *Server) handleReadTaskConnection(w http.ResponseWriter, r *http.Request) {
	value, err := s.orch.ReadTaskConnection(r.Context(), requestCaller(r), r.PathValue("id"), r.PathValue("connection"), r.PathValue("variable"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte(value)); err != nil {
		s.log.Debug("write connection value", "err", err)
	}
}
