package api

import (
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// --- pause and stop-all ------------------------------------------------------

// The scope of these routes comes from the body (or, for the preview, the
// project_id query parameter) and never from the X-Platform-Project header
// the SPA sends with every request: a pause of the whole instance must not
// turn into a project pause because a project is open in the UI.

func (s *Server) handlePauseState(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, reachablePauses(r, s.orch.PauseState(r.Context())))
}

// handlePause applies POST /api/pause: hold new agent work in the whole
// instance, or in body.project_id.
func (s *Server) handlePause(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.PauseInput
	if !decode(w, r, &in) || !s.projectAllowed(w, r, in.ProjectID) {
		return
	}
	state, err := s.orch.Pause(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, state)
}

// handleResume applies POST /api/resume.
func (s *Server) handleResume(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.PauseInput
	if !decode(w, r, &in) || !s.projectAllowed(w, r, in.ProjectID) {
		return
	}
	state, err := s.orch.Resume(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, state)
}

// handleStopAllPreview answers GET /api/stop-all: what a stop-all would stop
// now, for the confirmation.
func (s *Server) handleStopAllPreview(w http.ResponseWriter, r *http.Request) {
	project := strings.TrimSpace(r.URL.Query().Get("project_id"))
	if !s.projectAllowed(w, r, project) {
		return
	}
	preview, err := s.orch.StopAllPreview(r.Context(), project)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, preview)
}

// handleStopAll applies POST /api/stop-all: pause, then stop every active
// task in scope.
func (s *Server) handleStopAll(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.PauseInput
	if !decode(w, r, &in) || !s.projectAllowed(w, r, in.ProjectID) {
		return
	}
	result, err := s.orch.StopAll(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}
