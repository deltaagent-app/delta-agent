// Package agentcheck reads what first-run setup needs to know about an agent
// CLI on this machine: its version against the range Delta Agent was verified
// with, and whether it is signed in. It asks each CLI itself (`claude auth
// status`, `codex login status`, `opencode auth list`, `agy login --status`),
// so a sign-in kept in a keychain or an environment variable counts too.
//
// It never reads a credential file and never passes a CLI's own output on:
// that output can carry an account's email address, organisation or a masked
// key. What it reports is a fixed state, a method name it recognises and the
// command that signs the CLI in. It imports only the standard library and
// internal/i18n, which words the method for the panel.
package agentcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/i18n"
)

// The agent kinds this package knows. Any other kind has no version range
// and no sign-in check.
const (
	Claude   = "claude"
	Codex    = "codex"
	OpenCode = "opencode"
	Agy      = "agy"
)

// Timeouts for one probe. A CLI that has not answered by then is reported as
// unknown rather than holding the setup page.
const (
	VersionTimeout = 10 * time.Second
	SignInTimeout  = 15 * time.Second
)

// maxOutput bounds what is read from each of a CLI's output streams.
const maxOutput = 1 << 20

// Output is what a command printed and how it exited.
type Output struct {
	Stdout []byte
	// Stderr is read too: some CLIs answer there (`codex login status`).
	Stderr []byte
	Exit   int
}

// text is everything the command printed, stdout first.
func (o Output) text() string {
	return string(o.Stdout) + "\n" + string(o.Stderr)
}

// Runner runs name with args. err is set only when the command could not run
// or did not finish: it was not found, could not start, or ctx ended. A
// non-zero exit is not an error.
type Runner func(ctx context.Context, name string, args ...string) (Output, error)

// ExecRunner runs commands on this machine with the server's environment,
// from dir (the user's home when empty: a CLI must not pick up a project's
// own settings from the server's working directory). Its stdin is empty, so a
// CLI that would prompt gets end of file instead of waiting.
func ExecRunner(dir string) Runner {
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = home
		}
	}
	return func(ctx context.Context, name string, args ...string) (Output, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "NO_COLOR=1", "TERM=dumb")
		cmd.WaitDelay = time.Second
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &limitWriter{w: &stdout, n: maxOutput}
		cmd.Stderr = &limitWriter{w: &stderr, n: maxOutput}
		err := cmd.Run()
		if ctx.Err() != nil {
			return Output{Exit: -1}, fmt.Errorf("%s did not answer in time", name)
		}
		out := Output{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			out.Exit = exit.ExitCode()
			return out, nil
		}
		if err != nil {
			return Output{Exit: -1}, err
		}
		return out, nil
	}
}

// limitWriter keeps the first n bytes and drops the rest, so a CLI that
// prints without end cannot grow the buffer.
type limitWriter struct {
	w io.Writer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n <= 0 {
		return len(p), nil
	}
	keep := p
	if len(keep) > l.n {
		keep = keep[:l.n]
	}
	l.n -= len(keep)
	if _, err := l.w.Write(keep); err != nil {
		return 0, err
	}
	return len(p), nil
}

// --- versions ---------------------------------------------------------------

// Range is the span of a CLI's versions Delta Agent was verified with: Min is
// the oldest, Verified the newest major.minor. A version past Verified
// usually works; one before Min may lack a flag or a log format Delta Agent
// relies on.
type Range struct {
	Min      string `json:"min"`
	Verified string `json:"verified"`
}

// ranges are the versions Delta Agent is tested with. Min is the oldest release
// whose flags and log formats Delta Agent relies on (codex 0.170 for
// --no-daemon, OpenCode 2.0 for its session database). Verified is the
// newest major.minor a recorded screen in internal/prompt/testdata was
// captured with: internal/prompt's TestCompatibilityMatrix fails when a
// fixture is newer, and writes docs/compatibility.md from both (make compat).
var ranges = map[string]Range{
	Claude:   {Min: "2.1.0", Verified: "2.1"},
	Codex:    {Min: "0.170.0", Verified: "0.180"},
	OpenCode: {Min: "2.0.0", Verified: "2.7"},
	Agy:      {Min: "1.6.0", Verified: "1.6"},
}

// String is the range as people read it: "2.1.0–2.1.x".
func (r Range) String() string {
	if r.Min == "" && r.Verified == "" {
		return ""
	}
	return r.Min + "–" + r.Verified + ".x"
}

