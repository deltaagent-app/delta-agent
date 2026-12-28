package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// --- registry logins ---------------------------------------------------------

func (s *Server) handleListRegistryLogins(w http.ResponseWriter, r *http.Request) {
	logins, err := s.orch.ListRegistryLogins(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"registry_logins": logins})
}

func (s *Server) handleCreateRegistryLogin(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.RegistryLoginInput
	if !decode(w, r, &in) {
		return
	}
	login, err := s.orch.CreateRegistryLogin(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, login)
}

func (s *Server) handleUpdateRegistryLogin(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.RegistryLoginInput
	if !decode(w, r, &in) {
		return
	}
	login, err := s.orch.UpdateRegistryLogin(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, login)
}

func (s *Server) handleDeleteRegistryLogin(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteRegistryLogin(r.Context(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}
