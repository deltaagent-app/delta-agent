package api

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// --- connections -------------------------------------------------------------

func (s *Server) handleListConnections(w http.ResponseWriter, r *http.Request) {
	conns, err := s.orch.ListConnections(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"connections": conns})
}

func (s *Server) handleCreateConnection(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ConnectionInput
	if !decode(w, r, &in) {
		return
	}
	conn, err := s.orch.CreateConnection(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, conn)
}

func (s *Server) handleConnectionCatalog(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, s.orch.ConnectionCatalog())
}

func (s *Server) handleCreateConnectionFromTemplate(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ConnectorSetupInput
	if !decode(w, r, &in) {
		return
	}
	conn, err := s.orch.CreateConnectionFromTemplate(r.Context(), r.PathValue("template"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, conn)
}

func (s *Server) handleGetConnection(w http.ResponseWriter, r *http.Request) {
	conn, err := s.orch.GetConnection(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, conn)
}

func (s *Server) handleUpdateConnection(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.ConnectionInput
	if !decode(w, r, &in) {
		return
	}
	conn, err := s.orch.UpdateConnection(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, conn)
}

func (s *Server) handleDeleteConnection(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteConnection(r.Context(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleProjectConnection(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		s.writeCodedError(w, http.StatusBadRequest, "invalid_input", "enabled is required")
		return
	}
	conn, err := s.orch.SetProjectConnection(r.Context(), r.PathValue("id"), r.PathValue("connection_id"), *in.Enabled)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, conn)
}

// --- secrets -----------------------------------------------------------------

// handleListSecrets answers the project's own secrets and the shared ones
// that reach it, or with ?shared=true every shared secret.
func (s *Server) handleListSecrets(w http.ResponseWriter, r *http.Request) {
	if queryFlag(r, "shared") {
		secrets, err := s.orch.ListSharedSecrets(r.Context())
		if err != nil {
			s.writeError(w, err)
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]any{"secrets": secrets})
		return
	}
	list, err := s.orch.ProjectSecrets(r.Context(), projectID(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, list)
}

// handleSecretsKey reports whether the secrets key is locked, whether it is
// protected from the agents, and whether the caller's own password or passkey
// opens it. It never opens or returns anything sealed.
func (s *Server) handleSecretsKey(w http.ResponseWriter, r *http.Request) {
	userID := ""
	if c := callerOf(r); c.user != nil {
		userID = c.user.ID
	}
	s.writeJSON(w, http.StatusOK, s.orch.SecretsKeyFor(r.Context(), userID))
}

func (s *Server) handleCreateSecret(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.SecretInput
	if !decode(w, r, &in) {
		return
	}
	secret, err := s.orch.CreateSecret(r.Context(), projectID(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, secret)
}

func (s *Server) handleGetSecret(w http.ResponseWriter, r *http.Request) {
	secret, err := s.orch.GetSecret(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, secret)
}

func (s *Server) handleUpdateSecret(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.SecretInput
	if !decode(w, r, &in) {
		return
	}
	secret, err := s.orch.UpdateSecret(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, secret)
}

func (s *Server) handleDeleteSecret(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteSecret(r.Context(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleTaskSecrets(w http.ResponseWriter, r *http.Request) {
	secrets, err := s.orch.TaskSecrets(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"secrets": secrets})
}

// handleReadTaskSecret answers the bare value so a shell can substitute it
// directly. It is never cached and never logged.
func (s *Server) handleReadTaskSecret(w http.ResponseWriter, r *http.Request) {
	value, err := s.orch.ReadTaskSecret(r.Context(), requestCaller(r), r.PathValue("id"), r.PathValue("name"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte(value)); err != nil {
		s.log.Debug("write secret", "err", err)
	}
}

func (s *Server) handleRequestTaskSecret(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Reason string `json:"reason"`
	}
	if !decode(w, r, &in) {
		return
	}
	access, created, err := s.orch.RequestTaskSecret(r.Context(), r.PathValue("id"), r.PathValue("name"), in.Reason)
	if err != nil {
		s.writeError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	s.writeJSON(w, status, access)
}

func (s *Server) secretDecisionHandler(decision string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct{}
		if !decode(w, r, &in) {
			return
		}
		out, err := s.orch.DecideSecretRequest(r.Context(), r.PathValue("id"), decision)
		if err != nil {
			s.writeError(w, err)
			return
		}
		s.writeJSON(w, http.StatusOK, out)
	}
}
