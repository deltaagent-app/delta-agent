package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
)

// --- rubrics ---------------------------------------------------------------

func (s *Server) handleListRubrics(w http.ResponseWriter, r *http.Request) {
	rubrics, err := s.orch.ListRubrics(r.Context(), projectID(r),
		queryFlag(r, "include_archived"), r.URL.Query().Get("q"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"rubrics": rubrics})
}

func (s *Server) handleCreateRubric(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.RubricInput
	if !decode(w, r, &in) {
		return
	}
	rubric, err := s.orch.CreateRubric(r.Context(), projectID(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, rubric)
}

func (s *Server) handleGetRubric(w http.ResponseWriter, r *http.Request) {
	rubric, err := s.orch.GetRubric(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, rubric)
}

func (s *Server) handleUpdateRubric(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.RubricInput
	if !decode(w, r, &in) {
		return
	}
	rubric, err := s.orch.UpdateRubric(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, rubric)
}

func (s *Server) handleDeleteRubric(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteRubric(r.Context(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleSetRubricCheck(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.RubricCheckInput
	if !decode(w, r, &in) {
		return
	}
	task, err := s.orch.SetRubricCheck(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, task)
}

// --- learnings -------------------------------------------------------------

func (s *Server) handleListLearnings(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	learnings, err := s.orch.ListLearnings(r.Context(), store.LearningFilter{
		ProjectID: projectID(r),
		TaskID:    q.Get("task_id"),
		ProfileID: q.Get("profile_id"),
		Status:    q.Get("status"),
		Kind:      q.Get("kind"),
		Limit:     queryInt(r, "limit", 200),
	})
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"learnings": learnings})
}

func (s *Server) handleTaskLearnings(w http.ResponseWriter, r *http.Request) {
	learnings, err := s.orch.TaskLearnings(r.Context(), r.PathValue("id"), r.URL.Query().Get("status"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"learnings": learnings})
}

func (s *Server) handleAcceptLearning(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.AcceptLearningInput
	if !decode(w, r, &in) {
		return
	}
	result, err := s.orch.AcceptLearning(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleDismissLearning(w http.ResponseWriter, r *http.Request) {
	learning, err := s.orch.DismissLearning(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, learning)
}
