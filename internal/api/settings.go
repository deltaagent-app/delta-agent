package api

import (
	"encoding/json"
	"net/http"
)

// --- runtime settings ------------------------------------------------------

// handleUpdateSettings applies PATCH /api/settings. The body is an object
// keyed by config.toml path (queue.max_concurrent, notifications.webhooks,
// ...); the orchestrator checks every key and value, so an unknown or
// restart-only key is invalid input. It is an operator action behind the
// normal token: trigger secrets only reach POST /api/triggers/{id}/fire.
func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var in map[string]json.RawMessage
	if !decode(w, r, &in) {
		return
	}
	settings, err := s.orch.UpdateSettings(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, settings)
}

// settingsResetInput is the POST /api/settings/reset body.
type settingsResetInput struct {
	Keys []string `json:"keys"`
}

// handleResetSettings returns settings to their config.toml values.
func (s *Server) handleResetSettings(w http.ResponseWriter, r *http.Request) {
	var in settingsResetInput
	if !decode(w, r, &in) {
		return
	}
	settings, err := s.orch.ResetSettings(r.Context(), in.Keys)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, settings)
}
