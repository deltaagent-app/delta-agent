package api

import (
	"errors"
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// Work sources of private Agent threads. The API resolves the caller
// (membership and the role it gives in each project); the orchestrator
// re-checks archived state and module switches and assembles the data; the
// store queries. See internal/orchestrator/thread_sources.go.

// sourceReader is the request's caller as Work sources see them: a project
// is readable when the caller's role there may read it, which is every
// project for an account not limited to some; ranges are cut in their zone.
func sourceReader(r *http.Request) orchestrator.SourceReader {
	c := callerOf(r)
	return orchestrator.SourceReader{
		Reaches: func(project string) bool {
			role, ok := c.projectRole(project)
			return ok && roleAllows(role, http.MethodGet, "/api/projects/"+project+"/insights")
		},
		CreatesProjects: !c.limited() && roleAllows(c.role(), http.MethodPost, "/api/projects"),
		ChangesChecks:   !c.limited() && roleAllows(c.role(), http.MethodPost, "/api/checks"),
		ChangesProjects: !c.limited() && roleAllows(c.role(), http.MethodPatch, "/api/projects/id"),
		Administers: !c.limited() && roleAllows(c.role(), http.MethodPost, "/api/secrets") &&
			roleAllows(c.role(), http.MethodPost, "/api/connections"),
		DeletesWork: roleAllows(c.role(), http.MethodDelete, "/api/tasks/id"),
		SignedIn:    c.signedIn,
		Person:      personOf(r),
		Zone:        personZone(r),
	}
}

// handleSetThreadSources answers PUT /api/threads/{id}/sources: the owner's
// selection of projects and a date range; no projects clears it. A project
// the caller does not read is refused as such, never stored.
func (s *Server) handleSetThreadSources(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ThreadSourcesInput
	if !decodeStrict(w, r, &in, 16<<10) {
		return
	}
	view, err := s.orch.SetThreadSources(r.Context(), callerOf(r).threadOwner(), r.PathValue("id"), in, sourceReader(r))
	if errors.Is(err, orchestrator.ErrNotFound) && callerOf(r).limited() {
		s.refuseProject(w, callerOf(r), msgNotMember)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, view)
}
