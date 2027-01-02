package agentcheck

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/i18n"
)

// fakeRunner answers one command line with fixed output. The outputs below
// are what the CLIs printed on 12 Dec 2026 (Claude Code 2.1.346, codex-cli
// 0.174.0, OpenCode 2.3.0), with account details replaced.
type fakeRunner struct {
	out    string
	stderr string
	code   int
	err    error
	got    []string
}

func (f *fakeRunner) run(_ context.Context, name string, args ...string) (Output, error) {
	f.got = append([]string{name}, args...)
	if f.err != nil {
		return Output{Exit: -1}, f.err
	}
	return Output{Stdout: []byte(f.out), Stderr: []byte(f.stderr), Exit: f.code}, nil
}

func TestParseVersion(t *testing.T) {
	for out, want := range map[string]string{
		"2.1.346 (Claude Code)\n": "2.1.346",
		"codex-cli 0.174.0":       "0.174.0",
		"opencode v2.3.0\n":       "2.3.0",
		"1.6.1\n":                 "1.6.1",
		"herdr 0.9.5":             "0.9.5",
		"warning: x\n1.2\n":       "1.2",
		"no version here":         "",
	} {
		if got := ParseVersion(out); got != want {
			t.Errorf("ParseVersion(%q) = %q, want %q", out, got, want)
		}
	}
}

func TestCompatibility(t *testing.T) {
	for _, tc := range []struct{ kind, version, want string }{
		{Claude, "2.1.346", CompatOK},
		{Claude, "2.1.0", CompatOK},
		{Claude, "2.0.77", CompatOld},
		{Claude, "1.9.0", CompatOld},
		{Claude, "2.2.0", CompatNew},
		{Claude, "3.0.1", CompatNew},
		{Codex, "0.174.0", CompatOK},
		{Codex, "0.175.9", CompatOK},
		{Codex, "0.177.3", CompatOK},
		{Codex, "0.178.0", CompatOK},
		{Codex, "0.179.0", CompatOK},
		{Codex, "0.180.0", CompatOK},
		{Codex, "0.181.0", CompatNew},
		{Codex, "0.169.2", CompatOld},
		{OpenCode, "2.3.0", CompatOK},
		{OpenCode, "2.4.3", CompatOK},
		{OpenCode, "2.6.4", CompatOK},
		{OpenCode, "2.8.0", CompatNew},
		{OpenCode, "1.14.0", CompatOld},
		{Agy, "1.6.1", CompatOK},
		{Agy, "1.7.0", CompatNew},
		{Agy, "1.5.9", CompatOld},
		{OpenCode, "", CompatUnknown},
		{OpenCode, "2.x", CompatUnknown},
		{"custom", "1.0.0", CompatUnknown},
	} {
		if got := Compatibility(tc.kind, tc.version); got != tc.want {
			t.Errorf("Compatibility(%s, %q) = %q, want %q", tc.kind, tc.version, got, tc.want)
		}
	}
}

// A range reads as people write it.
func TestRangeString(t *testing.T) {
	if r, _ := RangeFor(Claude); r.String() != "2.1.0–2.1.x" {
		t.Errorf("claude range = %q", r.String())
	}
	if got := (Range{}).String(); got != "" {
		t.Errorf("empty range = %q", got)
	}
	for _, kind := range Kinds() {
		if _, ok := RangeFor(kind); !ok {
			t.Errorf("%s has no range", kind)
		}
	}
}

func TestVersion(t *testing.T) {
	f := &fakeRunner{out: "codex-cli 0.174.0\n"}
	v, err := Version(context.Background(), f.run, "/usr/bin/codex")
	if err != nil || v != "0.174.0" {
		t.Fatalf("Version = %q, %v", v, err)
	}
	if !slices.Equal(f.got, []string{"/usr/bin/codex", "--version"}) {
		t.Errorf("ran %q", f.got)
	}
	if _, err := Version(context.Background(), (&fakeRunner{code: 2}).run, "codex"); err == nil {
		t.Error("a failing --version is an error")
	}
	if _, err := Version(context.Background(), (&fakeRunner{err: errors.New("not found")}).run, "codex"); err == nil {
		t.Error("a missing binary is an error")
	}
}

const claudeSignedIn = `{
  "loggedIn": true,
  "authMethod": "claude.ai",
  "apiProvider": "firstParty",
  "configDirectory": "/home/u/.claude",
  "email": "someone@example.com",
  "orgName": "Example Org",
  "subscriptionType": "max"
}`

const claudeSignedOut = `{
  "loggedIn": false,
  "authMethod": "none",
  "apiProvider": "firstParty",
  "loginExpiresAt": null
}`

