package api

import (
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/userauth"
)

// --- sign-in and user accounts ---------------------------------------

// authStatusView tells the SPA which sign-in screen to show, and who it is
// signed in as.
type authStatusView struct {
	// Required is set when a request must carry a credential: an operator
	// token is configured or a user account exists.
	Required bool `json:"required"`
	// Authenticated is set when this request's credential passed.
	Authenticated bool `json:"authenticated"`
	// Accounts is set when user accounts exist: the screen asks for a
	// username and password.
	Accounts bool `json:"accounts"`
	// TokenSignIn is set when the operator token is configured, so the
	// screen can offer it too.
	TokenSignIn bool `json:"token_sign_in"`
	// User is the signed-in person; nil for the operator token, an agent,
	// or with sign-in off.
	User *model.User `json:"user,omitempty"`
	// Role is what this caller may do: the user's role, or admin for the
	// operator token and with sign-in off. Empty when not authenticated and
	// for an agent.
	Role string `json:"role,omitempty"`
	// Via says how the request authenticated: session, api_token,
	// operator_token, run_token, or open (sign-in is off).
	Via string `json:"via,omitempty"`
	// Require is [auth] require: "any" or "strong".
	Require string `json:"require"`
	// Methods are the sign-in methods besides a password, once accounts
	// exist.
	Methods *authMethodsView `json:"methods,omitempty"`
}

// handleAuthStatus answers GET /api/auth/status.
func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	c, ok, err := s.identify(r)
	if throttled := (*throttledError)(nil); errors.As(err, &throttled) {
		err = nil // not signed in; the sign-in itself says why
	}
	if err != nil {
		s.log.Warn("auth status", "err", err)
		s.writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", "could not check the credential")
		return
	}
	accounts, required, err := s.signInRequired(r)
	if err != nil {
		s.writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", "could not check the credential")
		return
	}
	out := authStatusView{Required: required, Authenticated: ok, Accounts: accounts, TokenSignIn: s.authRequired()}
	if s.orch != nil {
		out.Require = s.orch.SignInPolicy()
		if accounts {
			out.Methods = s.authMethods(r)
		}
	}
	if ok {
		s.upgradeOperatorCookie(w, r, c)
		out.User = c.user
		out.Via = callerVia(c)
		if !c.task {
			out.Role = c.role()
		}
	}
	s.writeJSON(w, http.StatusOK, out)
}

func callerVia(c caller) string {
	switch {
	case c.task:
		return "run_token"
	case c.user != nil && c.session != "":
		return "session"
	case c.user != nil:
		return "api_token"
	case c.operator:
		return "operator_token"
	}
	return "open"
}

// signInLimiter slows password guessing: at most signInFailures failed
// sign-ins per username in signInWindow, and at most signInParallel password
// checks at once, so a flood of sign-ins cannot pin the CPU on the KDF.
type signInLimiter struct {
	mu       sync.Mutex
	failures map[string][]time.Time
	slots    chan struct{}
}

const (
	signInFailures = 5
	signInWindow   = 15 * time.Minute
	signInParallel = 4
)

func newSignInLimiter() *signInLimiter {
	return &signInLimiter{failures: make(map[string][]time.Time), slots: make(chan struct{}, signInParallel)}
}

// blocked reports how long the username must wait, zero when it may try.
func (l *signInLimiter) blocked(username string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	recent := l.recentLocked(username, now)
	if len(recent) < signInFailures {
		return 0
	}
	return recent[0].Add(signInWindow).Sub(now)
}

func (l *signInLimiter) recentLocked(username string, now time.Time) []time.Time {
	kept := l.failures[username][:0]
	for _, at := range l.failures[username] {
		if now.Sub(at) < signInWindow {
			kept = append(kept, at)
		}
	}
	if len(kept) == 0 {
		delete(l.failures, username)
		return nil
	}
	l.failures[username] = kept
	return kept
}

