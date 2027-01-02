package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/userauth"
	"deltaagent.app/delta-agent/internal/webauthn/webauthntest"
)

// A personal secret is its owner's alone: listed and changed only under
// /api/me/secrets, read only by the owner's tasks; another admin and the
// operator token get 404 or 403 personal_secret, a viewer may keep none.
func TestPersonalSecretsThroughTheAPI(t *testing.T) {
	t.Cleanup(userauth.SetTestIterations(1000))
	const token = "operator-token"
	const bobAgent = "plt_run_bob-agent"
	const adaAgent = "plt_run_ada-agent"
	srv, _, st := newPhase4Server(t, Options{Token: token}, nil)
	ada, bob, cy := newPerson(t, srv.URL), newPerson(t, srv.URL), newPerson(t, srv.URL)
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/auth/session", map[string]any{"token": token}, nil)
	if code != http.StatusOK {
		t.Fatalf("token sign-in = %d %s", code, raw)
	}
	ids := map[string]string{}
	for _, u := range []map[string]any{
		{"username": "ada", "role": "admin", "password": adaPassword},
		{"username": "bob", "role": "operator", "password": bobPassword},
		{"username": "cy", "role": "viewer", "password": cyPassword},
	} {
		var made model.User
		code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/users", u, bearer(token))
		if code != http.StatusCreated {
			t.Fatalf("create %v = %d %s", u["username"], code, raw)
		}
		mustJSON(t, raw, &made)
		ids[made.Username] = made.ID
	}
	ada.signIn("ada", adaPassword)
	bob.signIn("bob", bobPassword)
	cy.signIn("cy", cyPassword)

	var project model.Project
	code, _, raw = doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Atlas", "path": t.TempDir()}, bearer(token))
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	mustJSON(t, raw, &project)

	var mine model.Secret
	if code, raw := bob.do(http.MethodPost, "/api/me/secrets", map[string]any{
		"name": "GH_TOKEN", "description": "Bob's GitHub", "value": "ghp_bob_only",
	}, &mine); code != http.StatusCreated {
		t.Fatalf("bob creates = %d %s", code, raw)
	}
	if !mine.Personal || mine.OwnerUserID != ids["bob"] {
		t.Fatalf("created = %+v", mine)
	}
	bob.wantRefused(http.MethodPost, "/api/me/secrets", map[string]any{"name": "ASKS", "value": "v", "always_ask": true}, http.StatusBadRequest, "invalid_input")
	cy.wantRefused(http.MethodPost, "/api/me/secrets", map[string]any{"name": "CY", "value": "v"}, http.StatusForbidden, "role_forbidden")
	code, _, raw = doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/me/secrets", nil, bearer(token))
	if code != http.StatusBadRequest || decodeErr(t, raw).Error.Code != "no_account" {
		t.Fatalf("operator token lists = %d %s", code, raw)
	}

	// Another admin neither sees nor changes it.
	var listed struct {
		Secrets []model.Secret `json:"secrets"`
	}
	if code, raw := ada.do(http.MethodGet, "/api/me/secrets", nil, &listed); code != http.StatusOK || len(listed.Secrets) != 0 {
		t.Fatalf("ada's own list = %d %s", code, raw)
	}
	if code, raw := ada.do(http.MethodGet, "/api/secrets?shared=1", nil, &listed); code != http.StatusOK || len(listed.Secrets) != 0 {
		t.Fatalf("shared list = %d %s", code, raw)
	}
	ada.wantRefused(http.MethodGet, "/api/secrets/"+mine.ID, nil, http.StatusNotFound, "not_found")
	ada.wantRefused(http.MethodPatch, "/api/secrets/"+mine.ID, map[string]any{"value": "stolen"}, http.StatusNotFound, "not_found")
	ada.wantRefused(http.MethodDelete, "/api/secrets/"+mine.ID, nil, http.StatusNotFound, "not_found")
	ada.wantRefused(http.MethodPatch, "/api/me/secrets/"+mine.ID, map[string]any{"value": "stolen"}, http.StatusNotFound, "not_found")
	ada.wantRefused(http.MethodDelete, "/api/me/secrets/"+mine.ID, nil, http.StatusNotFound, "not_found")

	// Bob's task reads it; nobody else does, through that task or their own.
	ownedRunWithToken(t, st, project.ID, t.TempDir(), "tsk_bob", bobAgent, ids["bob"])
	ownedRunWithToken(t, st, project.ID, t.TempDir(), "tsk_ada", adaAgent, ids["ada"])
	code, _, raw = doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/tasks/tsk_bob/secrets/GH_TOKEN", nil, bearer(bobAgent))
	if code != http.StatusOK || string(raw) != "ghp_bob_only" {
		t.Fatalf("bob's agent reads = %d %q", code, raw)
	}
	code, _, raw = doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/tasks/tsk_ada/secrets/GH_TOKEN", nil, bearer(adaAgent))
	if code != http.StatusNotFound {
		t.Fatalf("ada's agent reads bob's = %d %q", code, raw)
	}
	ada.wantRefused(http.MethodGet, "/api/tasks/tsk_bob/secrets/GH_TOKEN", nil, http.StatusForbidden, orchestrator.PersonalSecret)
	code, _, raw = doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/tasks/tsk_bob/secrets/GH_TOKEN", nil, bearer(token))
	if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != orchestrator.PersonalSecret {
		t.Fatalf("operator token reads bob's = %d %s", code, raw)
	}
	var access struct {
		Secrets []model.SecretAccess `json:"secrets"`
	}
	if code, raw := ada.do(http.MethodGet, "/api/tasks/tsk_bob/secrets", nil, &access); code != http.StatusOK || len(access.Secrets) != 1 || !access.Secrets[0].Personal {
		t.Fatalf("bob's task's secrets = %d %s", code, raw)
	}

	// Bob changes and deletes his own.
	if code, raw := bob.do(http.MethodPatch, "/api/me/secrets/"+mine.ID, map[string]any{"value": "ghp_bob_new"}, nil); code != http.StatusOK {
		t.Fatalf("bob updates = %d %s", code, raw)
	}
	if code, raw := bob.do(http.MethodDelete, "/api/me/secrets/"+mine.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("bob deletes = %d %s", code, raw)
	}
}

