package orchestrator

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/oidc"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// Single sign-on through an OpenID Connect provider: the
// authorization code flow with PKCE, state and nonce, configured by [auth]
// oidc (live setting auth.oidc). The client secret, when there is one, is
// sealed with the secrets key like a connection value; while the key is
// locked a confidential client cannot run, and the sign-in screen says so.
//
// A provider identity (issuer and subject) maps to one account:
//
//   - once linked, always that account;
//   - else the account whose email equals the provider's verified email,
//     which links it;
//   - else, with accounts = "create", a new account with default_role.
//
// allowed_domains and allowed_groups are checked on every sign-in, so a
// person the provider moves out of the group stops getting in. A link flow
// (Settings › Your account) attaches the identity to the signed-in account
// instead of signing anyone in.

const (
	oidcSecretName = "oidc_client_secret"
	// maxOIDCSecret bounds the client secret.
	maxOIDCSecret = 4 << 10
	// maxNext bounds where a flow returns to.
	maxNext = 512
)

// ErrOIDCOff refuses single sign-on while it is not configured.
var ErrOIDCOff = errors.New("single sign-on is not configured")

// ErrOIDCProvider reports that the provider could not be reached or used.
var ErrOIDCProvider = errors.New("the single sign-on provider could not be reached")

// Reasons single sign-on cannot run now (OIDCStatus.Reason).
const (
	OIDCSecretsLocked    = "secrets_locked"
	OIDCSecretUnreadable = "secret_unreadable"
)

