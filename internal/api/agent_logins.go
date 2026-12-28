package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// --- agent sign-ins ----------------------------------------------------------

// handleListAgentLogins lists every agent account with the sign-in Delta Agent
// holds for it (its method, never the credential) and where its runs sign
// in in each runtime.
func (s *Server) handleListAgentLogins(w http.ResponseWriter, r *http.Request) {
	logins, err := s.orch.ListAgentLogins(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"accounts": logins})
}

// handleSetAgentLogin stores the sign-in of one account, replacing the one
// it held. The value is write-only.
func (s *Server) handleSetAgentLogin(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.AgentLoginInput
	if !decode(w, r, &in) {
		return
	}
	login, err := s.orch.SetAgentLogin(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, login)
}

// handleDeleteAgentLogin removes the sign-in held for the account named by
// ?kind= and ?account=.
func (s *Server) handleDeleteAgentLogin(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kind, account := q.Get("kind"), q.Get("account")
	if err := s.orch.DeleteAgentLogin(r.Context(), kind, account); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "kind": kind, "account": account})
}