// After a restart, an admin's password opens the key: at sign-in, or from a
// browser whose session outlived the restart, through
// POST /api/me/secrets-key/unlock.
func TestAdminPasswordUnlocksTheSecretsKey(t *testing.T) {
	t.Cleanup(secretbox.SetTestKDFIterations(1000))
	t.Cleanup(userauth.SetTestIterations(1000))
	const human = "operator-token"
	sum := sha256.Sum256([]byte(human))
	hash := hex.EncodeToString(sum[:])
	opts := Options{TokenSHA256: hash}
	var cfg config.Config
	srv, orch, st := newPhase4Server(t, opts, func(c *config.Config) {
		c.Server.TokenSHA256 = hash
		cfg = *c
	})
	for _, u := range []map[string]any{
		{"username": "ada", "role": "admin", "password": adaPassword},
		{"username": "bob", "role": "operator", "password": bobPassword},
	} {
		if code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/users", u, bearer(human)); code != http.StatusCreated {
			t.Fatalf("create %v = %d %s", u["username"], code, raw)
		}
	}
	ada, bob := newPerson(t, srv.URL), newPerson(t, srv.URL)
	ada.signIn("ada", adaPassword)
	bob.signIn("bob", bobPassword)
	var s orchestrator.SecretsKeyStatus
	if code, raw := ada.do(http.MethodGet, "/api/secrets-key", nil, &s); code != http.StatusOK || s.State != "open" || s.Slots != 1 || !s.OwnSlot {
		t.Fatalf("status before the restart = %d %s", code, raw)
	}

	restart := func() string {
		t.Helper()
		orch2 := orchestrator.New(orchestrator.Deps{
			Config: cfg, Store: st, Bus: events.New(), Transcript: transcript.NewRegistry(transcript.Deps{}),
		})
		t.Cleanup(orch2.Close)
		o := opts
		o.UI = testUI
		srv2 := httptest.NewServer(NewWithOptions(orch2, nil, "test", o).Handler())
		t.Cleanup(srv2.Close)
		return srv2.URL
	}
	orch.Close()
	srv.Close()
	base := restart()
	// The browsers keep their sessions across the restart.
	for _, p := range []*person{ada, bob} {
		moveCookies(t, p, srv.URL, base)
	}
	s = orchestrator.SecretsKeyStatus{}
	if code, raw := bob.do(http.MethodGet, "/api/secrets-key", nil, &s); code != http.StatusOK || s.State != "locked" || s.OwnSlot || s.Slots != 1 {
		t.Fatalf("bob's status after the restart = %d %s", code, raw)
	}
	s = orchestrator.SecretsKeyStatus{}
	if code, raw := ada.do(http.MethodGet, "/api/secrets-key", nil, &s); code != http.StatusOK || s.State != "locked" || !s.OwnSlot {
		t.Fatalf("ada's status after the restart = %d %s", code, raw)
	}
	ada.wantRefused(http.MethodPost, "/api/me/secrets-key/unlock", map[string]any{"password": "wrong-password"}, http.StatusBadRequest, "invalid_input")
	bob.wantRefused(http.MethodPost, "/api/me/secrets-key/unlock", map[string]any{"password": bobPassword}, http.StatusConflict, "illegal_transition")
	if code, raw := ada.do(http.MethodPost, "/api/me/secrets-key/unlock", map[string]any{"password": adaPassword}, &s); code != http.StatusOK || s.State != "open" {
		t.Fatalf("unlock = %d %s", code, raw)
	}

	// Another restart: a fresh password sign-in opens it too.
	base2 := restart()
	fresh := newPerson(t, base2)
	if code, _, raw := doRequest(t, http.DefaultClient, http.MethodGet, base2+"/api/secrets-key", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d %s", code, raw)
	}
	fresh.signIn("ada", adaPassword)
	if code, raw := fresh.do(http.MethodGet, "/api/secrets-key", nil, &s); code != http.StatusOK || s.State != "open" {
		t.Fatalf("status after ada's sign-in = %d %s", code, raw)
	}
}

