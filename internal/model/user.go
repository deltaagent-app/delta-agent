package model

import (
	"context"
	"time"
)

// User is a person who signs in to Delta Agent. While no user exists
// Delta Agent runs as before: the single operator token, or no sign-in at all.
// The password hash never leaves the store.
type User struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	// DisplayName is how the timeline and the UI name the user; empty means
	// the username stands in.
	DisplayName string `json:"display_name"`
	// Email is optional, lower case and unique; single sign-on links an
	// account it has not seen by it.
	Email string `json:"email,omitempty"`
	// Role is admin, operator or viewer (userauth.Role*).
	Role string `json:"role"`
	// Timezone is the IANA zone the person chose for themselves: Agent Work
	// sources ranges and Insights weeks are cut in it. Empty follows the
	// zone of the browser they use (the X-Platform-Timezone header).
	Timezone string `json:"timezone,omitempty"`
	// HasPassword is false for an account that cannot sign in with a
	// password yet.
	HasPassword bool `json:"has_password"`
	// RecoveryUntil ends the window in which a password an admin or
	// `delta-agent user` set signs in on its own, even where a passkey or
	// single sign-on is required.
	RecoveryUntil *time.Time `json:"recovery_until,omitempty"`
	// Passkeys and Identities count the account's passkeys and linked
	// single sign-on identities; filled where the API lists accounts and
	// for GET /api/me, nil elsewhere.
	Passkeys   *int `json:"passkeys,omitempty"`
	Identities *int `json:"identities,omitempty"`
	// AllProjects is set when Role applies in every project, as it did
	// before project membership. When it is false the account
	// reaches only the projects in Projects, each with the role granted
	// there. An admin always reaches every project.
	AllProjects bool `json:"all_projects"`
	// Projects are the account's grants while AllProjects is false; empty
	// otherwise.
	Projects   []ProjectGrant `json:"projects,omitempty"`
	DisabledAt *time.Time     `json:"disabled_at,omitempty"`
	LastSeenAt *time.Time     `json:"last_seen_at,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
}

// Name is how the user is shown: the display name, else the username.
func (u User) Name() string {
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Username
}

// Disabled reports whether the account is switched off.
func (u User) Disabled() bool { return u.DisabledAt != nil }

// ProjectGrant is one account's role in one project: viewer or
// operator, never above the account's own role.
type ProjectGrant struct {
	ProjectID string `json:"project_id"`
	Role      string `json:"role"`
}

// PersonRef names an account where a row points at one: an issue's assignee,
// a task's watcher, a push device's owner. Name is the display name, else the
// username; Disabled marks an account that is switched off.
type PersonRef struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Disabled bool   `json:"disabled,omitempty"`
}

// UserToken is a personal API token, as its owner sees it: never the token
// itself, which is shown once when it is made.
type UserToken struct {
	ID     string `json:"id"`
	UserID string `json:"user_id"`
	Name   string `json:"name"`
	// Prefix is the token's first characters, to tell tokens apart.
	Prefix     string     `json:"prefix"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

// UserSession is a browser's sign-in, as its owner sees it.
type UserSession struct {
	// ID is a short, non-secret handle: the first characters of the token's
	// hash. It names the session for a sign-out of one device.
	ID        string `json:"id"`
	UserAgent string `json:"user_agent,omitempty"`
	// Method is how it signed in: password, password+passkey, passkey or
	// oidc.
	Method     string    `json:"method"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	// Current marks the session the request came from.
	Current bool `json:"current,omitempty"`
}

// InRecovery reports whether a password alone signs u in at now.
func (u User) InRecovery(now time.Time) bool {
	return u.RecoveryUntil != nil && now.Before(*u.RecoveryUntil)
}

// Session sign-in methods (UserSession.Method, user.signed_in's method).
const (
	SignInPassword        = "password"
	SignInPasswordPasskey = "password+passkey"
	SignInPasskey         = "passkey"
	SignInOIDC            = "oidc"
)

// Passkey is one of an account's WebAuthn credentials, as its owner sees
// it: never the key itself.
type Passkey struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// RPID is the host name it was registered at; it signs in only there.
	RPID string `json:"rp_id"`
	// Discoverable says the authenticator keeps it, so it signs in without
	// a username; false also when the browser did not say.
	Discoverable bool `json:"discoverable"`
	// BackedUp says it is synced (a platform passkey), not bound to one
	// device.
	BackedUp bool `json:"backed_up"`
	// OpensKey says signing in with it opens the secrets key (an admin's
	// passkey with a key slot). It is read from the key file, not stored.
	OpensKey   bool       `json:"opens_key,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// UserIdentity is an account's identity at an OpenID Connect provider.
type UserIdentity struct {
	ID         string     `json:"id"`
	Issuer     string     `json:"issuer"`
	Email      string     `json:"email"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// Actor is the person behind a change: a signed-in user, or the shared
// operator token once accounts exist. The API puts it on the request's
// context, and the store stamps it on every timeline event appended with
// that context, so attribution needs no change at each call site.
type Actor struct {
	// ID is the user's id, or ActorOperator for the operator token.
	ID string
	// Name is the user's display name (or username) at the time.
	Name string
}

// ActorOperator is the actor id of a request made with the shared operator
// token while user accounts exist.
const ActorOperator = "operator"

// OperatorActorName names the shared operator token on the timeline.
const OperatorActorName = "Operator token"

type actorKey struct{}

// WithActor returns ctx carrying a. A zero Actor leaves ctx unchanged.
func WithActor(ctx context.Context, a Actor) context.Context {
	if a.ID == "" {
		return ctx
	}
	return context.WithValue(ctx, actorKey{}, a)
}

// ActorFrom returns the actor ctx carries, if any.
func ActorFrom(ctx context.Context) (Actor, bool) {
	a, ok := ctx.Value(actorKey{}).(Actor)
	return a, ok && a.ID != ""
}

// WithoutActor returns ctx with no actor, for work a request starts that
// nobody should be named for (an agent's own turn, a background sweep).
func WithoutActor(ctx context.Context) context.Context {
	if _, ok := ActorFrom(ctx); !ok {
		return ctx
	}
	return context.WithValue(ctx, actorKey{}, Actor{})
}
