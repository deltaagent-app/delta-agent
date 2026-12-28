package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

var printedCode = regexp.MustCompile(`#token=(pll_[A-Za-z0-9_-]+)`)

// startedServer is what a first `delta-agent serve` leaves behind: config.toml
// with the token's hash, and the database.
func startedServer(t *testing.T, content string) (string, config.Config, *store.Store, string) {
	t.Helper()
	path := tokenTestConfig(t, content)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	needs := cfg.Server.NeedsToken(!fileExists(cfg.Server.DB))
	if err := os.MkdirAll(filepath.Dir(cfg.Server.DB), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg, code, err := prepareSignIn(t.Context(), st, path, cfg, needs)
	if err != nil {
		t.Fatal(err)
	}
	return path, cfg, st, code
}

func serverOn(t *testing.T, cfg config.Config, st *store.Store) *orchestrator.Orchestrator {
	t.Helper()
	o := orchestrator.New(orchestrator.Deps{Config: cfg, Store: st, Bus: events.New()})
	t.Cleanup(o.Close)
	return o
}

func noEnv(string) string { return "" }

func TestPrepareSignIn(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		makes      bool
	}{
		{"a new file", "", true},
		{"an old file, first start", "[server]\naddr = \"127.0.0.1:8789\"\n", true},
		{"beyond this machine", "[server]\naddr = \"0.0.0.0:8789\"\n", true},
		{"off", "[server]\nauth = \"off\"\n", false},
		{"a token of one's own", "[server]\ntoken = \"mine\"\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, cfg, _, code := startedServer(t, tc.body)
			if (code != "") != tc.makes || (tc.makes && cfg.Server.TokenSHA256 == "") {
				t.Fatalf("code %v, server %+v", code != "", cfg.Server)
			}
			if err := cfg.Server.CheckExposure(); err != nil {
				t.Fatalf("the start would be refused: %v", err)
			}
		})
	}
}

// With accounts the people sign in with those; only a listener beyond this
// machine still needs the operator's token.
func TestPrepareSignInWithAccounts(t *testing.T) {
	path, _, st, _ := startedServer(t, "[server]\nauth = \"off\"\n")
	if _, err := st.CreateUser(t.Context(), store.UserRecord{User: model.User{ID: "usr_1", Username: "ada", Role: userauth.RoleAdmin}, PasswordHash: "x"}); err != nil {
		t.Fatal(err)
	}
	local := config.Config{Server: config.ServerConfig{Auth: config.AuthOn, Addr: "127.0.0.1:8789"}}
	if got, code, err := prepareSignIn(t.Context(), st, path, local, true); err != nil || code != "" || got.Server.AuthConfigured() {
		t.Fatalf("accounts on loopback: code %v, %+v, %v", code != "", got.Server, err)
	}
	wide := config.Config{Server: config.ServerConfig{Auth: config.AuthOn, Addr: "0.0.0.0:8789"}}
	if got, code, err := prepareSignIn(t.Context(), st, path, wide, true); err != nil || code == "" || !got.Server.AuthConfigured() {
		t.Fatalf("accounts beyond loopback: code %v, %+v, %v", code != "", got.Server, err)
	}
}

func TestAnnounceSignIn(t *testing.T) {
	cfg := config.Config{Server: config.ServerConfig{Addr: "127.0.0.1:8789", TokenSHA256: sha("t")}}
	say := func(format, code string, open bool) string {
		var out bytes.Buffer
		var h slog.Handler = slog.NewTextHandler(&out, nil)
		if format == "json" {
			h = slog.NewJSONHandler(&out, nil)
		}
		announceSignIn(&out, slog.New(h), format, cfg, code, open)
		return out.String()
	}
	const link = "http://127.0.0.1:8789/#token=pll_code"
	if got := say("text", "pll_code", false); !strings.Contains(got, "  "+link+"\n") || !strings.Contains(got, "delta-agent token url") {
		t.Errorf("text:\n%s", got)
	}
	if got := say("json", "pll_code", false); !strings.Contains(got, `"sign_in_url":"`+link+`"`) || strings.Count(got, "\n") != 1 {
		t.Errorf("json:\n%s", got)
	}
	if got := say("text", "", false); got != "" {
		t.Errorf("a signed-in server says %q", got)
	}
	if got := say("text", "", true); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "delta-agent token new") {
		t.Errorf("an open server says %q", got)
	}
}