const openCodeProviders = `[
 {"id":"opencode-go","name":"OpenCode Go","connections":[{"type":"credential","id":"x","label":"Default","method":"key"}]},
 {"id":"google","name":"Google","connections":[{"type":"credential","id":"y","label":"Default","method":"oauth"}]},
 {"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"z","label":"Default","method":"oauth"}]},
 {"id":"ollama","name":"Ollama (local)","connections":[{"type":"credential","id":"w","label":"Default","method":"key"}]},
 {"id":"empty","name":"Unused","connections":[]}
]`

func TestCheckSignIn(t *testing.T) {
	for _, tc := range []struct {
		name, kind, out string
		code            int
		err             error
		want            SignIn
		args            []string
	}{
		{"claude signed in", Claude, claudeSignedIn, 0, nil,
			SignIn{State: SignedIn, Method: "Claude account (Max)"}, []string{"claude", "auth", "status", "--json"}},
		{"claude signed out", Claude, claudeSignedOut, 1, nil, SignIn{State: SignedOut}, nil},
		{"claude api key", Claude, `{"loggedIn":true,"authMethod":"api_key"}`, 0, nil,
			SignIn{State: SignedIn, Method: "API key"}, nil},
		{"claude too old", Claude, "error: unknown command 'auth'", 1, nil, SignIn{State: Unknown}, nil},
		{"claude missing", Claude, "", 0, errors.New("exec: not found"), SignIn{State: Unknown}, nil},
		{"codex chatgpt", Codex, "Logged in using ChatGPT\n", 0, nil,
			SignIn{State: SignedIn, Method: "ChatGPT"}, []string{"codex", "login", "status"}},
		{"codex api key", Codex, "Logged in using an API key - sk-proj-***abcd\n", 0, nil,
			SignIn{State: SignedIn, Method: "API key"}, nil},
		{"codex signed out", Codex, "Not logged in\n", 1, nil, SignIn{State: SignedOut}, nil},
		{"codex odd", Codex, "something else", 3, nil, SignIn{State: Unknown}, nil},
		{"opencode providers", OpenCode, openCodeProviders, 0, nil,
			SignIn{State: SignedIn, Method: "OpenCode Go, Google, OpenAI and 1 more"},
			[]string{"opencode", "auth", "list", "--format", "json"}},
		{"opencode none", OpenCode, "[]", 0, nil, SignIn{State: SignedOut}, nil},
		{"opencode old", OpenCode, "Error: unknown option --format", 1, nil, SignIn{State: Unknown}, nil},
		{"agy signed in", Agy, "Signed in\n", 0, nil, SignIn{State: SignedIn}, []string{"agy", "login", "--status"}},
		{"agy signed out", Agy, "Error: not signed in; run 'agy login' to sign in\n", 1, nil, SignIn{State: SignedOut}, nil},
		{"agy odd", Agy, "something else", 2, nil, SignIn{State: Unknown}, nil},
		{"custom kind", "aider", "", 0, nil, SignIn{State: Unknown}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRunner{out: tc.out, code: tc.code, err: tc.err}
			got := CheckSignIn(context.Background(), f.run, tc.kind, tc.kind)
			if got.State != tc.want.State || got.Method != tc.want.Method {
				t.Errorf("CheckSignIn = %+v, want %+v", got, tc.want)
			}
			// The panel words the method and detail as the English says them.
			if got.MethodMsg != nil && i18n.Render(got.MethodMsg) != got.Method {
				t.Errorf("method message words %q, the English is %q", i18n.Render(got.MethodMsg), got.Method)
			}
			if got.State == Unknown && got.Detail == "" {
				t.Error("an unknown state says why")
			}
			if got.Detail != "" {
				if got.DetailMsg == nil {
					t.Errorf("detail %q has no message", got.Detail)
				} else if i18n.Render(got.DetailMsg) != got.Detail {
					t.Errorf("detail message words %q, the English is %q", i18n.Render(got.DetailMsg), got.Detail)
				}
			}
			if tc.args != nil && !slices.Equal(f.got, tc.args) {
				t.Errorf("ran %q, want %q", f.got, tc.args)
			}
			for _, leak := range []string{"someone@example.com", "Example Org", "sk-proj"} {
				if strings.Contains(got.Method+got.Detail, leak) {
					t.Errorf("result repeats the CLI's account detail %q", leak)
				}
			}
		})
	}
}

