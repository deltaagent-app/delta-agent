package api

import "net/http"

// handleListAgentNotices lists the one-time warnings of the agents that an
// admin can accept for the whole server, with who accepted each and when.
func (s *Server) handleListAgentNotices(w http.ResponseWriter, r *http.Request) {
	notices, err := s.orch.AgentNotices(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"notices": notices})
}

// handleSetAgentNotice accepts a warning for the whole server, or takes the
// acceptance back.
func (s *Server) handleSetAgentNotice(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Accepted *bool `json:"accepted"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Accepted == nil {
		s.writeErrorCode(w, http.StatusBadRequest, "invalid", "accepted is required")
		return
	}
	notice, err := s.orch.SetAgentNotice(r.Context(), r.PathValue("id"), *in.Accepted)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, notice)
}
