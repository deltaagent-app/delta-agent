package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// A person's own groups of agents in Agent mode: human-only and owner-only,
// as the agents in them. See internal/orchestrator/thread_agent_groups.go.

// maxAgentGroupBody fits a name and the IDs of every agent a person can have.
const maxAgentGroupBody = 16 << 10

func (s *Server) handleListThreadAgentGroups(w http.ResponseWriter, r *http.Request) {
	groups, err := s.orch.ListThreadAgentGroups(r.Context(), callerOf(r).threadOwner())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"groups": groups})
}

func (s *Server) handleCreateThreadAgentGroup(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ThreadAgentGroupInput
	if !decodeStrict(w, r, &in, maxAgentGroupBody) {
		return
	}
	g, err := s.orch.CreateThreadAgentGroup(r.Context(), callerOf(r).threadOwner(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, g)
}

func (s *Server) handleUpdateThreadAgentGroup(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ThreadAgentGroupPatch
	if !decodeStrict(w, r, &in, maxAgentGroupBody) {
		return
	}
	g, err := s.orch.UpdateThreadAgentGroup(r.Context(), callerOf(r).threadOwner(), r.PathValue("group"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, g)
}

func (s *Server) handleDeleteThreadAgentGroup(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("group")
	if err := s.orch.DeleteThreadAgentGroup(r.Context(), callerOf(r).threadOwner(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": id, "deleted": true})
}
