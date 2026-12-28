package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/userauth"
)

const (
	// authCookieName is the HttpOnly cookie the SPA receives after presenting
	// the operator token or a sign-in link's code: an operator session, for
	// 30 days. EventSource cannot set headers, so the cookie is what keeps
	// SSE authenticated. A cookie from before sessions holds the token
	// itself; GET /api/auth/status replaces it.
	authCookieName = "platform_token"
	// sessionCookieName holds a user's sign-in session, the same
	// way: HttpOnly, SameSite=Strict, 30 days.
	sessionCookieName = "platform_session"
)

// authRequired reports whether a token was configured. User accounts ask
// for a sign-in too: signInRequired covers both.
func (s *Server) authRequired() bool { return len(s.operatorHash()) > 0 }

// operatorHash is the SHA-256 of the operator's token, nil without one. A new
// token replaces it while the server runs (handleNewOperatorToken).
func (s *Server) operatorHash() []byte {
	if h := s.tokenHash.Load(); h != nil {
		return *h
	}
	return nil
}

func (s *Server) setOperatorHash(hash []byte) { s.tokenHash.Store(&hash) }

// operatorSHA is operatorHash as the store keeps it, in hex.
func (s *Server) operatorSHA() string { return hex.EncodeToString(s.operatorHash()) }

// signInRequired reports whether a request must present a credential: an
// operator token is configured, or a user account exists.
func (s *Server) signInRequired(r *http.Request) (accounts, required bool, err error) {
	if s.orch != nil {
		if accounts, err = s.orch.AccountsEnabled(r.Context()); err != nil {
			return false, true, err
		}
	}
	return accounts, accounts || s.authRequired(), nil
}

// operatorTokenHash is the SHA-256 the server checks presented tokens
// against: of token when set, else decoded from tokenSHA256 (config validated
// it). Nil, or an undecodable hash, disables auth.
func operatorTokenHash(token, tokenSHA256 string) []byte {
	if token != "" {
		sum := sha256.Sum256([]byte(token))
		return sum[:]
	}
	if sum, err := hex.DecodeString(strings.TrimSpace(tokenSHA256)); err == nil && len(sum) == sha256.Size {
		return sum
	}
	return nil
}

// operatorToken reports, in constant time, whether candidate is the
// operator's token.
func (s *Server) operatorToken(candidate string) bool {
	if !s.authRequired() {
		return false
	}
	sum := sha256.Sum256([]byte(candidate))
	return subtle.ConstantTimeCompare(sum[:], s.operatorHash()) == 1
}

// throttledError refuses an operator token without comparing it: the client
// presented too many wrong ones.
type throttledError struct{ wait time.Duration }

func (e *throttledError) Error() string { return "too many wrong operator tokens" }

// checkOperatorToken reports whether candidate is the operator's token, and
// charges a wrong one to r's client. A client past the limit gets a
// *throttledError for any token, the right one included: anything else would
// tell it which guess was right.
func (s *Server) checkOperatorToken(r *http.Request, candidate string) (bool, error) {
	keys, now := tokenGuessKeys(r), time.Now()
	if wait := s.tokenGuesses.blocked(keys, now); wait > 0 {
		return false, &throttledError{wait: wait}
	}
	if s.operatorToken(candidate) {
		return true, nil
	}
	s.tokenGuesses.failed(keys, candidate, now)
	return false, nil
}

// writeThrottled answers a *throttledError and reports whether err was one.
func (s *Server) writeThrottled(w http.ResponseWriter, err error) bool {
	var t *throttledError
	if !errors.As(err, &t) {
		return false
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(t.wait.Seconds())+1))
	s.writeErrorCode(w, http.StatusTooManyRequests, "too_many_attempts",
		"too many wrong operator tokens from this address; try again later, or run `delta-agent token url` where the server runs for a sign-in link")
	return true
}

