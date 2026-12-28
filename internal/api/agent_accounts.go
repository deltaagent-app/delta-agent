package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// handleListAgentAccounts lists every enabled agent account with its enabled
// platforms and default platform.
func (s *Server) handleListAgentAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := s.orch.ListAgentAccounts(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"accounts": accounts})
}

// handleSetAgentAccountDefault chooses one account's default agent
// platform, model and effort.
func (s *Server) handleSetAgentAccountDefault(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.AgentAccountInput
	if !decode(w, r, &in) {
		return
	}
	account, err := s.orch.SetAgentAccountDefault(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, account)
}
