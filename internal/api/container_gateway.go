package api

import (
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// ContainerHandler is Delta Agent's API as a task container reaches it, through
// its run's gateway (internal/egress, served by the orchestrator on a socket
// mounted into the container). It takes nothing but a live run token of
// taskID: the operator's token and cookie are dropped from the request, so a
// caller here is always the task's agent, with an agent's limits (human
// gates, its own task's secrets). /api/health alone answers without a token,
// as on the main listener, so an agent can tell a missing API from a refused
// credential. Paths outside /api/ are not served. An empty taskID takes the
// run token of any task, for a gateway no single task owns.
func (s *Server) ContainerHandler(taskID string) http.Handler {
	next := s.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			s.writeErrorCode(w, http.StatusNotFound, "not_found", "the container gateway serves Delta Agent's API under /api/ only")
			return
		}
		r = r.Clone(r.Context())
		runToken := containerRunToken(r)
		// Only the run token goes on: no operator token, no session cookie.
		r.Header.Del("Cookie")
		r.Header.Del("X-Platform-Token")
		r.Header.Del("Authorization")
		if runToken != "" {
			r.Header.Set("Authorization", "Bearer "+runToken)
		}
		if r.URL.Path == "/api/health" {
			next.ServeHTTP(w, r)
			return
		}
		if runToken == "" {
			s.writeErrorCode(w, http.StatusUnauthorized, "unauthorized",
				"the container gateway takes this task's run token: Authorization: Bearer $DELTA_AGENT_TOKEN")
			return
		}
		owner, valid, err := s.orch.RunTokenTask(r.Context(), runToken)
		if err != nil {
			s.log.Warn("container gateway: resolve run token", "err", err)
			s.writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", "could not check the credential")
			return
		}
		if !valid {
			s.writeErrorCode(w, http.StatusUnauthorized, "unauthorized", "the run token is unknown or its run has ended")
			return
		}
		if taskID != "" && owner != taskID {
			s.writeErrorCode(w, http.StatusForbidden, "task_scope", "this container's gateway takes its own task's run token only")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// containerRunToken is the first run token the request presents, in the
// Authorization or X-Platform-Token header; cookies never carry one.
func containerRunToken(r *http.Request) string {
	if h := strings.TrimSpace(r.Header.Get("Authorization")); h != "" {
		if scheme, token, ok := strings.Cut(h, " "); ok && strings.EqualFold(scheme, "bearer") {
			if token = strings.TrimSpace(token); orchestrator.IsRunToken(token) {
				return token
			}
		}
	}
	if token := strings.TrimSpace(r.Header.Get("X-Platform-Token")); orchestrator.IsRunToken(token) {
		return token
	}
	return ""
}
