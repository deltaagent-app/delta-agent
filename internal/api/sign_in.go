package api

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/webauthn"
)

// --- passkeys and single sign-on ---------------------------------

const (
	// oidcCookieName ties a single sign-on round trip to the browser that
	// started it. SameSite=Lax: the provider's redirect back is a
	// cross-site navigation, which a Strict cookie would not ride on.
	oidcCookieName = "platform_oidc"
	oidcCookiePath = "/api/auth/oidc"
	oidcCallback   = "/api/auth/oidc/callback"
)

// Sign-in ceremony starts: passkey options and single sign-on
// starts are public and put an attempt in memory (or fetch the provider's
// discovery document once its cache expires), so each client may start only
// a few a minute. Kinds have separate buckets: a flood of one does not stop
// the other.
const (
	signInStartsPerWindow = 10
	signInStartWindow     = time.Minute
	signInStartMaxKeys    = 10_000

	startKindPasskey = "passkey"
	startKindOIDC    = "oidc"
)

type signInStartKey struct {
	kind   string
	client string
}

// signInStartLimiter is a sliding-window limiter keyed by ceremony kind and
// client address. mu is a leaf lock.
type signInStartLimiter struct {
	mu       sync.Mutex
	attempts map[signInStartKey][]time.Time
}

func newSignInStartLimiter() *signInStartLimiter {
	return &signInStartLimiter{attempts: make(map[signInStartKey][]time.Time)}
}

// allow records a start for kind by client at now. It returns zero when the
// start may proceed, else how long until the oldest attempt leaves the window.
func (l *signInStartLimiter) allow(kind, client string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := signInStartKey{kind: kind, client: client}
	recent := l.attempts[key][:0]
	for _, at := range l.attempts[key] {
		if now.Sub(at) < signInStartWindow {
			recent = append(recent, at)
		}
	}
	if len(recent) >= signInStartsPerWindow {
		l.attempts[key] = recent
		return recent[0].Add(signInStartWindow).Sub(now)
	}
	if len(l.attempts) >= signInStartMaxKeys {
		// Bound the map: a stream of addresses must not grow it forever.
		for k, times := range l.attempts {
			if len(times) == 0 || now.Sub(times[len(times)-1]) >= signInStartWindow {
				delete(l.attempts, k)
			}
		}
		if len(l.attempts) >= signInStartMaxKeys {
			clear(l.attempts)
		}
	}
	l.attempts[key] = append(recent, now)
	return 0
}

// allowSignInStart enforces the per-client ceremony-start limit.
func (s *Server) allowSignInStart(w http.ResponseWriter, r *http.Request, kind string) bool {
	wait := s.signInStarts.allow(kind, clientAddress(r), time.Now())
	if wait <= 0 {
		return true
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
	s.writeErrorCode(w, http.StatusTooManyRequests, "too_many_attempts", "too many sign-in attempts from this address; try again later")
	return false
}

// clientAddress is the address a sign-in start is charged to: the network
// peer, or behind a reverse proxy on this host the address the proxy
// forwarded (the rightmost X-Forwarded-For entry it appended, else X-Real-IP).
// A forwarded header from a remote peer is ignored, since the caller could
// make it up.
func clientAddress(r *http.Request) string {
	peer, ok := parseClientIP(r.RemoteAddr)
	if !ok {
		return "unknown"
	}
	if sameHostPeer(r) {
		if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
			if ip, ok := forwardedClientIP(forwarded); ok {
				return ip.String()
			}
		}
		if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
			if ip, ok := parseClientIP(real); ok && !ip.IsUnspecified() && !ip.IsLoopback() {
				return ip.String()
			}
		}
	}
	return peer.String()
}

func forwardedClientIP(header string) (netip.Addr, bool) {
	parts := strings.Split(header, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip, ok := parseClientIP(parts[i])
		if !ok || ip.IsUnspecified() || ip.IsLoopback() {
			continue
		}
		return ip, true
	}
	return netip.Addr{}, false
}

func parseClientIP(raw string) (netip.Addr, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return netip.Addr{}, false
	}
	if ap, err := netip.ParseAddrPort(raw); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	ip, err := netip.ParseAddr(strings.Trim(raw, "[]"))
	if err != nil {
		return netip.Addr{}, false
	}
	return ip.Unmap().WithZone(""), true
}