// An admin who signs in with a passkey alone opens a locked key after a
// restart: at sign-in, or from a browser whose session outlived
// the restart.
func TestPasskeyUnlocksTheSecretsKey(t *testing.T) {
	t.Cleanup(secretbox.SetTestKDFIterations(1000))
	t.Cleanup(userauth.SetTestIterations(1000))
	var cfg config.Config
	srv, orch, st := newPhase4Server(t, Options{}, func(c *config.Config) { cfg = *c })
	// A fixed public origin: a passkey belongs to one, and the test servers'
	// ports differ.
	const origin = "https://platform.example.test"
	opts := Options{PublicURL: origin, UI: testUI}
	serve := func(orch *orchestrator.Orchestrator) string {
		t.Helper()
		s := httptest.NewServer(NewWithOptions(orch, nil, "test", opts).Handler())
		t.Cleanup(s.Close)
		return s.URL
	}
	srv.Close()
	base := serve(orch)
	ada := newPerson(t, base)
	ada.origin = origin
	if code, raw := ada.do(http.MethodPost, "/api/users", map[string]any{"username": "ada", "role": "admin", "password": adaPassword}, nil); code != http.StatusCreated {
		t.Fatalf("create ada = %d %s", code, raw)
	}

	a := webauthntest.New(origin)
	a.PRF = true
	var created orchestrator.PasskeyCreation
	if code, raw := ada.do(http.MethodPost, "/api/me/passkeys/options", map[string]any{}, &created); code != http.StatusOK {
		t.Fatalf("passkey options = %d %s", code, raw)
	}
	cred, err := a.Create(created.Options)
	if err != nil {
		t.Fatal(err)
	}
	var added orchestrator.AddedPasskey
	if code, raw := ada.do(http.MethodPost, "/api/me/passkeys", map[string]any{"flow": created.Flow, "name": "Laptop", "credential": cred}, &added); code != http.StatusCreated || !added.ConfirmKey || added.OpensKey {
		t.Fatalf("add passkey = %d %s", code, raw)
	}
	use := func(p *person, options, finish string, body map[string]any, out any) (int, []byte) {
		t.Helper()
		var ch orchestrator.PasskeyChallenge
		if code, raw := p.do(http.MethodPost, options, body, &ch); code != http.StatusOK {
			t.Fatalf("%s = %d %s", options, code, raw)
		}
		resp, err := a.Get(ch.Options)
		if err != nil {
			t.Fatal(err)
		}
		return p.do(http.MethodPost, finish, map[string]any{"flow": ch.Flow, "credential": resp}, out)
	}
	var s orchestrator.SecretsKeyStatus
	if code, raw := use(ada, "/api/me/secrets-key/passkey/options", "/api/me/secrets-key/passkey", map[string]any{"passkey": added.ID}, &s); code != http.StatusOK || s.State != "open" || s.PasskeySlots != 1 {
		t.Fatalf("confirm = %d %s", code, raw)
	}
	var list struct {
		Passkeys []model.Passkey `json:"passkeys"`
	}
	if code, raw := ada.do(http.MethodGet, "/api/me/passkeys", nil, &list); code != http.StatusOK || len(list.Passkeys) != 1 || !list.Passkeys[0].OpensKey {
		t.Fatalf("passkeys = %d %s", code, raw)
	}

	restart := func() string {
		t.Helper()
		next := orchestrator.New(orchestrator.Deps{
			Config: cfg, Store: st, Bus: events.New(), Transcript: transcript.NewRegistry(transcript.Deps{}),
		})
		t.Cleanup(next.Close)
		return serve(next)
	}
	orch.Close()
	base2 := restart()
	fresh := newPerson(t, base2)
	fresh.origin = origin
	if code, raw := use(fresh, "/api/auth/passkey/options", "/api/auth/passkey", map[string]any{}, nil); code != http.StatusOK {
		t.Fatalf("passkey sign-in = %d %s", code, raw)
	}
	s = orchestrator.SecretsKeyStatus{}
	if code, raw := fresh.do(http.MethodGet, "/api/secrets-key", nil, &s); code != http.StatusOK || s.State != "open" {
		t.Fatalf("status after the passkey sign-in = %d %s", code, raw)
	}

	base3 := restart()
	moveCookies(t, fresh, base2, base3)
	s = orchestrator.SecretsKeyStatus{}
	if code, raw := fresh.do(http.MethodGet, "/api/secrets-key", nil, &s); code != http.StatusOK || s.State != "locked" ||
		len(s.OwnPasskeyHosts) != 1 || s.OwnPasskeyHosts[0] != "platform.example.test" {
		t.Fatalf("status after another restart = %d %s", code, raw)
	}
	fresh.wantRefused(http.MethodPost, "/api/me/secrets-key/passkey", map[string]any{"flow": "unknown", "credential": map[string]any{}}, http.StatusBadRequest, "invalid_input")
	if code, raw := use(fresh, "/api/me/secrets-key/passkey/options", "/api/me/secrets-key/passkey", map[string]any{}, &s); code != http.StatusOK || s.State != "open" {
		t.Fatalf("unlock with the passkey = %d %s", code, raw)
	}
	if code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, base3+"/api/me/secrets-key/passkey/options", map[string]any{}, nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d %s", code, raw)
	}
}

