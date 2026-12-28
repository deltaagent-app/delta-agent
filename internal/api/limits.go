package api

import (
	"errors"
	"net/http"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

func (s *Server) handleRedeemLimitReset(w http.ResponseWriter, r *http.Request) {
	if s.orch != nil && s.orch.Offline() {
		s.writeError(w, orchestrator.ErrOffline)
		return
	}
	var in limits.RedeemInput
	if !decode(w, r, &in) {
		return
	}
	provider, err := s.limits.Redeem(r.Context(), in)
	switch {
	case err == nil:
		s.writeJSON(w, http.StatusOK, provider)
	case errors.Is(err, limits.ErrResetInvalid):
		s.writeCodedError(w, http.StatusBadRequest, "invalid_input", err.Error())
	case errors.Is(err, limits.ErrResetUnavailable):
		s.writeCodedError(w, http.StatusConflict, "reset_unavailable", err.Error())
	case errors.Is(err, limits.ErrResetCheck):
		s.writeCodedError(w, http.StatusBadGateway, "reset_check_failed", err.Error())
	default:
		s.writeCodedError(w, http.StatusBadGateway, "reset_result_unknown", err.Error())
	}
}
