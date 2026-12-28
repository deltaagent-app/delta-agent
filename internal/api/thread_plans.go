package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// maxPlanBody covers a plan at its limits, as JSON escapes it.
const maxPlanBody = 256 << 10

// handleEditThreadPlan answers PUT /api/threads/{id}/plans/{plan}: the owner
// replaces the outline of a draft.
func (s *Server) handleEditThreadPlan(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.PlanEdit
	if !decodeStrict(w, r, &in, maxPlanBody) {
		return
	}
	plan, err := s.orch.EditThreadPlan(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), r.PathValue("plan"), in, sourceReader(r))
	s.writePlan(w, plan, err)
}

// handleApproveThreadPlan answers POST /api/threads/{id}/plans/{plan}/approve:
// the owner has the issues of a draft created, and its new project first.
func (s *Server) handleApproveThreadPlan(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.PlanApproval
	if !decodeStrict(w, r, &in, 4<<10) {
		return
	}
	plan, err := s.orch.ApproveThreadPlan(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), r.PathValue("plan"), in, sourceReader(r))
	s.writePlan(w, plan, err)
}

// handleSetThreadPlanStarts answers POST /api/threads/{id}/plans/{plan}/starts:
// the owner lets the work of a created plan start by itself, or stops that.
func (s *Server) handleSetThreadPlanStarts(w http.ResponseWriter, r *http.Request) {
	var in struct {
		On *bool `json:"on"`
	}
	if !decodeStrict(w, r, &in, 4<<10) {
		return
	}
	if in.On == nil {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "on is required")
		return
	}
	plan, err := s.orch.SetThreadPlanStarts(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), r.PathValue("plan"), *in.On, sourceReader(r))
	s.writePlan(w, plan, err)
}

// handleDiscardThreadPlan answers DELETE /api/threads/{id}/plans/{plan}.
func (s *Server) handleDiscardThreadPlan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("plan")
	if err := s.orch.DiscardThreadPlan(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) writePlan(w http.ResponseWriter, plan *model.AgentPlan, err error) {
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, plan)
}
