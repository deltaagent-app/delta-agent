package api

import "net/http"

// handleUpdates returns the current release-check status.
func (s *Server) handleUpdates(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, s.orch.UpdateStatus())
}

// handleCheckUpdates performs a manual release check. Admin and human-gated;
// offline mode refuses with 409 network_offline. A network or parse failure is
// recorded in the returned status's last_error.
func (s *Server) handleCheckUpdates(w http.ResponseWriter, r *http.Request) {
	status, err := s.orch.CheckUpdates(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, status)
}

// handleWhatsNew returns the embedded release notes for the running version
// and whether they are unseen.
func (s *Server) handleWhatsNew(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, s.orch.WhatsNew())
}

// handleMarkWhatsNewSeen acknowledges the running version's release notes.
func (s *Server) handleMarkWhatsNewSeen(w http.ResponseWriter, r *http.Request) {
	wn, err := s.orch.MarkWhatsNewSeen(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, wn)
}
