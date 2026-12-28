package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/oidc"
	"deltaagent.app/delta-agent/internal/oidc/oidctest"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
	"deltaagent.app/delta-agent/internal/webauthn"
	"deltaagent.app/delta-agent/internal/webauthn/webauthntest"
)

var testSite = webauthn.Site{Origin: "http://localhost:8789", RPID: "localhost"}

// signInOrchestrator is a server with an admin ada and a viewer vic, both
// with passwords and past their recovery windows.
func signInOrchestrator(t *testing.T) (*Orchestrator, *model.User, *model.User) {
	t.Helper()
	o, st := newTestOrchestrator(t)
	t.Cleanup(userauth.SetTestIterations(1000))
	ctx := context.Background()
	ada, err := o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleAdmin, Password: adaPassword, Email: "Ada@Example.test"})
	if err != nil {
		t.Fatal(err)
	}
	vic, err := o.CreateUser(ctx, CreateUserInput{Username: "vic", Role: userauth.RoleViewer, Password: bobPassword})
	if err != nil {
		t.Fatal(err)
	}
	if ada.Email != "ada@example.test" || ada.RecoveryUntil == nil {
		t.Fatalf("ada = %+v", ada)
	}
	for _, id := range []string{ada.ID, vic.ID} {
		if _, err := st.UpdateUser(ctx, id, store.UserChange{ClearRecovery: true}); err != nil {
			t.Fatal(err)
		}
	}
	return o, ada, vic
}

func registerPasskey(t *testing.T, o *Orchestrator, a *webauthntest.Authenticator, userID string) *model.Passkey {
	t.Helper()
	ctx := context.Background()
	created, err := o.BeginPasskeyRegistration(ctx, userID, testSite)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := a.Create(created.Options)
	if err != nil {
		t.Fatal(err)
	}
	key, err := o.FinishPasskeyRegistration(ctx, userID, testSite, RegisterPasskeyInput{Flow: created.Flow, Name: "Laptop", Credential: resp})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	return &key.Passkey
}

func setRequire(t *testing.T, o *Orchestrator, byUser, require string) error {
	t.Helper()
	ctx := model.WithActor(context.Background(), model.Actor{ID: byUser, Name: byUser})
	_, err := o.UpdateSignInSettings(ctx, UpdateSignInSettingsInput{Require: &require})
	return err
}

