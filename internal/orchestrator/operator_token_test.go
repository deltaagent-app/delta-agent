package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// operatorTokenFixture is a data directory with a config.toml of its own.
func operatorTokenFixture(t *testing.T, body string) (string, config.Config, *store.Store) {
	t.Helper()
	t.Cleanup(secretbox.SetTestKDFIterations(1))
	dir := t.TempDir()
	// The secrets key lives in the data directory: never this machine's own.
	t.Setenv("XDG_DATA_HOME", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	st := newTestStore(t)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.DB = st.Path()
	return path, cfg, st
}

func operatorTokenServer(t *testing.T, path string, cfg config.Config, st *store.Store) *Orchestrator {
	t.Helper()
	o := New(Deps{Config: cfg, Store: st, Bus: events.New(), ConfigPath: path})
	t.Cleanup(o.Close)
	if key, err := o.keyPath(); err != nil || !strings.HasPrefix(key, filepath.Dir(path)) && !strings.HasPrefix(key, filepath.Dir(st.Path())) {
		t.Fatalf("the test would use the secrets key at %s, %v", key, err)
	}
	return o
}

func TestFirstSignIn(t *testing.T) {
	ctx := context.Background()
	path, cfg, st := operatorTokenFixture(t, "[server]\nauth = \"on\"\n")
	cfg, code, err := FirstSignIn(ctx, st, path, cfg, true)
	if err != nil || !userauth.IsSignInCode(code) || cfg.Server.TokenSHA256 == "" || cfg.Server.Token != "" {
		t.Fatalf("first start: code %v, server %+v, %v", code != "", cfg.Server, err)
	}
	if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), cfg.Server.TokenSHA256) || strings.Contains(string(raw), code) {
		t.Fatalf("config.toml:\n%s", raw)
	}

	// Nobody opened the link: the next start makes another token and link.
	unused := cfg.Server.TokenSHA256
	cfg, second, err := FirstSignIn(ctx, st, path, cfg, false)
	if err != nil || second == "" || second == code || cfg.Server.TokenSHA256 == unused {
		t.Fatalf("second start kept the token nobody has: %v", err)
	}
	o := operatorTokenServer(t, path, cfg, st)
	if _, err := o.RedeemSignInCode(ctx, code, cfg.Server.TokenSHA256, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("the replaced link still works: %v", err)
	}

	in, err := o.RedeemSignInCode(ctx, second, cfg.Server.TokenSHA256, "browser")
	if err != nil || !in.First || in.Unseen || userauth.HashToken(in.Token) != cfg.Server.TokenSHA256 {
		t.Fatalf("redeem: first %v, unseen %v, %v", in != nil && in.First, in != nil && in.Unseen, err)
	}
	if token, err := o.ResolveOperatorSession(ctx, in.Session, cfg.Server.TokenSHA256); err != nil || token != in.Token {
		t.Fatalf("the session does not carry the token: %v", err)
	}
	if _, err := o.RedeemSignInCode(ctx, second, cfg.Server.TokenSHA256, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a link worked twice: %v", err)
	}

	// Somebody has it now: a restart keeps the token and the session.
	after, third, err := FirstSignIn(ctx, st, path, cfg, false)
	if err != nil || third != "" || after.Server.TokenSHA256 != cfg.Server.TokenSHA256 {
		t.Fatalf("a restart replaced a token in use: %v", err)
	}
	if _, err := operatorTokenServer(t, path, after, st).ResolveOperatorSession(ctx, in.Session, after.Server.TokenSHA256); err != nil {
		t.Fatalf("the session did not survive a restart: %v", err)
	}
}

func TestFirstSignInNeedsAWritableConfig(t *testing.T) {
	path, cfg, st := operatorTokenFixture(t, "[server]\nauth = \"on\"\n")
	// A file where the folder should be refuses the write for root too.
	_, _, err := FirstSignIn(context.Background(), st, filepath.Join(path, "config.toml"), cfg, true)
	if err == nil || !strings.Contains(err.Error(), "token_sha256") {
		t.Fatalf("err = %v", err)
	}
}

