package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func TestClaudeAccountIdentity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeProbeFile(t, filepath.Join(home, ".claude.json"),
		`{"oauthAccount":{"accountUuid":"default-uuid","organizationUuid":"default-org","emailAddress":"Me@Example.com"}}`)
	def := filepath.Join(home, ".claude")
	id := claudeAccountIdentity(def)
	if id.AccountUUID != "default-uuid" || id.OrgUUID != "default-org" || !strings.EqualFold(id.Email, "me@example.com") {
		t.Fatalf("default identity = %+v", id)
	}
	if got := claudeOAuthAccountUUID(def); got != "default-uuid" {
		t.Fatalf("claudeOAuthAccountUUID = %q", got)
	}

	// An added account keeps .claude.json inside its config directory.
	work := filepath.Join(home, ".claude-work")
	writeProbeFile(t, filepath.Join(work, ".claude.json"),
		`{"oauthAccount":{"accountUuid":"work-uuid","organizationUuid":"work-org","emailAddress":"work@example.com"}}`)
	if id := claudeAccountIdentity(work); id.AccountUUID != "work-uuid" || id.OrgUUID != "work-org" || id.Email != "work@example.com" {
		t.Fatalf("work identity = %+v", id)
	}

	// A directory with only .credentials.json still names its account.
	cred := filepath.Join(home, ".claude-cred")
	writeProbeFile(t, filepath.Join(cred, ".credentials.json"),
		`{"claudeAiOauth":{"accountUuid":"cred-uuid","organizationUuid":"cred-org"}}`)
	if id := claudeAccountIdentity(cred); id.AccountUUID != "cred-uuid" || id.OrgUUID != "cred-org" {
		t.Fatalf("credentials identity = %+v", id)
	}
	if id := claudeAccountIdentity(t.TempDir()); id.known() || claudeOAuthAccountUUID(filepath.Join(home, "missing")) != "" {
		t.Fatalf("unknown directory identity = %+v", id)
	}
}

// A held sign-in whose organization belongs to another configured Claude
// account is refused when it is stored under the wrong account.
func TestSetAgentLoginRejectsAnotherClaudeAccount(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeProbeFile(t, filepath.Join(home, ".claude.json"),
		`{"oauthAccount":{"accountUuid":"default-uuid","organizationUuid":"default-org","emailAddress":"sam@home.example"}}`)
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	workDir := t.TempDir()
	writeProbeFile(t, filepath.Join(workDir, ".claude.json"),
		`{"oauthAccount":{"accountUuid":"work-uuid","organizationUuid":"work-org","emailAddress":"sam@work.example"}}`)
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: workDir})
	if err != nil {
		t.Fatal(err)
	}
	o.claudeLoginProbe = func(_ context.Context, _ string, value string) (claudeTokenOwner, error) {
		if value == heldClaudeWorkToken || value == heldClaudeKey {
			return claudeTokenOwner{OrgUUID: "work-org"}, nil
		}
		return claudeTokenOwner{OrgUUID: "default-org"}, nil
	}

	for name, in := range map[string]AgentLoginInput{
		"token":   {Kind: "claude", Account: "default", Method: model.LoginOAuthToken, Value: heldClaudeWorkToken},
		"api key": {Kind: "claude", Method: model.LoginAPIKey, Value: heldClaudeKey},
	} {
		_, err := o.SetAgentLogin(ctx, in)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
			continue
		}
		if !strings.Contains(err.Error(), `Claude account "Work"`) || !strings.Contains(err.Error(), `"Default"`) ||
			!strings.Contains(err.Error(), `store it under "Work"`) {
			t.Errorf("%s: err = %v, want both accounts and where to store it", name, err)
		}
		if strings.Contains(err.Error(), in.Value) {
			t.Errorf("%s: the error carries the credential", name)
		}
	}
	if _, err := st.GetAgentLogin(ctx, "claude", DefaultClaudeAccountID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a mismatched default sign-in was stored: %v", err)
	}

	// The same credential is accepted for the account it belongs to, and
	// Default accepts its own.
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{
		Kind: "claude", Account: work.ID, Method: model.LoginOAuthToken, Value: heldClaudeWorkToken,
	}); err != nil {
		t.Fatalf("store Work token under Work: %v", err)
	}
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{
		Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken,
	}); err != nil {
		t.Fatalf("store Default token: %v", err)
	}
}

