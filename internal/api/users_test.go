package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"os"
	"regexp"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// person is a browser with its own cookie jar.
type person struct {
	t      *testing.T
	base   string
	client *http.Client
	origin string // the Origin header, when the page is not at base
	zone   string // the browser's zone (X-Platform-Timezone), when set
}

func newPerson(t *testing.T, base string) *person {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &person{t: t, base: base, client: &http.Client{Jar: jar}}
}

func (p *person) do(method, path string, body any, out any) (int, []byte) {
	p.t.Helper()
	headers := map[string]string{}
	if p.origin != "" {
		headers["Origin"] = p.origin
	}
	if p.zone != "" {
		headers[timezoneHeader] = p.zone
	}
	code, _, raw := doRequest(p.t, p.client, method, p.base+path, body, headers)
	if out != nil && code < 300 && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			p.t.Fatalf("%s %s: decode %s: %v", method, path, raw, err)
		}
	}
	return code, raw
}

func (p *person) signIn(username, password string) {
	p.t.Helper()
	if code, raw := p.do(http.MethodPost, "/api/auth/login", map[string]any{"username": username, "password": password}, nil); code != http.StatusOK {
		p.t.Fatalf("sign in %s = %d %s", username, code, raw)
	}
}

func (p *person) status() authStatusView {
	p.t.Helper()
	var st authStatusView
	if code, raw := p.do(http.MethodGet, "/api/auth/status", nil, &st); code != http.StatusOK {
		p.t.Fatalf("auth status = %d %s", code, raw)
	}
	return st
}

// wantRefused checks a request is refused with status and code.
func (p *person) wantRefused(method, path string, body any, status int, code string) {
	p.t.Helper()
	got, raw := p.do(method, path, body, nil)
	if got != status {
		p.t.Fatalf("%s %s = %d %s, want %d %s", method, path, got, raw, status, code)
	}
	if e := decodeErr(p.t, raw); e.Error.Code != code {
		p.t.Fatalf("%s %s code = %q (%s), want %q", method, path, e.Error.Code, e.Error.Message, code)
	}
}

const (
	adaPassword = "ada-password-1"
	bobPassword = "bob-password-1"
	cyPassword  = "cy-password-12"
)

// teamServer starts an instance without an operator token, where Ada set up
// the first admin account and added Bob (operator) and Cy (viewer). Each
// returned person is signed in.
func teamServer(t *testing.T) (base string, ada, bob, cy *person) {
	t.Helper()
	base, ada, bob, cy, _ = teamServerStore(t)
	return base, ada, bob, cy
}

