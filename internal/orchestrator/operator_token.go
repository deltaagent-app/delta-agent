package orchestrator

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// The operator token's sign-ins.
//
// Sign-in is on from the first start: it makes the operator token, writes
// only its SHA-256 to config.toml and prints a one-time link. The link holds
// a code, never the token, because the server's log keeps it and agents can
// read that log. The code is exchanged once for an operator session, the
// cookie a browser keeps, and that first exchange also hands the token to
// the person, who has not seen it yet.
//
// A session and a link each carry the operator token sealed under themselves
// (store.OperatorSessionRecord): the database alone opens nothing, and a
// browser that comes back after a restart still opens the secrets key. One
// made by a command (operator_token_mint.go) carries no token, since only the
// person has it: it signs in, but does not open a locked key.

const (
	// FirstSignInLifetime is how long the link of the first start works. A
	// restart replaces an unused one, so a later visit is never locked out.
	FirstSignInLifetime = 24 * time.Hour
	// SignInLinkLifetime is how long a link of `delta-agent token url` works.
	SignInLinkLifetime = 15 * time.Minute
	// operatorCacheFor is how long a resolved session is not read again.
	operatorCacheFor = 10 * time.Second
	// maxOperatorCache bounds the cache of resolved sessions.
	maxOperatorCache = 1000
)

// operatorSessions caches resolved operator sessions by hash and serialises
// changes of the token. mu is a leaf lock; rotate is held across one change,
// adopt while a command's sign-in moves into the store.
type operatorSessions struct {
	rotate sync.Mutex
	adopt  sync.Mutex
	mu     sync.Mutex
	cached map[string]cachedOperator
}

type cachedOperator struct {
	operatorSHA string
	token       string
	until       time.Time
}

func (c *operatorSessions) get(hash, operatorSHA string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.cached[hash]
	if !ok || e.operatorSHA != operatorSHA || !now.Before(e.until) {
		return "", false
	}
	return e.token, true
}

func (c *operatorSessions) put(hash, operatorSHA, token string, until time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cached == nil || len(c.cached) >= maxOperatorCache {
		c.cached = make(map[string]cachedOperator)
	}
	c.cached[hash] = cachedOperator{operatorSHA: operatorSHA, token: token, until: until}
}

func (c *operatorSessions) clear() {
	c.mu.Lock()
	c.cached = nil
	c.mu.Unlock()
}

// OperatorTokenSHA256 is the hex SHA-256 of the configured operator token, ""
// without one.
func OperatorTokenSHA256(s config.ServerConfig) string {
	if s.Token != "" {
		return userauth.HashToken(s.Token)
	}
	return s.TokenSHA256
}

// operatorBox seals an operator token under secret, a session or a link code:
// 32 random bytes, so one hash makes a key no one can guess.
func operatorBox(secret string) (*secretbox.Box, error) {
	key := sha256.Sum256([]byte("platform operator session\x00" + secret))
	return secretbox.New(key[:])
}

// createOperatorSession stores secret as a session or link of kind for the
// operator token operatorSHA names. token is that token when the caller has
// it, else "".
func createOperatorSession(ctx context.Context, st *store.Store, secret, kind, operatorSHA, token, userAgent string, lifetime time.Duration) error {
	if operatorSHA == "" {
		return errors.New("no operator token is configured")
	}
	sealed := ""
	if token != "" {
		box, err := operatorBox(secret)
		if err != nil {
			return err
		}
		if sealed, err = box.Seal(token); err != nil {
			return err
		}
	}
	return st.CreateOperatorSession(ctx, store.OperatorSessionRecord{
		TokenHash: userauth.HashToken(secret), Kind: kind, OperatorSHA256: operatorSHA, SealedToken: sealed,
		UserAgent: clipUserAgent(userAgent), ExpiresAt: time.Now().UTC().Add(lifetime),
	})
}

func clipUserAgent(ua string) string {
	if len(ua) > maxUserAgent {
		ua = ua[:maxUserAgent]
		for !utf8.ValidString(ua) {
			ua = ua[:len(ua)-1]
		}
	}
	return ua
}

// operatorTokenEdits are the config.toml changes that make token the
// operator's, with sign-in on and nothing but the hash in the file.
func operatorTokenEdits(token string) []config.Edit {
	return []config.Edit{
		{Key: "server.auth", Value: config.AuthOn},
		{Key: "server.token_sha256", Value: userauth.HashToken(token)},
		{Key: "server.token", Unset: true},
	}
}

// SetOperatorToken writes token as the operator's to the configuration file
// at path: sign-in on, and only the token's SHA-256.
func SetOperatorToken(path, token string) (config.Config, error) {
	return config.Set(path, operatorTokenEdits(token))
}