// guard applies CSRF/origin checks to mutating API requests and the optional
// token gate to every API path except health, metrics and the auth endpoints.
// The SPA itself is never gated so the token screen can load.
//
// The path is validated before any routing decision. The middleware and
// http.ServeMux must agree on which path is being protected: cleaning the path
// here would let it classify /api/tasks/..%2f..%2fhealth as /health while the
// router (which matches the escaped path) still dispatches the API route.
// Non-canonical paths and encoded separators are therefore rejected with 400.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Responses differ by Origin, so caches must key on it.
		w.Header().Add("Vary", "Origin")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("X-API-Version", strconv.Itoa(apiMajorVersion))
		}
		requestPath, ok := canonicalRequestPath(r)
		if !ok {
			s.writeErrorCode(w, http.StatusBadRequest, "invalid_path", "request path is not canonical")
			return
		}
		if strings.HasPrefix(requestPath, "/api/") {
			// DNS rebinding: a remote page can make the browser send its own
			// Host to a loopback server. Only a known host may reach the API;
			// the SPA stays reachable below so a remote user can still see the
			// UI and its "host not allowed" explanation.
			if !s.hostAllowed(r.Host) {
				s.writeErrorCode(w, http.StatusForbidden, "host_forbidden", "request host is not allowed")
				return
			}
			if isMutatingMethod(r.Method) {
				if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && !s.originAllowed(origin, r) {
					s.writeErrorCode(w, http.StatusForbidden, "origin_forbidden", "request origin is not allowed")
					return
				}
			}
			// The runner connect endpoint is authenticated by the runner's
			// own token in its handler; an operator or run token never
			// opens it. The same goes for the tools of an Agent turn and the
			// turn's credential, which opens nothing but them.
			if !publicAPIPath(requestPath) && !triggerFireRequest(r.Method, requestPath) && !runnerConnectRequest(r.Method, requestPath) && !turnToolsRequest(requestPath) {
				c, ok, err := s.identify(r)
				if s.writeThrottled(w, err) {
					return
				}
				if err != nil {
					s.log.Warn("resolve credential", "err", err)
					s.writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", "could not check the credential")
					return
				}
				if !ok {
					s.writeErrorCode(w, http.StatusUnauthorized, "unauthorized", "authentication required")
					return
				}
				// The operator's token opens the secrets key, which is
				// kept only in memory (a no-op once it is open).
				if !c.task && c.operatorToken != "" && s.orch != nil {
					s.orch.UnlockSecrets(c.operatorToken)
				}
				if c.task {
					// An agent's run token is task-scoped: the human gates
					// are refused here, whatever the agent's instructions
					// say.
					if code, msg, allowed := taskCallerAllowed(c, r.Method, requestPath); !allowed {
						s.writeErrorCode(w, http.StatusForbidden, code, msg)
						return
					}
					if !s.questionMayCall(w, r, c, requestPath) {
						return
					}
				} else if role := c.role(); !roleAllows(role, r.Method, requestPath) {
					// A person's role bounds what they may do.
					s.writeErrorCode(w, http.StatusForbidden, "role_forbidden", roleRefusal(role, r.Method, requestPath))
					return
				}
				// A person an admin limited to some projects reaches only
				// those, and an agent only its own task's.
				if !s.limitProjects(w, r, c, requestPath) {
					return
				}
				// The gates that depend on the body or on who created a
				// row are decided by the orchestrator, which gets the
				// caller from the request context; the store names the
				// person on every timeline event the request appends.
				ctx := withCaller(r.Context(), c)
				if a, ok := c.actor(); ok {
					ctx = model.WithActor(ctx, a)
				}
				r = r.WithContext(ctx)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// canonicalRequestPath returns the request path only when it is exactly the
// path the router will see. The root is the sole exception to path.Clean
// equality; a trailing slash on any other path is rejected rather than
// silently rewritten.
func canonicalRequestPath(r *http.Request) (string, bool) {
	// EscapedPath returns the original RawPath when it is a valid encoding, so
	// this catches a decoded "/" or "\" hidden inside one segment.
	if hasEncodedPathSeparator(r.URL.EscapedPath()) {
		return "", false
	}
	p := r.URL.Path
	if p == "" {
		p = "/"
	}
	// A literal backslash or NUL is never produced by a legitimate route and
	// is treated as a separator by some filesystems/proxies.
	if strings.ContainsAny(p, "\\\x00") {
		return "", false
	}
	if p != "/" && path.Clean(p) != p {
		return "", false
	}
	return p, true
}

// hasEncodedPathSeparator reports whether an escaped path contains %2f or %5c
// (any case). Those decode to path separators and can make the escaped and
// cleaned paths disagree.
func hasEncodedPathSeparator(escaped string) bool {
	for i := 0; i+2 < len(escaped); i++ {
		if escaped[i] != '%' {
			continue
		}
		hi, lo := escaped[i+1], escaped[i+2]
		if hi == '2' && (lo == 'f' || lo == 'F') {
			return true
		}
		if hi == '5' && (lo == 'c' || lo == 'C') {
			return true
		}
	}
	return false
}

func (s *Server) writeErrorCode(w http.ResponseWriter, status int, code, message string) {
	var body errBody
	body.Error.Code = code
	body.Error.Message = message
	s.writeJSON(w, status, body)
}

// loopbackHosts are always accepted: a local browser or CLI is the default and
// recommended client. Remote names must be added to [server] allowed_hosts (or
// match the concrete listen address).
var loopbackHosts = []string{"127.0.0.1", "localhost", "::1"}

// allowedHostSet builds the exact-host allow-list. Entries are normalized to a
// lowercase host; an optional port is ignored.
func allowedHostSet(entries []string, listenAddr string) map[string]bool {
	set := make(map[string]bool, len(loopbackHosts)+len(entries)+1)
	for _, host := range loopbackHosts {
		set[host] = true
	}
	if host := listenHost(listenAddr); host != "" {
		set[host] = true
	}
	for _, entry := range entries {
		if host := allowedHostEntry(entry); host != "" {
			set[host] = true
		}
	}
	return set
}

// listenHost extracts the concrete host from a listen address. A wildcard bind
// (0.0.0.0, ::) or an empty host chooses no name, so it contributes nothing.
func listenHost(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	host = normalizeHost(host)
	if host == "" || wildcardHost(host) {
		return ""
	}
	return host
}

// allowedHostEntry normalizes one allowed_hosts entry: host, host:port, or a
// full origin for tolerance. The port is deliberately dropped.
func allowedHostEntry(entry string) string {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return ""
	}
	if strings.Contains(entry, "://") {
		u, err := url.Parse(entry)
		if err != nil {
			return ""
		}
		return normalizeHost(u.Hostname())
	}
	if host, _, err := net.SplitHostPort(entry); err == nil {
		entry = host
	}
	return normalizeHost(entry)
}

func normalizeHost(host string) string {
	host = strings.TrimSpace(strings.ToLower(host))
	host = strings.Trim(host, "[]")
	return strings.TrimSuffix(host, ".")
}

func wildcardHost(host string) bool {
	switch host {
	case "", "0.0.0.0", "::", "*":
		return true
	default:
		return false
	}
}

// hostAllowed reports whether the request Host names a trusted local or
// explicitly configured host. The port is ignored.
func (s *Server) hostAllowed(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = normalizeHost(host)
	if host == "" {
		return false
	}
	return s.allowedHosts[host]
}

// publicHosts adds public_url's host to the allowed hosts.
func publicHosts(hosts []string, publicURL string) []string {
	out := append([]string(nil), hosts...)
	if u, err := url.Parse(publicURL); err == nil && u.Hostname() != "" {
		out = append(out, u.Hostname())
	}
	return out
}

// publicHTTPSHost is public_url's normalized host and port ("443" when it
// names none) for an https:// URL, else "".
func publicHTTPSHost(publicURL string) string {
	u, err := url.Parse(publicURL)
	if err != nil || u.Scheme != "https" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(normalizeHost(u.Hostname()), port)
}

// viaPublicHTTPS reports a request for an https public_url's host and port.
// A Host without a port is what a reverse proxy or tunnel in front passes on,
// so it counts; a Host with another port, such as the plain addr reached
// directly at http://name:8789, does not, or the browser would drop the
// Secure cookie that request sets.
func (s *Server) viaPublicHTTPS(r *http.Request) bool {
	if s.publicHTTPSHost == "" {
		return false
	}
	wantHost, wantPort, _ := net.SplitHostPort(s.publicHTTPSHost)
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		host, port = r.Host, wantPort
	}
	return normalizeHost(host) == wantHost && port == wantPort
}