// Kinds are the agent kinds with a range, in a fixed order.
func Kinds() []string { return []string{Claude, Codex, OpenCode, Agy} }

// RangeFor returns kind's verified range.
func RangeFor(kind string) (Range, bool) {
	r, ok := ranges[kind]
	return r, ok
}

// startsFrom is the oldest version Delta Agent can start at all, for a kind
// whose older versions lack what a start needs. An older one than Range.Min of
// any other kind starts, and may misread.
var startsFrom = map[string]string{
	// 1.x has no `opencode api`, which makes the session a task runs in.
	OpenCode: "2.0.0",
}

// TooOldToStart returns the version kind needs when Delta Agent cannot start
// version at all, "" when it can or the version is not known.
func TooOldToStart(kind, version string) string {
	least, ok := startsFrom[kind]
	if !ok {
		return ""
	}
	v, known := parseNumbers(version)
	min, _ := parseNumbers(least)
	if !known || compare(v[:], min[:]) >= 0 {
		return ""
	}
	return least
}

// Compatibility of a version with its kind's Range.
const (
	// CompatOK is within the verified range.
	CompatOK = "ok"
	// CompatOld is older than the range: update the CLI.
	CompatOld = "old"
	// CompatNew is newer than the newest verified major.minor.
	CompatNew = "new"
	// CompatUnknown is a version that could not be read, or a kind without
	// a range.
	CompatUnknown = "unknown"
)

var versionRE = regexp.MustCompile(`\d+\.\d+(?:\.\d+)?`)

// ParseVersion picks the version out of a CLI's --version output:
// "2.1.346 (Claude Code)", "codex-cli 0.174.0", "opencode v2.3.0".
func ParseVersion(output string) string {
	for _, line := range strings.Split(output, "\n") {
		if v := versionRE.FindString(line); v != "" {
			return v
		}
	}
	return ""
}

// Compatibility reports where version falls in kind's range.
func Compatibility(kind, version string) string {
	r, ok := ranges[kind]
	if !ok {
		return CompatUnknown
	}
	return r.Compatibility(version)
}

// Compatibility reports where version falls in the range.
func (r Range) Compatibility(version string) string {
	v, ok := parseNumbers(version)
	if !ok {
		return CompatUnknown
	}
	minV, _ := parseNumbers(r.Min)
	if compare(v[:], minV[:]) < 0 {
		return CompatOld
	}
	verified, _ := parseNumbers(r.Verified)
	if compare(v[:2], verified[:2]) > 0 {
		return CompatNew
	}
	return CompatOK
}

// parseNumbers reads "1.2" or "1.2.3" as three numbers.
func parseNumbers(version string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(strings.TrimSpace(version), ".")
	if len(parts) < 2 || len(parts) > 3 {
		return out, false
	}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func compare(a, b []int) int {
	for i := range min(len(a), len(b)) {
		switch {
		case a[i] < b[i]:
			return -1
		case a[i] > b[i]:
			return 1
		}
	}
	return 0
}

// Version runs `binary --version` and returns the version it prints, or ""
// with the reason it could not be read.
func Version(ctx context.Context, run Runner, binary string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, VersionTimeout)
	defer cancel()
	out, err := run(ctx, binary, "--version")
	if err != nil {
		return "", err
	}
	if out.Exit != 0 {
		return "", fmt.Errorf("%s --version exited with status %d", binary, out.Exit)
	}
	v := ParseVersion(string(out.Stdout))
	if v == "" {
		v = ParseVersion(string(out.Stderr))
	}
	if v == "" {
		return "", fmt.Errorf("%s --version printed no version", binary)
	}
	return v, nil
}

// --- sign-in ----------------------------------------------------------------

// Sign-in states.
const (
	SignedIn  = "signed_in"
	SignedOut = "signed_out"
	// Unknown is a CLI that could not be asked, or that answered in a way
	// this package does not recognise.
	Unknown = "unknown"
)

// SignIn is what a CLI says about its own sign-in.
type SignIn struct {
	State string `json:"state"`
	// Method names how it is signed in, when that is known: "Claude
	// account (Max)", "API key", "ChatGPT", or the OpenCode providers.
	// MethodMsg words it for the panel; a method that is only a name
	// (ChatGPT, one provider) has none.
	Method    string    `json:"method,omitempty"`
	MethodMsg *i18n.Msg `json:"method_msg,omitempty"`
	// Detail says why the state is unknown. DetailMsg words it for the
	// panel.
	Detail    string    `json:"detail,omitempty"`
	DetailMsg *i18n.Msg `json:"detail_msg,omitempty"`
}