func (l *signInLimiter) failed(username string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// Bound the map: a flood of made-up names must not grow it forever.
	if len(l.failures) > 10_000 {
		clear(l.failures)
	}
	l.failures[username] = append(l.recentLocked(username, now), now)
}

func (l *signInLimiter) succeeded(username string) {
	l.mu.Lock()
	delete(l.failures, username)
	l.mu.Unlock()
}

// handleAuthLogin answers POST /api/auth/login: a username and password for
// a session cookie.
func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decode(w, r, &body) {
		return
	}
	accounts, _, err := s.signInRequired(r)
	if err != nil {
		s.writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", "could not check the credential")
		return
	}
	if !accounts {
		s.writeErrorCode(w, http.StatusConflict, "no_accounts", "no user account exists yet; sign in with the operator token")
		return
	}
	key, err := userauth.NormalizeUsername(body.Username)
	if err != nil {
		key = "?" // every malformed name shares one bucket
	}
	now := time.Now()
	if wait := s.signIns.blocked(key, now); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		s.writeErrorCode(w, http.StatusTooManyRequests, "too_many_attempts", "too many failed sign-ins for this username; try again later")
		return
	}
	select {
	case s.signIns.slots <- struct{}{}:
		defer func() { <-s.signIns.slots }()
	default:
		w.Header().Set("Retry-After", "1")
		s.writeErrorCode(w, http.StatusTooManyRequests, "too_many_attempts", "too many sign-ins at once; try again in a moment")
		return
	}
	res, err := s.orch.SignInWithPassword(r.Context(), orchestrator.PasswordSignIn{
		Username: body.Username, Password: body.Password, UserAgent: r.UserAgent(), Site: s.passkeySite(r),
	})
	if errors.Is(err, orchestrator.ErrSignIn) {
		s.signIns.failed(key, now)
		s.writeErrorCode(w, http.StatusUnauthorized, "unauthorized", "the username or password is wrong")
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.signIns.succeeded(key)
	if res.SecondFactor != nil {
		w.Header().Set("Cache-Control", "no-store")
		s.writeJSON(w, http.StatusOK, secondFactorView{SecondFactor: res.SecondFactor})
		return
	}
	// A browser signing in again leaves its earlier session behind.
	if old := sessionCookie(r); old != "" {
		_ = s.orch.SignOut(r.Context(), old)
	}
	s.setSessionCookie(w, r, res.Token)
	s.writeJSON(w, http.StatusOK, map[string]any{"user": res.User})
}

// handleAuthLogout answers POST /api/auth/logout: it ends the browser's
// session and drops both sign-in cookies.
func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if !decode(w, r, &body) {
		return
	}
	if session := sessionCookie(r); session != "" && s.orch != nil {
		if err := s.orch.SignOut(r.Context(), session); err != nil {
			s.writeError(w, err)
			return
		}
	}
	s.endOperatorCookie(r)
	secure := s.cookieSecure(r)
	for _, name := range []string{sessionCookieName, authCookieName} {
		http.SetCookie(w, &http.Cookie{
			Name: name, Value: "", Path: "/", MaxAge: -1,
			HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: secure,
		})
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(orchestrator.SessionLifetime / time.Second),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   s.cookieSecure(r),
	})
}

// cookieSecure says whether a sign-in cookie set for r is Secure: the
// request came over https (directly or through a proxy that says so), or
// it names an https public_url's host.
func (s *Server) cookieSecure(r *http.Request) bool {
	return requestScheme(r) == "https" || s.viaPublicHTTPS(r)
}

// handleListUsers answers GET /api/users (admin).
func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.orch.ListUsersWithMethods(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

// handleUserDirectory answers GET /api/users/directory: every account by
// name, for whoever is signed in.
func (s *Server) handleUserDirectory(w http.ResponseWriter, r *http.Request) {
	dir, err := s.orch.UserDirectory(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"users": dir})
}