// A config directory shared by several accounts no longer identifies one of
// them, so storing either account's credential skips the identity check. An
// unshared directory still refuses a credential confirmed for another account.
func TestSetAgentLoginSkipsIdentityCheckForSharedConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeProbeFile(t, filepath.Join(home, ".claude.json"),
		`{"oauthAccount":{"accountUuid":"default-uuid","organizationUuid":"default-org"}}`)
	shared := filepath.Join(home, ".claude")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: shared})
	if err != nil {
		t.Fatal(err)
	}
	o.claudeLoginProbe = func(_ context.Context, _ string, value string) (claudeTokenOwner, error) {
		if value == heldClaudeWorkToken {
			return claudeTokenOwner{OrgUUID: "work-org"}, nil
		}
		return claudeTokenOwner{OrgUUID: "default-org"}, nil
	}
	// The local identity names Default, but Work may still store its own
	// token for the shared directory.
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{
		Kind: "claude", Account: work.ID, Method: model.LoginOAuthToken, Value: heldClaudeWorkToken,
	}); err != nil {
		t.Fatalf("store Work token for shared config dir: %v", err)
	}
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{
		Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken,
	}); err != nil {
		t.Fatalf("store Default token for shared config dir: %v", err)
	}

	unshared := filepath.Join(home, ".claude-other")
	writeProbeFile(t, filepath.Join(unshared, ".claude.json"),
		`{"oauthAccount":{"accountUuid":"other-uuid","organizationUuid":"other-org"}}`)
	other, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Other", ConfigDir: unshared})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{
		Kind: "claude", Account: other.ID, Method: model.LoginOAuthToken, Value: heldClaudeWorkToken,
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unshared mismatched sign-in err = %v, want ErrInvalid", err)
	}
}

// A probe that cannot answer does not prevent storing a sign-in; there is no
// mismatch to report, and the run checks it again when the credential is used.
func TestSetAgentLoginAllowsUnverifiableSignIn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeProbeFile(t, filepath.Join(home, ".claude.json"),
		`{"oauthAccount":{"accountUuid":"default-uuid","organizationUuid":"default-org"}}`)
	o, _ := newTestOrchestrator(t)
	o.claudeLoginProbe = func(context.Context, string, string) (claudeTokenOwner, error) {
		return claudeTokenOwner{}, errors.New("network unavailable")
	}
	if _, err := o.SetAgentLogin(context.Background(), AgentLoginInput{
		Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken,
	}); err != nil {
		t.Fatalf("SetAgentLogin with an unavailable probe: %v", err)
	}
}

