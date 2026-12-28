package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// --- first-run setup ----------------------------------------------------------

// handleSetup answers GET /api/setup: what the setup wizard checks (agent
// CLIs, the runtime, API access). ?refresh=1 asks the agent CLIs again.
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh")
	status := s.orch.SetupStatus(r.Context(), refresh == "1" || refresh == "true")
	// The guard's own state is what protects the API.
	accounts, _, err := s.signInRequired(r)
	switch {
	case err == nil && accounts:
		status.Access.Auth = "accounts"
	case !s.authRequired():
		status.Access.Auth = "off"
	case status.Access.Auth == "off":
		status.Access.Auth = "token"
	}
	s.writeJSON(w, http.StatusOK, status)
}

// handleStartClone applies POST /api/projects/clone: start cloning a
// repository into a new folder for a project. It answers 202 with the job at
// once; every refusal comes before anything runs. A human gate.
func (s *Server) handleStartClone(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.CloneInput
	if !decode(w, r, &in) {
		return
	}
	job, err := s.orch.StartClone(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusAccepted, job)
}

// handleCloneOptions answers GET /api/projects/clone/options?url=: the
// projects root and the connections that can sign in to the URL's host.
func (s *Server) handleCloneOptions(w http.ResponseWriter, r *http.Request) {
	options, err := s.orch.CloneOptions(r.Context(), r.URL.Query().Get("url"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, options)
}

// handleGetCloneJob answers GET /api/projects/clone/jobs/{id}: a clone's
// state and git's progress.
func (s *Server) handleGetCloneJob(w http.ResponseWriter, r *http.Request) {
	job, err := s.orch.GetCloneJob(r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, job)
}

// handleCancelCloneJob applies DELETE /api/projects/clone/jobs/{id}: stop a
// running clone and remove its folder. A human gate.
func (s *Server) handleCancelCloneJob(w http.ResponseWriter, r *http.Request) {
	job, err := s.orch.CancelCloneJob(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, job)
}

// handleCreateSampleProject applies POST /api/projects/sample: write a fresh
// practice repository into the data directory and create its project.
// A human gate, like creating any project.
func (s *Server) handleCreateSampleProject(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.SampleInput
	if !decode(w, r, &in) {
		return
	}
	project, err := s.orch.CreateSampleProject(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, project)
}