func mustJSON(t *testing.T, raw []byte, out any) {
	t.Helper()
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
}

// moveCookies copies p's cookies for one server to another, as a browser
// keeps its cookies across a server restart (the test servers' ports
// differ).
func moveCookies(t *testing.T, p *person, from, to string) {
	t.Helper()
	fu, err := url.Parse(from)
	if err != nil {
		t.Fatal(err)
	}
	tu, err := url.Parse(to)
	if err != nil {
		t.Fatal(err)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	jar.SetCookies(tu, p.client.Jar.Cookies(fu))
	p.client.Jar = jar
	p.base = to
}

// Without token_sha256 the first admin, made from the panel, locks the key
// with their password alone. After a restart it stays locked until
// an admin's password opens it; a plaintext operator token neither opens nor
// locks it, and the last password that opens it cannot be taken away.
func TestPasswordsLockTheKeyWithoutATokenHash(t *testing.T) {
	t.Cleanup(secretbox.SetTestKDFIterations(1000))
	t.Cleanup(userauth.SetTestIterations(1000))
	var cfg config.Config
	srv, orch, st := newPhase4Server(t, Options{}, func(c *config.Config) { cfg = *c })
	ada := newPerson(t, srv.URL)
	if code, raw := ada.do(http.MethodPost, "/api/users", map[string]any{"username": "ada", "role": "admin", "password": adaPassword}, nil); code != http.StatusCreated {
		t.Fatalf("create the first admin = %d %s", code, raw)
	}
	var s orchestrator.SecretsKeyStatus
	if code, raw := ada.do(http.MethodGet, "/api/secrets-key", nil, &s); code != http.StatusOK || s.State != "open" || !s.Protected || !s.PasswordsOnly || !s.OwnSlot || s.Note == "" {
		t.Fatalf("status after the first admin = %d %s", code, raw)
	}
	path := filepath.Join(filepath.Dir(st.Path()), secretbox.KeyFile)
	if info, err := secretbox.Describe(path); err != nil || info.State != secretbox.KeyLocked || info.Token {
		t.Fatalf("key file = %+v, %v", info, err)
	}
	var me struct {
		User struct{ ID string } `json:"user"`
	}
	if code, raw := ada.do(http.MethodGet, "/api/auth/status", nil, &me); code != http.StatusOK {
		t.Fatalf("auth status = %d %s", code, raw)
	}
	// The only admin: the last-admin refusal answers first.
	ada.wantRefused(http.MethodPatch, "/api/users/"+me.User.ID, map[string]any{"role": "operator"}, http.StatusBadRequest, "invalid_input")
	// Another admin made on the server, whose password has not reached it:
	// ada's is still the only one that opens the key.
	hash, err := userauth.HashPassword(bobPassword)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(context.Background(), store.UserRecord{
		User: model.User{Username: "bob", Role: userauth.RoleAdmin}, PasswordHash: hash,
	}); err != nil {
		t.Fatal(err)
	}
	ada.wantRefused(http.MethodPatch, "/api/users/"+me.User.ID, map[string]any{"role": "operator"}, http.StatusConflict, "illegal_transition")
	ada.wantRefused(http.MethodDelete, "/api/users/"+me.User.ID, nil, http.StatusConflict, "illegal_transition")

	orch.Close()
	srv.Close()
	orch2 := orchestrator.New(orchestrator.Deps{
		Config: cfg, Store: st, Bus: events.New(), Transcript: transcript.NewRegistry(transcript.Deps{}),
	})
	t.Cleanup(orch2.Close)
	srv2 := httptest.NewServer(NewWithOptions(orch2, nil, "test", Options{UI: testUI}).Handler())
	t.Cleanup(srv2.Close)
	moveCookies(t, ada, srv.URL, srv2.URL)
	s = orchestrator.SecretsKeyStatus{}
	if code, raw := ada.do(http.MethodGet, "/api/secrets-key", nil, &s); code != http.StatusOK || s.State != "locked" || !s.OwnSlot || !s.PasswordsOnly {
		t.Fatalf("status after the restart = %d %s", code, raw)
	}
	if code, raw := ada.do(http.MethodPost, "/api/me/secrets-key/unlock", map[string]any{"password": adaPassword}, &s); code != http.StatusOK || s.State != "open" {
		t.Fatalf("unlock = %d %s", code, raw)
	}
}