// LoginCommand is the command that signs kind in, run in a terminal as the
// user the agents run as.
func LoginCommand(kind string) string {
	switch kind {
	case Claude:
		return "claude auth login"
	case Codex:
		return "codex login"
	case OpenCode:
		return "opencode auth login"
	case Agy:
		return "agy login"
	default:
		return ""
	}
}

// InstallHint is how to install kind, with the page that documents it.
type InstallHint struct {
	Command string `json:"command"`
	Docs    string `json:"docs"`
}

// Install returns kind's install hint: the installer each project's own
// documentation puts first. None of them needs Node, which a machine that
// installed Delta Agent from a release may not have. OpenCode's is the one
// for 2.x: the older address installs 1.x, which is too old.
func Install(kind string) (InstallHint, bool) {
	switch kind {
	case Claude:
		return InstallHint{Command: "curl -fsSL https://claude.ai/install.sh | bash", Docs: "https://code.claude.com/docs/en/setup"}, true
	case Codex:
		return InstallHint{Command: "curl -fsSL https://chatgpt.com/codex/install.sh | sh", Docs: "https://github.com/openai/codex"}, true
	case OpenCode:
		return InstallHint{Command: "curl -fsSL https://opencode.ai/v2/install | bash", Docs: "https://opencode.ai/docs"}, true
	case Agy:
		return InstallHint{Command: "curl -fsSL https://antigravity.google/cli/install.sh | bash", Docs: "https://antigravity.google/docs/getting-started"}, true
	default:
		return InstallHint{}, false
	}
}

// InstallDirs are the folders under home that Install's commands put the
// agents in. Each installer adds its own to the shell's startup file, which a
// server that already runs never reads.
func InstallDirs(home string) []string {
	return []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, ".opencode", "bin")}
}

// Update returns the command that brings kind's install up to date. Claude
// Code and Antigravity CLI update themselves, however they were installed.
// Versions too old for Delta Agent came from npm for the other two. npm
// refuses to put @opencode/cli's opencode over the link the old opencode-ai
// package left, so that package goes first (removing it when absent does
// nothing).
func Update(kind string) (string, bool) {
	switch kind {
	case Claude:
		return "claude update", true
	case Codex:
		return "npm install -g @openai/codex", true
	case OpenCode:
		return "npm uninstall -g opencode-ai && npm install -g @opencode/cli", true
	case Agy:
		return "agy update", true
	default:
		return "", false
	}
}

// CheckSignIn asks binary, a CLI of kind, whether it is signed in.
func CheckSignIn(ctx context.Context, run Runner, kind, binary string) SignIn {
	ctx, cancel := context.WithTimeout(ctx, SignInTimeout)
	defer cancel()
	switch kind {
	case Claude:
		out, err := run(ctx, binary, "auth", "status", "--json")
		if err != nil {
			return unknown(err)
		}
		return claudeSignIn(out.Stdout, out.Exit)
	case Codex:
		out, err := run(ctx, binary, "login", "status")
		if err != nil {
			return unknown(err)
		}
		// Codex 0.174 prints its answer on stderr.
		return codexSignIn([]byte(out.text()), out.Exit)
	case OpenCode:
		out, err := run(ctx, binary, "auth", "list", "--format", "json")
		if err != nil {
			return unknown(err)
		}
		return openCodeSignIn(out.Stdout, out.Exit)
	case Agy:
		out, err := run(ctx, binary, "login", "--status")
		if err != nil {
			return unknown(err)
		}
		return agySignIn([]byte(out.text()), out.Exit)
	default:
		return NoSignInCheck()
	}
}

func unknown(err error) SignIn {
	return unknownDetail(msgDetailAskFailed, i18n.Args{"error": err.Error()})
}

// NoSignInCheck is the unknown state for an agent kind Delta Agent has no
// sign-in check for.
func NoSignInCheck() SignIn {
	return unknownDetail(msgDetailNoCheck, nil)
}

// unknownDetail is an unknown sign-in state whose reason m words with args.
func unknownDetail(m i18n.Message, args i18n.Args) SignIn {
	text, msg := m.Say(args)
	return SignIn{State: Unknown, Detail: text, DetailMsg: msg}
}

