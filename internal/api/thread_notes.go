package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// Notes of an agent in Agent mode: human-only, and each person's own. {agent}
// is "builtin" for the built-in Agent. Which agent and notes the caller gets
// is decided in internal/orchestrator/thread_notes.go.

func (s *Server) handleListAgentNotes(w http.ResponseWriter, r *http.Request) {
	notes, err := s.orch.AgentNotes(r.Context(), callerOf(r).threadOwner(), r.PathValue("agent"), sourceReader(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, notes)
}

// handleSwitchAgentNotes answers PATCH /api/thread-agents/{agent}/notes:
// whether the agent keeps and uses notes for the caller.
func (s *Server) handleSwitchAgentNotes(w http.ResponseWriter, r *http.Request) {
	var in struct {
		On *bool `json:"on"`
	}
	if !decodeStrict(w, r, &in, 4<<10) {
		return
	}
	if in.On == nil {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid_input", "specify on")
		return
	}
	notes, err := s.orch.SetAgentNotes(r.Context(), callerOf(r).threadOwner(), r.PathValue("agent"), *in.On, sourceReader(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, notes)
}

func (s *Server) handleDeleteAgentNotes(w http.ResponseWriter, r *http.Request) {
	n, err := s.orch.DeleteAgentNotes(r.Context(), callerOf(r).threadOwner(), r.PathValue("agent"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": n})
}

// handleUpdateAgentNote answers PATCH /api/thread-agents/{agent}/notes/{note}.
// A project the note does not name yet is checked as a new link is.
func (s *Server) handleUpdateAgentNote(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.AgentNotePatch
	if !decodeStrict(w, r, &in, 16<<10) {
		return
	}
	n, err := s.orch.UpdateAgentNote(r.Context(), callerOf(r).threadOwner(), r.PathValue("agent"), r.PathValue("note"), in, sourceReader(r))
	if err != nil {
		s.writeThreadAgentError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, n)
}

func (s *Server) handleDeleteAgentNote(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("note")
	if err := s.orch.DeleteAgentNote(r.Context(), callerOf(r).threadOwner(), r.PathValue("agent"), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": id, "deleted": true})
}
