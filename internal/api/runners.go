package api

import (
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// --- remote runners ------------------------------------------------

func (s *Server) handleListRunners(w http.ResponseWriter, r *http.Request) {
	runners, err := s.orch.ListRunners(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"runners": runners})
}

func (s *Server) handleGetRunner(w http.ResponseWriter, r *http.Request) {
	runner, err := s.orch.GetRunner(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, runner)
}

// handleCreateRunner registers a runner and answers with its token, the
// only time the token is shown.
func (s *Server) handleCreateRunner(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.RunnerInput
	if !decode(w, r, &in) {
		return
	}
	created, err := s.orch.CreateRunner(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleUpdateRunner(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.RunnerInput
	if !decode(w, r, &in) {
		return
	}
	runner, err := s.orch.UpdateRunner(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, runner)
}

func (s *Server) handleDeleteRunner(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteRunner(r.Context(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// handleRotateRunnerToken replaces a runner's token and shows the new one
// once; the old one stops working at once.
func (s *Server) handleRotateRunnerToken(w http.ResponseWriter, r *http.Request) {
	rotated, err := s.orch.RotateRunnerToken(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusOK, rotated)
}

func (s *Server) handleRunnerAgentVersions(w http.ResponseWriter, r *http.Request) {
	versions, err := s.orch.RunnerAgentVersions(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"versions": versions})
}

// handleRunnerLimits answers a connected runner's own plan usage, the
// reading its queue holds use; ?refresh=1 asks the runner to read
// its providers again.
func (s *Server) handleRunnerLimits(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh")
	snap, err := s.orch.RunnerLimits(r.Context(), r.PathValue("id"), refresh == "1" || refresh == "true")
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, snap)
}

// handleRunnerFolders is GET /api/fs?runner_id=: one folder of a
// connected runner, for the picker of a project that runs there.
func (s *Server) handleRunnerFolders(w http.ResponseWriter, r *http.Request, runnerID string) {
	listing, err := s.orch.ListRunnerFolders(r.Context(), runnerID, strings.TrimSpace(r.URL.Query().Get("path")))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, listing)
}

// runnerConnectRequest reports whether a request is a runner's connect
// request, which its handler authenticates by the runner's own token.
func runnerConnectRequest(method, p string) bool {
	return method == http.MethodGet && p == tunnel.ConnectPath
}

// handleRunnerConnect takes a runner's connection: the runner's token in
// Authorization: Bearer, an upgrade to the runner protocol, and from then on
// HTTP/2 over the same connection with this server as the client
// (internal/tunnel). Only a runner token opens it; an operator or run token
// does not.
func (s *Server) handleRunnerConnect(w http.ResponseWriter, r *http.Request) {
	if s.orch != nil && s.orch.Offline() {
		s.writeError(w, orchestrator.ErrOffline)
		return
	}
	if !tunnel.Requested(r) {
		s.writeErrorCode(w, http.StatusUpgradeRequired, "upgrade_required", "connect with Upgrade: "+tunnel.Protocol)
		return
	}
	id, ok, err := s.orch.AuthenticateRunner(r.Context(), bearerToken(r))
	if err != nil {
		s.log.Warn("runner connect: check token", "err", err)
		s.writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", "could not check the runner token")
		return
	}
	if !ok {
		s.writeErrorCode(w, http.StatusUnauthorized, "unauthorized", "unknown runner token")
		return
	}
	// The hello is advisory: the runner's /v1/info answer, asked once the
	// connection is up, is what the orchestrator records.
	hello := tunnel.RequestHello(r)
	conn, err := tunnel.Accept(w, r)
	if err != nil {
		s.log.Warn("runner connect: upgrade", "runner", id, "err", err)
		return
	}
	// The connection now belongs to the orchestrator; this request ends.
	if err := s.orch.ConnectRunner(id, hello, conn); err != nil {
		s.log.Warn("runner connect", "runner", id, "err", err)
	}
}
