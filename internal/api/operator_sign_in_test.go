package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/userauth"
)

// operatorServer starts a server the way `delta-agent serve` does on a config.toml
// with body: FirstSignIn first. code is the link's, "" when none was made.
func operatorServer(t *testing.T, body string, fresh bool) (srv *httptest.Server, st *store.Store, cfg config.Config, code string) {
	t.Helper()
	t.Cleanup(secretbox.SetTestKDFIterations(1))
	installAPIFakeAgent(t, "claude")
	dir := t.TempDir()
	// The secrets key lives in the data directory: never this machine's own.
	t.Setenv("XDG_DATA_HOME", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cfg.Storage.DataDir, dir) {
		t.Fatalf("the test would use the data directory %s", cfg.Storage.DataDir)
	}
	st = newTestStore(t)
	if cfg, code, err = orchestrator.FirstSignIn(t.Context(), st, path, cfg, cfg.Server.NeedsToken(fresh)); err != nil {
		t.Fatal(err)
	}
	cfg.Agents.Default = "claude"
	orch := orchestrator.New(orchestrator.Deps{
		Config: cfg, Store: st, Bus: events.New(), Transcript: transcript.NewRegistry(transcript.Deps{}), ConfigPath: path,
	})
	t.Cleanup(orch.Close)
	srv = httptest.NewServer(NewWithOptions(orch, nil, "test", Options{
		UI: testUI, Token: cfg.Server.Token, TokenSHA256: cfg.Server.TokenSHA256,
	}).Handler())
	t.Cleanup(srv.Close)
	return srv, st, cfg, code
}

func (p *person) session(token string) (int, string, string) {
	p.t.Helper()
	code, raw := p.do(http.MethodPost, "/api/auth/session", map[string]any{"token": token}, nil)
	var out struct {
		OperatorToken string `json:"operator_token"`
	}
	if code == http.StatusOK {
		mustUnmarshal(p.t, raw, &out)
		return code, out.OperatorToken, ""
	}
	return code, "", decodeErr(p.t, raw).Error.Code
}

func (p *person) tasks() int {
	p.t.Helper()
	code, _ := p.do(http.MethodGet, "/api/tasks", nil, nil)
	return code
}

func (p *person) cookie(name string) string {
	p.t.Helper()
	req, err := http.NewRequest(http.MethodGet, p.base, nil)
	if err != nil {
		p.t.Fatal(err)
	}
	for _, c := range p.client.Jar.Cookies(req.URL) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

// A fresh install takes nobody without a sign-in, whether its config.toml
// says so or is an older one without the key.
func TestFreshInstallRefusesUnauthenticatedCalls(t *testing.T) {
	for name, body := range map[string]string{"auth on": "[server]\nauth = \"on\"\n", "auth unset": "[server]\n"} {
		t.Run(name, func(t *testing.T) {
			srv, _, _, code := operatorServer(t, body, true)
			for _, r := range [][2]string{
				{http.MethodGet, "/api/tasks"}, {http.MethodGet, "/api/projects"}, {http.MethodGet, "/api/settings"},
				{http.MethodPost, "/api/tasks"}, {http.MethodPost, "/api/admin/operator-token"}, {http.MethodGet, "/api/events/stream"},
			} {
				var body any
				if r[0] == http.MethodPost {
					body = map[string]any{}
				}
				if got, _, raw := doRequest(t, http.DefaultClient, r[0], srv.URL+r[1], body, nil); got != http.StatusUnauthorized {
					t.Errorf("%s %s = %d %s, want 401", r[0], r[1], got, raw)
				}
			}

			browser := newPerson(t, srv.URL)
			status, token, _ := browser.session(code)
			if status != http.StatusOK || len(token) != 64 {
				t.Fatalf("first sign-in = %d, a token of %d characters", status, len(token))
			}
			if browser.tasks() != http.StatusOK {
				t.Fatal("the browser is not signed in")
			}
			if got := browser.cookie(authCookieName); !userauth.IsOperatorSession(got) {
				t.Fatal("the cookie does not hold an operator session")
			}
			if status, _, errCode := newPerson(t, srv.URL).session(code); status != http.StatusUnauthorized || errCode != "link_used" {
				t.Fatalf("the link again = %d %s", status, errCode)
			}
			// The token it handed over signs in elsewhere, and is not echoed.
			other := newPerson(t, srv.URL)
			if status, again, _ := other.session(token); status != http.StatusOK || again != "" || other.tasks() != http.StatusOK {
				t.Fatalf("sign in with the token = %d, echoed %v", status, again != "")
			}
		})
	}
}

// An install that ran without a token before keeps running without one.
func TestExistingOpenInstallStaysOpen(t *testing.T) {
	srv, _, cfg, code := operatorServer(t, "[server]\n", false)
	if code != "" || cfg.Server.AuthConfigured() {
		t.Fatalf("a token was made: %+v", cfg.Server)
	}
	if got := newPerson(t, srv.URL).tasks(); got != http.StatusOK {
		t.Fatalf("tasks = %d", got)
	}
}

// An agent that leaves its run token out is nobody, not the operator.
func TestDroppedRunTokenIsUnauthorized(t *testing.T) {
	srv, st, _, code := operatorServer(t, "[server]\nauth = \"on\"\n", true)
	human := newPerson(t, srv.URL)
	if status, _, _ := human.session(code); status != http.StatusOK {
		t.Fatal("sign in")
	}
	repo := t.TempDir()
	var project model.Project
	if got, raw := human.do(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, &project); got != http.StatusCreated {
		t.Fatalf("create project = %d %s", got, raw)
	}
	const agent = "plt_run_agent-token"
	liveRunWithToken(t, st, project.ID, repo, "tsk_agent", agent)

	done := srv.URL + "/api/tasks/tsk_agent/done"
	if got, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, done, map[string]any{}, bearer(agent)); got != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("with its token = %d %s", got, raw)
	}
	for name, headers := range map[string]map[string]string{
		"no token": nil, "an empty one": {"Authorization": "Bearer "}, "a made-up one": bearer("plt_run_other"),
	} {
		if got, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, done, map[string]any{}, headers); got != http.StatusUnauthorized {
			t.Errorf("%s = %d %s, want 401", name, got, raw)
		}
	}
	// Nor may it make itself the operator, with its token or through a
	// browser's cookie it added its token to.
	if got, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, srv.URL+"/api/admin/operator-token", map[string]any{}, bearer(agent)); got != http.StatusForbidden {
		t.Errorf("new operator token as an agent = %d %s", got, raw)
	}
	if got, _, raw := doRequest(t, human.client, http.MethodPost, srv.URL+"/api/admin/operator-token", map[string]any{}, bearer(agent)); got != http.StatusForbidden {
		t.Errorf("the same with the human's cookie = %d %s", got, raw)
	}
}

