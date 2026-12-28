package api

import (
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// handleHandbackPreview composes the outcome of the parent's subtasks named in
// ?subtasks=id,id (comma-separated or repeated) without sending anything.
// ?add_ready=1 adds the parent's other ready subtasks to the named ones.
func (s *Server) handleHandbackPreview(w http.ResponseWriter, r *http.Request) {
	var ids []string
	for _, raw := range r.URL.Query()["subtasks"] {
		for _, id := range strings.Split(raw, ",") {
			if id = strings.TrimSpace(id); id != "" {
				ids = append(ids, id)
			}
		}
	}
	addReady := r.URL.Query().Get("add_ready")
	preview, err := s.orch.HandbackPreview(r.Context(), r.PathValue("id"), ids, addReady == "1" || addReady == "true")
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, preview)
}

// handleHandback sends the subtasks' outcome (or the human's edit of it) to
// the parent's live agent. It is a human gate: agents never call it.
func (s *Server) handleHandback(w http.ResponseWriter, r *http.Request) {
	var body orchestrator.HandbackInput
	if !decode(w, r, &body) {
		return
	}
	result, err := s.orch.SendHandback(r.Context(), r.PathValue("id"), body)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}