// publicOrigins adds public_url, an origin with a scheme, to the allowed
// origins.
func publicOrigins(origins []string, publicURL string) []string {
	out := append([]string(nil), origins...)
	if publicURL != "" {
		out = append(out, publicURL)
	}
	return out
}

// isMutatingMethod reports whether a request needs an origin check.
func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPatch, http.MethodDelete, http.MethodPut:
		return true
	default:
		return false
	}
}

// publicAPIPath is reachable without a token even when auth is enabled.
func publicAPIPath(p string) bool {
	return p == "/api/health" || p == "/api/metrics" || p == "/api/openapi.json" || p == "/api/docs" || strings.HasPrefix(p, "/api/auth/")
}

// triggerFireRequest reports whether a request is the external trigger entry
// point, POST /api/triggers/{id}/fire, and nothing wider. That route is
// authenticated by the trigger's own secret in its handler, so it skips the
// Delta Agent token. The host, origin and canonical-path checks still apply: the
// path is canonical by the time this runs, so the id is one non-empty segment.
func triggerFireRequest(method, p string) bool {
	if method != http.MethodPost {
		return false
	}
	rest, ok := strings.CutPrefix(p, "/api/triggers/")
	if !ok {
		return false
	}
	id, ok := strings.CutSuffix(rest, "/fire")
	return ok && id != "" && !strings.Contains(id, "/")
}

