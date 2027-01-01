package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// --- schedules -------------------------------------------------------------

func (s *Server) handleListSchedules(w http.ResponseWriter, r *http.Request) {
	schedules, err := s.orch.ListSchedules(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"schedules": schedules})
}

func (s *Server) handleCreateSchedule(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ScheduleInput
	if !decode(w, r, &in) {
		return
	}
	schedule, err := s.orch.CreateScheduleAs(r.Context(), requestCaller(r), projectID(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, schedule)
}

// handlePreviewSchedule answers when a cadence would run, by the
// scheduler's own rules, so the editor never computes it a second way.
func (s *Server) handlePreviewSchedule(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.SchedulePreviewInput
	if !decode(w, r, &in) {
		return
	}
	preview, err := s.orch.PreviewSchedule(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, preview)
}

func (s *Server) handleGetSchedule(w http.ResponseWriter, r *http.Request) {
	schedule, err := s.orch.GetSchedule(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, schedule)
}

func (s *Server) handleUpdateSchedule(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ScheduleInput
	if !decode(w, r, &in) {
		return
	}
	schedule, err := s.orch.UpdateScheduleAs(r.Context(), requestCaller(r), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, schedule)
}

func (s *Server) handleDeleteSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteSchedule(r.Context(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleRunSchedule(w http.ResponseWriter, r *http.Request) {
	schedule, task, err := s.orch.RunScheduleNowAs(r.Context(), requestCaller(r), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"schedule": schedule, "task": task})
}

func (s *Server) handlePauseSchedule(w http.ResponseWriter, r *http.Request) {
	schedule, err := s.orch.PauseSchedule(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, schedule)
}

func (s *Server) handleResumeSchedule(w http.ResponseWriter, r *http.Request) {
	schedule, err := s.orch.ResumeScheduleAs(r.Context(), requestCaller(r), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, schedule)
}
