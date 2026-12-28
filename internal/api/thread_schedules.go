package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// Schedules of private Agent threads: human-only (the /api/threads/** gate)
// and owner-only, as the thread itself. They carry no project's work, only
// the person's own question; a run reads the projects its owner reaches
// then (internal/orchestrator/thread_schedules.go).

// maxScheduleBody fits an 8 KiB question with JSON escaping.
const maxScheduleBody = 64 << 10

// handleListAgentSchedules answers GET /api/threads/{id}/schedules, and GET
// /api/threads/schedules for every thread of the caller.
func (s *Server) handleListAgentSchedules(w http.ResponseWriter, r *http.Request) {
	list, err := s.orch.ListAgentSchedules(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"schedules": list})
}

func (s *Server) handleCreateAgentSchedule(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.AgentScheduleInput
	if !decodeStrict(w, r, &in, maxScheduleBody) {
		return
	}
	// The reader carries the person's timezone, the schedule's default.
	ctx := orchestrator.WithSourceReader(r.Context(), sourceReader(r))
	v, err := s.orch.CreateAgentSchedule(ctx, callerOf(r).threadOwner(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, v)
}

func (s *Server) handleUpdateAgentSchedule(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.AgentScheduleInput
	if !decodeStrict(w, r, &in, maxScheduleBody) {
		return
	}
	v, err := s.orch.UpdateAgentSchedule(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), r.PathValue("schedule"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleDeleteAgentSchedule(w http.ResponseWriter, r *http.Request) {
	schedule := r.PathValue("schedule")
	if err := s.orch.DeleteAgentSchedule(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), schedule); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": schedule, "deleted": true})
}

// handleRunAgentSchedule answers POST .../run: the schedule runs now, with
// the caller's access, and keeps its next run.
func (s *Server) handleRunAgentSchedule(w http.ResponseWriter, r *http.Request) {
	ctx := orchestrator.WithSourceReader(r.Context(), sourceReader(r))
	v, err := s.orch.RunAgentSchedule(ctx, callerOf(r).threadOwner(), r.PathValue("id"), r.PathValue("schedule"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, v)
}