// requestOrigin is the origin of the page that sent r: its Origin header,
// which the guard checked on every mutating request, else the scheme and
// host the request reached.
func (s *Server) requestOrigin(r *http.Request) string {
	if o := strings.TrimSpace(r.Header.Get("Origin")); o != "" && o != "null" {
		if u, err := url.Parse(o); err == nil && u.Scheme != "" && u.Host != "" {
			return u.Scheme + "://" + u.Host
		}
	}
	scheme := requestScheme(r)
	if s.viaPublicHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// passkeySite is where a passkey ceremony for r runs; the zero Site when
// the page's address cannot hold passkeys.
func (s *Server) passkeySite(r *http.Request) webauthn.Site {
	origin := s.requestOrigin(r)
	rpID, ok := webauthn.RelyingParty(origin)
	if !ok {
		return webauthn.Site{}
	}
	return webauthn.Site{Origin: origin, RPID: rpID}
}

// authMethodsView is what the sign-in screen offers besides a password.
type authMethodsView struct {
	Passkey bool            `json:"passkey"`
	OIDC    *oidcButtonView `json:"oidc"`
}

type oidcButtonView struct {
	Label     string `json:"label"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

func (s *Server) authMethods(r *http.Request) *authMethodsView {
	m := &authMethodsView{Passkey: s.passkeySite(r).RPID != ""}
	if st := s.orch.OIDCStatus(r.Context()); st.Enabled {
		m.OIDC = &oidcButtonView{Label: st.Label, Available: st.Available, Reason: st.Reason}
	}
	return m
}

// secondFactorView answers a right password whose account confirms it with
// a passkey.
type secondFactorView struct {
	SecondFactor *orchestrator.PasskeyChallenge `json:"second_factor"`
}

// handleAuthPasskeyOptions answers POST /api/auth/passkey/options: a
// challenge any passkey this site holds can answer.
func (s *Server) handleAuthPasskeyOptions(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if !decode(w, r, &body) {
		return
	}
	if !s.allowSignInStart(w, r, startKindPasskey) {
		return
	}
	if !s.requireAccounts(w, r) {
		return
	}
	ch, err := s.orch.BeginPasskeySignIn(r.Context(), s.passkeySite(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusOK, ch)
}

// handleAuthPasskey answers POST /api/auth/passkey: a passkey's answer to a
// sign-in or second-factor challenge, for a session cookie.
func (s *Server) handleAuthPasskey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Flow       string                     `json:"flow"`
		Credential webauthn.AssertionResponse `json:"credential"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !s.requireAccounts(w, r) {
		return
	}
	res, err := s.orch.FinishPasskeySignIn(r.Context(), s.passkeySite(r), body.Flow, body.Credential, r.UserAgent())
	if err != nil {
		s.writeError(w, err)
		return
	}
	if old := sessionCookie(r); old != "" {
		_ = s.orch.SignOut(r.Context(), old)
	}
	s.setSessionCookie(w, r, res.Token)
	s.writeJSON(w, http.StatusOK, map[string]any{"user": res.User})
}

// requireAccounts writes 409 no_accounts while no account exists: there is
// nobody to sign in as.
func (s *Server) requireAccounts(w http.ResponseWriter, r *http.Request) bool {
	accounts, _, err := s.signInRequired(r)
	if err != nil {
		s.writeErrorCode(w, http.StatusServiceUnavailable, "unavailable", "could not check the credential")
		return false
	}
	if !accounts {
		s.writeErrorCode(w, http.StatusConflict, "no_accounts", "no user account exists yet; sign in with the operator token")
		return false
	}
	return true
}

// beginOIDC starts a round trip and sets the binding cookie.
func (s *Server) beginOIDC(w http.ResponseWriter, r *http.Request, next, linkUserID string) {
	authURL, binding, err := s.orch.BeginOIDC(r.Context(), orchestrator.BeginOIDCInput{
		RedirectURI: s.requestOrigin(r) + oidcCallback, Next: next, LinkUserID: linkUserID,
	})
	if err != nil {
		s.writeError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: oidcCookieName, Value: binding, Path: oidcCookiePath, MaxAge: 600,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.cookieSecure(r),
	})
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusOK, map[string]any{"url": authURL})
}