// claudeStatus is the part of `claude auth status --json` read here. Email
// and organisation fields are deliberately not decoded.
type claudeStatus struct {
	LoggedIn         *bool  `json:"loggedIn"`
	AuthMethod       string `json:"authMethod"`
	SubscriptionType string `json:"subscriptionType"`
}

func claudeSignIn(out []byte, code int) SignIn {
	var status claudeStatus
	if err := json.Unmarshal(bytes.TrimSpace(out), &status); err != nil || status.LoggedIn == nil {
		if code != 0 {
			return unknownDetail(msgDetailClaudeFailed, nil)
		}
		return unknownDetail(msgDetailClaudeUnrecognised, nil)
	}
	if !*status.LoggedIn {
		return SignIn{State: SignedOut}
	}
	switch strings.ToLower(status.AuthMethod) {
	case "claude.ai", "oauth", "oauth_token":
		plan := "none"
		if p := word(status.SubscriptionType); p != "" {
			plan = strings.ToUpper(p[:1]) + p[1:]
		}
		return signedIn(msgMethodClaude.Msg(i18n.Args{"plan": plan}))
	case "api_key", "apikey", "api-key", "console":
		return signedIn(msgMethodAPIKey.Msg(nil))
	case "", "none":
		return SignIn{State: SignedIn}
	default:
		return signedIn(word(status.AuthMethod))
	}
}

// How a CLI is signed in, worded for the panel (Settings › Health and
// first-run setup). A plan or a provider's name is a value.
var (
	msgMethodClaude = i18n.Define("server.agent.method.claudeAccount",
		"Claude account{plan, select, none {} other { ({plan})}}",
		"How an agent CLI is signed in: with a Claude account. {plan} is the account's plan (Max, Pro), or none.")
	msgMethodAPIKey = i18n.Define("server.agent.method.apiKey", "API key",
		"How an agent CLI is signed in: with an API key.")
	msgMethodAccessToken = i18n.Define("server.agent.method.accessToken", "access token",
		"How Codex is signed in: with an access token. In lower case: it stands inside a sentence.")
	msgMethodProvider = i18n.Define("server.agent.method.provider", "a provider",
		"OpenCode is signed in to a model provider whose name Delta Agent does not show. It stands in a list of provider names.")
	msgMethodList = i18n.Define("server.agent.method.list", "{first}, {rest}",
		"Joins a list of OpenCode's model providers: {first} is one provider, {rest} the rest of the list.")
	msgMethodMore = i18n.Define("server.agent.method.more", "{list} and {more, plural, other {# more}}",
		"OpenCode's model providers when there are more than three: {list} names three, {more} counts the others.")
)

// Why an agent's sign-in could not be read, worded for the panel (first-run
// setup, and as a check's raw detail in Settings › Health).
var (
	msgDetailNoCheck = i18n.Define("server.agent.signIn.noCheck",
		"Delta Agent has no sign-in check for this agent.",
		"First-run setup: Delta Agent cannot check this agent kind's sign-in.")
	msgDetailAskFailed = i18n.Define("server.agent.signIn.askFailed",
		"Could not ask the CLI: {error}.",
		"First-run setup: the CLI's sign-in command could not run. {error} is the raw error.")
	msgDetailClaudeFailed = i18n.Define("server.agent.signIn.claudeFailed",
		"claude auth status failed; this Claude Code may be too old to report its sign-in.",
		"First-run setup: Claude Code's sign-in command failed. claude auth status is a command: keep it.")
	msgDetailClaudeUnrecognised = i18n.Define("server.agent.signIn.claudeUnrecognised",
		"claude auth status gave an answer Delta Agent does not recognise.",
		"First-run setup: Claude Code's sign-in command printed something Delta Agent cannot read. claude auth status is a command: keep it.")
	msgDetailCodexFailed = i18n.Define("server.agent.signIn.codexFailed",
		"codex login status exited with status {code}.",
		"First-run setup: Codex's sign-in command failed. {code} is its exit status; codex login status is a command: keep it.")
	msgDetailCodexUnrecognised = i18n.Define("server.agent.signIn.codexUnrecognised",
		"codex login status gave an answer Delta Agent does not recognise.",
		"First-run setup: Codex's sign-in command printed something Delta Agent cannot read. codex login status is a command: keep it.")
	msgDetailOpenCodeFailed = i18n.Define("server.agent.signIn.opencodeFailed",
		"opencode auth list failed; OpenCode 2.0 or newer reports its providers.",
		"First-run setup: OpenCode's sign-in command failed. opencode auth list is a command: keep it.")
	msgDetailOpenCodeUnrecognised = i18n.Define("server.agent.signIn.opencodeUnrecognised",
		"opencode auth list gave an answer Delta Agent does not recognise.",
		"First-run setup: OpenCode's sign-in command printed something Delta Agent cannot read. opencode auth list is a command: keep it.")
	msgDetailAgyFailed = i18n.Define("server.agent.signIn.agyFailed",
		"agy login --status exited with status {code}.",
		"First-run setup: Antigravity CLI's sign-in command failed. {code} is its exit status; agy login --status is a command: keep it.")
	msgDetailAgyUnrecognised = i18n.Define("server.agent.signIn.agyUnrecognised",
		"agy login --status gave an answer Delta Agent does not recognise.",
		"First-run setup: Antigravity CLI's sign-in command printed something Delta Agent cannot read. agy login --status is a command: keep it.")
)

