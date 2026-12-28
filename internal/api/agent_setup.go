package api

import "net/http"

// --- project setup ---------------------------------------------------------
//
// Project setup proposed named agents, which were archived. Its sessions stay
// readable; starting or applying one is refused with where agents are made now.

func (s *Server) handleCurrentAgentSetup(w http.ResponseWriter, r *http.Request) {
	setup, err := s.orch.CurrentAgentSetup(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"setup": setup})
}

// handleRefusedAgentSetup answers starting a scan and applying one.
func (s *Server) handleRefusedAgentSetup(w http.ResponseWriter, _ *http.Request) {
	s.writeError(w, s.orch.RefuseAgentSetup())
}

func (s *Server) handleGetAgentSetup(w http.ResponseWriter, r *http.Request) {
	setup, err := s.orch.GetAgentSetup(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, setup)
}

func (s *Server) handleDiscardAgentSetup(w http.ResponseWriter, r *http.Request) {
	setup, err := s.orch.DiscardAgentSetup(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, setup)
}