func presentedTokens(r *http.Request) []string {
	out := make([]string, 0, 3)
	if c, err := r.Cookie(authCookieName); err == nil && c.Value != "" {
		out = append(out, c.Value)
	}
	if h := strings.TrimSpace(r.Header.Get("Authorization")); h != "" {
		if parts := strings.SplitN(h, " ", 2); len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
			if token := strings.TrimSpace(parts[1]); token != "" {
				out = append(out, token)
			}
		}
	}
	if token := strings.TrimSpace(r.Header.Get("X-Platform-Token")); token != "" {
		out = append(out, token)
	}
	return out
}

// handleAuthSession exchanges the operator token, or a sign-in link's
// one-time code, for an HttpOnly cookie. The token is echoed in one case: the
// link of the start that made it, which is the first time anyone can see it.
func (s *Server) handleAuthSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !s.authRequired() {
		s.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	out := map[string]any{"ok": true}
	var token, session string
	if userauth.IsSignInCode(body.Token) {
		in, err := s.orch.RedeemSignInCode(r.Context(), body.Token, s.operatorSHA(), r.UserAgent())
		if errors.Is(err, orchestrator.ErrUnauthorized) {
			s.writeErrorCode(w, http.StatusUnauthorized, "link_used",
				"this sign-in link was used already or has run out; `delta-agent token url` prints another")
			return
		}
		if err != nil {
			s.writeError(w, err)
			return
		}
		token, session = in.Token, in.Session
		if in.Unseen {
			if fresh, err := s.replaceOperatorToken(r.Context()); err != nil {
				s.log.Warn("nobody has the operator token, and no new one could be made", "err", err)
			} else if session, err = s.orch.OpenOperatorSession(r.Context(), fresh, r.UserAgent()); err != nil {
				s.writeError(w, err)
				return
			} else {
				token, in.First = fresh, true
			}
		}
		if in.First && token != "" {
			out["operator_token"] = token
		}
	} else {
		ok, err := s.checkOperatorToken(r, body.Token)
		if s.writeThrottled(w, err) {
			return
		}
		if !ok {
			s.writeErrorCode(w, http.StatusUnauthorized, "unauthorized", "invalid token")
			return
		}
		token = body.Token
		if session, err = s.orch.OpenOperatorSession(r.Context(), token, r.UserAgent()); err != nil {
			s.writeError(w, err)
			return
		}
	}
	s.orch.UnlockSecrets(token)
	// The token names no person: once accounts exist the timeline says the
	// operator token signed in.
	if accounts, err := s.orch.AccountsEnabled(r.Context()); err == nil && accounts {
		s.orch.RecordOperatorSignIn(model.WithActor(r.Context(), model.Actor{ID: model.ActorOperator, Name: model.OperatorActorName}))
	}
	s.endOperatorCookie(r)
	s.setOperatorCookie(w, r, session)
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusOK, out)
}

// setOperatorCookie keeps an operator session in the browser.
func (s *Server) setOperatorCookie(w http.ResponseWriter, r *http.Request, session string) {
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    session,
		Path:     "/",
		MaxAge:   int(orchestrator.SessionLifetime / time.Second),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		// Behind a TLS-terminating proxy r.TLS is nil; X-Forwarded-Proto,
		// or the request reaching an https public_url's host, says the
		// browser's connection is secure.
		Secure: s.cookieSecure(r),
	})
}

