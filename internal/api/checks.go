package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// --- checks ----------------------------------------------------------------

func (s *Server) handleListChecks(w http.ResponseWriter, r *http.Request) {
	checks, err := s.orch.ListChecks(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"checks": checks})
}

func (s *Server) handleCreateCheck(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.CheckInput
	if !decode(w, r, &in) {
		return
	}
	check, err := s.orch.CreateCheck(r.Context(), projectID(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, check)
}

func (s *Server) handleGetCheck(w http.ResponseWriter, r *http.Request) {
	check, err := s.orch.GetCheck(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, check)
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.CheckInput
	if !decode(w, r, &in) {
		return
	}
	check, err := s.orch.UpdateCheck(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, check)
}

func (s *Server) handleDeleteCheck(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteCheck(r.Context(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleRunChecks(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.RunChecksInput
	if !decode(w, r, &in) {
		return
	}
	task, err := s.orch.RunChecks(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, task)
}
