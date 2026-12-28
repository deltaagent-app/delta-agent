package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/oidc"
	"deltaagent.app/delta-agent/internal/oidc/oidctest"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
	"deltaagent.app/delta-agent/internal/webauthn/webauthntest"
)

// signInServer starts an instance where Ada (admin, ada@example.test) and
// Cy (viewer) have accounts. It returns the server reached at localhost,
// where passkeys work, and at 127.0.0.1, where they do not.
func signInServer(t *testing.T) (local, ip string, orch *orchestrator.Orchestrator, ada *person) {
	t.Helper()
	t.Cleanup(userauth.SetTestIterations(1000))
	srv, orch, st := newPhase4Server(t, Options{}, nil)
	ip = srv.URL
	local = strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	ada = newPerson(t, local)
	if code, raw := ada.do(http.MethodPost, "/api/users", map[string]any{
		"username": "ada", "role": "admin", "password": adaPassword, "email": "Ada@Example.test",
	}, nil); code != http.StatusCreated {
		t.Fatalf("first admin = %d %s", code, raw)
	}
	var cy model.User
	if code, raw := ada.do(http.MethodPost, "/api/users", map[string]any{
		"username": "cy", "role": "viewer", "password": cyPassword,
	}, &cy); code != http.StatusCreated || cy.RecoveryUntil == nil {
		t.Fatalf("cy = %d %s", code, raw)
	}
	// Both are past the recovery window a password set by an admin opens.
	recs, err := st.ListUsers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if _, err := st.UpdateUser(context.Background(), r.ID, store.UserChange{ClearRecovery: true}); err != nil {
			t.Fatal(err)
		}
	}
	return local, ip, orch, ada
}

func registerAPIPasskey(t *testing.T, p *person, a *webauthntest.Authenticator) model.Passkey {
	t.Helper()
	var created orchestrator.PasskeyCreation
	if code, raw := p.do(http.MethodPost, "/api/me/passkeys/options", map[string]any{}, &created); code != http.StatusOK {
		t.Fatalf("passkey options = %d %s", code, raw)
	}
	resp, err := a.Create(created.Options)
	if err != nil {
		t.Fatal(err)
	}
	var key model.Passkey
	if code, raw := p.do(http.MethodPost, "/api/me/passkeys", map[string]any{
		"flow": created.Flow, "name": "Laptop", "credential": resp,
	}, &key); code != http.StatusCreated {
		t.Fatalf("add passkey = %d %s", code, raw)
	}
	return key
}

func TestPasskeySignInOverHTTP(t *testing.T) {
	local, ip, _, ada := signInServer(t)
	a := webauthntest.New(local)

	anon := newPerson(t, local)
	st := anon.status()
	if st.Require != "any" || st.Methods == nil || !st.Methods.Passkey || st.Methods.OIDC != nil {
		t.Fatalf("status = %+v (methods %+v)", st, st.Methods)
	}
	if st := newPerson(t, ip).status(); st.Methods == nil || st.Methods.Passkey {
		t.Fatalf("an IP address offers passkeys: %+v", st.Methods)
	}
	newPerson(t, ip).wantRefused(http.MethodPost, "/api/auth/passkey/options", map[string]any{}, http.StatusBadRequest, "passkeys_unavailable")

	key := registerAPIPasskey(t, ada, a)
	var me model.User
	if code, raw := ada.do(http.MethodGet, "/api/me", nil, &me); code != http.StatusOK || me.Passkeys == nil || *me.Passkeys != 1 {
		t.Fatalf("me = %d %s", code, raw)
	}

	// Passwordless, in a fresh browser.
	var ch orchestrator.PasskeyChallenge
	if code, raw := anon.do(http.MethodPost, "/api/auth/passkey/options", map[string]any{}, &ch); code != http.StatusOK {
		t.Fatalf("sign-in options = %d %s", code, raw)
	}
	resp, err := a.Get(ch.Options)
	if err != nil {
		t.Fatal(err)
	}
	if code, raw := anon.do(http.MethodPost, "/api/auth/passkey", map[string]any{"flow": ch.Flow, "credential": resp}, nil); code != http.StatusOK {
		t.Fatalf("passkey sign-in = %d %s", code, raw)
	}
	if st := anon.status(); !st.Authenticated || st.User == nil || st.User.Username != "ada" {
		t.Fatalf("after the passkey = %+v", st)
	}
	// The same answer again is refused.
	newPerson(t, local).wantRefused(http.MethodPost, "/api/auth/passkey", map[string]any{"flow": ch.Flow, "credential": resp}, http.StatusUnauthorized, "unauthorized")

	// The password now asks for the passkey, and signs in only after it.
	second := newPerson(t, local)
	var sf secondFactorView
	if code, raw := second.do(http.MethodPost, "/api/auth/login", map[string]any{"username": "ada", "password": adaPassword}, &sf); code != http.StatusOK || sf.SecondFactor == nil {
		t.Fatalf("login = %d %s", code, raw)
	}
	if st := second.status(); st.Authenticated {
		t.Fatal("a password alone signed in an account with a passkey")
	}
	resp, _ = a.Get(sf.SecondFactor.Options)
	if code, raw := second.do(http.MethodPost, "/api/auth/passkey", map[string]any{"flow": sf.SecondFactor.Flow, "credential": resp}, nil); code != http.StatusOK {
		t.Fatalf("second factor = %d %s", code, raw)
	}
	var sessions struct {
		Sessions []model.UserSession `json:"sessions"`
	}
	if code, raw := second.do(http.MethodGet, "/api/me/sessions", nil, &sessions); code != http.StatusOK {
		t.Fatalf("sessions = %d %s", code, raw)
	}
	methods := map[string]bool{}
	for _, s := range sessions.Sessions {
		methods[s.Method] = true
	}
	if !methods[model.SignInPasskey] || !methods[model.SignInPasswordPasskey] || !methods[model.SignInPassword] {
		t.Fatalf("session methods = %v", methods)
	}
	// At the IP address the passkey does not exist: refused, not let through.
	newPerson(t, ip).wantRefused(http.MethodPost, "/api/auth/login", map[string]any{"username": "ada", "password": adaPassword}, http.StatusForbidden, "passkey_elsewhere")

	// Renaming, and keeping the passkey beside the password.
	if code, raw := ada.do(http.MethodPatch, "/api/me/passkeys/"+key.ID, map[string]any{"name": "Work laptop"}, nil); code != http.StatusOK {
		t.Fatalf("rename = %d %s", code, raw)
	}
	ada.wantRefused(http.MethodPatch, "/api/me/passkeys/"+key.ID, map[string]any{"name": ""}, http.StatusBadRequest, "invalid_input")
	var list struct {
		Passkeys []model.Passkey `json:"passkeys"`
	}
	if code, _ := ada.do(http.MethodGet, "/api/me/passkeys", nil, &list); code != http.StatusOK || len(list.Passkeys) != 1 || list.Passkeys[0].Name != "Work laptop" {
		t.Fatalf("passkeys = %+v", list)
	}
	if code, raw := ada.do(http.MethodDelete, "/api/me/passkeys/"+key.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete = %d %s", code, raw)
	}
	newPerson(t, ip).signIn("ada", adaPassword)
}

