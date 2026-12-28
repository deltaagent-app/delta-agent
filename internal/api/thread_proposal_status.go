package api

import "net/http"

// handleListThreadProposals answers what became of the proposals the owner
// filed from a thread: key, project and the issue as it is now. Only the
// thread's owner reads it, and only for projects they still reach: after
// losing access to one, its proposals carry their key and time alone. The
// newest orchestrator.MaxThreadProposalStatuses at most.
func (s *Server) handleListThreadProposals(w http.ResponseWriter, r *http.Request) {
	list, err := s.orch.ThreadProposalStatuses(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"),
		func(project string) bool { return reaches(r, project) })
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, list)
}
