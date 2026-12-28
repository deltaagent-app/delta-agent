package api

import "net/http"

// handleListPullRequests lists the pull and merge requests a project's tasks
// opened, with each one's last read status. Database only; it never runs a CLI.
func (s *Server) handleListPullRequests(w http.ResponseWriter, r *http.Request) {
	report, err := s.orch.PullRequests(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, report)
}

// handlePullRequestStatus reads one of the project's requests from its
// provider through gh, glab or az. Read-only; refresh=1 skips the cache.
func (s *Server) handlePullRequestStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.orch.PullRequestStatus(r.Context(), projectID(r),
		r.URL.Query().Get("url"), queryFlag(r, "refresh"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, status)
}

// handlePullRequestStatuses reads several of the project's requests, one url
// parameter each, sharing provider calls. Read-only; refresh=1 skips the cache.
func (s *Server) handlePullRequestStatuses(w http.ResponseWriter, r *http.Request) {
	report, err := s.orch.PullRequestStatuses(r.Context(), projectID(r),
		r.URL.Query()["url"], queryFlag(r, "refresh"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, report)
}