func TestTokenURL(t *testing.T) {
	path, cfg, st, first := startedServer(t, "")
	var out bytes.Buffer
	if err := tokenURL(path, noEnv, &out); err != nil {
		t.Fatal(err)
	}
	m := printedCode.FindStringSubmatch(out.String())
	if m == nil || m[1] == first || !strings.Contains(out.String(), "http://127.0.0.1:8789/#token=pll_") {
		t.Fatalf("no new link:\n%s", out.String())
	}
	if in, err := serverOn(t, cfg, st).RedeemSignInCode(t.Context(), m[1], cfg.Server.TokenSHA256, ""); err != nil || in.Session == "" {
		t.Fatalf("the server does not take the link: %v", err)
	}

	// An agent's shell has the files too, but says who it is.
	out.Reset()
	agent := func(k string) string {
		if k == "DELTA_AGENT_TOKEN" {
			return orchestrator.RunTokenPrefix + "x"
		}
		return ""
	}
	if err := tokenURL(path, agent, &out); err == nil || out.Len() > 0 {
		t.Fatalf("an agent got a link: %v\n%s", err, out.String())
	}
}

func TestTokenURLWithoutAToken(t *testing.T) {
	var out bytes.Buffer
	path := tokenTestConfig(t, "")
	if err := tokenURL(path, noEnv, &out); err == nil || !strings.Contains(err.Error(), "start the server") {
		t.Fatalf("before the first start: %v", err)
	}
	if cfg, _ := config.Load(path); fileExists(cfg.Server.DB) {
		t.Fatal("the command made the database, so the first start would not be one")
	}
	path, _, _, _ = startedServer(t, "[server]\nauth = \"off\"\n")
	if err := tokenURL(path, noEnv, &out); err == nil || !strings.Contains(err.Error(), "delta-agent token new") {
		t.Fatalf("with sign-in off: %v", err)
	}
}

func TestTokenNewTurnsSignInOn(t *testing.T) {
	path := tokenTestConfig(t, "[server]\nauth = \"off\"\n")
	var out bytes.Buffer
	if err := newToken(path, true, nil, &out); err != nil || printedToken.MatchString(out.String()) {
		t.Fatalf("--if-missing with sign-in off: %v\n%s", err, out.String())
	}
	if err := newToken(path, false, nil, &out); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil || cfg.Server.Auth != config.AuthOn || cfg.Server.TokenSHA256 != sha(tokenFrom(t, out.String())) {
		t.Fatalf("server = %+v, %v", cfg.Server, err)
	}
}

// config.toml holds only the hash, so the pause commands sign themselves in.
func TestPauseCLISignsItselfIn(t *testing.T) {
	_, cfg, st, _ := startedServer(t, "")
	fake, cli, _, errOut := newPauseCLITest(t, nil)
	cfg.Server.Addr = strings.TrimPrefix(cli.getenv("DELTA_AGENT_URL"), "http://")
	cli.loadConfig = func(string) (config.Config, error) { return cfg, nil }
	cli.signIn = signInThroughFiles

	// A server named by DELTA_AGENT_URL may be another one: no session for it.
	if code := cli.run("pause", nil); code != 0 || fake.auth[len(fake.auth)-1] != "" {
		t.Fatalf("with DELTA_AGENT_URL = %d, sent %v: %s", code, fake.auth[len(fake.auth)-1] != "", errOut)
	}
	cli.getenv = noEnv
	if code := cli.run("pause", nil); code != 0 {
		t.Fatalf("pause = %d: %s", code, errOut)
	}
	session := strings.TrimPrefix(fake.auth[len(fake.auth)-1], "Bearer ")
	if !userauth.IsOperatorSession(session) {
		t.Fatal("no operator session was sent")
	}
	if _, err := serverOn(t, cfg, st).ResolveOperatorSession(t.Context(), session, cfg.Server.TokenSHA256); err != nil {
		t.Fatalf("the server does not take the session: %v", err)
	}
}
