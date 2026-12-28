package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/userauth"
	"deltaagent.app/delta-agent/internal/webauthn"
)

// --- personal secrets and key slots ----------------------------------

// handleListMySecrets answers GET /api/me/secrets: the caller's personal
// secrets, never their values.
func (s *Server) handleListMySecrets(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	secrets, err := s.orch.ListOwnSecrets(r.Context(), c.user.ID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"secrets": secrets})
}

// personalSecretWriter is the signed-in person when they may keep personal
// secrets: an operator or admin. A viewer starts no task, so a personal
// secret would reach nothing; deleting one stays open to them.
func (s *Server) personalSecretWriter(w http.ResponseWriter, r *http.Request) (caller, bool) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return c, false
	}
	if userauth.RoleRank(c.role()) < userauth.RoleRank(userauth.RoleOperator) {
		s.writeErrorCode(w, http.StatusForbidden, "role_forbidden",
			"a viewer starts no task, so a personal secret would reach nothing; ask an admin for the operator role")
		return c, false
	}
	return c, true
}

// handleCreateMySecret answers POST /api/me/secrets.
func (s *Server) handleCreateMySecret(w http.ResponseWriter, r *http.Request) {
	c, ok := s.personalSecretWriter(w, r)
	if !ok {
		return
	}
	var in orchestrator.SecretInput
	if !decode(w, r, &in) {
		return
	}
	secret, err := s.orch.CreateOwnSecret(r.Context(), c.user.ID, in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, secret)
}

// handleUpdateMySecret answers PATCH /api/me/secrets/{id}.
func (s *Server) handleUpdateMySecret(w http.ResponseWriter, r *http.Request) {
	c, ok := s.personalSecretWriter(w, r)
	if !ok {
		return
	}
	var in orchestrator.SecretInput
	if !decode(w, r, &in) {
		return
	}
	secret, err := s.orch.UpdateOwnSecret(r.Context(), c.user.ID, r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, secret)
}

// handleDeleteMySecret answers DELETE /api/me/secrets/{id}.
func (s *Server) handleDeleteMySecret(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.orch.DeleteOwnSecret(r.Context(), c.user.ID, id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// handleSecretsKeyPasskeyOptions answers POST
// /api/me/secrets-key/passkey/options: a challenge for a passkey of the
// signed-in admin that opens the secrets key, or is to open it from now on.
func (s *Server) handleSecretsKeyPasskeyOptions(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	var body struct {
		Passkey string `json:"passkey"`
	}
	if !decode(w, r, &body) {
		return
	}
	challenge, err := s.orch.BeginKeyPasskey(r.Context(), c.user.ID, body.Passkey, s.passkeySite(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusOK, challenge)
}

// handleSecretsKeyPasskey answers POST /api/me/secrets-key/passkey: the
// passkey's answer opens a locked key, for a browser whose session outlived
// a restart, or, with the key open, lets the passkey open it from now on.
func (s *Server) handleSecretsKeyPasskey(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	var body struct {
		Flow       string                     `json:"flow"`
		Credential webauthn.AssertionResponse `json:"credential"`
	}
	if !decode(w, r, &body) {
		return
	}
	status, err := s.orch.FinishKeyPasskey(r.Context(), c.user.ID, s.passkeySite(r), body.Flow, body.Credential)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, status)
}

// handleUnlockMySecretsKey answers POST /api/me/secrets-key/unlock: a
// signed-in admin's password opens a locked secrets key, for a browser whose
// session outlived a restart. It counts against the same per-username limit
// as a sign-in, since it checks a password.
func (s *Server) handleUnlockMySecretsKey(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if !decode(w, r, &body) {
		return
	}
	key := c.user.Username
	now := time.Now()
	if wait := s.signIns.blocked(key, now); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		s.writeErrorCode(w, http.StatusTooManyRequests, "too_many_attempts", "too many wrong passwords for this account; try again later")
		return
	}
	select {
	case s.signIns.slots <- struct{}{}:
		defer func() { <-s.signIns.slots }()
	default:
		w.Header().Set("Retry-After", "1")
		s.writeErrorCode(w, http.StatusTooManyRequests, "too_many_attempts", "too many password checks at once; try again in a moment")
		return
	}
	status, err := s.orch.UnlockSecretsAs(r.Context(), c.user.ID, body.Password)
	if errors.Is(err, orchestrator.ErrInvalid) {
		s.signIns.failed(key, now)
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.signIns.succeeded(key)
	s.writeJSON(w, http.StatusOK, status)
}