// signedIn is a signed-in state whose method is method: a *i18n.Msg, or a
// string that is a name and stays as it is.
func signedIn(method any) SignIn {
	s := SignIn{State: SignedIn}
	switch m := method.(type) {
	case *i18n.Msg:
		s.Method, s.MethodMsg = i18n.Render(m), m
	case string:
		s.Method = m
	}
	return s
}

// word keeps a short identifier from a CLI's output and drops anything else,
// so a free-form value is never shown.
var wordRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 ._()-]{0,31}$`)

func word(s string) string {
	s = strings.TrimSpace(s)
	if !wordRE.MatchString(s) {
		return ""
	}
	return s
}

func codexSignIn(out []byte, code int) SignIn {
	text := strings.ToLower(string(out))
	switch {
	case strings.Contains(text, "not logged in"):
		return SignIn{State: SignedOut}
	case code != 0:
		return unknownDetail(msgDetailCodexFailed, i18n.Args{"code": code})
	case strings.Contains(text, "chatgpt"):
		return signedIn("ChatGPT")
	case strings.Contains(text, "api key"):
		return signedIn(msgMethodAPIKey.Msg(nil))
	case strings.Contains(text, "access token"):
		return signedIn(msgMethodAccessToken.Msg(nil))
	case strings.Contains(text, "logged in"):
		return SignIn{State: SignedIn}
	default:
		return unknownDetail(msgDetailCodexUnrecognised, nil)
	}
}

// openCodeIntegration is one entry of `opencode auth list --format json`.
// Only names and whether connections exist are read.
type openCodeIntegration struct {
	Name        string            `json:"name"`
	Connections []json.RawMessage `json:"connections"`
}

func openCodeSignIn(out []byte, code int) SignIn {
	var list []openCodeIntegration
	if err := json.Unmarshal(bytes.TrimSpace(out), &list); err != nil {
		if code != 0 {
			return unknownDetail(msgDetailOpenCodeFailed, nil)
		}
		return unknownDetail(msgDetailOpenCodeUnrecognised, nil)
	}
	// A name is a value; a provider without a plain name is "a provider".
	var names []any
	for _, item := range list {
		if len(item.Connections) == 0 {
			continue
		}
		if name := word(item.Name); name != "" {
			names = append(names, name)
		} else {
			names = append(names, msgMethodProvider.Msg(nil))
		}
	}
	if len(names) == 0 {
		return SignIn{State: SignedOut}
	}
	return signedIn(listNames(names, 3))
}

// agySignIn reads `agy login --status`: exit 0 means signed in, and the
// signed-out error says "not signed in" (stderr, exit 1).
func agySignIn(out []byte, code int) SignIn {
	text := strings.ToLower(string(out))
	switch {
	case strings.Contains(text, "not signed in"):
		return SignIn{State: SignedOut}
	case code == 0:
		return SignIn{State: SignedIn}
	case code != 0:
		return unknownDetail(msgDetailAgyFailed, i18n.Args{"code": code})
	default:
		return unknownDetail(msgDetailAgyUnrecognised, nil)
	}
}

// listNames joins at most n names, "and 2 more" for the rest.
func listNames(names []any, n int) any {
	if len(names) <= n {
		return i18n.List(msgMethodList, names)
	}
	return msgMethodMore.Msg(i18n.Args{"list": i18n.List(msgMethodList, names[:n]), "more": len(names) - n})
}