func TestLoginAndInstall(t *testing.T) {
	for _, kind := range []string{Claude, Codex, OpenCode, Agy} {
		if LoginCommand(kind) == "" {
			t.Errorf("%s has no login command", kind)
		}
		hint, ok := Install(kind)
		if !ok || hint.Command == "" || !strings.HasPrefix(hint.Docs, "https://") {
			t.Errorf("%s install hint = %+v", kind, hint)
		}
		// A machine that installed a release has no Node, so no npm.
		if !strings.HasPrefix(hint.Command, "curl -fsSL https://") {
			t.Errorf("%s install = %q, want its own installer", kind, hint.Command)
		}
		if update, ok := Update(kind); !ok || update == "" {
			t.Errorf("%s has no update command", kind)
		}
		if _, ok := RangeFor(kind); !ok {
			t.Errorf("%s has no version range", kind)
		}
	}
	if LoginCommand("aider") != "" {
		t.Error("a custom kind has no login command")
	}
	if _, ok := Update("aider"); ok {
		t.Error("a custom kind has an update command")
	}
	// OpenCode 2 has an installer of its own; the older address installs 1.x.
	if hint, _ := Install(OpenCode); hint.Command != "curl -fsSL https://opencode.ai/v2/install | bash" {
		t.Errorf("opencode install = %q", hint.Command)
	}
	// npm's opencode-ai stopped at 1.x and holds the opencode link an update
	// has to free first.
	if update, _ := Update(OpenCode); update != "npm uninstall -g opencode-ai && npm install -g @opencode/cli" {
		t.Errorf("opencode update = %q", update)
	}
	if update, _ := Update(Agy); update != "agy update" {
		t.Errorf("agy update = %q", update)
	}
}

// Codex 0.174 answers `codex login status` on stderr, with stdout empty.
func TestCheckSignInReadsCodexStderr(t *testing.T) {
	for stderr, want := range map[string]SignIn{
		"Logged in using ChatGPT\n":                      {State: SignedIn, Method: "ChatGPT"},
		"Logged in using an API key - sk-proj-***abcd\n": {State: SignedIn, Method: "API key"},
		"Not logged in\n":                                {State: SignedOut},
	} {
		code := 0
		if want.State == SignedOut {
			code = 1
		}
		f := &fakeRunner{stderr: stderr, code: code}
		if got := CheckSignIn(context.Background(), f.run, Codex, "codex"); got.State != want.State ||
			got.Method != want.Method || got.Detail != "" {
			t.Errorf("stderr %q: CheckSignIn = %+v, want %+v", stderr, got, want)
		}
	}
}

// A provider name with parentheses is shown as it is; one that is not a plain
// name is counted without being shown.
func TestOpenCodeProviderNames(t *testing.T) {
	out := `[{"name":"Ollama (local)","connections":[{}]},{"name":"<script>","connections":[{}]}]`
	f := &fakeRunner{out: out}
	got := CheckSignIn(context.Background(), f.run, OpenCode, "opencode")
	if want := "Ollama (local), a provider"; got.Method != want {
		t.Errorf("Method = %q, want %q", got.Method, want)
	}
	// "a provider" and the list's comma are the panel's to word; the name
	// stays as it is.
	raw, _ := json.Marshal(got.MethodMsg)
	if want := `{"code":"server.agent.method.list","params":{"first":"Ollama (local)","rest":{"code":"server.agent.method.provider"}}}`; string(raw) != want {
		t.Errorf("MethodMsg = %s, want %s", raw, want)
	}
	// One plain name is a value without a message.
	f = &fakeRunner{out: `[{"name":"OpenAI","connections":[{}]}]`}
	if got := CheckSignIn(context.Background(), f.run, OpenCode, "opencode"); got.Method != "OpenAI" || got.MethodMsg != nil {
		t.Errorf("one provider = %+v", got)
	}
}

// Every detail agentcheck builds itself carries its message, including the
// unknown kind's NoSignInCheck.
func TestSignInDetailMessages(t *testing.T) {
	noCheck := NoSignInCheck()
	if noCheck.State != Unknown || noCheck.DetailMsg == nil || i18n.Render(noCheck.DetailMsg) != noCheck.Detail {
		t.Errorf("NoSignInCheck = %+v", noCheck)
	}
	raw, _ := json.Marshal(noCheck)
	if !strings.Contains(string(raw), `"detail_msg":{"code":"server.agent.signIn.noCheck"}`) {
		t.Errorf("NoSignInCheck JSON = %s", raw)
	}
}

func TestTooOldToStart(t *testing.T) {
	for _, tc := range []struct{ kind, version, want string }{
		{OpenCode, "1.19.6", "2.0.0"}, {OpenCode, "2.0.0", ""}, {OpenCode, "2.7.0", ""}, {OpenCode, "", ""}, {OpenCode, "next", ""},
		{Claude, "2.0.1", ""}, {"custom", "0.1", ""},
	} {
		if got := TooOldToStart(tc.kind, tc.version); got != tc.want {
			t.Errorf("%s %s needs %q, want %q", tc.kind, tc.version, got, tc.want)
		}
	}
}