// Signing out ends the session itself, so a copy of the cookie is worth
// nothing.
func TestOperatorSignOutEndsTheSession(t *testing.T) {
	srv, _, _, code := operatorServer(t, "[server]\nauth = \"on\"\n", true)
	p := newPerson(t, srv.URL)
	if status, _, _ := p.session(code); status != http.StatusOK || p.tasks() != http.StatusOK {
		t.Fatal("sign in")
	}
	copied := p.cookie(authCookieName)
	if got, raw := p.do(http.MethodPost, "/api/auth/logout", map[string]any{}, nil); got != http.StatusOK {
		t.Fatalf("sign out = %d %s", got, raw)
	}
	if p.tasks() != http.StatusUnauthorized {
		t.Fatal("still signed in")
	}
	if got, _, _ := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/tasks", nil, map[string]string{"Cookie": authCookieName + "=" + copied}); got != http.StatusUnauthorized {
		t.Fatalf("the copied cookie = %d", got)
	}
}

// A cookie from before operator sessions holds the token itself; the next
// status read replaces it.
func TestOldOperatorCookieBecomesASession(t *testing.T) {
	const token = "operator-token-for-tests"
	srv, _, _ := newPhase4Server(t, Options{Token: token}, func(c *config.Config) { c.Server.Token = token })
	p := newPerson(t, srv.URL)
	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.client.Jar.SetCookies(req.URL, []*http.Cookie{{Name: authCookieName, Value: token, Path: "/"}})
	if s := p.status(); !s.Authenticated {
		t.Fatalf("status = %+v", s)
	}
	if got := p.cookie(authCookieName); !userauth.IsOperatorSession(got) {
		t.Fatal("the cookie still holds the token")
	}
	if p.tasks() != http.StatusOK {
		t.Fatal("the replacement does not sign in")
	}
}

func TestNewOperatorToken(t *testing.T) {
	srv, _, _, _ := operatorServer(t, "[server]\nauth = \"off\"\n", true)
	ada, other := newPerson(t, srv.URL), newPerson(t, srv.URL)
	if ada.tasks() != http.StatusOK || other.tasks() != http.StatusOK {
		t.Fatal("auth off asks for a sign-in")
	}
	var first, second struct {
		Token string `json:"token"`
	}
	if got, raw := ada.do(http.MethodPost, "/api/admin/operator-token", map[string]any{}, &first); got != http.StatusOK || first.Token == "" {
		t.Fatalf("turn sign-in on = %d %s", got, raw)
	}
	if ada.tasks() != http.StatusOK || other.tasks() != http.StatusUnauthorized {
		t.Fatal("only the browser that turned sign-in on is signed in")
	}
	if status, _, _ := other.session(first.Token); status != http.StatusOK {
		t.Fatalf("sign in with the new token = %d", status)
	}
	if got, raw := ada.do(http.MethodPost, "/api/admin/operator-token", map[string]any{}, &second); got != http.StatusOK || second.Token == first.Token {
		t.Fatalf("replace it = %d %s", got, raw)
	}
	if ada.tasks() != http.StatusOK || other.tasks() != http.StatusUnauthorized {
		t.Fatal("the old token's browser is still signed in")
	}
	if got, _, _ := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/tasks", nil, bearer(first.Token)); got != http.StatusUnauthorized {
		t.Fatalf("the old token = %d", got)
	}
}