// OIDCStatus is what the sign-in screen needs to know.
type OIDCStatus struct {
	Enabled   bool   `json:"enabled"`
	Label     string `json:"label,omitempty"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// OIDCSecretState says whether a client secret is held, never its value.
type OIDCSecretState struct {
	Set       bool       `json:"set"`
	Locked    bool       `json:"locked"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

type oidcFlow struct {
	binding     [sha256.Size]byte
	verifier    string
	nonce       string
	redirectURI string
	next        string
	issuer      string
	linkUserID  string
}

// oidcSecret returns the client secret: "" for a public client.
func (o *Orchestrator) oidcSecret(ctx context.Context) (string, error) {
	row, err := o.st.GetAuthSecret(ctx, oidcSecretName)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	box, err := o.sealer()
	if err != nil {
		return "", err
	}
	plain, err := box.Open(row.Sealed)
	if err != nil {
		return "", fmt.Errorf("%w: the single sign-on client secret was sealed with another key; set it again", ErrSecretUnreadable)
	}
	return plain, nil
}

func (o *Orchestrator) oidcSecretState(ctx context.Context) (OIDCSecretState, string) {
	row, err := o.st.GetAuthSecret(ctx, oidcSecretName)
	if err != nil {
		return OIDCSecretState{}, ""
	}
	at := row.UpdatedAt
	state := OIDCSecretState{Set: true, UpdatedAt: &at}
	_, err = o.oidcSecret(ctx)
	switch {
	case errors.Is(err, ErrSecretsLocked):
		state.Locked = true
		return state, OIDCSecretsLocked
	case err != nil:
		return state, OIDCSecretUnreadable
	}
	return state, ""
}

// SignInPolicy is [auth] require: "any" or "strong".
func (o *Orchestrator) SignInPolicy() string { return o.conf().Auth.Require }

// OIDCStatus reports whether single sign-on is configured and can run now.
// It reads no network.
func (o *Orchestrator) OIDCStatus(ctx context.Context) OIDCStatus {
	cfg := o.conf().Auth.OIDC
	if !cfg.Enabled() {
		return OIDCStatus{}
	}
	st := OIDCStatus{Enabled: true, Label: cfg.ButtonLabel(), Available: true}
	if o.Offline() {
		st.Available, st.Reason = false, "network_offline"
		return st
	}
	if _, reason := o.oidcSecretState(ctx); reason != "" {
		st.Available, st.Reason = false, reason
	}
	return st
}

// CleanNext returns next when it is a path on this server, else "/". It
// refuses another origin ("//host", "/\\host", a scheme) so a flow can
// never send the browser elsewhere.
func CleanNext(next string) string {
	if next == "" || len(next) > maxNext || next[0] != '/' || strings.HasPrefix(next, "//") ||
		strings.HasPrefix(next, `/\`) || strings.ContainsAny(next, "\\\r\n\t") {
		return "/"
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/"
	}
	return next
}

// BeginOIDCInput starts a round trip through the provider.
type BeginOIDCInput struct {
	// RedirectURI is this server's callback at the origin the browser is
	// on.
	RedirectURI string
	Next        string
	// LinkUserID links the identity to this account instead of signing in.
	LinkUserID string
}

// BeginOIDC returns the provider's authorization URL and the binding value
// the browser keeps in a cookie until it comes back.
func (o *Orchestrator) BeginOIDC(ctx context.Context, in BeginOIDCInput) (authURL, binding string, err error) {
	if o.Offline() {
		return "", "", ErrOffline
	}
	cfg := o.conf().Auth.OIDC
	if !cfg.Enabled() {
		return "", "", ErrOIDCOff
	}
	if _, err := o.oidcSecret(ctx); err != nil {
		return "", "", err
	}
	meta, err := o.oidcClient().Discover(ctx, cfg.Issuer)
	if err != nil {
		o.log.Warn("single sign-on: discovery", "issuer", cfg.Issuer, "err", err)
		return "", "", fmt.Errorf("%w: %v", ErrOIDCProvider, err)
	}
	var state, nonce, verifier string
	for _, p := range []*string{&state, &nonce, &verifier, &binding} {
		if *p, err = oidc.Random(32); err != nil {
			return "", "", err
		}
	}
	flow := oidcFlow{
		binding: sha256.Sum256([]byte(binding)), verifier: verifier, nonce: nonce,
		redirectURI: in.RedirectURI, next: CleanNext(in.Next), issuer: cfg.Issuer, linkUserID: in.LinkUserID,
	}
	if _, err := o.signIn.oidc.put(state, flow, oidcFlowTTL); err != nil {
		return "", "", err
	}
	return oidc.AuthCodeURL(meta, oidc.AuthRequest{
		ClientID: cfg.ClientID, RedirectURI: in.RedirectURI, Scopes: cfg.Scopes,
		State: state, Nonce: nonce, Verifier: verifier,
	}), binding, nil
}

// FinishOIDCInput is the provider's redirect back.
type FinishOIDCInput struct {
	State     string
	Code      string
	Error     string
	Binding   string
	UserAgent string
}

// OIDC failure codes, sent back to the SPA as sign_in_error.
const (
	OIDCDenied          = "oidc_denied"
	OIDCExpired         = "oidc_expired"
	OIDCFailed          = "oidc_failed"
	OIDCNotAllowed      = "oidc_not_allowed"
	OIDCNoAccount       = "oidc_no_account"
	OIDCDisabled        = "oidc_disabled"
	OIDCLinkedElsewhere = "oidc_linked_elsewhere"
)

// OIDCOutcome is how a round trip ended. Next is where the browser goes;
// Error is a failure code, "" on success.
type OIDCOutcome struct {
	Next   string
	Error  string
	Token  string
	User   *model.User
	Linked bool
}

// FinishOIDC completes a round trip: checks the flow, redeems the code,
// verifies the ID token, finds the account and opens a session, or links
// the identity for a link flow.
func (o *Orchestrator) FinishOIDC(ctx context.Context, in FinishOIDCInput) OIDCOutcome {
	flow, ok := o.signIn.oidc.take(in.State)
	if !ok {
		return OIDCOutcome{Next: "/", Error: OIDCExpired}
	}
	out := OIDCOutcome{Next: flow.next}
	fail := func(code string, why string, args ...any) OIDCOutcome {
		o.log.Info("single sign-on refused", "code", code, "reason", fmt.Sprintf(why, args...))
		out.Error = code
		return out
	}
	got := sha256.Sum256([]byte(in.Binding))
	if in.Binding == "" || subtle.ConstantTimeCompare(got[:], flow.binding[:]) != 1 {
		return fail(OIDCExpired, "the browser that came back did not start the flow")
	}
	if in.Error != "" {
		return fail(OIDCDenied, "the provider answered %q", in.Error)
	}
	cfg := o.conf().Auth.OIDC
	if o.Offline() || !cfg.Enabled() || cfg.Issuer != flow.issuer {
		return fail(OIDCFailed, "single sign-on changed during the flow")
	}
	if in.Code == "" {
		return fail(OIDCFailed, "no code")
	}
	secret, err := o.oidcSecret(ctx)
	if errors.Is(err, ErrSecretsLocked) {
		return fail(OIDCSecretsLocked, "the secrets key is locked")
	}
	if err != nil {
		return fail(OIDCFailed, "client secret: %v", err)
	}
	client := o.oidcClient()
	meta, err := client.Discover(ctx, cfg.Issuer)
	if err != nil {
		return fail(OIDCFailed, "discovery: %v", err)
	}
	raw, err := client.ExchangeCode(ctx, meta, oidc.Exchange{
		ClientID: cfg.ClientID, ClientSecret: secret, Code: in.Code,
		RedirectURI: flow.redirectURI, Verifier: flow.verifier,
	})
	if err != nil {
		return fail(OIDCFailed, "code exchange: %v", err)
	}
	claims, err := client.VerifyIDToken(ctx, meta, oidc.Verify{ClientID: cfg.ClientID, Nonce: flow.nonce, GroupsClaim: cfg.GroupsClaim}, raw)
	if err != nil {
		return fail(OIDCFailed, "ID token: %v", err)
	}
	if code, why := oidcAllowed(cfg, claims); code != "" {
		return fail(code, "%s", why)
	}
	email := ""
	if claims.EmailVerified {
		email = claims.Email
	}
	if flow.linkUserID != "" {
		return o.linkIdentity(ctx, out, flow.linkUserID, claims, email, fail)
	}
	rec, code, err := o.oidcAccount(ctx, cfg, claims, email)
	if err != nil {
		o.log.Warn("single sign-on: account", "err", err)
		return fail(OIDCFailed, "account: %v", err)
	}
	if code != "" {
		return fail(code, "no account for subject %q", claims.Subject)
	}
	if rec.Disabled() {
		return fail(OIDCDisabled, "account %s is disabled", rec.ID)
	}
	token, err := o.completeSignIn(ctx, *rec, model.SignInOIDC, in.UserAgent, map[string]any{"issuer": claims.Issuer})
	if err != nil {
		return fail(OIDCFailed, "session: %v", err)
	}
	out.Token, out.User = token, &rec.User
	return out
}

// oidcAllowed applies allowed_domains and allowed_groups.
func oidcAllowed(cfg config.OIDCConfig, c *oidc.Claims) (code, why string) {
	if len(cfg.AllowedDomains) > 0 {
		domain := ""
		if c.EmailVerified {
			if at := strings.LastIndexByte(c.Email, '@'); at >= 0 {
				domain = c.Email[at+1:]
			}
		}
		if !slices.Contains(cfg.AllowedDomains, domain) && !slices.Contains(cfg.AllowedDomains, c.HostedDomain) {
			return OIDCNotAllowed, fmt.Sprintf("email domain %q (verified: %t) is not allowed", domain, c.EmailVerified)
		}
	}
	if len(cfg.AllowedGroups) > 0 {
		for _, g := range c.Groups {
			if slices.Contains(cfg.AllowedGroups, g) {
				return "", ""
			}
		}
		return OIDCNotAllowed, fmt.Sprintf("in none of the allowed groups (claim %q has %d)", cfg.GroupsClaim, len(c.Groups))
	}
	return "", ""
}

// oidcAccount finds or makes the account an identity signs in to. code is
// a failure code when there is none to sign in to.
func (o *Orchestrator) oidcAccount(ctx context.Context, cfg config.OIDCConfig, c *oidc.Claims, email string) (*store.UserRecord, string, error) {
	now := time.Now().UTC()
	idn, err := o.st.GetIdentity(ctx, c.Issuer, c.Subject)
	if err == nil {
		if err := o.st.UseIdentity(ctx, idn.ID, c.Email, now); err != nil {
			return nil, "", err
		}
		rec, err := o.st.GetUser(ctx, idn.UserID)
		return rec, "", err
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, "", err
	}
	rec, err := o.st.GetUserByEmail(ctx, email)
	switch {
	case err == nil:
	case !errors.Is(err, store.ErrNotFound):
		return nil, "", err
	case cfg.Accounts != config.OIDCAccountsCreate:
		return nil, OIDCNoAccount, nil
	default:
		if rec, err = o.createOIDCAccount(ctx, cfg, c, email); err != nil {
			return nil, "", err
		}
	}
	if _, err := o.st.CreateIdentity(ctx, store.IdentityRecord{
		UserID: rec.ID, Subject: c.Subject,
		UserIdentity: model.UserIdentity{Issuer: c.Issuer, Email: c.Email, LastUsedAt: &now},
	}); err != nil {
		return nil, "", err
	}
	o.timeline(model.WithActor(ctx, actorOf(rec.User)), "", "", "user.identity_linked",
		map[string]any{"user": rec.ID, "issuer": c.Issuer, "by_email": email != "" && rec.Email == email})
	o.publishUsers()
	return rec, "", nil
}

func (o *Orchestrator) createOIDCAccount(ctx context.Context, cfg config.OIDCConfig, c *oidc.Claims, email string) (*store.UserRecord, error) {
	display, err := userauth.NormalizeDisplayName(c.Name)
	if err != nil {
		display = ""
	}
	base := oidcUsernameBase(c)
	for i := 1; i <= 100; i++ {
		name := base
		if i > 1 {
			suffix := "-" + strconv.Itoa(i)
			name = strings.TrimRight(base[:min(len(base), 40-len(suffix))], ".-_") + suffix
		}
		rec, err := o.st.CreateUser(ctx, store.UserRecord{
			User: model.User{Username: name, DisplayName: display, Email: email, Role: cfg.DefaultRole},
		})
		if errors.Is(err, store.ErrDuplicateEmail) {
			// Another sign-in made it meanwhile; this one links to it.
			return o.st.GetUserByEmail(ctx, email)
		}
		if errors.Is(err, store.ErrDuplicate) {
			continue
		}
		if err != nil {
			return nil, err
		}
		o.users.clear()
		o.timeline(ctx, "", "", "user.created", map[string]any{
			"user": rec.ID, "username": rec.Username, "role": rec.Role, "via": "oidc",
		})
		o.notifyPeopleChanged(ctx)
		return rec, nil
	}
	return nil, fmt.Errorf("no free username near %q", base)
}

// oidcUsernameBase is a username from the provider's claims: the
// preferred username or the email's local part, folded to the username
// rules.
func oidcUsernameBase(c *oidc.Claims) string {
	for _, raw := range []string{c.PreferredUsername, c.Email, c.Name} {
		if at := strings.IndexByte(raw, '@'); at >= 0 {
			raw = raw[:at]
		}
		var b strings.Builder
		for _, r := range strings.ToLower(raw) {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
				b.WriteRune(r)
			case r == '.' || r == '_' || r == '-':
				if b.Len() > 0 {
					b.WriteRune(r)
				}
			case r == ' ':
				if b.Len() > 0 {
					b.WriteRune('.')
				}
			}
		}
		name := b.String()
		if len(name) > 40 {
			name = name[:40]
		}
		if name, err := userauth.NormalizeUsername(name); err == nil {
			return name
		}
	}
	return "user"
}

func (o *Orchestrator) linkIdentity(ctx context.Context, out OIDCOutcome, userID string, c *oidc.Claims, email string,
	fail func(string, string, ...any) OIDCOutcome,
) OIDCOutcome {
	rec, err := o.st.GetUser(ctx, userID)
	if err != nil || rec.Disabled() {
		return fail(OIDCDisabled, "the account linking is gone or disabled")
	}
	if idn, err := o.st.GetIdentity(ctx, c.Issuer, c.Subject); err == nil {
		if idn.UserID != userID {
			return fail(OIDCLinkedElsewhere, "identity linked to %s", idn.UserID)
		}
		out.Linked = true
		return out
	}
	now := time.Now().UTC()
	_, err = o.st.CreateIdentity(ctx, store.IdentityRecord{
		UserID: userID, Subject: c.Subject,
		UserIdentity: model.UserIdentity{Issuer: c.Issuer, Email: c.Email, LastUsedAt: &now},
	})
	if errors.Is(err, store.ErrDuplicate) {
		return fail(OIDCLinkedElsewhere, "identity linked meanwhile")
	}
	if err != nil {
		return fail(OIDCFailed, "link: %v", err)
	}
	o.timeline(model.WithActor(ctx, actorOf(rec.User)), "", "", "user.identity_linked",
		map[string]any{"user": userID, "issuer": c.Issuer, "verified_email": email != ""})
	o.publishUsers()
	out.Linked = true
	return out
}

// ListOwnIdentities returns the user's linked identities.
func (o *Orchestrator) ListOwnIdentities(ctx context.Context, userID string) ([]model.UserIdentity, error) {
	recs, err := o.st.ListIdentities(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]model.UserIdentity, len(recs))
	for i, r := range recs {
		out[i] = r.UserIdentity
	}
	return out, nil
}

// DeleteOwnIdentity unlinks one of the user's identities; the account keeps
// one way to sign in.
func (o *Orchestrator) DeleteOwnIdentity(ctx context.Context, userID, id string) error {
	rec, err := o.st.DeleteIdentity(ctx, userID, id)
	if err != nil {
		return signInMethodError(err)
	}
	o.timeline(ctx, "", "", "user.identity_unlinked", map[string]any{"user": userID, "issuer": rec.Issuer})
	o.publishUsers()
	return nil
}

// SetOIDCClientSecret seals and stores the client secret.
func (o *Orchestrator) SetOIDCClientSecret(ctx context.Context, secret string) error {
	secret = strings.TrimSpace(secret)
	if secret == "" || len(secret) > maxOIDCSecret {
		return fmt.Errorf("%w: the client secret is 1 to %d bytes; DELETE removes it", ErrInvalid, maxOIDCSecret)
	}
	box, err := o.sealer()
	if err != nil {
		return err
	}
	sealed, err := box.Seal(secret)
	if err != nil {
		return err
	}
	if err := o.st.SetAuthSecret(ctx, oidcSecretName, sealed); err != nil {
		return err
	}
	o.timeline(ctx, "", "", "auth.oidc_secret_set", map[string]any{"key_id": box.KeyID()})
	o.bus.Publish(events.Event{Type: events.SettingsUpdated})
	return nil
}

// DeleteOIDCClientSecret removes the client secret: Delta Agent is a public
// client from then on.
func (o *Orchestrator) DeleteOIDCClientSecret(ctx context.Context) error {
	if err := o.st.DeleteAuthSecret(ctx, oidcSecretName); err != nil {
		return err
	}
	o.timeline(ctx, "", "", "auth.oidc_secret_removed", nil)
	o.bus.Publish(events.Event{Type: events.SettingsUpdated})
	return nil
}

// SignInSettings is the admin's view of how people sign in. The API fills
// RedirectURI and Passkeys from the request.
type SignInSettings struct {
	Require      SettingValue[string]            `json:"require"`
	OIDC         SettingValue[config.OIDCConfig] `json:"oidc"`
	ClientSecret OIDCSecretState                 `json:"client_secret"`
	RedirectURI  string                          `json:"redirect_uri"`
	Passkeys     bool                            `json:"passkeys"`
	OIDCStatus   OIDCStatus                      `json:"oidc_status"`
}

// SignInSettings returns the sign-in policy and single sign-on settings.
func (o *Orchestrator) SignInSettings(ctx context.Context) SignInSettings {
	s := o.settingsSnapshot()
	cfg := o.conf()
	secret, _ := o.oidcSecretState(ctx)
	src, at := s.source(config.KeyAuthOIDC)
	return SignInSettings{
		Require: stringSetting(s, config.KeyAuthRequire, cfg.Auth.Require, s.file.Auth.Require),
		OIDC: SettingValue[config.OIDCConfig]{
			Value: cfg.Auth.OIDC.Clone(), FileValue: s.file.Auth.OIDC.Clone(), Source: src, UpdatedAt: at,
		},
		ClientSecret: secret,
		OIDCStatus:   o.OIDCStatus(ctx),
	}
}

// UpdateSignInSettingsInput changes the policy, single sign-on, or both.
type UpdateSignInSettingsInput struct {
	Require *string            `json:"require"`
	OIDC    *config.OIDCConfig `json:"oidc"`
}

// checkStrongRequire refuses to require strong sign-in on behalf of an
// account that has neither a passkey nor a linked identity: it would leave
// that admin a recovery window as the only way back. The operator token and
// a change that keeps strong pass.
func (o *Orchestrator) checkStrongRequire(ctx context.Context, require string) error {
	if require != config.RequireStrong || o.conf().Auth.Require == config.RequireStrong {
		return nil
	}
	a, ok := model.ActorFrom(ctx)
	if !ok || a.ID == model.ActorOperator {
		return nil
	}
	counts, err := o.st.CountSignIns(ctx, a.ID)
	if err != nil {
		return err
	}
	if c := counts[a.ID]; c.Passkeys == 0 && c.Identities == 0 {
		return fmt.Errorf("%w: add a passkey or link single sign-on to your own account first, so you can still sign in once a password alone is not enough", ErrInvalid)
	}
	return nil
}

// UpdateSignInSettings stores the live settings auth.require and auth.oidc.
func (o *Orchestrator) UpdateSignInSettings(ctx context.Context, in UpdateSignInSettingsInput) (*SignInSettings, error) {
	if in.Require == nil && in.OIDC == nil {
		return nil, fmt.Errorf("%w: give require, oidc or both", ErrInvalid)
	}
	var require string
	if in.Require != nil {
		var err error
		if require, err = config.NormalizeRequire(*in.Require); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if err := o.checkStrongRequire(ctx, require); err != nil {
			return nil, err
		}
	}
	var oc config.OIDCConfig
	if in.OIDC != nil {
		var err error
		if oc, err = config.NormalizeOIDC(*in.OIDC); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	_, err := o.changeSettings(ctx, "set", func(next *config.Overrides, file config.Config, _ *config.Config) error {
		if in.Require != nil {
			setStringOverride(next, file, config.KeyAuthRequire, require)
		}
		if in.OIDC != nil {
			if oc.Equal(file.Auth.OIDC) {
				next.AuthOIDC = nil
			} else {
				c := oc.Clone()
				next.AuthOIDC = &c
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	view := o.SignInSettings(ctx)
	return &view, nil
}

// OIDCCheck is what reading the provider found.
type OIDCCheck struct {
	OK                    bool   `json:"ok"`
	Issuer                string `json:"issuer,omitempty"`
	AuthorizationEndpoint string `json:"authorization_endpoint,omitempty"`
	Error                 string `json:"error,omitempty"`
}

// CheckOIDC reads the configured provider's discovery document and keys.
func (o *Orchestrator) CheckOIDC(ctx context.Context) (*OIDCCheck, error) {
	if o.Offline() {
		return nil, ErrOffline
	}
	cfg := o.conf().Auth.OIDC
	if !cfg.Enabled() {
		return nil, ErrOIDCOff
	}
	m, err := o.oidcClient().Check(ctx, cfg.Issuer)
	if err != nil {
		return &OIDCCheck{Error: strings.TrimPrefix(err.Error(), "oidc: ")}, nil
	}
	return &OIDCCheck{OK: true, Issuer: m.Issuer, AuthorizationEndpoint: m.AuthorizationEndpoint}, nil
}