// endOperatorCookie ends the operator session in r's cookie, if any.
func (s *Server) endOperatorCookie(r *http.Request) {
	c, err := r.Cookie(authCookieName)
	if err != nil || s.orch == nil {
		return
	}
	if err := s.orch.EndOperatorSession(r.Context(), c.Value); err != nil {
		s.log.Warn("end operator session", "err", err)
	}
}

// upgradeOperatorCookie replaces a cookie from before operator sessions,
// which holds the token itself, with a session.
func (s *Server) upgradeOperatorCookie(w http.ResponseWriter, r *http.Request, c caller) {
	cookie, err := r.Cookie(authCookieName)
	if err != nil || c.task || c.operatorToken == "" || cookie.Value != c.operatorToken || s.orch == nil {
		return
	}
	session, err := s.orch.OpenOperatorSession(r.Context(), c.operatorToken, r.UserAgent())
	if err != nil {
		s.log.Warn("replace the operator token's cookie", "err", err)
		return
	}
	s.setOperatorCookie(w, r, session)
}

// replaceOperatorToken makes a new operator token and accepts it from now on
// instead of the one before.
func (s *Server) replaceOperatorToken(ctx context.Context) (string, error) {
	token, err := s.orch.RotateOperatorToken(ctx)
	if err != nil {
		return "", err
	}
	s.setOperatorHash(operatorTokenHash(token, ""))
	return token, nil
}

// handleNewOperatorToken answers POST /api/admin/operator-token: a new
// operator token, shown this once, with sign-in on from now on. Every browser
// signed in with the one before is signed out, but not the one asking.
func (s *Server) handleNewOperatorToken(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if !decode(w, r, &body) {
		return
	}
	token, err := s.replaceOperatorToken(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	if c := callerOf(r); c.user == nil {
		session, err := s.orch.OpenOperatorSession(r.Context(), token, r.UserAgent())
		if err != nil {
			s.log.Warn("operator session after a new token", "err", err)
		} else {
			s.setOperatorCookie(w, r, session)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusOK, map[string]any{"token": token})
}

// originAllowed accepts a mutating request when its Origin host equals the
// request host (default ports normalized) or is listed in allowed_origins.
// `Origin: null` and opaque origins are rejected.
func (s *Server) originAllowed(origin string, r *http.Request) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	originHost, originPort := canonicalHostPort(u.Host, u.Scheme)
	if originHost == "" {
		return false
	}
	requestHost, requestPort := canonicalHostPort(r.Host, requestScheme(r))
	if originHost == requestHost && originPort == requestPort {
		return true
	}
	for _, entry := range s.allowedOrigins {
		if originEntryMatches(entry, originHost, originPort) {
			return true
		}
	}
	return false
}

// originEntryMatches compares one allowed_origins entry. A scheme implies its
// default port; a bare host also matches any port, which is convenient for
// loopback entries such as ["127.0.0.1", "localhost"].
func originEntryMatches(entry, host, port string) bool {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return false
	}
	if strings.Contains(entry, "://") {
		u, err := url.Parse(entry)
		if err != nil || u.Host == "" {
			return false
		}
		entryHost, entryPort := canonicalHostPort(u.Host, u.Scheme)
		return entryHost == host && entryPort == port
	}
	entryHost, entryPort := canonicalHostPort(entry, "")
	return entryHost == host && (entryPort == "" || entryPort == port)
}

// requestScheme honours a reverse proxy's X-Forwarded-Proto so https origins
// match their default 443 even though the backend connection is plain HTTP.
func requestScheme(r *http.Request) string {
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		if i := strings.IndexByte(proto, ','); i >= 0 {
			proto = proto[:i]
		}
		switch p := strings.ToLower(strings.TrimSpace(proto)); p {
		case "http", "https":
			return p
		}
	}
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

// canonicalHostPort lowercases the host, strips brackets/trailing dots and
// substitutes the scheme's default port when none is present.
func canonicalHostPort(hostport, scheme string) (host, port string) {
	hostport = strings.TrimSpace(hostport)
	if hostport == "" {
		return "", ""
	}
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = hostport, ""
	}
	host = strings.Trim(strings.TrimSuffix(strings.ToLower(host), "."), "[]")
	if port == "" {
		port = defaultPort(scheme)
	}
	return host, port
}

func defaultPort(scheme string) string {
	switch strings.ToLower(scheme) {
	case "https", "wss":
		return "443"
	case "http", "ws":
		return "80"
	default:
		return ""
	}
}
