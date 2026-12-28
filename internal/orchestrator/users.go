package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
	"deltaagent.app/delta-agent/internal/webauthn"
)

// User accounts. While no account exists Delta Agent runs as before:
// the operator token from config.toml, or no sign-in at all. The first
// account must be an admin; from then on every request needs a sign-in (a
// session cookie or a personal API token), the operator token still works
// and acts as an admin, and an agent's run token keeps its own limits.
//
// The roles separate duties, and only one line between them is a hard
// boundary: an operator starts agents, and an agent runs commands as the
// server's OS user, so an operator can reach what that user can. A viewer
// starts nothing and reads no secret.

const (
	// SessionLifetime is how long a sign-in lasts.
	SessionLifetime = 30 * 24 * time.Hour
	// sessionCacheTTL is how long a resolved session or token is trusted
	// without asking the database again. A change made through the server
	// clears the cache at once; one made by `delta-agent user` while the server
	// runs applies within this. The accounts as notifications and the
	// waiting list see them (freshNotifyPeople) age by it too.
	sessionCacheTTL = 10 * time.Second
	// userCountTTL bounds how stale the server's idea of whether accounts
	// exist may be, for the same reason.
	userCountTTL = 3 * time.Second
	// touchEvery throttles last-seen writes.
	touchEvery = 5 * time.Minute
	// maxTokenName bounds a personal token's name.
	maxTokenName = 80
	// maxTokenDays bounds a personal token's lifetime when one is given.
	maxTokenDays = 3650
	// maxUserAgent bounds the user agent stored with a session.
	maxUserAgent = 200
)

// userCache keeps the answers every request needs: whether accounts exist,
// and who a session or token belongs to. mu is a leaf lock.
type userCache struct {
	mu       sync.Mutex
	count    int
	countAt  time.Time
	resolved map[string]resolvedCredential
}

type resolvedCredential struct {
	user    model.User
	tokenID string
	until   time.Time
}

func (c *userCache) clear() {
	c.mu.Lock()
	c.resolved = nil
	c.countAt = time.Time{}
	c.mu.Unlock()
}

// AccountsEnabled reports whether any user account exists, which is when
// Delta Agent asks everyone to sign in.
func (o *Orchestrator) AccountsEnabled(ctx context.Context) (bool, error) {
	o.users.mu.Lock()
	if !o.users.countAt.IsZero() && time.Since(o.users.countAt) < userCountTTL {
		n := o.users.count
		o.users.mu.Unlock()
		return n > 0, nil
	}
	o.users.mu.Unlock()
	n, _, err := o.st.CountUsers(ctx)
	if err != nil {
		return false, err
	}
	o.users.mu.Lock()
	o.users.count, o.users.countAt = n, time.Now()
	o.users.mu.Unlock()
	return n > 0, nil
}

// ListUsers returns every account.
func (o *Orchestrator) ListUsers(ctx context.Context) ([]model.User, error) {
	recs, err := o.st.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.User, len(recs))
	for i, r := range recs {
		out[i] = r.User
	}
	return out, nil
}

// ListUsersWithMethods returns every account with how many passkeys and
// identities each has, for the admin's list.
func (o *Orchestrator) ListUsersWithMethods(ctx context.Context) ([]model.User, error) {
	users, err := o.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	counts, err := o.st.CountSignIns(ctx, "")
	if err != nil {
		return nil, err
	}
	for i := range users {
		withCounts(&users[i], counts[users[i].ID])
	}
	return users, nil
}

func withCounts(u *model.User, c store.SignInCounts) {
	passkeys, identities := c.Passkeys, c.Identities
	u.Passkeys, u.Identities = &passkeys, &identities
}

// OwnAccount returns the signed-in user's account afresh, with its sign-in
// method counts.
func (o *Orchestrator) OwnAccount(ctx context.Context, userID string) (*model.User, error) {
	rec, err := o.st.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	counts, err := o.st.CountSignIns(ctx, userID)
	if err != nil {
		return nil, err
	}
	u := rec.User
	withCounts(&u, counts[userID])
	return &u, nil
}

// RecoveryWindow is how long a password an admin or `delta-agent user` set
// signs in on its own.
const RecoveryWindow = 24 * time.Hour

