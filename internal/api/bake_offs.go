package api

import (
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// handleCreateBakeOff sends one brief to two or three contenders, each a
// queued task in its own worktree.
func (s *Server) handleCreateBakeOff(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.CreateBakeOffInput
	if !decode(w, r, &in) {
		return
	}
	// The selected project scopes the contenders and supplies the checkout.
	if strings.TrimSpace(in.ProjectID) == "" {
		in.ProjectID = projectID(r)
	}
	if !s.projectAllowed(w, r, in.ProjectID) {
		return
	}
	b, err := s.orch.CreateBakeOffAs(r.Context(), requestCaller(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, b)
}

// handleListBakeOffs lists the selected project's bake-offs, newest first.
func (s *Server) handleListBakeOffs(w http.ResponseWriter, r *http.Request) {
	list, err := s.orch.ListBakeOffs(r.Context(), projectID(r), queryInt(r, "limit", 50))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"bake_offs": list})
}

// handleGetBakeOff returns the comparison: one column per contender.
func (s *Server) handleGetBakeOff(w http.ResponseWriter, r *http.Request) {
	b, err := s.orch.GetBakeOff(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, b)
}

// handleKeepBakeOff records the human's decision: keep one contender, or close
// the bake-off without a winner when close is explicitly true.
func (s *Server) handleKeepBakeOff(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.KeepBakeOffInput
	if !decode(w, r, &in) {
		return
	}
	b, err := s.orch.KeepBakeOff(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, b)
}
