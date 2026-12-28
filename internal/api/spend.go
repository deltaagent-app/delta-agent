package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/model"
)

func (s *Server) handleSpendStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.orch.SpendStatus(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleSetSpendPolicy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		model.SpendPolicy
		Revision int64 `json:"revision"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := s.orch.SetSpendPolicy(r.Context(), in.Revision, in.SpendPolicy); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