// teamServerStore is teamServer with the server's store, for reading what
// the API does not serve.
func teamServerStore(t *testing.T) (base string, ada, bob, cy *person, st *store.Store) {
	t.Helper()
	t.Cleanup(userauth.SetTestIterations(1000))
	srv, _, st := newPhase4Server(t, Options{}, nil)
	ada = newPerson(t, srv.URL)
	if st := ada.status(); st.Required || st.Accounts || !st.Authenticated || st.Role != userauth.RoleAdmin || st.Via != "open" {
		t.Fatalf("status before accounts = %+v", st)
	}
	if code, raw := ada.do(http.MethodPost, "/api/users", map[string]any{
		"username": "ada", "display_name": "Ada", "role": "operator", "password": adaPassword,
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("a first account that is not an admin = %d %s", code, raw)
	}
	var first model.User
	if code, raw := ada.do(http.MethodPost, "/api/users", map[string]any{
		"username": "Ada", "display_name": "Ada", "role": "admin", "password": adaPassword,
	}, &first); code != http.StatusCreated {
		t.Fatalf("create the first admin = %d %s", code, raw)
	}
	if first.Username != "ada" || first.Role != "admin" {
		t.Fatalf("first admin = %+v", first)
	}
	// Making the first account signed the browser in as it.
	if st := ada.status(); !st.Required || !st.Accounts || st.User == nil || st.User.ID != first.ID || st.Via != "session" {
		t.Fatalf("status after the first admin = %+v", st)
	}
	for _, u := range []map[string]any{
		{"username": "bob", "display_name": "Bob", "role": "operator", "password": bobPassword},
		{"username": "cy", "role": "viewer", "password": cyPassword},
	} {
		if code, raw := ada.do(http.MethodPost, "/api/users", u, nil); code != http.StatusCreated {
			t.Fatalf("create %v = %d %s", u["username"], code, raw)
		}
	}
	bob, cy = newPerson(t, srv.URL), newPerson(t, srv.URL)
	bob.signIn("bob", bobPassword)
	cy.signIn("CY", cyPassword)
	return srv.URL, ada, bob, cy, st
}

func TestAccountsRequireSignIn(t *testing.T) {
	base, _, bob, _ := teamServer(t)
	stranger := newPerson(t, base)
	if st := stranger.status(); !st.Required || st.Authenticated || !st.Accounts || st.TokenSignIn {
		t.Fatalf("stranger status = %+v", st)
	}
	stranger.wantRefused(http.MethodGet, "/api/tasks", nil, http.StatusUnauthorized, "unauthorized")
	stranger.wantRefused(http.MethodPost, "/api/auth/login",
		map[string]any{"username": "bob", "password": "not-bobs-password"}, http.StatusUnauthorized, "unauthorized")
	stranger.wantRefused(http.MethodPost, "/api/auth/login",
		map[string]any{"username": "nobody", "password": bobPassword}, http.StatusUnauthorized, "unauthorized")
	if st := bob.status(); st.User == nil || st.User.Username != "bob" || st.Role != userauth.RoleOperator {
		t.Fatalf("bob status = %+v", st)
	}
	if code, _ := bob.do(http.MethodGet, "/api/tasks", nil, nil); code != http.StatusOK {
		t.Fatalf("bob lists tasks = %d", code)
	}
	// Signing out ends the session server-side as well.
	if code, raw := bob.do(http.MethodPost, "/api/auth/logout", map[string]any{}, nil); code != http.StatusOK {
		t.Fatalf("sign out = %d %s", code, raw)
	}
	bob.wantRefused(http.MethodGet, "/api/tasks", nil, http.StatusUnauthorized, "unauthorized")
}

func TestRolesBoundWhatPeopleMayDo(t *testing.T) {
	base, ada, bob, cy := teamServer(t)
	repo := t.TempDir()

	// Projects are an admin's: Bob may not make one, Ada may.
	bob.wantRefused(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, http.StatusForbidden, "role_forbidden")
	var project model.Project
	if code, raw := ada.do(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, &project); code != http.StatusCreated {
		t.Fatalf("ada creates a project = %d %s", code, raw)
	}
	task := map[string]any{"prompt": "fix the bug", "repo_path": repo, "agent_kind": "claude", "autostart": false, "project_id": project.ID}

	// A viewer reads but starts nothing.
	cy.wantRefused(http.MethodPost, "/api/tasks", task, http.StatusForbidden, "role_forbidden")
	var created model.TaskView
	if code, raw := bob.do(http.MethodPost, "/api/tasks", task, &created); code != http.StatusCreated {
		t.Fatalf("bob creates a task = %d %s", code, raw)
	}
	if code, _ := cy.do(http.MethodGet, "/api/tasks/"+created.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("cy reads the task = %d", code)
	}
	for _, r := range []struct{ method, path string }{
		{http.MethodPost, "/api/tasks/" + created.ID + "/start"},
		{http.MethodPost, "/api/tasks/" + created.ID + "/messages"},
		{http.MethodPost, "/api/tasks/" + created.ID + "/answer"},
		{http.MethodPost, "/api/tasks/" + created.ID + "/keys"},
		{http.MethodPost, "/api/tasks/" + created.ID + "/done"},
		{http.MethodDelete, "/api/tasks/" + created.ID},
		{http.MethodPost, "/api/issues"},
		{http.MethodPost, "/api/pause"},
	} {
		cy.wantRefused(r.method, r.path, map[string]any{}, http.StatusForbidden, "role_forbidden")
	}

	// Secrets: written by an admin, read by nobody but the task's agent.
	if code, raw := ada.do(http.MethodPost, "/api/secrets?project_id="+project.ID, map[string]any{"name": "NPM_TOKEN", "value": "npm-value"}, nil); code != http.StatusCreated {
		t.Fatalf("ada stores a secret = %d %s", code, raw)
	}
	bob.wantRefused(http.MethodPost, "/api/secrets?project_id="+project.ID, map[string]any{"name": "B", "value": "v"}, http.StatusForbidden, "role_forbidden")
	for _, p := range []*person{bob, cy} {
		p.wantRefused(http.MethodGet, "/api/tasks/"+created.ID+"/secrets/NPM_TOKEN", nil, http.StatusForbidden, "role_forbidden")
	}
	cy.wantRefused(http.MethodGet, "/api/admin/export", nil, http.StatusForbidden, "role_forbidden")
	cy.wantRefused(http.MethodGet, "/api/health/diagnostics", nil, http.StatusForbidden, "role_forbidden")
	cy.wantRefused(http.MethodGet, "/api/support/report", nil, http.StatusForbidden, "role_forbidden")
	cy.wantRefused(http.MethodGet, "/api/support/bundle", nil, http.StatusForbidden, "role_forbidden")
	bob.wantRefused(http.MethodGet, "/api/fs", nil, http.StatusForbidden, "role_forbidden")

	// Settings and users are an admin's; the directory is everyone's.
	bob.wantRefused(http.MethodPatch, "/api/settings", map[string]any{}, http.StatusForbidden, "role_forbidden")
	bob.wantRefused(http.MethodGet, "/api/users", nil, http.StatusForbidden, "role_forbidden")
	var dir struct {
		Users []map[string]any `json:"users"`
	}
	if code, _ := cy.do(http.MethodGet, "/api/users/directory", nil, &dir); code != http.StatusOK || len(dir.Users) != 3 {
		t.Fatalf("cy reads the directory = %d %v", code, dir)
	}
	if _, ok := dir.Users[0]["password_hash"]; ok {
		t.Fatal("the directory carries a password hash")
	}

	// Everyone keeps their own account, a viewer included.
	var me model.User
	if code, raw := cy.do(http.MethodPatch, "/api/me", map[string]any{"display_name": "Cy"}, &me); code != http.StatusOK || me.DisplayName != "Cy" {
		t.Fatalf("cy renames themselves = %d %s", code, raw)
	}
	_ = base
}

func TestActionsNameThePerson(t *testing.T) {
	_, ada, bob, _, st := teamServerStore(t)
	repo := t.TempDir()
	var project model.Project
	if code, raw := ada.do(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	var created model.TaskView
	if code, raw := bob.do(http.MethodPost, "/api/tasks", map[string]any{
		"prompt": "fix the bug", "repo_path": repo, "agent_kind": "claude", "autostart": false, "project_id": project.ID,
	}, &created); code != http.StatusCreated {
		t.Fatalf("bob creates a task = %d %s", code, raw)
	}
	var bobUser model.User
	if code, _ := bob.do(http.MethodGet, "/api/me", nil, &bobUser); code != http.StatusOK {
		t.Fatalf("bob reads his account = %d", code)
	}
	if created.CreatedByUserID != bobUser.ID {
		t.Fatalf("task created_by_user_id = %q, want bob %q", created.CreatedByUserID, bobUser.ID)
	}

	// An issue's activity names who filed it.
	var issue struct {
		ID string `json:"id"`
	}
	if code, raw := bob.do(http.MethodPost, "/api/issues", map[string]any{"title": "Flaky test", "project_id": project.ID}, &issue); code != http.StatusCreated {
		t.Fatalf("bob files an issue = %d %s", code, raw)
	}
	var detail struct {
		Events []model.TimelineEvent `json:"events"`
	}
	if code, raw := ada.do(http.MethodGet, "/api/issues/"+issue.ID, nil, &detail); code != http.StatusOK {
		t.Fatalf("read issue = %d %s", code, raw)
	}
	if len(detail.Events) == 0 {
		t.Fatal("the issue has no activity")
	}
	for _, e := range detail.Events {
		if e.ActorID != bobUser.ID || e.ActorName != "Bob" {
			t.Fatalf("issue event %s actor = %q %q, want bob", e.Type, e.ActorID, e.ActorName)
		}
	}

	// Bob stops the task and Ada marks it done: the task's timeline names
	// each of them for their own action.
	if code, raw := bob.do(http.MethodPost, "/api/tasks/"+created.ID+"/stop", map[string]any{}, nil); code != http.StatusOK {
		t.Fatalf("bob stops the task = %d %s", code, raw)
	}
	if code, raw := ada.do(http.MethodPost, "/api/tasks/"+created.ID+"/done", map[string]any{}, nil); code != http.StatusOK {
		t.Fatalf("ada marks the task done = %d %s", code, raw)
	}
	events, err := st.ListEvents(context.Background(), created.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	who := map[string]string{}
	for _, e := range events {
		who[e.Type] = e.ActorName
	}
	if who["task.created"] != "Bob" || who["task.done"] != "Ada" {
		t.Fatalf("task timeline actors = %v, want task.created by Bob and task.done by Ada", who)
	}
	stopped := false
	for typ, name := range who {
		if strings.Contains(typ, "stop") && name == "Bob" {
			stopped = true
		}
	}
	if !stopped {
		t.Fatalf("task timeline actors = %v, want a stop event by Bob", who)
	}
}

func TestOperatorTokenBesideAccounts(t *testing.T) {
	t.Cleanup(userauth.SetTestIterations(1000))
	const token = "operator-token-for-tests"
	srv, _, st := newPhase4Server(t, Options{Token: token}, nil)
	op := newPerson(t, srv.URL)
	if st := op.status(); !st.Required || st.Authenticated || st.Accounts || !st.TokenSignIn {
		t.Fatalf("status before sign-in = %+v", st)
	}
	if code, raw := op.do(http.MethodPost, "/api/auth/session", map[string]any{"token": token}, nil); code != http.StatusOK {
		t.Fatalf("token sign-in = %d %s", code, raw)
	}
	// Without accounts the token names nobody on the timeline.
	if code, raw := op.do(http.MethodPost, "/api/users", map[string]any{
		"username": "ada", "display_name": "Ada", "role": "admin", "password": adaPassword,
	}, nil); code != http.StatusCreated {
		t.Fatalf("create the first admin with the token = %d %s", code, raw)
	}
	// The browser now holds both cookies: its own session names Ada.
	if s := op.status(); s.User == nil || s.User.Username != "ada" || s.Via != "session" {
		t.Fatalf("status with both cookies = %+v", s)
	}
	// A script with only the token is the operator, an admin, and the
	// timeline says so once accounts exist.
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/auth/status", nil, bearer(token))
	var s authStatusView
	_ = json.Unmarshal(raw, &s)
	if code != http.StatusOK || s.Via != "operator_token" || s.Role != userauth.RoleAdmin || s.User != nil {
		t.Fatalf("token status = %d %+v", code, s)
	}
	code, _, raw = doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/users",
		map[string]any{"username": "bob", "role": "operator", "password": bobPassword}, bearer(token))
	if code != http.StatusCreated {
		t.Fatalf("token creates bob = %d %s", code, raw)
	}
	evs, err := st.ListEvents(t.Context(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var created []model.TimelineEvent
	for _, e := range evs {
		if e.Type == "user.created" {
			created = append(created, e)
		}
	}
	if len(created) != 2 || created[0].ActorID != "" || created[1].ActorID != model.ActorOperator {
		t.Fatalf("user.created actors = %+v", created)
	}
}

func TestPersonalTokens(t *testing.T) {
	base, _, bob, _ := teamServer(t)
	var made struct {
		ID     string `json:"id"`
		Token  string `json:"token"`
		Prefix string `json:"prefix"`
	}
	if code, raw := bob.do(http.MethodPost, "/api/me/tokens", map[string]any{"name": "ci"}, &made); code != http.StatusCreated {
		t.Fatalf("create token = %d %s", code, raw)
	}
	if !userauth.IsAPIToken(made.Token) || !strings.HasPrefix(made.Token, made.Prefix) {
		t.Fatalf("token = %+v", made)
	}
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodGet, base+"/api/auth/status", nil, bearer(made.Token))
	var s authStatusView
	_ = json.Unmarshal(raw, &s)
	if code != http.StatusOK || s.Via != "api_token" || s.User == nil || s.User.Username != "bob" || s.Role != userauth.RoleOperator {
		t.Fatalf("token status = %d %+v", code, s)
	}
	// The listing never repeats the token.
	_, list := bob.do(http.MethodGet, "/api/me/tokens", nil, nil)
	if strings.Contains(string(list), made.Token) {
		t.Fatal("the token list repeats the token")
	}
	if code, raw := bob.do(http.MethodDelete, "/api/me/tokens/"+made.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("revoke = %d %s", code, raw)
	}
	if code, _, _ := doRequest(t, http.DefaultClient, http.MethodGet, base+"/api/tasks", nil, bearer(made.Token)); code != http.StatusUnauthorized {
		t.Fatalf("a revoked token = %d", code)
	}
}

func TestPasswordChangeAndDisableEndSessions(t *testing.T) {
	base, ada, bob, _ := teamServer(t)
	other := newPerson(t, base)
	other.signIn("bob", bobPassword)
	bob.wantRefused(http.MethodPost, "/api/me/password",
		map[string]any{"current_password": "wrong-password", "new_password": "bob-password-2"}, http.StatusBadRequest, "invalid_input")
	if code, raw := bob.do(http.MethodPost, "/api/me/password",
		map[string]any{"current_password": bobPassword, "new_password": "bob-password-2"}, nil); code != http.StatusOK {
		t.Fatalf("change password = %d %s", code, raw)
	}
	// The browser that asked stays signed in; the other one is out.
	if code, _ := bob.do(http.MethodGet, "/api/tasks", nil, nil); code != http.StatusOK {
		t.Fatalf("bob after his own change = %d", code)
	}
	other.wantRefused(http.MethodGet, "/api/tasks", nil, http.StatusUnauthorized, "unauthorized")

	var list struct {
		Users []model.User `json:"users"`
	}
	ada.do(http.MethodGet, "/api/users", nil, &list)
	var bobID, adaID string
	for _, u := range list.Users {
		switch u.Username {
		case "bob":
			bobID = u.ID
		case "ada":
			adaID = u.ID
		}
	}
	if code, raw := ada.do(http.MethodPatch, "/api/users/"+bobID, map[string]any{"disabled": true}, nil); code != http.StatusOK {
		t.Fatalf("disable bob = %d %s", code, raw)
	}
	bob.wantRefused(http.MethodGet, "/api/tasks", nil, http.StatusUnauthorized, "unauthorized")
	newPerson(t, base).wantRefused(http.MethodPost, "/api/auth/login",
		map[string]any{"username": "bob", "password": "bob-password-2"}, http.StatusUnauthorized, "unauthorized")
	// Ada is the only admin: she can neither demote nor delete herself.
	ada.wantRefused(http.MethodPatch, "/api/users/"+adaID, map[string]any{"role": "viewer"}, http.StatusBadRequest, "invalid_input")
	ada.wantRefused(http.MethodDelete, "/api/users/"+adaID, nil, http.StatusBadRequest, "invalid_input")
}

func TestSignInFailuresAreLimited(t *testing.T) {
	base, _, _, _ := teamServer(t)
	p := newPerson(t, base)
	for range signInFailures {
		p.wantRefused(http.MethodPost, "/api/auth/login", map[string]any{"username": "bob", "password": "guess-guess-guess"}, http.StatusUnauthorized, "unauthorized")
	}
	p.wantRefused(http.MethodPost, "/api/auth/login", map[string]any{"username": "bob", "password": bobPassword}, http.StatusTooManyRequests, "too_many_attempts")
	// Another username is not held up.
	p.signIn("cy", cyPassword)
}

func TestAgentTokenNeverReachesAccounts(t *testing.T) {
	t.Cleanup(userauth.SetTestIterations(1000))
	const agent = "plt_run_agent-token"
	srv, _, st := newPhase4Server(t, Options{}, nil)
	ada := newPerson(t, srv.URL)
	if code, raw := ada.do(http.MethodPost, "/api/users", map[string]any{
		"username": "ada", "role": "admin", "password": adaPassword,
	}, nil); code != http.StatusCreated {
		t.Fatalf("create admin = %d %s", code, raw)
	}
	repo := t.TempDir()
	var project model.Project
	if code, raw := ada.do(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	liveRunWithToken(t, st, project.ID, repo, "tsk_agent", agent)
	// The run token still works once accounts exist...
	if code, _, raw := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/tasks", nil, bearer(agent)); code != http.StatusOK {
		t.Fatalf("agent lists tasks = %d %s", code, raw)
	}
	// ...but never manages people or holds an account.
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, "/api/users"},
		{http.MethodPost, "/api/users"},
		{http.MethodGet, "/api/me"},
		{http.MethodPost, "/api/me/tokens"},
	} {
		code, _, raw := doRequest(t, http.DefaultClient, r.method, srv.URL+r.path, map[string]any{}, bearer(agent))
		if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
			t.Fatalf("agent %s %s = %d %s", r.method, r.path, code, raw)
		}
	}
	// Without its token it is a stranger.
	if code, _, _ := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/tasks", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("no credential = %d", code)
	}
}