// adoptServerAuth copies the sign-in settings of from, a configuration just
// written, into cfg, which may carry overrides the file does not.
func adoptServerAuth(cfg *config.Config, from config.Config) {
	cfg.Server.Auth, cfg.Server.Token, cfg.Server.TokenSHA256 = from.Server.Auth, from.Server.Token, from.Server.TokenSHA256
}

// FirstSignIn makes sure a starting server that should ask for a sign-in has
// an operator token someone can get. It makes one when cfg has none and
// sign-in is on (needsToken), and again when the last start made one and
// nobody used its link. It returns cfg with the token's hash and the code of
// the new one-time link, "" when nothing was made. The secrets key is left
// alone: the first sign-in locks it, so a token nobody ever received never
// locks anything.
func FirstSignIn(ctx context.Context, st *store.Store, cfgPath string, cfg config.Config, needsToken bool) (config.Config, string, error) {
	if !needsToken && cfg.Server.TokenSHA256 != "" {
		unseen, err := st.OperatorTokenUnseen(ctx, cfg.Server.TokenSHA256)
		if err != nil {
			return cfg, "", err
		}
		needsToken = unseen
	}
	code := ""
	if needsToken {
		token, err := userauth.NewOperatorToken()
		if err != nil {
			return cfg, "", err
		}
		if code, err = userauth.NewSignInCode(); err != nil {
			return cfg, "", err
		}
		// The link first: a token whose link was never stored would be one
		// nobody can get.
		if err := createOperatorSession(ctx, st, code, store.OperatorFirstLink, userauth.HashToken(token), token, "", FirstSignInLifetime); err != nil {
			return cfg, "", err
		}
		written, err := SetOperatorToken(cfgPath, token)
		if err != nil {
			return cfg, "", fmt.Errorf("store the operator token's SHA-256: %w. Make the file writable for this start, set [server] token_sha256 in it, or set auth = \"off\"", err)
		}
		adoptServerAuth(&cfg, written)
	}
	return cfg, code, st.DeleteOperatorSessions(ctx, OperatorTokenSHA256(cfg.Server))
}

// OpenOperatorSession signs a browser in that presented the operator token.
func (o *Orchestrator) OpenOperatorSession(ctx context.Context, token, userAgent string) (string, error) {
	session, err := userauth.NewOperatorSession()
	if err != nil {
		return "", err
	}
	if err := createOperatorSession(ctx, o.st, session, store.OperatorSessionCookie, userauth.HashToken(token), token, userAgent, SessionLifetime); err != nil {
		return "", err
	}
	return session, nil
}

// OperatorSignIn is what a one-time sign-in code was exchanged for.
type OperatorSignIn struct {
	// Session is the new operator session, for the browser's cookie.
	Session string
	// Token is the operator token when the link carried it, else "".
	Token string
	// First says the token was never shown to anyone: the link is the one
	// printed by the start that made it.
	First bool
	// Unseen says nobody has the token: this was a link of `delta-agent token
	// url` while the first start's own link was still unused. The caller
	// makes a new token, or nothing would ever open the secrets key.
	Unseen bool
}

// RedeemSignInCode exchanges a one-time code for an operator session. A code
// that was used, ran out or stands for another operator token than
// operatorSHA is ErrUnauthorized.
func (o *Orchestrator) RedeemSignInCode(ctx context.Context, code, operatorSHA, userAgent string) (*OperatorSignIn, error) {
	if !userauth.IsSignInCode(code) || operatorSHA == "" {
		return nil, ErrUnauthorized
	}
	if err := o.adoptMinted(ctx, code); err != nil {
		return nil, err
	}
	rec, unseen, err := o.st.TakeOperatorLink(ctx, userauth.HashToken(code), operatorSHA, time.Now().UTC())
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	o.log.Info("operator sign-in with a one-time link", "first_start", rec.Kind == store.OperatorFirstLink)
	out := &OperatorSignIn{Token: o.openOperatorToken(code, rec.SealedToken), First: rec.Kind == store.OperatorFirstLink, Unseen: unseen}
	if out.Session, err = userauth.NewOperatorSession(); err != nil {
		return nil, err
	}
	if err := createOperatorSession(ctx, o.st, out.Session, store.OperatorSessionCookie, operatorSHA, out.Token, userAgent, SessionLifetime); err != nil {
		return nil, err
	}
	return out, nil
}

// ResolveOperatorSession returns the operator token a live session carries,
// "" for one that signs in without it. A session that ended, or stands for
// another operator token than operatorSHA, is ErrUnauthorized.
func (o *Orchestrator) ResolveOperatorSession(ctx context.Context, session, operatorSHA string) (string, error) {
	if !userauth.IsOperatorSession(session) || operatorSHA == "" {
		return "", ErrUnauthorized
	}
	hash, now := userauth.HashToken(session), time.Now().UTC()
	if token, ok := o.operators.get(hash, operatorSHA, now); ok {
		return token, nil
	}
	rec, err := o.st.OperatorSession(ctx, hash, operatorSHA, now)
	if errors.Is(err, store.ErrNotFound) {
		// The first request of a command that signed itself in.
		if err := o.adoptMinted(ctx, session); err != nil {
			return "", err
		}
		rec, err = o.st.OperatorSession(ctx, hash, operatorSHA, now)
	}
	if errors.Is(err, store.ErrNotFound) {
		return "", ErrUnauthorized
	}
	if err != nil {
		return "", err
	}
	token := o.openOperatorToken(session, rec.SealedToken)
	until := now.Add(operatorCacheFor)
	if rec.ExpiresAt.Before(until) {
		until = rec.ExpiresAt
	}
	o.operators.put(hash, operatorSHA, token, until)
	return token, nil
}