// handleAuthOIDCStart answers POST /api/auth/oidc/start.
func (s *Server) handleAuthOIDCStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Next string `json:"next"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !s.allowSignInStart(w, r, startKindOIDC) {
		return
	}
	if !s.requireAccounts(w, r) {
		return
	}
	s.beginOIDC(w, r, body.Next, "")
}

// handleAuthOIDCCallback answers GET /api/auth/oidc/callback, where the
// provider sends the browser back: it signs in (or links) and redirects to
// where the flow began, with ?sign_in_error= on a failure.
func (s *Server) handleAuthOIDCCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	binding := ""
	if c, err := r.Cookie(oidcCookieName); err == nil {
		binding = c.Value
	}
	out := s.orch.FinishOIDC(r.Context(), orchestrator.FinishOIDCInput{
		State: q.Get("state"), Code: q.Get("code"), Error: q.Get("error"),
		Binding: binding, UserAgent: r.UserAgent(),
	})
	http.SetCookie(w, &http.Cookie{
		Name: oidcCookieName, Value: "", Path: oidcCookiePath, MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.cookieSecure(r),
	})
	next, err := url.Parse(orchestrator.CleanNext(out.Next))
	if err != nil {
		next = &url.URL{Path: "/"}
	}
	params := next.Query()
	switch {
	case out.Error != "":
		params.Set("sign_in_error", out.Error)
	case out.Linked:
		params.Set("sso_linked", "1")
	case out.Token != "":
		s.setSessionCookie(w, r, out.Token)
	}
	next.RawQuery = params.Encode()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, next.String(), http.StatusSeeOther)
}

// handleListMyPasskeys answers GET /api/me/passkeys.
func (s *Server) handleListMyPasskeys(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	keys, err := s.orch.ListOwnPasskeys(r.Context(), c.user.ID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"passkeys": keys})
}

// handleMyPasskeyOptions answers POST /api/me/passkeys/options.
func (s *Server) handleMyPasskeyOptions(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	var body struct{}
	if !decode(w, r, &body) {
		return
	}
	created, err := s.orch.BeginPasskeyRegistration(r.Context(), c.user.ID, s.passkeySite(r))
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusOK, created)
}

// handleAddMyPasskey answers POST /api/me/passkeys.
func (s *Server) handleAddMyPasskey(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	var in orchestrator.RegisterPasskeyInput
	if !decode(w, r, &in) {
		return
	}
	key, err := s.orch.FinishPasskeyRegistration(r.Context(), c.user.ID, s.passkeySite(r), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, key)
}

// handleRenameMyPasskey answers PATCH /api/me/passkeys/{id}.
func (s *Server) handleRenameMyPasskey(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &body) {
		return
	}
	key, err := s.orch.RenameOwnPasskey(r.Context(), c.user.ID, r.PathValue("id"), body.Name)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, key)
}

// handleDeleteMyPasskey answers DELETE /api/me/passkeys/{id}.
func (s *Server) handleDeleteMyPasskey(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.orch.DeleteOwnPasskey(r.Context(), c.user.ID, id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// handleListMyIdentities answers GET /api/me/identities.
func (s *Server) handleListMyIdentities(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	ids, err := s.orch.ListOwnIdentities(r.Context(), c.user.ID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"identities": ids})
}

// handleLinkMyIdentity answers POST /api/me/identities/oidc: a round trip
// that links the provider identity to this account.
func (s *Server) handleLinkMyIdentity(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	var body struct {
		Next string `json:"next"`
	}
	if !decode(w, r, &body) {
		return
	}
	s.beginOIDC(w, r, body.Next, c.user.ID)
}

// handleUnlinkMyIdentity answers DELETE /api/me/identities/{id}.
func (s *Server) handleUnlinkMyIdentity(w http.ResponseWriter, r *http.Request) {
	c, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.orch.DeleteOwnIdentity(r.Context(), c.user.ID, id); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) signInSettingsView(r *http.Request, v orchestrator.SignInSettings) orchestrator.SignInSettings {
	v.RedirectURI = s.requestOrigin(r) + oidcCallback
	v.Passkeys = s.passkeySite(r).RPID != ""
	return v
}

// handleGetSignInSettings answers GET /api/admin/sign-in.
func (s *Server) handleGetSignInSettings(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, s.signInSettingsView(r, s.orch.SignInSettings(r.Context())))
}

// handleUpdateSignInSettings answers PATCH /api/admin/sign-in.
func (s *Server) handleUpdateSignInSettings(w http.ResponseWriter, r *http.Request) {
	var in orchestrator.UpdateSignInSettingsInput
	if !decode(w, r, &in) {
		return
	}
	v, err := s.orch.UpdateSignInSettings(r.Context(), in)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, s.signInSettingsView(r, *v))
}

// handleSetOIDCSecret answers PUT /api/admin/sign-in/oidc-secret.
func (s *Server) handleSetOIDCSecret(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Secret string `json:"secret"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.orch.SetOIDCClientSecret(r.Context(), body.Secret); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, s.signInSettingsView(r, s.orch.SignInSettings(r.Context())))
}

// handleDeleteOIDCSecret answers DELETE /api/admin/sign-in/oidc-secret.
func (s *Server) handleDeleteOIDCSecret(w http.ResponseWriter, r *http.Request) {
	if err := s.orch.DeleteOIDCClientSecret(r.Context()); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, s.signInSettingsView(r, s.orch.SignInSettings(r.Context())))
}

// handleCheckOIDC answers POST /api/admin/sign-in/oidc-check.
func (s *Server) handleCheckOIDC(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if !decode(w, r, &body) {
		return
	}
	res, err := s.orch.CheckOIDC(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

// signInError maps the sign-in refusals that are not plain sentinel
// errors; ok is false for any other error.
func signInError(err error) (code string, status int, ok bool) {
	var elsewhere *orchestrator.PasskeyElsewhereError
	switch {
	case errors.Is(err, orchestrator.ErrStrongSignIn):
		return "strong_sign_in_required", http.StatusForbidden, true
	case errors.As(err, &elsewhere):
		return "passkey_elsewhere", http.StatusForbidden, true
	case errors.Is(err, orchestrator.ErrPasskeysUnavailable):
		return "passkeys_unavailable", http.StatusBadRequest, true
	case errors.Is(err, orchestrator.ErrOIDCOff):
		return "oidc_off", http.StatusConflict, true
	case errors.Is(err, orchestrator.ErrOIDCProvider):
		return "provider_error", http.StatusBadGateway, true
	}
	return "", 0, false
}