func TestLoginWithoutAccounts(t *testing.T) {
	srv, _, _ := newPhase4Server(t, Options{}, nil)
	newPerson(t, srv.URL).wantRefused(http.MethodPost, "/api/auth/login",
		map[string]any{"username": "ada", "password": adaPassword}, http.StatusConflict, "no_accounts")
}

// samplePath turns a role-table pattern into a concrete path.
func samplePath(pattern string) string {
	return strings.NewReplacer("**", "x", "*", "x").Replace(pattern)
}

// An operator must not reach an admin's route through an agent's run
// token, so every admin route that changes something is a human gate too.
func TestAdminRoutesAreHumanGates(t *testing.T) {
	for _, r := range adminRoutes {
		methods := []string{r.method}
		if r.method == "" {
			methods = []string{http.MethodPost, http.MethodPatch, http.MethodDelete, http.MethodPut}
		}
		for _, m := range methods {
			if !isMutatingMethod(m) {
				continue
			}
			if !humanGate(m, samplePath(r.pattern)) {
				t.Errorf("%s %s is an admin's route but not a human gate: an operator could reach it through an agent", m, r.pattern)
			}
		}
	}
}

var routePattern = regexp.MustCompile(`HandleFunc\("([A-Z]+) (/api/[^"]*)"`)