// A mismatched sign-in stored before the check existed fails the start with
// an actionable error instead of running on the other account.
func TestStartFailsWhenHeldClaudeLoginBelongsToAnotherAccount(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	home, _ := os.UserHomeDir()
	writeProbeFile(t, filepath.Join(home, ".claude.json"),
		`{"oauthAccount":{"accountUuid":"default-uuid","organizationUuid":"default-org"}}`)
	workDir := t.TempDir()
	writeProbeFile(t, filepath.Join(workDir, ".claude.json"),
		`{"oauthAccount":{"accountUuid":"work-uuid","organizationUuid":"work-org"}}`)
	if _, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: workDir}); err != nil {
		t.Fatal(err)
	}
	box, err := o.sealer()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal(heldClaudeWorkToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetAgentLogin(ctx, store.AgentLoginRecord{
		Kind: "claude", Account: DefaultClaudeAccountID, Method: model.LoginOAuthToken, Sealed: sealed,
	}); err != nil {
		t.Fatal(err)
	}
	o.claudeLoginProbe = func(context.Context, string, string) (claudeTokenOwner, error) {
		return claudeTokenOwner{OrgUUID: "work-org"}, nil
	}

	createSharedTask(t, st, "tsk_bad_login", repo)
	_, err = o.StartTask(ctx, "tsk_bad_login")
	task, gerr := st.GetTask(ctx, "tsk_bad_login")
	if err == nil || gerr != nil || task.Status != model.TaskFailed ||
		!strings.Contains(err.Error(), `Claude account "Work"`) || !strings.Contains(err.Error(), `"Default"`) {
		t.Fatalf("StartTask = %v; task = %+v, %v; want failed on the mismatched sign-in", err, task, gerr)
	}
	if len(fake.workspaceEnvs()) != 0 {
		t.Fatal("a workspace was created with the mismatched sign-in")
	}
	assertNowhere(t, heldClaudeWorkToken, st, "tsk_bad_login", fake, "")

	// Removing the bad sign-in lets Default start on its own account.
	if err := o.DeleteAgentLogin(ctx, "claude", DefaultClaudeAccountID); err != nil {
		t.Fatal(err)
	}
	createSharedTask(t, st, "tsk_ok_default", repo)
	view, err := o.StartTask(ctx, "tsk_ok_default")
	if err != nil || view.Task.Status == model.TaskFailed {
		t.Fatalf("StartTask after removing the mismatched sign-in = %+v, %v", view.Task, err)
	}
	env := fake.workspaceEnvs()[0]
	if _, ok := env[envClaudeOAuthToken]; ok {
		t.Errorf("%s set for Default without a held sign-in", envClaudeOAuthToken)
	}
	if _, ok := env["CLAUDE_CONFIG_DIR"]; ok {
		t.Errorf("CLAUDE_CONFIG_DIR set for Default: %v", env)
	}
}

func TestProbeClaudeTokenOwner(t *testing.T) {
	var method, path, auth, key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, auth, key = r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("x-api-key")
		w.Header().Set("anthropic-organization-id", "org-from-header")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error"}}`))
	}))
	defer srv.Close()
	prev := claudeOwnerProbeURL
	claudeOwnerProbeURL = srv.URL + "/v1/messages"
	t.Cleanup(func() { claudeOwnerProbeURL = prev })
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()

	owner, err := o.probeClaudeTokenOwner(ctx, model.LoginOAuthToken, heldClaudeToken)
	if err != nil || owner.OrgUUID != "org-from-header" {
		t.Fatalf("oauth probe = %+v, %v", owner, err)
	}
	if method != http.MethodPost || path != "/v1/messages" || auth != "Bearer "+heldClaudeToken || key != "" {
		t.Fatalf("oauth request = %s %s auth=%q key=%q", method, path, auth, key)
	}
	owner, err = o.probeClaudeTokenOwner(ctx, model.LoginAPIKey, heldClaudeKey)
	if err != nil || owner.OrgUUID != "org-from-header" {
		t.Fatalf("api key probe = %+v, %v", owner, err)
	}
	if auth != "" || key != heldClaudeKey {
		t.Fatalf("api key request auth=%q key=%q", auth, key)
	}

	// A rejected credential names no organization and puts no credential in
	// the error.
	reject := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error"}}`))
	}))
	defer reject.Close()
	claudeOwnerProbeURL = reject.URL + "/v1/messages"
	_, err = o.probeClaudeTokenOwner(ctx, model.LoginOAuthToken, heldClaudeToken)
	if err == nil || strings.Contains(err.Error(), heldClaudeToken) {
		t.Fatalf("rejected probe = %v, want error without the credential", err)
	}
}

