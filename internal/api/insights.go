package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/model"
)

// handleProjectInsights serves GET /api/projects/{id}/insights?weeks=N,
// its weeks cut in the caller's zone (personZone).
func (s *Server) handleProjectInsights(w http.ResponseWriter, r *http.Request) {
	weeks := queryInt(r, "weeks", model.InsightsDefaultWeeks)
	insights, err := s.orch.ProjectInsights(r.Context(), r.PathValue("id"), weeks, personZone(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, insights)
}

// handleCrossProjectInsights serves GET /api/projects/insights?weeks=N,
// its weeks cut in the caller's zone (personZone).
func (s *Server) handleCrossProjectInsights(w http.ResponseWriter, r *http.Request) {
	weeks := queryInt(r, "weeks", model.InsightsDefaultWeeks)
	insights, err := s.orch.CrossProjectInsights(r.Context(), weeks, personZone(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, insights)
}
