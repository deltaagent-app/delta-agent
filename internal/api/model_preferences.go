package api

import (
	"errors"
	"net/http"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// A person's own subscription and model preferences: human-only, and only
// ever the caller's. See internal/orchestrator/model_preferences.go.

// maxModelPreferencesBody fits every list at its longest.
const maxModelPreferencesBody = 256 << 10

func (s *Server) handleModelPreferences(w http.ResponseWriter, r *http.Request) {
	v, err := s.orch.ModelPreferences(r.Context(), callerOf(r).threadOwner(), sourceReader(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, v)
}

// handleSetModelPreferences answers PUT /api/me/model-preferences: it
// replaces what the caller set in one scope. A project the caller does not
// open is refused as such.
func (s *Server) handleSetModelPreferences(w http.ResponseWriter, r *http.Request) {
	var in model.ModelPreferences
	if !decodeStrict(w, r, &in, maxModelPreferencesBody) {
		return
	}
	p, err := s.orch.SetModelPreferences(r.Context(), callerOf(r).threadOwner(), in, sourceReader(r))
	if err != nil {
		s.writeModelPreferencesError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, p)
}

// handleEffectiveModelPreferences answers GET
// /api/me/model-preferences/effective: what the caller's settings mean for
// work in ?project= with the agent of Agent mode ?agent=, both optional.
func (s *Server) handleEffectiveModelPreferences(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	e, err := s.orch.MyEffectivePreferences(r.Context(), callerOf(r).threadOwner(), query.Get("project"), query.Get("agent"), sourceReader(r))
	if err != nil {
		s.writeModelPreferencesError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, e)
}

func (s *Server) writeModelPreferencesError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, orchestrator.ErrLinkNotFound) && callerOf(r).limited() {
		s.refuseProject(w, callerOf(r), msgNotMember)
		return
	}
	s.writeError(w, err)
}