func TestClaudeTokenOwnerCachedByHash(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	calls := 0
	o.claudeLoginProbe = func(context.Context, string, string) (claudeTokenOwner, error) {
		calls++
		return claudeTokenOwner{OrgUUID: "org-1"}, nil
	}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		owner, err := o.claudeTokenOwnerFor(ctx, model.LoginOAuthToken, heldClaudeToken)
		if err != nil || owner.OrgUUID != "org-1" {
			t.Fatalf("owner = %+v, %v", owner, err)
		}
	}
	if calls != 1 {
		t.Fatalf("probe calls = %d, want one cached answer", calls)
	}
	var key string
	o.claudeLoginOwners.Range(func(k, _ any) bool {
		key = k.(string)
		return false
	})
	if key == "" || len(key) != 32 || strings.Contains(key, heldClaudeToken) {
		t.Fatalf("cache key = %q, want a credential hash", key)
	}
}

// The usage reader may fall back from a held setup token to a config
// directory's own sign-in only when Anthropic names the token's organization
// and the directory records the same one; otherwise the answer says why.
func TestClaudeUsageSignInCheck(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeProbeFile(t, filepath.Join(home, ".claude.json"),
		`{"oauthAccount":{"accountUuid":"default-uuid","organizationUuid":"default-org"}}`)
	def := filepath.Join(home, ".claude")
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	workDir := t.TempDir()
	writeProbeFile(t, filepath.Join(workDir, ".claude.json"),
		`{"oauthAccount":{"accountUuid":"work-uuid","organizationUuid":"work-org"}}`)
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: workDir})
	if err != nil {
		t.Fatal(err)
	}
	probes := 0
	identify := true
	defaultOrg := "default-org"
	o.claudeLoginProbe = func(_ context.Context, _ string, value string) (claudeTokenOwner, error) {
		probes++
		if !identify {
			return claudeTokenOwner{}, errors.New("offline")
		}
		if value == heldClaudeWorkToken || value == heldClaudeKey {
			return claudeTokenOwner{OrgUUID: "work-org"}, nil
		}
		return claudeTokenOwner{OrgUUID: defaultOrg}, nil
	}
	check := func(name, account, dir, want string) {
		t.Helper()
		err := o.ClaudeUsageSignInCheck(ctx, account, dir)
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: err = %v, want a match", name, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: err = %v, want %q", name, err, want)
		}
		if err != nil && (strings.Contains(err.Error(), heldClaudeToken) || strings.Contains(err.Error(), heldClaudeWorkToken)) {
			t.Errorf("%s: the answer carries the credential", name)
		}
	}

	check("no held sign-in", "default", def, "holds no token")
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Account: work.ID, Method: model.LoginAPIKey, Value: heldClaudeKey}); err != nil {
		t.Fatal(err)
	}

	check("default", "default", def, "")
	check("default, empty id", "", def, "")
	check("default token, Work's directory", "default", workDir, "belongs to Claude organization default-org")
	check("held API key", work.ID, workDir, "holds no token")
	check("no recorded organization", "default", t.TempDir(), "records no Claude organization")
	check("no directory", "default", "", "no config directory")

	// The owner is cached by the token's hash.
	before := probes
	check("default again", "default", def, "")
	if probes != before {
		t.Errorf("probes = %d after a cached match, want %d", probes, before)
	}

	// Stored while Anthropic cannot identify it, which storing allows; it
	// does not match until Anthropic names its organization.
	identify = false
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Account: work.ID, Method: model.LoginOAuthToken, Value: heldClaudeWorkToken}); err != nil {
		t.Fatal(err)
	}
	check("unidentified", work.ID, workDir, "Anthropic did not say which account")
	identify = true
	check("Work", work.ID, workDir, "")

	// A Default token that Anthropic says is Work's names Work.
	defaultOrg = "work-org"
	o.claudeLoginOwners.Clear()
	check("default token of Work", "default", def, `belongs to Claude account "Work", not "Default"`)
}
