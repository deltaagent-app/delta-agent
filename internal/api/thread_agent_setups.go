package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// Setting up agents of Agent mode for a project: human-only, and each caller
// reads and changes their own answers and proposal alone. The path names the
// project; a caller who cannot open it, or no longer can, is refused.

func (s *Server) handleGetThreadAgentSetup(w http.ResponseWriter, r *http.Request) {
	v, err := s.orch.ThreadAgentSetup(r.Context(), callerOf(r).threadOwner(), r.PathValue("project"), sourceReader(r))
	s.writeThreadAgentSetup(w, r, v, false, err)
}

func (s *Server) handleUpdateThreadAgentSetup(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ThreadAgentSetupPatch
	if !decodeStrict(w, r, &in, maxThreadAgentBody) {
		return
	}
	v, err := s.orch.UpdateThreadAgentSetup(r.Context(), callerOf(r).threadOwner(), r.PathValue("project"), in, sourceReader(r))
	s.writeThreadAgentSetup(w, r, v, false, err)
}

// handleStartThreadAgentSetup answers POST .../job: propose agents, or change
// the proposal. 201 when it started, 200 for a repeat.
func (s *Server) handleStartThreadAgentSetup(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ThreadAgentSetupJobInput
	if !decodeStrict(w, r, &in, 32<<10) {
		return
	}
	v, started, err := s.orch.StartThreadAgentSetup(r.Context(), callerOf(r).threadOwner(), r.PathValue("project"), in, sourceReader(r))
	s.writeThreadAgentSetup(w, r, v, started, err)
}

// handleStopThreadAgentSetup answers PUT .../job with {"state":"cancelled"}:
// it stops the running job, or takes the notice of an ended one away.
func (s *Server) handleStopThreadAgentSetup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		State string `json:"state"`
	}
	if !decodeStrict(w, r, &in, 1<<10) {
		return
	}
	if in.State != "cancelled" {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "only cancellation is allowed")
		return
	}
	v, err := s.orch.StopThreadAgentSetup(r.Context(), callerOf(r).threadOwner(), r.PathValue("project"), sourceReader(r))
	s.writeThreadAgentSetup(w, r, v, false, err)
}

type threadAgentSetupResult struct {
	ID string `json:"id"`
	// Outcome is created, existing for one that was created before, or failed.
	Outcome string                `json:"outcome"`
	Agent   *model.ThreadAgent    `json:"agent,omitempty"`
	Error   *threadProposalFailed `json:"error,omitempty"`
}

// handleApproveThreadAgentSetup answers POST .../approve: it creates the
// proposed agents the body names. A repeat returns the ones there are.
func (s *Server) handleApproveThreadAgentSetup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Agents []string `json:"agents"`
	}
	if !decodeStrict(w, r, &in, 4<<10) {
		return
	}
	outcomes, err := s.orch.ApproveThreadAgentSetup(r.Context(), callerOf(r).threadOwner(), r.PathValue("project"), in.Agents, sourceReader(r))
	if err != nil {
		s.writeThreadAgentError(w, r, err)
		return
	}
	results := make([]threadAgentSetupResult, len(outcomes))
	for i, o := range outcomes {
		results[i] = threadAgentSetupResult{ID: o.ID, Outcome: "existing", Agent: o.Agent}
		switch {
		case o.Err != nil:
			code, _ := errorStatus(o.Err)
			results[i].Outcome, results[i].Error = "failed", &threadProposalFailed{Code: code, Message: o.Err.Error()}
		case o.Created:
			results[i].Outcome = "created"
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *Server) handleDeleteThreadAgentSetup(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	if err := s.orch.DeleteThreadAgentSetup(r.Context(), callerOf(r).threadOwner(), project, sourceReader(r)); err != nil {
		s.writeThreadAgentError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"project_id": project, "deleted": true})
}

func (s *Server) writeThreadAgentSetup(w http.ResponseWriter, r *http.Request, v *model.ThreadAgentSetup, started bool, err error) {
	if err != nil {
		s.writeThreadAgentError(w, r, err)
		return
	}
	status := http.StatusOK
	if started {
		status = http.StatusCreated
	}
	s.writeJSON(w, status, v)
}