// `delta-agent token url` before anybody signed in: nobody has the token, so the
// sign-in makes one the person can have.
func TestCommandLinkHandsOverAnUnseenToken(t *testing.T) {
	srv, _, cfg, first := operatorServer(t, "[server]\nauth = \"on\"\n", true)
	code, err := orchestrator.MintSignInCode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := newPerson(t, srv.URL)
	status, token, _ := p.session(code)
	if status != http.StatusOK || token == "" || userauth.HashToken(token) == cfg.Server.TokenSHA256 {
		t.Fatalf("sign in = %d, handed over %v", status, token != "")
	}
	if p.tasks() != http.StatusOK {
		t.Fatal("not signed in")
	}
	if status, _, errCode := newPerson(t, srv.URL).session(first); status != http.StatusUnauthorized || errCode != "link_used" {
		t.Fatalf("the first link after that = %d %s", status, errCode)
	}
}

func TestWrongOperatorTokensAreLimited(t *testing.T) {
	const token = "operator-token-for-tests"
	srv, _, _ := newPhase4Server(t, Options{Token: token}, func(c *config.Config) { c.Server.Token = token })
	signedIn, guesser := newPerson(t, srv.URL), newPerson(t, srv.URL)
	if status, _, _ := signedIn.session(token); status != http.StatusOK {
		t.Fatal("sign in")
	}
	// The same wrong token over and over is one guess.
	for range 3 * tokenGuessLimit {
		if status, _, _ := guesser.session("stale"); status != http.StatusUnauthorized {
			t.Fatalf("a repeated wrong token = %d", status)
		}
	}
	// The sign-in and a header count together.
	for i := 1; i < tokenGuessLimit; i++ {
		if i%2 == 0 {
			if status, _, _ := guesser.session(fmt.Sprintf("guess-%d", i)); status != http.StatusUnauthorized {
				t.Fatalf("guess %d = %d", i, status)
			}
			continue
		}
		if got, _, _ := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/tasks", nil, bearer(fmt.Sprintf("guess-%d", i))); got != http.StatusUnauthorized {
			t.Fatalf("guess %d = %d", i, got)
		}
	}
	for _, guess := range []string{"one-more", token} {
		if status, _, errCode := guesser.session(guess); status != http.StatusTooManyRequests || errCode != "too_many_attempts" {
			t.Fatalf("past the limit = %d %s", status, errCode)
		}
	}
	got, header, _ := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+"/api/tasks", nil, bearer(token))
	if got != http.StatusTooManyRequests || header.Get("Retry-After") == "" {
		t.Fatalf("a header past the limit = %d, Retry-After %q", got, header.Get("Retry-After"))
	}
	// No credential is not a guess, and a live session goes on.
	if got := guesser.tasks(); got != http.StatusUnauthorized {
		t.Fatalf("no credential = %d", got)
	}
	if got := signedIn.tasks(); got != http.StatusOK {
		t.Fatalf("a signed-in browser = %d", got)
	}
}

func TestTokenGuessLimiter(t *testing.T) {
	request := func(remote, forwarded string) []tokenGuessKey {
		r := httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
		r.RemoteAddr = remote
		if forwarded != "" {
			r.Header.Set("X-Forwarded-For", forwarded)
		}
		return tokenGuessKeys(r)
	}
	now := time.Now()
	l := newTokenGuessLimiter()
	for i := range tokenGuessLimit {
		l.failed(request("127.0.0.1:1", "203.0.113.7"), fmt.Sprint(i), now.Add(time.Duration(i)*time.Second))
	}
	later := now.Add(time.Minute)
	if l.blocked(request("127.0.0.1:1", "203.0.113.7"), later) == 0 {
		t.Error("the client is not blocked")
	}
	if l.blocked(request("127.0.0.1:1", "203.0.113.8"), later) != 0 {
		t.Error("another client behind the same proxy is blocked")
	}
	if l.blocked(request("127.0.0.1:1", "203.0.113.7"), now.Add(tokenGuessWindow+time.Millisecond)) != 0 {
		t.Error("still blocked once the oldest guess left the window")
	}

	// A program here that writes a new X-Forwarded-For each time runs into
	// its peer's own limit.
	l = newTokenGuessLimiter()
	for i := range tokenGuessPeerLimit {
		l.failed(request("127.0.0.1:1", fmt.Sprintf("203.0.113.%d", i)), fmt.Sprint(i), now)
	}
	if l.blocked(request("127.0.0.1:1", "198.51.100.1"), now) == 0 {
		t.Error("forged addresses have no limit")
	}

	// One IPv6 client holds a whole /64.
	l = newTokenGuessLimiter()
	for i := range tokenGuessLimit {
		l.failed(request(fmt.Sprintf("[2001:db8::%x]:1", i+1), ""), fmt.Sprint(i), now)
	}
	if l.blocked(request("[2001:db8::ffff]:1", ""), now) == 0 || l.blocked(request("[2001:db8:0:1::1]:1", ""), now) != 0 {
		t.Error("IPv6 clients are not counted by /64")
	}
}

func mustUnmarshal(t *testing.T, raw []byte, out any) {
	t.Helper()
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
}