func TestStrongSignInOverHTTP(t *testing.T) {
	local, _, _, ada := signInServer(t)
	cy := newPerson(t, local)
	cy.signIn("cy", cyPassword)
	cy.wantRefused(http.MethodPatch, "/api/admin/sign-in", map[string]any{"require": "strong"}, http.StatusForbidden, "role_forbidden")

	// Ada first needs a way in that is not a password alone.
	ada.wantRefused(http.MethodPatch, "/api/admin/sign-in", map[string]any{"require": "strong"}, http.StatusBadRequest, "invalid_input")
	registerAPIPasskey(t, ada, webauthntest.New(local))
	var view orchestrator.SignInSettings
	if code, raw := ada.do(http.MethodPatch, "/api/admin/sign-in", map[string]any{"require": "strong"}, &view); code != http.StatusOK || view.Require.Value != "strong" {
		t.Fatalf("require strong = %d %s", code, raw)
	}
	if !view.Passkeys || view.RedirectURI != local+"/api/auth/oidc/callback" {
		t.Fatalf("view = %+v", view)
	}
	if st := newPerson(t, local).status(); st.Require != "strong" {
		t.Fatalf("status require = %q", st.Require)
	}
	newPerson(t, local).wantRefused(http.MethodPost, "/api/auth/login", map[string]any{"username": "cy", "password": cyPassword}, http.StatusForbidden, "strong_sign_in_required")

	// An admin's reset: the password alone works for a day.
	var users struct {
		Users []model.User `json:"users"`
	}
	ada.do(http.MethodGet, "/api/users", nil, &users)
	for _, u := range users.Users {
		if u.Username != "cy" {
			continue
		}
		if code, raw := ada.do(http.MethodPatch, "/api/users/"+u.ID, map[string]any{"password": "cy-reset-password"}, nil); code != http.StatusOK {
			t.Fatalf("reset = %d %s", code, raw)
		}
	}
	newPerson(t, local).signIn("cy", "cy-reset-password")
}