// normalizeEmail checks an optional account email: lower case, one '@'
// with something on both sides, no spaces, at most 254 bytes.
func normalizeEmail(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return "", nil
	}
	at := strings.LastIndexByte(email, '@')
	if len(email) > 254 || at < 1 || at == len(email)-1 || strings.ContainsAny(email, " \t\r\n<>,;\"") ||
		strings.Count(email, "@") != 1 {
		return "", fmt.Errorf("%w: %q is not an email address", ErrInvalid, email)
	}
	return email, nil
}

func emailTaken(email string) error {
	return &DuplicateNameError{Message: fmt.Sprintf("another account has the email %q", email)}
}

// UserDirectoryEntry is what every signed-in person may know about another:
// enough to name them.
type UserDirectoryEntry struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	Disabled    bool   `json:"disabled,omitempty"`
}

// UserDirectory lists every account by name, for showing who did what.
func (o *Orchestrator) UserDirectory(ctx context.Context) ([]UserDirectoryEntry, error) {
	users, err := o.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]UserDirectoryEntry, len(users))
	for i, u := range users {
		out[i] = UserDirectoryEntry{ID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Role: u.Role, Disabled: u.Disabled()}
	}
	return out, nil
}

// CreateUserInput is a new account.
type CreateUserInput struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Email       string `json:"email"`
	Role        string `json:"role"`
	// Password may be empty for any account but the first: it then signs
	// in through single sign-on, or once an admin sets a password.
	Password string `json:"password"`
	// AllProjects gives the account its role in every project; omitted, it
	// does. False limits it to Projects, which an admin cannot be.
	AllProjects *bool `json:"all_projects"`
	// Projects are the account's roles per project while it does not have
	// every project.
	Projects []model.ProjectGrant `json:"projects"`
}