// openOperatorToken opens the token sealed under secret, "" for none or one
// that does not open.
func (o *Orchestrator) openOperatorToken(secret, sealed string) string {
	if sealed == "" {
		return ""
	}
	box, err := operatorBox(secret)
	if err != nil {
		return ""
	}
	token, err := box.Open(sealed)
	if err != nil {
		o.log.Warn("operator session: its token does not open", "err", err)
		return ""
	}
	return token
}

// EndOperatorSession signs the browser with session out.
func (o *Orchestrator) EndOperatorSession(ctx context.Context, session string) error {
	if !userauth.IsOperatorSession(session) {
		return nil
	}
	if err := o.st.DeleteOperatorSession(ctx, userauth.HashToken(session)); err != nil {
		return err
	}
	o.operators.clear()
	return nil
}

// RotateOperatorToken makes a new operator token while the server runs,
// turning sign-in on when it was off. config.toml gets its SHA-256, the open
// secrets key is locked under it, and every browser and link signed in with
// the one before is signed out. The token is returned once and kept nowhere.
//
// This is the way back for someone who lost the token: `delta-agent token url`
// signs them in, and the key this process holds open moves to the new token.
// A key that is locked cannot move, so the change is refused then, rather
// than leave every stored value unreadable.
func (o *Orchestrator) RotateOperatorToken(ctx context.Context) (string, error) {
	if o.configPath == "" {
		return "", fmt.Errorf("%w: this server does not know its config.toml", ErrUnavailable)
	}
	o.operators.rotate.Lock()
	defer o.operators.rotate.Unlock()
	keyPath, err := o.keyPath()
	if err != nil {
		return "", err
	}
	info, err := secretbox.Describe(keyPath)
	if err != nil {
		return "", err
	}
	if info.State == secretbox.KeyLocked && o.openedBox() == nil {
		return "", fmt.Errorf("%w: the secrets key is locked, so it cannot move to a new token and every stored value would be lost. "+
			"Sign in with the current operator token (or an admin's password) first; with sign-in off, turn [server] auth on again for that. If nobody has it any more, move %s aside, restart Delta Agent, make the token and enter the values again",
			ErrConflict, keyPath)
	}
	before, err := os.ReadFile(o.configPath)
	if err != nil {
		return "", fmt.Errorf("%w: read config.toml: %v", ErrUnavailable, err)
	}
	token, err := userauth.NewOperatorToken()
	if err != nil {
		return "", err
	}
	written, err := SetOperatorToken(o.configPath, token)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if err := o.moveKeyToToken(keyPath, info.State, token); err != nil {
		if back := os.WriteFile(o.configPath, before, 0o600); back != nil {
			o.log.Error("operator token: config.toml was not restored", "err", back)
		}
		return "", fmt.Errorf("lock the secrets key with the new token: %w", err)
	}
	was := OperatorTokenSHA256(o.conf().Server) != ""
	o.live.mu.Lock()
	adoptServerAuth(&o.live.file, written)
	effective := o.conf().Clone()
	adoptServerAuth(&effective, written)
	o.cfg.Store(&effective)
	o.live.mu.Unlock()
	// Opens, creates or locks a key this process had not settled yet.
	o.UnlockSecrets(token)
	if err := o.st.DeleteOperatorSessions(ctx, userauth.HashToken(token)); err != nil {
		// They stand for the old token, so they open nothing anyway.
		o.log.Warn("operator token: old sessions not removed", "err", err)
	}
	o.operators.clear()
	o.log.Info("the operator token was replaced; config.toml holds its SHA-256")
	o.timeline(ctx, "", "", "operator_token.changed", map[string]any{"replaced": was})
	return token, nil
}

// moveKeyToToken locks the key file this process holds open under token. A
// missing file, and a plain one the process has not settled, are left to
// UnlockSecrets once the token is configured.
func (o *Orchestrator) moveKeyToToken(path string, state secretbox.KeyState, token string) error {
	switch state {
	case secretbox.KeyLocked:
		if err := secretbox.WrapToken(path, o.openedBox(), token); err != nil {
			return err
		}
		o.vault.tokenless.Store(false)
		return nil
	case secretbox.KeyPlain:
		return secretbox.Relock(path, "", token)
	}
	return nil
}