// A link of the command line signs in without the token, and says so when
// nobody has it.
func TestMintedSignInCode(t *testing.T) {
	ctx := context.Background()
	path, cfg, st := operatorTokenFixture(t, "[server]\nauth = \"on\"\n")
	cfg, _, err := FirstSignIn(ctx, st, path, cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	o, sha := operatorTokenServer(t, path, cfg, st), cfg.Server.TokenSHA256
	o.CheckExternalDBWrites(ctx)
	code, err := MintSignInCode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	in, err := o.RedeemSignInCode(ctx, code, sha, "")
	if err != nil || in.Token != "" || in.First || !in.Unseen {
		t.Fatalf("redeem beside an unused first link = %+v, %v", in, err)
	}
	if token, err := o.ResolveOperatorSession(ctx, in.Session, sha); err != nil || token != "" {
		t.Fatalf("resolve = %q, %v", token, err)
	}
	if code, err = MintSignInCode(cfg); err != nil {
		t.Fatal(err)
	}
	if in, err = o.RedeemSignInCode(ctx, code, sha, ""); err != nil || in.Unseen {
		t.Fatalf("redeem once somebody signed in = %+v, %v", in, err)
	}
	if err := o.EndOperatorSession(ctx, in.Session); err != nil {
		t.Fatal(err)
	}
	if _, err := o.ResolveOperatorSession(ctx, in.Session, sha); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("an ended session still resolves: %v", err)
	}
	if code, err = MintSignInCode(cfg); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(cfg.Storage.DataDir, mintedDir, userauth.HashToken(code))
	raw, err := os.ReadFile(file)
	if err != nil || strings.Contains(string(raw), code) {
		t.Fatalf("the link's file: %v\n%s", err, raw)
	}
	if _, err := o.RedeemSignInCode(ctx, code, sha, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("the file outlives its link: %v", err)
	}
	// A server on another token, or a file that claims years, is refused.
	if err := os.WriteFile(filepath.Join(filepath.Dir(file), userauth.HashToken("pll_forever")),
		[]byte(`{"kind":"link","operator_sha256":"`+sha+`","expires_at":"2099-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := o.RedeemSignInCode(ctx, "pll_forever", sha, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a link without end = %v", err)
	}
	if o.CheckExternalDBWrites(ctx) {
		t.Fatal("a command's sign-in counts as a write behind the server's back")
	}
	if _, err := MintSignInCode(config.Config{}); err == nil {
		t.Fatal("a link was made for a server without a token")
	}
}

func TestRotateOperatorToken(t *testing.T) {
	ctx := context.Background()
	path, cfg, st := operatorTokenFixture(t, "# kept\n[server]\nauth = \"off\"\n")
	o := operatorTokenServer(t, path, cfg, st)
	box, err := o.sealer()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal("value")
	if err != nil {
		t.Fatal(err)
	}
	keyPath, err := o.keyPath()
	if err != nil {
		t.Fatal(err)
	}

	// From off: sign-in comes on and the plain key is locked.
	first, err := o.RotateOperatorToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil || loaded.Server.Auth != config.AuthOn || loaded.Server.TokenSHA256 != userauth.HashToken(first) {
		t.Fatalf("config.toml after the first token: %+v, %v", loaded.Server, err)
	}
	if o.conf().Server.TokenSHA256 != loaded.Server.TokenSHA256 || o.conf().Server.Auth != config.AuthOn {
		t.Fatalf("running config: %+v", o.conf().Server)
	}
	opens := func(token string) bool {
		t.Helper()
		box, err := secretbox.Load(keyPath, token)
		if err != nil {
			return false
		}
		v, err := box.Open(sealed)
		return err == nil && v == "value"
	}
	if state, err := secretbox.Inspect(keyPath); err != nil || state != secretbox.KeyLocked || !opens(first) {
		t.Fatalf("key is %q after the first token, %v", state, err)
	}
	session, err := o.OpenOperatorSession(ctx, first, "browser")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.ResolveOperatorSession(ctx, session, loaded.Server.TokenSHA256); err != nil {
		t.Fatal(err)
	}

	// Again, with the key open: it moves, and the old sign-ins end.
	second, err := o.RotateOperatorToken(ctx)
	if err != nil || second == first {
		t.Fatalf("rotate: %v", err)
	}
	if !opens(second) || opens(first) {
		t.Fatal("the key did not move to the new token")
	}
	for _, sha := range []string{userauth.HashToken(first), userauth.HashToken(second)} {
		if _, err := o.ResolveOperatorSession(ctx, session, sha); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("a session of the old token resolves: %v", err)
		}
	}

	// After a restart nothing has opened the key: changing the token now
	// would lose every stored value.
	if cfg, err = config.Load(path); err != nil {
		t.Fatal(err)
	}
	cfg.Server.DB = st.Path()
	restarted := operatorTokenServer(t, path, cfg, st)
	if _, err := restarted.RotateOperatorToken(ctx); !errors.Is(err, ErrConflict) {
		t.Fatalf("rotate with a locked key = %v, want ErrConflict", err)
	}
	if again, _ := config.Load(path); again.Server.TokenSHA256 != userauth.HashToken(second) || !opens(second) {
		t.Fatal("a refused change touched config.toml or the key")
	}
	restarted.UnlockSecrets(second)
	if third, err := restarted.RotateOperatorToken(ctx); err != nil || !opens(third) {
		t.Fatalf("rotate once the key is open: %v", err)
	}
	if raw, _ := os.ReadFile(path); !strings.HasPrefix(string(raw), "# kept\n") || strings.Contains(string(raw), second) {
		t.Fatalf("config.toml:\n%s", raw)
	}
}