func TestPasskeySignInAndSecondFactor(t *testing.T) {
	o, ada, vic := signInOrchestrator(t)
	ctx := context.Background()
	a := webauthntest.New(testSite.Origin)

	// Without a passkey a password signs in.
	res, err := o.SignInWithPassword(ctx, PasswordSignIn{Username: "ada", Password: adaPassword, Site: testSite})
	if err != nil || res.Token == "" || res.SecondFactor != nil {
		t.Fatalf("password alone: %+v %v", res, err)
	}

	key := registerPasskey(t, o, a, ada.ID)
	if key.RPID != "localhost" || key.Name != "Laptop" {
		t.Fatalf("passkey = %+v", key)
	}
	if _, err := o.BeginPasskeyRegistration(ctx, ada.ID, webauthn.Site{}); !errors.Is(err, ErrPasskeysUnavailable) {
		t.Fatalf("an IP address: %v", err)
	}

	// Passwordless.
	ch, err := o.BeginPasskeySignIn(ctx, testSite)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Options.UserVerification != "required" || len(ch.Options.AllowCredentials) != 0 {
		t.Fatalf("options = %+v", ch.Options)
	}
	resp, err := a.Get(ch.Options)
	if err != nil {
		t.Fatal(err)
	}
	res, err = o.FinishPasskeySignIn(ctx, testSite, ch.Flow, resp, "test")
	if err != nil || res.User.ID != ada.ID || res.Token == "" {
		t.Fatalf("passkey sign-in: %+v %v", res, err)
	}
	if _, err := o.FinishPasskeySignIn(ctx, testSite, ch.Flow, resp, "test"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a challenge used twice: %v", err)
	}
	sessions, err := o.ListOwnSessions(ctx, ada.ID, res.Token)
	if err != nil || !hasMethod(sessions, model.SignInPasskey) {
		t.Fatalf("sessions = %+v %v", sessions, err)
	}

	// Now the password asks for the passkey.
	var elsewhere *PasskeyElsewhereError
	if _, _, err := o.SignIn(ctx, "ada", adaPassword, "test"); !errors.As(err, &elsewhere) {
		t.Fatalf("SignIn without a browser address: %v", err)
	}
	res, err = o.SignInWithPassword(ctx, PasswordSignIn{Username: "ada", Password: adaPassword, Site: testSite})
	if err != nil || res.SecondFactor == nil || res.Token != "" {
		t.Fatalf("second factor: %+v %v", res, err)
	}
	if n := len(res.SecondFactor.Options.AllowCredentials); n != 1 || res.SecondFactor.Options.UserVerification != "preferred" {
		t.Fatalf("second factor options = %+v", res.SecondFactor.Options)
	}
	// Presence alone is enough after a password.
	a.UV = false
	resp, err = a.Get(res.SecondFactor.Options)
	if err != nil {
		t.Fatal(err)
	}
	res, err = o.FinishPasskeySignIn(ctx, testSite, res.SecondFactor.Flow, resp, "test")
	if err != nil || res.User.ID != ada.ID {
		t.Fatalf("password then passkey: %+v %v", res, err)
	}
	sessions, _ = o.ListOwnSessions(ctx, ada.ID, "")
	if !hasMethod(sessions, model.SignInPasswordPasskey) {
		t.Fatalf("sessions = %+v", sessions)
	}
	// ...but not for a passwordless sign-in.
	ch, _ = o.BeginPasskeySignIn(ctx, testSite)
	resp, _ = a.Get(ch.Options)
	if _, err := o.FinishPasskeySignIn(ctx, testSite, ch.Flow, resp, "test"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("passwordless without user verification: %v", err)
	}
	a.UV = true

	// Vic's passkey cannot answer Ada's second factor.
	b := webauthntest.New(testSite.Origin)
	registerPasskey(t, o, b, vic.ID)
	res, _ = o.SignInWithPassword(ctx, PasswordSignIn{Username: "ada", Password: adaPassword, Site: testSite})
	opts := res.SecondFactor.Options
	opts.AllowCredentials = nil
	resp, err = b.Get(opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.FinishPasskeySignIn(ctx, testSite, res.SecondFactor.Flow, resp, "test"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("another account's passkey: %v", err)
	}

	// At another address the passkey does not exist: the password is
	// refused rather than let through alone.
	other := webauthn.Site{Origin: "https://box.example.test", RPID: "box.example.test"}
	if _, err := o.SignInWithPassword(ctx, PasswordSignIn{Username: "ada", Password: adaPassword, Site: other}); !errors.As(err, &elsewhere) ||
		elsewhere.Hosts[0] != "localhost" {
		t.Fatalf("passkeys elsewhere: %v", err)
	}
	if _, err := o.SignInWithPassword(ctx, PasswordSignIn{Username: "ada", Password: adaPassword}); !errors.As(err, &elsewhere) {
		t.Fatalf("an address with no passkeys at all: %v", err)
	}
	// A wrong password says nothing about passkeys.
	if _, err := o.SignInWithPassword(ctx, PasswordSignIn{Username: "ada", Password: "wrong-password", Site: testSite}); !errors.Is(err, ErrSignIn) {
		t.Fatalf("wrong password: %v", err)
	}
}

func hasMethod(sessions []model.UserSession, method string) bool {
	for _, s := range sessions {
		if s.Method == method {
			return true
		}
	}
	return false
}

func TestStrongSignInAndRecovery(t *testing.T) {
	o, ada, vic := signInOrchestrator(t)
	ctx := context.Background()

	// Ada has no passkey yet: requiring strong sign-in would lock her out.
	if err := setRequire(t, o, ada.ID, config.RequireStrong); !errors.Is(err, ErrInvalid) {
		t.Fatalf("strong from an admin without a passkey: %v", err)
	}
	adaCtx := model.WithActor(ctx, model.Actor{ID: ada.ID, Name: "ada"})
	if _, err := o.UpdateSettings(adaCtx, map[string]json.RawMessage{config.KeyAuthRequire: json.RawMessage(`"strong"`)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("strong through the settings page from an admin without a passkey: %v", err)
	}
	registerPasskey(t, o, webauthntest.New(testSite.Origin), ada.ID)
	if err := setRequire(t, o, ada.ID, config.RequireStrong); err != nil {
		t.Fatal(err)
	}
	if o.SignInPolicy() != config.RequireStrong {
		t.Fatalf("policy = %q", o.SignInPolicy())
	}

	// Vic has only a password: refused, and a wrong one still reads as wrong.
	if _, err := o.SignInWithPassword(ctx, PasswordSignIn{Username: "vic", Password: bobPassword, Site: testSite}); !errors.Is(err, ErrStrongSignIn) {
		t.Fatalf("password alone under strong: %v", err)
	}
	if _, err := o.SignInWithPassword(ctx, PasswordSignIn{Username: "vic", Password: "not-vics-password", Site: testSite}); !errors.Is(err, ErrSignIn) {
		t.Fatalf("a wrong password under strong: %v", err)
	}
	// Ada's password still leads to her passkey.
	if res, err := o.SignInWithPassword(ctx, PasswordSignIn{Username: "ada", Password: adaPassword, Site: testSite}); err != nil || res.SecondFactor == nil {
		t.Fatalf("ada under strong: %+v %v", res, err)
	}

	// An admin's reset opens the recovery window: the password alone works,
	// even past Ada's passkey after her own reset.
	newPassword := "vic-new-password"
	if _, err := o.UpdateUser(ctx, vic.ID, UpdateUserInput{Password: &newPassword}); err != nil {
		t.Fatal(err)
	}
	res, err := o.SignInWithPassword(ctx, PasswordSignIn{Username: "vic", Password: newPassword, Site: testSite})
	if err != nil || res.Token == "" {
		t.Fatalf("inside the recovery window: %+v %v", res, err)
	}
	if _, err := o.UpdateUser(ctx, ada.ID, UpdateUserInput{Password: &newPassword}); err != nil {
		t.Fatal(err)
	}
	if res, err := o.SignInWithPassword(ctx, PasswordSignIn{Username: "ada", Password: newPassword, Site: testSite}); err != nil || res.Token == "" {
		t.Fatalf("a reset password past the passkey: %+v %v", res, err)
	}
	// Changing one's own password closes the window.
	if _, err := o.ChangeOwnPassword(ctx, vic.ID, newPassword, "vic-own-password", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.SignInWithPassword(ctx, PasswordSignIn{Username: "vic", Password: "vic-own-password", Site: testSite}); !errors.Is(err, ErrStrongSignIn) {
		t.Fatalf("after an own change: %v", err)
	}
	// An expired window is no window.
	past := time.Now().Add(-time.Minute)
	if _, err := o.st.UpdateUser(ctx, ada.ID, store.UserChange{RecoveryUntil: &past}); err != nil {
		t.Fatal(err)
	}
	if res, err := o.SignInWithPassword(ctx, PasswordSignIn{Username: "ada", Password: newPassword, Site: testSite}); err != nil || res.SecondFactor == nil {
		t.Fatalf("an expired window: %+v %v", res, err)
	}
}

func TestKeepOneWayToSignIn(t *testing.T) {
	o, ada, _ := signInOrchestrator(t)
	ctx := context.Background()
	// An account without a password, signing in by passkey alone.
	noPass, err := o.CreateUser(ctx, CreateUserInput{Username: "np", Role: userauth.RoleViewer})
	if err != nil {
		t.Fatalf("an account without a password: %v", err)
	}
	if noPass.HasPassword || noPass.RecoveryUntil != nil {
		t.Fatalf("np = %+v", noPass)
	}
	key := registerPasskey(t, o, webauthntest.New(testSite.Origin), noPass.ID)
	if err := o.DeleteOwnPasskey(ctx, noPass.ID, key.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the last way in: %v", err)
	}
	if err := o.DeleteOwnPasskey(ctx, ada.ID, key.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("another's passkey: %v", err)
	}
	adaKey := registerPasskey(t, o, webauthntest.New(testSite.Origin), ada.ID)
	if err := o.DeleteOwnPasskey(ctx, ada.ID, adaKey.ID); err != nil {
		t.Fatalf("a passkey beside a password: %v", err)
	}
	users, err := o.ListUsersWithMethods(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range users {
		if u.ID == noPass.ID && (u.Passkeys == nil || *u.Passkeys != 1) {
			t.Fatalf("np's passkeys = %v", u.Passkeys)
		}
	}
	// The first account needs a password; emails are unique.
	if _, err := o.CreateUser(ctx, CreateUserInput{Username: "dup", Role: userauth.RoleViewer, Email: "ada@example.test"}); err == nil {
		t.Fatal("a taken email was accepted")
	}
	if _, err := o.CreateUser(ctx, CreateUserInput{Username: "bad", Role: userauth.RoleViewer, Email: "not-an-email"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a bad email: %v", err)
	}
}

// oidcOrchestrator configures single sign-on against a fake provider.
func oidcOrchestrator(t *testing.T, secret string, edit func(*config.OIDCConfig)) (*Orchestrator, *oidctest.Provider, *model.User) {
	t.Helper()
	o, ada, _ := signInOrchestrator(t)
	p := oidctest.New("platform", secret)
	t.Cleanup(p.Close)
	o.SetOIDCClient(oidc.NewClient(p.Client()))
	cfg := config.OIDCConfig{Issuer: p.Issuer, ClientID: "platform", Label: "Example ID"}
	if edit != nil {
		edit(&cfg)
	}
	if _, err := o.UpdateSignInSettings(context.Background(), UpdateSignInSettingsInput{OIDC: &cfg}); err != nil {
		t.Fatal(err)
	}
	if secret != "" {
		if err := o.SetOIDCClientSecret(context.Background(), secret); err != nil {
			t.Fatal(err)
		}
	}
	return o, p, ada
}

// roundTrip runs one OIDC flow for whoever p.Next names; tamper may change
// the callback before it reaches the server.
func roundTrip(t *testing.T, o *Orchestrator, p *oidctest.Provider, linkUser string, tamper func(*FinishOIDCInput)) OIDCOutcome {
	t.Helper()
	authURL, binding, err := o.BeginOIDC(context.Background(), BeginOIDCInput{
		RedirectURI: "http://localhost:8789/api/auth/oidc/callback", Next: "/tasks?x=1", LinkUserID: linkUser,
	})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	back, err := p.Authorize(authURL)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(back)
	in := FinishOIDCInput{State: u.Query().Get("state"), Code: u.Query().Get("code"), Error: u.Query().Get("error"), Binding: binding, UserAgent: "test"}
	if tamper != nil {
		tamper(&in)
	}
	return o.FinishOIDC(context.Background(), in)
}

func TestOIDCSignIn(t *testing.T) {
	o, p, ada := oidcOrchestrator(t, "client-secret", nil)
	ctx := context.Background()

	if st := o.OIDCStatus(ctx); !st.Enabled || !st.Available || st.Label != "Example ID" {
		t.Fatalf("status = %+v", st)
	}
	view := o.SignInSettings(ctx)
	if !view.ClientSecret.Set || view.ClientSecret.Locked || view.OIDC.Source != "override" {
		t.Fatalf("settings = %+v", view)
	}

	// An unverified email links nothing; "link" makes no account.
	p.Next = map[string]any{"sub": "ada-1", "email": "ada@example.test", "email_verified": false}
	if out := roundTrip(t, o, p, "", nil); out.Error != OIDCNoAccount || out.Next != "/tasks?x=1" {
		t.Fatalf("unverified email: %+v", out)
	}
	// A verified one links Ada's account and signs her in.
	p.Next["email_verified"] = true
	out := roundTrip(t, o, p, "", nil)
	if out.Error != "" || out.User == nil || out.User.ID != ada.ID || out.Token == "" {
		t.Fatalf("by email: %+v", out)
	}
	ids, _ := o.ListOwnIdentities(ctx, ada.ID)
	if len(ids) != 1 || ids[0].Issuer != p.Issuer {
		t.Fatalf("identities = %+v", ids)
	}
	// From now on the subject alone decides, whatever the email says.
	p.Next = map[string]any{"sub": "ada-1", "email": "someone@else.test", "email_verified": true}
	if out := roundTrip(t, o, p, "", nil); out.Error != "" || out.User.ID != ada.ID {
		t.Fatalf("by subject: %+v", out)
	}
	sessions, _ := o.ListOwnSessions(ctx, ada.ID, "")
	if !hasMethod(sessions, model.SignInOIDC) {
		t.Fatalf("sessions = %+v", sessions)
	}

	// The callback must come back to the browser that started it, once.
	p.Next = map[string]any{"sub": "ada-1"}
	if out := roundTrip(t, o, p, "", func(in *FinishOIDCInput) { in.Binding = "another browser" }); out.Error != OIDCExpired {
		t.Fatalf("another browser: %+v", out)
	}
	if out := roundTrip(t, o, p, "", func(in *FinishOIDCInput) { in.State = "made-up" }); out.Error != OIDCExpired || out.Next != "/" {
		t.Fatalf("unknown state: %+v", out)
	}
	p.Next = nil
	if out := roundTrip(t, o, p, "", nil); out.Error != OIDCDenied {
		t.Fatalf("the provider refused: %+v", out)
	}
	p.Next = map[string]any{"sub": "ada-1"}
	p.Tamper = func(c map[string]any) { c["aud"] = "someone-else" }
	if out := roundTrip(t, o, p, "", nil); out.Error != OIDCFailed {
		t.Fatalf("a token for another client: %+v", out)
	}
	p.Tamper = nil

	// A disabled account does not sign in.
	disabled := true
	vicPass := "vic-password-2"
	vicU, err := o.CreateUser(ctx, CreateUserInput{Username: "ed", Role: userauth.RoleViewer, Password: vicPass, Email: "ed@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.UpdateUser(ctx, vicU.ID, UpdateUserInput{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	p.Next = map[string]any{"sub": "ed-1", "email": "ed@example.test", "email_verified": true}
	if out := roundTrip(t, o, p, "", nil); out.Error != OIDCDisabled {
		t.Fatalf("a disabled account: %+v", out)
	}
}

func TestOIDCCreateAndRestrict(t *testing.T) {
	o, p, ada := oidcOrchestrator(t, "", func(c *config.OIDCConfig) {
		c.Accounts = config.OIDCAccountsCreate
		c.DefaultRole = "operator"
		c.AllowedDomains = []string{"example.test"}
		c.AllowedGroups = []string{"platform-users"}
	})
	ctx := context.Background()
	if v := o.SignInSettings(ctx); v.ClientSecret.Set {
		t.Fatalf("a public client holds a secret: %+v", v.ClientSecret)
	}

	p.Next = map[string]any{"sub": "g-1", "email": "grace@example.test", "email_verified": true,
		"name": "Grace H", "preferred_username": "Grace.Hopper@example.test", "groups": []string{"platform-users"}}
	out := roundTrip(t, o, p, "", nil)
	if out.Error != "" || out.User == nil {
		t.Fatalf("create: %+v", out)
	}
	if out.User.Username != "grace.hopper" || out.User.Role != "operator" || out.User.HasPassword ||
		out.User.Email != "grace@example.test" || out.User.DisplayName != "Grace H" {
		t.Fatalf("created = %+v", out.User)
	}
	// A second person with the same preferred name gets another username.
	p.Next = map[string]any{"sub": "g-2", "email": "grace.hopper@example.test", "email_verified": true,
		"groups": "platform-users"}
	if out := roundTrip(t, o, p, "", nil); out.Error != "" || out.User.Username != "grace.hopper-2" {
		t.Fatalf("second grace: %+v", out)
	}

	for name, claims := range map[string]map[string]any{
		"another domain":           {"sub": "x-1", "email": "x@other.test", "email_verified": true, "groups": []string{"platform-users"}},
		"an unverified domain":     {"sub": "x-2", "email": "x@example.test", "email_verified": false, "groups": []string{"platform-users"}},
		"outside the groups":       {"sub": "x-3", "email": "x@example.test", "email_verified": true, "groups": []string{"other"}},
		"a member who was removed": {"sub": "g-1", "email": "grace@example.test", "email_verified": true, "groups": []string{}},
	} {
		p.Next = claims
		if out := roundTrip(t, o, p, "", nil); out.Error != OIDCNotAllowed {
			t.Errorf("%s: %+v", name, out)
		}
	}
	// Google's hosted domain counts without an email.
	p.Next = map[string]any{"sub": "hd-1", "hd": "example.test", "groups": []string{"platform-users"}}
	if out := roundTrip(t, o, p, "", nil); out.Error != "" {
		t.Fatalf("hd: %+v", out)
	}

	// Linking from Ada's account.
	p.Next = map[string]any{"sub": "ada-9", "email": "ada@example.test", "email_verified": true, "groups": []string{"platform-users"}}
	out = roundTrip(t, o, p, ada.ID, nil)
	if out.Error != "" || !out.Linked || out.Token != "" {
		t.Fatalf("link: %+v", out)
	}
	// Grace's identity cannot be linked to Ada.
	p.Next = map[string]any{"sub": "g-1", "email": "grace@example.test", "email_verified": true, "groups": []string{"platform-users"}}
	if out := roundTrip(t, o, p, ada.ID, nil); out.Error != OIDCLinkedElsewhere {
		t.Fatalf("linked elsewhere: %+v", out)
	}
	ids, _ := o.ListOwnIdentities(ctx, ada.ID)
	if len(ids) != 1 {
		t.Fatalf("ada's identities = %+v", ids)
	}
	if err := o.DeleteOwnIdentity(ctx, ada.ID, ids[0].ID); err != nil {
		t.Fatalf("unlink beside a password: %v", err)
	}
}

func TestOIDCSecretSealedAndLocked(t *testing.T) {
	o, p, _ := oidcOrchestrator(t, "client-secret", nil)
	ctx := context.Background()
	row, err := o.st.GetAuthSecret(ctx, oidcSecretName)
	if err != nil || strings.Contains(row.Sealed, "client-secret") {
		t.Fatalf("stored = %+v %v", row, err)
	}
	// The wrong secret fails the exchange.
	if err := o.SetOIDCClientSecret(ctx, "wrong"); err != nil {
		t.Fatal(err)
	}
	p.Next = map[string]any{"sub": "ada-1", "email": "ada@example.test", "email_verified": true}
	if out := roundTrip(t, o, p, "", nil); out.Error != OIDCFailed {
		t.Fatalf("a wrong secret: %+v", out)
	}
	// A secret sealed under another key cannot be opened.
	if err := o.st.SetAuthSecret(ctx, oidcSecretName, "v1:not-sealed-here"); err != nil {
		t.Fatal(err)
	}
	if st := o.OIDCStatus(ctx); st.Available || st.Reason != OIDCSecretUnreadable {
		t.Fatalf("status = %+v", st)
	}
	if err := o.DeleteOIDCClientSecret(ctx); err != nil {
		t.Fatal(err)
	}
	if st := o.OIDCStatus(ctx); !st.Available {
		t.Fatalf("a public client: %+v", st)
	}
	// Off when the issuer goes.
	off := config.OIDCConfig{}
	if _, err := o.UpdateSignInSettings(ctx, UpdateSignInSettingsInput{OIDC: &off}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.BeginOIDC(ctx, BeginOIDCInput{RedirectURI: "http://localhost/cb"}); !errors.Is(err, ErrOIDCOff) {
		t.Fatalf("begin while off: %v", err)
	}
	if bad := (config.OIDCConfig{Issuer: "http://idp.example.test", ClientID: "x"}); true {
		if _, err := o.UpdateSignInSettings(ctx, UpdateSignInSettingsInput{OIDC: &bad}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("a plain-http issuer: %v", err)
		}
	}
}

func TestCleanNext(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "/",
		"/":                      "/",
		"/tasks?x=1#y":           "/tasks?x=1#y",
		"//evil.example":         "/",
		"/\\evil.example":        "/",
		"https://evil.example/x": "/",
		"tasks":                  "/",
		"/a\r\nLocation: x":      "/",
	} {
		if got := CleanNext(in); got != want {
			t.Errorf("CleanNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFlowStoreIsBoundedAndTakenOnce(t *testing.T) {
	var s flowStore[int]
	first, err := s.put("", 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	expired, _ := s.put("", 2, -time.Second)
	if v, ok := s.take(first); !ok || v != 1 {
		t.Fatalf("take = %d %v", v, ok)
	}
	if _, ok := s.take(first); ok {
		t.Fatal("a flow was taken twice")
	}
	if _, ok := s.take(expired); ok {
		t.Fatal("an expired flow was taken")
	}
	if _, ok := s.take(""); ok {
		t.Fatal("the empty id named a flow")
	}

	// Many at once never grow past the bound; the oldest goes first.
	oldest, _ := s.put("", 0, time.Second)
	done := make(chan struct{})
	for g := 0; g < 8; g++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for i := 0; i < maxFlows/4; i++ {
				id, err := s.put("", i, time.Minute)
				if err != nil {
					t.Error(err)
					return
				}
				if i%3 == 0 {
					s.take(id)
				}
			}
		}()
	}
	for g := 0; g < 8; g++ {
		<-done
	}
	s.mu.Lock()
	n := len(s.m)
	s.mu.Unlock()
	if n > maxFlows {
		t.Fatalf("%d flows kept, bound %d", n, maxFlows)
	}
	if _, ok := s.take(oldest); ok {
		t.Fatal("the oldest flow survived a full store")
	}
}