func TestOIDCSignInOverHTTP(t *testing.T) {
	local, ip, orch, ada := signInServer(t)
	p := oidctest.New("platform", "client-secret")
	t.Cleanup(p.Close)
	orch.SetOIDCClient(oidc.NewClient(p.Client()))

	newPerson(t, local).wantRefused(http.MethodPost, "/api/auth/oidc/start", map[string]any{}, http.StatusConflict, "oidc_off")
	var view orchestrator.SignInSettings
	if code, raw := ada.do(http.MethodPatch, "/api/admin/sign-in", map[string]any{
		"oidc": map[string]any{"issuer": p.Issuer, "client_id": "platform", "label": "Example ID"},
	}, &view); code != http.StatusOK || view.OIDC.Value.Issuer != p.Issuer {
		t.Fatalf("configure = %d %s", code, raw)
	}
	if code, raw := ada.do(http.MethodPut, "/api/admin/sign-in/oidc-secret", map[string]any{"secret": "client-secret"}, &view); code != http.StatusOK ||
		!view.ClientSecret.Set || strings.Contains(string(raw), "client-secret") {
		t.Fatalf("secret = %d %s", code, raw)
	}
	var check orchestrator.OIDCCheck
	if code, raw := ada.do(http.MethodPost, "/api/admin/sign-in/oidc-check", map[string]any{}, &check); code != http.StatusOK || !check.OK {
		t.Fatalf("check = %d %s", code, raw)
	}
	if st := newPerson(t, ip).status(); st.Methods == nil || st.Methods.OIDC == nil || st.Methods.OIDC.Label != "Example ID" || !st.Methods.OIDC.Available {
		t.Fatalf("status = %+v", st.Methods)
	}

	p.Next = map[string]any{"sub": "ada-1", "email": "ada@example.test", "email_verified": true}
	browser := newPerson(t, ip)
	browser.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	start := func(b *person) string {
		t.Helper()
		var out struct {
			URL string `json:"url"`
		}
		if code, raw := b.do(http.MethodPost, "/api/auth/oidc/start", map[string]any{"next": "/tasks?view=mine"}, &out); code != http.StatusOK {
			t.Fatalf("start = %d %s", code, raw)
		}
		if !strings.Contains(out.URL, url.QueryEscape(ip+"/api/auth/oidc/callback")) {
			t.Fatalf("authorization URL %s does not come back here", out.URL)
		}
		back, err := p.Authorize(out.URL)
		if err != nil {
			t.Fatal(err)
		}
		return back
	}
	callback := func(b *person, back string) *url.URL {
		t.Helper()
		resp, err := b.client.Get(back)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("callback = %d", resp.StatusCode)
		}
		loc, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		return loc
	}

	// A callback in another browser than the one that started is refused.
	back := start(browser)
	thief := newPerson(t, ip)
	thief.client.CheckRedirect = browser.client.CheckRedirect
	if loc := callback(thief, back); loc.Path != "/tasks" || loc.Query().Get("sign_in_error") != orchestrator.OIDCExpired {
		t.Fatalf("another browser went to %s", loc)
	}
	if thief.status().Authenticated {
		t.Fatal("the other browser was signed in")
	}

	back = start(browser)
	loc := callback(browser, back)
	if loc.Path != "/tasks" || loc.Query().Get("view") != "mine" || loc.Query().Get("sign_in_error") != "" || loc.Host != "" {
		t.Fatalf("signed in to %s", loc)
	}
	if st := browser.status(); !st.Authenticated || st.User == nil || st.User.Username != "ada" {
		t.Fatalf("after single sign-on = %+v", st)
	}
	var ids struct {
		Identities []model.UserIdentity `json:"identities"`
	}
	if code, _ := ada.do(http.MethodGet, "/api/me/identities", nil, &ids); code != http.StatusOK || len(ids.Identities) != 1 {
		t.Fatalf("identities = %+v", ids)
	}

	// Nobody else matches and accounts are only linked.
	p.Next = map[string]any{"sub": "zed-1", "email": "zed@example.test", "email_verified": true}
	other := newPerson(t, ip)
	other.client.CheckRedirect = browser.client.CheckRedirect
	if loc := callback(other, start(other)); loc.Query().Get("sign_in_error") != orchestrator.OIDCNoAccount {
		t.Fatalf("an unknown person went to %s", loc)
	}

	if code, raw := ada.do(http.MethodDelete, "/api/admin/sign-in/oidc-secret", nil, &view); code != http.StatusOK || view.ClientSecret.Set {
		t.Fatalf("remove secret = %d %s", code, raw)
	}
	if code, raw := ada.do(http.MethodDelete, "/api/me/identities/"+ids.Identities[0].ID, nil, nil); code != http.StatusOK {
		t.Fatalf("unlink = %d %s", code, raw)
	}
}

func TestPasskeySiteFromRequest(t *testing.T) {
	s := &Server{}
	for _, tc := range []struct {
		host, origin, rpID string
	}{
		{"localhost:8789", "", "localhost"},
		{"127.0.0.1:8789", "", ""},
		{"box.example.test", "https://box.example.test", "box.example.test"},
		{"box.example.test", "http://box.example.test", ""},
		{"localhost:8789", "null", "localhost"},
	} {
		r, _ := http.NewRequest(http.MethodPost, "http://"+tc.host+"/api/auth/passkey/options", nil)
		r.Host = tc.host
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if got := s.passkeySite(r); got.RPID != tc.rpID {
			t.Errorf("%s (origin %q): rp = %+v, want %q", tc.host, tc.origin, got, tc.rpID)
		}
	}
}