// CreateUser adds an account. The first account must be an admin, since it
// switches sign-in on for everyone.
func (o *Orchestrator) CreateUser(ctx context.Context, in CreateUserInput) (*model.User, error) {
	username, err := userauth.NormalizeUsername(in.Username)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	display, err := userauth.NormalizeDisplayName(in.DisplayName)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	role := strings.TrimSpace(in.Role)
	if !userauth.ValidRole(role) {
		return nil, fmt.Errorf("%w: role must be admin, operator or viewer", ErrInvalid)
	}
	email, err := normalizeEmail(in.Email)
	if err != nil {
		return nil, err
	}
	n, _, err := o.st.CountUsers(ctx)
	if err != nil {
		return nil, err
	}
	if n == 0 && role != userauth.RoleAdmin {
		return nil, fmt.Errorf("%w: the first account must be an admin: it switches sign-in on for everyone", ErrInvalid)
	}
	if in.Password != "" || n == 0 {
		if err := userauth.CheckPassword(in.Password); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	limit, grants, err := NewAccountProjects(ctx, o.st, role, in.AllProjects, in.Projects)
	if err != nil {
		return nil, err
	}
	hash := ""
	var recovery *time.Time
	if in.Password != "" {
		if hash, err = userauth.HashPassword(in.Password); err != nil {
			return nil, err
		}
		// The person registers a passkey with it where one is required.
		at := time.Now().UTC().Add(RecoveryWindow)
		recovery = &at
	}
	rec, err := o.st.CreateUser(ctx, store.UserRecord{
		User: model.User{
			Username: username, DisplayName: display, Email: email, Role: role,
			RecoveryUntil: recovery, Projects: grants,
		},
		PasswordHash:  hash,
		LimitProjects: limit,
	})
	if errors.Is(err, store.ErrDuplicateEmail) {
		return nil, emailTaken(email)
	}
	if errors.Is(err, store.ErrDuplicate) {
		return nil, &DuplicateNameError{Message: fmt.Sprintf("the username %q is taken", username)}
	}
	if err != nil {
		return nil, err
	}
	o.users.clear()
	created := map[string]any{
		"user": rec.ID, "username": rec.Username, "role": rec.Role, "first": n == 0,
	}
	if limit {
		created["all_projects"], created["projects"] = false, rec.Projects
	}
	o.timeline(ctx, "", "", "user.created", created)
	o.notifyPeopleChanged(ctx)
	o.publishUsers()
	// A new admin's password opens the key from now on, when it is open to
	// wrap; under accounts without token_sha256 it locks a plain key.
	o.syncKeySlot(ctx, *rec, &in.Password)
	return &rec.User, nil
}

// UpdateUserInput changes an account. A nil field stays as it is.
type UpdateUserInput struct {
	DisplayName *string `json:"display_name"`
	Email       *string `json:"email"`
	Role        *string `json:"role"`
	Disabled    *bool   `json:"disabled"`
	// Password sets a new password, ending every session of the account.
	// An admin's reset opens the recovery window.
	Password *string `json:"password"`
	// AllProjects gives the account every project (true, dropping its
	// grants) or limits it to its grants (false). Making an account an
	// admin gives it every project.
	AllProjects *bool `json:"all_projects"`
	// Projects replaces the account's roles per project; only for an
	// account limited to some projects.
	Projects *[]model.ProjectGrant `json:"projects"`
	// own marks the account's own password change, which opens no
	// recovery window.
	own bool
	// timezone is the account's own zone, set only by its owner
	// (UpdateOwnProfile): an admin's PATCH cannot reach it.
	timezone *string
}

// UpdateUser changes an account. Nothing may leave the server without an
// enabled admin.
func (o *Orchestrator) UpdateUser(ctx context.Context, id string, in UpdateUserInput) (*model.User, error) {
	var ch store.UserChange
	if in.DisplayName != nil {
		display, err := userauth.NormalizeDisplayName(*in.DisplayName)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		ch.DisplayName = &display
	}
	if in.Role != nil {
		role := strings.TrimSpace(*in.Role)
		if !userauth.ValidRole(role) {
			return nil, fmt.Errorf("%w: role must be admin, operator or viewer", ErrInvalid)
		}
		ch.Role = &role
	}
	if in.Password != nil {
		if err := userauth.CheckPassword(*in.Password); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		hash, err := userauth.HashPassword(*in.Password)
		if err != nil {
			return nil, err
		}
		ch.PasswordHash = &hash
		if in.own {
			ch.ClearRecovery = true
		} else {
			at := time.Now().UTC().Add(RecoveryWindow)
			ch.RecoveryUntil = &at
		}
	}
	if in.Email != nil {
		email, err := normalizeEmail(*in.Email)
		if err != nil {
			return nil, err
		}
		ch.Email = &email
	}
	if in.timezone != nil {
		zone, err := NormalizeTimeZone(*in.timezone)
		if err != nil {
			return nil, err
		}
		ch.Timezone = &zone
	}
	ch.Disabled = in.Disabled
	before, err := o.st.GetUser(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := ChangeAccountProjects(ctx, o.st, before.User, in.AllProjects, in.Projects, &ch); err != nil {
		return nil, err
	}
	if err := o.keepWayInFor(ctx, *before, ch); err != nil {
		return nil, err
	}
	rec, err := o.st.UpdateUser(ctx, id, ch)
	if errors.Is(err, store.ErrDuplicateEmail) && ch.Email != nil {
		return nil, emailTaken(*ch.Email)
	}
	if err != nil {
		return nil, userError(err)
	}
	o.users.clear()
	o.syncKeySlot(ctx, *rec, in.Password)
	change := map[string]any{"user": rec.ID, "username": rec.Username}
	if before.Role != rec.Role {
		change["role"], change["from_role"] = rec.Role, before.Role
	}
	if before.Disabled() != rec.Disabled() {
		change["disabled"] = rec.Disabled()
	}
	if before.DisplayName != rec.DisplayName {
		change["display_name"] = rec.DisplayName
	}
	if before.Email != rec.Email {
		change["email"] = rec.Email
	}
	if before.Timezone != rec.Timezone {
		change["timezone"] = rec.Timezone
	}
	NoteAccountProjects(change, before.User, rec.User)
	if in.Password != nil {
		change["password_reset"] = true
	}
	o.timeline(ctx, "", "", "user.changed", change)
	// A disabled account's devices stop receiving; a new name shows on
	// what it owns.
	o.notifyPeopleChanged(ctx)
	o.publishUsers()
	// Which shared agents it can use, and others can use of it, may differ.
	o.agentSharingChanged(ctx)
	return &rec.User, nil
}

// DeleteUser removes an account, its sessions, tokens, personal secrets and
// key slots. Its name stays on the timeline.
func (o *Orchestrator) DeleteUser(ctx context.Context, id string) error {
	rec, err := o.st.GetUser(ctx, id)
	if err != nil {
		return err
	}
	if slotAdmin(*rec) {
		if err := o.keepWayIn(ctx, *rec, false); err != nil {
			return err
		}
	}
	// The store deletes the account's personal secrets with it; they are
	// listed first so the timeline says which went.
	personal, err := o.st.ListPersonalSecrets(ctx, id)
	if err != nil {
		return err
	}
	o.secretMu.Lock()
	err = o.st.DeleteUser(ctx, id)
	o.secretMu.Unlock()
	if err != nil {
		return userError(err)
	}
	o.users.clear()
	o.cancelThreadTurns(id, "")
	o.cancelActionClones(id, "")
	o.dropKeySlot(id, "account deleted", OwnKeySlots(id))
	o.timeline(ctx, "", "", "user.deleted", map[string]any{"user": rec.ID, "username": rec.Username})
	for _, r := range personal {
		o.secretChanged(ctx, "deleted", r.Secret, map[string]any{"reason": "account deleted"})
	}
	// Its devices, preferences and watches went with it.
	o.notifyPeopleChanged(ctx)
	o.publishUsers()
	// The agents it shared went too.
	o.agentSharingChanged(ctx)
	return nil
}

// keepWayInFor refuses ch when it would drop the last sign-in that opens a
// key locked with admins' key slots alone: it takes before's admin role
// or enabled state away, or sets a password while the key is locked, which
// cannot be wrapped.
func (o *Orchestrator) keepWayInFor(ctx context.Context, before store.UserRecord, ch store.UserChange) error {
	if !slotAdmin(before) {
		return nil
	}
	after := before
	if ch.Role != nil {
		after.Role = *ch.Role
	}
	if ch.Disabled != nil && *ch.Disabled {
		now := time.Now()
		after.DisabledAt = &now
	}
	switch {
	case !slotAdmin(after):
		return o.keepWayIn(ctx, before, false)
	case ch.PasswordHash != nil && o.openedBox() == nil:
		return o.keepWayIn(ctx, before, true)
	}
	return nil
}

func userError(err error) error {
	if errors.Is(err, store.ErrLastAdmin) {
		return fmt.Errorf("%w: keep at least one enabled admin: make another account an admin first", ErrInvalid)
	}
	return err
}

func (o *Orchestrator) publishUsers() {
	if o.bus != nil {
		o.bus.Publish(events.Event{Type: events.UsersUpdated})
	}
}

// ErrSignIn refuses a sign-in. It never says whether the username exists.
var ErrSignIn = errors.New("the username or password is wrong")

// SignIn checks a username and password and opens a session, returning its
// token (the cookie value) and the user. It knows no browser address, so an
// account with passkeys is refused (PasskeyElsewhereError):
// SignInWithPassword is the sign-in form's path.
func (o *Orchestrator) SignIn(ctx context.Context, username, password, userAgent string) (string, *model.User, error) {
	res, err := o.SignInWithPassword(ctx, PasswordSignIn{Username: username, Password: password, UserAgent: userAgent})
	if err != nil {
		return "", nil, err
	}
	return res.Token, res.User, nil
}

// PasswordSignIn is a username and password from a sign-in form.
type PasswordSignIn struct {
	Username  string
	Password  string
	UserAgent string
	// Site is where the browser is, for a passkey that confirms the
	// password; a zero Site has no passkeys.
	Site webauthn.Site
}

// SignInResult is a sign-in: a session, or the passkey challenge that
// still stands before one.
type SignInResult struct {
	Token        string
	User         *model.User
	SecondFactor *PasskeyChallenge
}

// SignInWithPassword checks a username and password. With the right
// password it opens a session, unless the account has passkeys (one must
// confirm the password, SecondFactor) or the instance requires strong
// sign-in (ErrStrongSignIn). A password inside its recovery window skips
// both.
func (o *Orchestrator) SignInWithPassword(ctx context.Context, in PasswordSignIn) (*SignInResult, error) {
	name, err := userauth.NormalizeUsername(in.Username)
	if err != nil {
		userauth.DummyVerify(in.Password)
		return nil, ErrSignIn
	}
	rec, err := o.st.GetUserByUsername(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		userauth.DummyVerify(in.Password)
		return nil, ErrSignIn
	}
	if err != nil {
		return nil, err
	}
	if !userauth.VerifyPassword(rec.PasswordHash, in.Password) || rec.Disabled() {
		return nil, ErrSignIn
	}
	// An admin's password opens a locked secrets key, or gets its slot
	// while the key is open (key_slots.go). The password alone is the key
	// material, so this runs before a passkey confirms it; that passkey may
	// hold a slot of its own.
	o.keySlotSignIn(ctx, *rec, in.Password)
	now := time.Now()
	if !rec.InRecovery(now) {
		challenge, err := o.passwordSecondFactor(ctx, *rec, in.Site)
		if err != nil {
			return nil, err
		}
		if challenge != nil {
			return &SignInResult{User: &rec.User, SecondFactor: challenge}, nil
		}
		if o.conf().Auth.Require == config.RequireStrong {
			return nil, ErrStrongSignIn
		}
	}
	token, err := o.completeSignIn(ctx, *rec, model.SignInPassword, in.UserAgent, map[string]any{"recovery": rec.InRecovery(now)})
	if err != nil {
		return nil, err
	}
	return &SignInResult{Token: token, User: &rec.User}, nil
}

// completeSignIn opens a session for rec after any method's checks passed
// and records the sign-in.
func (o *Orchestrator) completeSignIn(ctx context.Context, rec store.UserRecord, method, userAgent string, extra map[string]any) (string, error) {
	token, err := o.openSession(ctx, rec.ID, userAgent, method)
	if err != nil {
		return "", err
	}
	// Expired sessions match nothing; a sign-in is a good moment to drop
	// them, the table being small.
	if _, err := o.st.PruneSessions(ctx, time.Now().UTC()); err != nil {
		o.log.Debug("prune sessions", "err", err)
	}
	payload := map[string]any{"user": rec.ID, "method": method}
	for k, v := range extra {
		if v != false && v != "" && v != nil {
			payload[k] = v
		}
	}
	o.timeline(model.WithActor(ctx, actorOf(rec.User)), "", "", "user.signed_in", payload)
	return token, nil
}

func (o *Orchestrator) openSession(ctx context.Context, userID, userAgent, method string) (string, error) {
	token, err := userauth.NewSessionToken()
	if err != nil {
		return "", err
	}
	if err := o.st.CreateSession(ctx, userID, userauth.HashToken(token), clipUserAgent(userAgent), method, time.Now().UTC().Add(SessionLifetime)); err != nil {
		return "", err
	}
	return token, nil
}

// OpenSession signs userID in on a new session, for the account a person
// just made for themselves (the first admin) or a new password.
func (o *Orchestrator) OpenSession(ctx context.Context, userID, userAgent string) (string, error) {
	return o.openSession(ctx, userID, userAgent, model.SignInPassword)
}

// SignOut ends the session token belongs to.
func (o *Orchestrator) SignOut(ctx context.Context, token string) error {
	if !userauth.IsSessionToken(token) {
		return nil
	}
	if err := o.st.DeleteSession(ctx, userauth.HashToken(token)); err != nil {
		return err
	}
	o.users.clear()
	return nil
}

// ResolveSession returns the enabled user a session token belongs to, or
// ErrUnauthorized.
func (o *Orchestrator) ResolveSession(ctx context.Context, token string) (*model.User, error) {
	if !userauth.IsSessionToken(token) {
		return nil, ErrUnauthorized
	}
	hash := userauth.HashToken(token)
	if u, ok := o.cachedCredential(hash); ok {
		return &u.user, nil
	}
	now := time.Now().UTC()
	rec, seen, err := o.st.SessionUser(ctx, hash, now)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	if rec.Disabled() {
		return nil, ErrUnauthorized
	}
	if now.Sub(seen) > touchEvery {
		if err := o.st.TouchSession(ctx, hash, rec.ID, now); err != nil {
			o.log.Debug("touch session", "err", err)
		}
	}
	o.cacheCredential(hash, rec.User, "")
	return &rec.User, nil
}

// ResolveAPIToken returns the enabled user a personal API token belongs to,
// or ErrUnauthorized.
func (o *Orchestrator) ResolveAPIToken(ctx context.Context, token string) (*model.User, error) {
	if !userauth.IsAPIToken(token) {
		return nil, ErrUnauthorized
	}
	hash := userauth.HashToken(token)
	if u, ok := o.cachedCredential(hash); ok {
		return &u.user, nil
	}
	now := time.Now().UTC()
	rec, tok, err := o.st.TokenUser(ctx, hash, now)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	if rec.Disabled() {
		return nil, ErrUnauthorized
	}
	if tok.LastUsedAt == nil || now.Sub(*tok.LastUsedAt) > touchEvery {
		if err := o.st.TouchUserToken(ctx, tok.ID, rec.ID, now); err != nil {
			o.log.Debug("touch user token", "err", err)
		}
	}
	o.cacheCredential(hash, rec.User, tok.ID)
	return &rec.User, nil
}

func (o *Orchestrator) cachedCredential(hash string) (resolvedCredential, bool) {
	o.users.mu.Lock()
	defer o.users.mu.Unlock()
	r, ok := o.users.resolved[hash]
	if !ok || time.Now().After(r.until) {
		return resolvedCredential{}, false
	}
	return r, true
}

func (o *Orchestrator) cacheCredential(hash string, u model.User, tokenID string) {
	o.users.mu.Lock()
	defer o.users.mu.Unlock()
	if o.users.resolved == nil {
		o.users.resolved = make(map[string]resolvedCredential)
	}
	// A bounded cache: when it fills, start again rather than track ages.
	if len(o.users.resolved) >= 1024 {
		clear(o.users.resolved)
	}
	o.users.resolved[hash] = resolvedCredential{user: u, tokenID: tokenID, until: time.Now().Add(sessionCacheTTL)}
}

// actorOf is the timeline actor for a user.
func actorOf(u model.User) model.Actor { return model.Actor{ID: u.ID, Name: u.Name()} }

// UpdateOwnProfileInput is what a person may change about their own account.
type UpdateOwnProfileInput struct {
	DisplayName *string `json:"display_name"`
	// Timezone is an IANA zone name; "" follows the browser's zone.
	Timezone *string `json:"timezone"`
}

// UpdateOwnProfile changes the signed-in user's own display name and
// timezone.
func (o *Orchestrator) UpdateOwnProfile(ctx context.Context, userID string, in UpdateOwnProfileInput) (*model.User, error) {
	return o.UpdateUser(ctx, userID, UpdateUserInput{DisplayName: in.DisplayName, timezone: in.Timezone})
}

// maxTimeZoneName bounds a zone name; the longest IANA names are about 30
// bytes.
const maxTimeZoneName = 64

// NormalizeTimeZone checks a person's timezone: "" (follow the browser) or
// an IANA zone this host knows. "Local" is refused: it names whatever zone
// the server runs in, not the person's.
func NormalizeTimeZone(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}
	if len(name) > maxTimeZoneName {
		return "", fmt.Errorf("%w: timezone must be an IANA zone name such as \"Europe/Amsterdam\" or \"UTC\"", ErrInvalid)
	}
	loc, err := loadScheduleZone(name)
	if err != nil {
		return "", err
	}
	return loc.String(), nil
}

// ChangeOwnPassword sets a new password after checking the current one. It
// ends every session of the account, and returns a new session token for
// the browser that asked, so it stays signed in.
func (o *Orchestrator) ChangeOwnPassword(ctx context.Context, userID, current, next, userAgent string) (string, error) {
	rec, err := o.st.GetUser(ctx, userID)
	if err != nil {
		return "", err
	}
	if !userauth.VerifyPassword(rec.PasswordHash, current) {
		return "", fmt.Errorf("%w: the current password is wrong", ErrInvalid)
	}
	// The current password opens a locked key with its slot, so the slot is
	// wrapped under the new one instead of dropped.
	if slotHolder(*rec) && !o.vault.settled.Load() {
		if path, locked := o.lockedKeyPath(); locked {
			o.openWithSlot(ctx, path, *rec, slotTag(rec.PasswordHash), current)
		}
	}
	if _, err := o.UpdateUser(ctx, userID, UpdateUserInput{Password: &next, own: true}); err != nil {
		return "", err
	}
	return o.openSession(ctx, userID, userAgent, model.SignInPassword)
}

// ListOwnSessions returns the user's live sessions; current marks the one
// whose token is given.
func (o *Orchestrator) ListOwnSessions(ctx context.Context, userID, currentToken string) ([]model.UserSession, error) {
	sessions, hashes, err := o.st.ListSessions(ctx, userID, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	cur := ""
	if userauth.IsSessionToken(currentToken) {
		cur = userauth.HashToken(currentToken)
	}
	for i := range sessions {
		sessions[i].Current = hashes[i] == cur
	}
	return sessions, nil
}

// EndOwnSession signs one of the user's devices out by session id.
func (o *Orchestrator) EndOwnSession(ctx context.Context, userID, id string) error {
	if err := o.st.DeleteSessionByID(ctx, userID, id); err != nil {
		return err
	}
	o.users.clear()
	return nil
}

// EndOtherSessions signs the user out everywhere but the session whose
// token is given, and returns how many sessions ended.
func (o *Orchestrator) EndOtherSessions(ctx context.Context, userID, currentToken string) (int64, error) {
	keep := ""
	if userauth.IsSessionToken(currentToken) {
		keep = userauth.HashToken(currentToken)
	}
	n, err := o.st.DeleteUserSessions(ctx, userID, keep)
	if err != nil {
		return 0, err
	}
	o.users.clear()
	return n, nil
}

// ListOwnTokens returns the user's personal API tokens.
func (o *Orchestrator) ListOwnTokens(ctx context.Context, userID string) ([]model.UserToken, error) {
	return o.st.ListUserTokens(ctx, userID)
}

// CreateTokenInput is a new personal API token.
type CreateTokenInput struct {
	Name string `json:"name"`
	// ExpiresInDays is the token's lifetime; 0 means it does not expire.
	ExpiresInDays int `json:"expires_in_days"`
}

// CreatedToken is a new token with its value, shown this once.
type CreatedToken struct {
	model.UserToken
	Token string `json:"token"`
}

// CreateOwnToken makes a personal API token for the user.
func (o *Orchestrator) CreateOwnToken(ctx context.Context, userID string, in CreateTokenInput) (*CreatedToken, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > maxTokenName {
		return nil, fmt.Errorf("%w: name the token in 1 to %d characters", ErrInvalid, maxTokenName)
	}
	if in.ExpiresInDays < 0 || in.ExpiresInDays > maxTokenDays {
		return nil, fmt.Errorf("%w: expires_in_days must be 0 (never) to %d", ErrInvalid, maxTokenDays)
	}
	token, err := userauth.NewAPIToken()
	if err != nil {
		return nil, err
	}
	t := model.UserToken{UserID: userID, Name: name, Prefix: token[:userauth.DisplayPrefixLength]}
	if in.ExpiresInDays > 0 {
		at := time.Now().UTC().Add(time.Duration(in.ExpiresInDays) * 24 * time.Hour)
		t.ExpiresAt = &at
	}
	saved, err := o.st.CreateUserToken(ctx, t, userauth.HashToken(token))
	if err != nil {
		return nil, err
	}
	o.timeline(ctx, "", "", "user.token_created", map[string]any{"user": userID, "token": saved.ID, "name": saved.Name})
	return &CreatedToken{UserToken: *saved, Token: token}, nil
}

// RevokeOwnToken deletes one of the user's personal API tokens.
func (o *Orchestrator) RevokeOwnToken(ctx context.Context, userID, id string) error {
	if err := o.st.DeleteUserToken(ctx, userID, id); err != nil {
		return err
	}
	o.users.clear()
	o.timeline(ctx, "", "", "user.token_revoked", map[string]any{"user": userID, "token": id})
	return nil
}

// RecordOperatorSignIn notes on the timeline that the shared operator token
// signed a browser in while accounts exist; ctx carries its actor.
func (o *Orchestrator) RecordOperatorSignIn(ctx context.Context) {
	o.timeline(ctx, "", "", "user.signed_in", map[string]any{"operator_token": true})
}