// handleCreateUser answers POST /api/users (admin). The first account
// switches sign-in on, so the browser that made it is signed in as it.
func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.CreateUserInput
	if !decode(w, r, &in) {
		return
	}
	first := !callerOf(r).accounts
	u, err := s.orch.CreateUser(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if first {
		token, err := s.orch.OpenSession(r.Context(), u.ID, r.UserAgent())
		if err != nil {
			s.writeError(w, err)
			return
		}
		s.setSessionCookie(w, r, token)
	}
	s.writeJSON(w, http.StatusCreated, u)
}

// handleUpdateUser answers PATCH /api/users/{id} (admin).
func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.UpdateUserInput
	if !decode(w, r, &in) {
		return
	}
	u, err := s.orch.UpdateUser(r.Context(), r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, u)
}

// handleDeleteUser answers DELETE /api/users/{id} (admin).
func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.orch.DeleteUser(r.Context(), id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// signedInUser is the request's user, or a 400 no_account written for a
// credential that is not a person's account (the operator token, sign-in
// off).
func (s *Server) signedInUser(w http.ResponseWriter, r *http.Request) (caller, bool) {
	c := callerOf(r)
	if c.user == nil {
		s.writeErrorCode(w, http.StatusBadRequest, "no_account",
			"this request is not signed in to a user account: the operator token and an instance without accounts have none")
		return c, false
	}
	return c, true
}

// handleGetMe answers GET /api/me, with the account's sign-in methods.
func (s *Server) handleGetMe(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	u, err := s.orch.OwnAccount(r.Context(), c.user.ID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, u)
}

// handleUpdateMe answers PATCH /api/me: the user's own display name.
func (s *Server) handleUpdateMe(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	var in orchestrator.UpdateOwnProfileInput
	if !decode(w, r, &in) {
		return
	}
	u, err := s.orch.UpdateOwnProfile(r.Context(), c.user.ID, in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, u)
}

// handleChangeMyPassword answers POST /api/me/password. Every session of the
// account ends; the browser that asked gets a new one.
func (s *Server) handleChangeMyPassword(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	var in struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if !decode(w, r, &in) {
		return
	}
	token, err := s.orch.ChangeOwnPassword(r.Context(), c.user.ID, in.Current, in.New, r.UserAgent())
	if err != nil {
		s.writeError(w, err)
		return
	}
	if c.session != "" {
		s.setSessionCookie(w, r, token)
	} else {
		// A personal token asked: no browser to keep signed in.
		_ = s.orch.SignOut(r.Context(), token)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleListMySessions answers GET /api/me/sessions.
func (s *Server) handleListMySessions(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	sessions, err := s.orch.ListOwnSessions(r.Context(), c.user.ID, c.session)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

// handleEndMySession answers DELETE /api/me/sessions/{id}.
func (s *Server) handleEndMySession(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.orch.EndOwnSession(r.Context(), c.user.ID, id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// handleEndOtherSessions answers POST /api/me/sessions/sign-out-others.
func (s *Server) handleEndOtherSessions(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	var body struct{}
	if !decode(w, r, &body) {
		return
	}
	n, err := s.orch.EndOtherSessions(r.Context(), c.user.ID, c.session)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"ended": n})
}

// handleListMyTokens answers GET /api/me/tokens.
func (s *Server) handleListMyTokens(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	tokens, err := s.orch.ListOwnTokens(r.Context(), c.user.ID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
}

// handleCreateMyToken answers POST /api/me/tokens. The token is in this
// response only.
func (s *Server) handleCreateMyToken(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	var in orchestrator.CreateTokenInput
	if !decode(w, r, &in) {
		return
	}
	created, err := s.orch.CreateOwnToken(r.Context(), c.user.ID, in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusCreated, created)
}

// handleRevokeMyToken answers DELETE /api/me/tokens/{id}.
func (s *Server) handleRevokeMyToken(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.orch.RevokeOwnToken(r.Context(), c.user.ID, id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}