// registeredRoutes reads the routes server.go registers.
func registeredRoutes(t *testing.T) [][2]string {
	t.Helper()
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	var out [][2]string
	for _, m := range routePattern.FindAllStringSubmatch(string(src), -1) {
		path := regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(m[2], "x")
		out = append(out, [2]string{m[1], path})
	}
	if len(out) < 100 {
		t.Fatalf("found only %d routes in server.go", len(out))
	}
	return out
}

// Every entry of the role tables names a route that exists, so a renamed
// route cannot silently fall back to the operator's default.
func TestRoleTablesNameRealRoutes(t *testing.T) {
	routes := registeredRoutes(t)
	for _, table := range [][]struct{ method, pattern string }{adminRoutes, operatorReads, selfRoutes} {
		for _, r := range table {
			found := false
			for _, route := range routes {
				if (r.method == "" || r.method == route[0]) && routeIn([]struct{ method, pattern string }{r}, route[0], route[1]) {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("role table entry %s %s matches no route in server.go", r.method, r.pattern)
			}
		}
	}
	// And the viewer's line holds: no registered route that changes
	// something is open to a viewer but their own account's.
	for _, route := range routes {
		if isMutatingMethod(route[0]) && roleAllows(userauth.RoleViewer, route[0], route[1]) && !routeIn(selfRoutes, route[0], route[1]) {
			t.Errorf("a viewer may call %s %s", route[0], route[1])
		}
	}
}

// The session cookie follows the operator token's cookie: Secure through an
// https public_url's host even when the proxy does not say so.
func TestSessionCookieSecureForHTTPSPublicURL(t *testing.T) {
	t.Cleanup(userauth.SetTestIterations(1000))
	const token = "public-session-token"
	srv, _, _ := newPhase4Server(t, Options{Token: token, PublicURL: "https://p.example.ts.net"}, nil)
	if code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/users", map[string]any{
		"username": "ada", "role": "admin", "password": adaPassword,
	}, bearer(token)); code != http.StatusCreated {
		t.Fatalf("create the first admin = %d %s", code, raw)
	}
	login := func(host string) string {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"username": "ada", "password": adaPassword})
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/auth/login", strings.NewReader(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("login via %s = %d", host, resp.StatusCode)
		}
		for _, c := range resp.Header.Values("Set-Cookie") {
			if strings.HasPrefix(c, sessionCookieName+"=") {
				return c
			}
		}
		t.Fatalf("login via %s set no session cookie", host)
		return ""
	}
	if c := login("p.example.ts.net"); !strings.Contains(c, "Secure") {
		t.Fatalf("session cookie via the public host = %q, want Secure", c)
	}
	if c := login("127.0.0.1:8789"); strings.Contains(c, "Secure") {
		t.Fatalf("session cookie via loopback = %q, want not Secure", c)
	}
}
