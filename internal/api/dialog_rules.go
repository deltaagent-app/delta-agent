package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// --- auto-answer rules ---------------------------------------------------------

func (s *Server) handleListDialogRules(w http.ResponseWriter, r *http.Request) {
	rules, err := s.orch.ListDialogRules(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

func (s *Server) handleCreateDialogRule(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.DialogRuleInput
	if !decode(w, r, &in) {
		return
	}
	rule, err := s.orch.CreateDialogRule(r.Context(), projectID(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, rule)
}

func (s *Server) handleGetDialogRule(w http.ResponseWriter, r *http.Request) {
	rule, err := s.orch.GetDialogRule(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, rule)
}

func (s *Server) handleUpdateDialogRule(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.DialogRuleInput
	if !decode(w, r, &in) {
		return
	}
	rule, err := s.orch.UpdateDialogRule(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, rule)
}

func (s *Server) handleDeleteDialogRule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteDialogRule(r.Context(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}
