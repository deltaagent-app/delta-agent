package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func checkBody(t *testing.T, body string) CheckResult {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Check(path)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	return res
}

func issueFor(t *testing.T, res CheckResult, key string) Issue {
	t.Helper()
	for _, is := range res.Issues {
		if is.Key == key {
			return is
		}
	}
	t.Fatalf("no issue for %s in %+v", key, res.Issues)
	return Issue{}
}

func TestCheckMissingFileIsClean(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "missing", "config.toml")
	res, err := Check(path)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || len(res.Issues) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("Check created the config file: %v", err)
	}
}

func TestCheckDefaultFileIsClean(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	res, err := Check(path)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || len(res.Issues) != 0 {
		t.Fatalf("fresh default file has issues: %+v\n%s", res.Issues, readFile(t, path))
	}
}

func TestCheckUnknownKeySuggestsAndNamesLine(t *testing.T) {
	res := checkBody(t, "[server]\naddr = \"127.0.0.1:8789\"\nadrr = \"127.0.0.1:9000\"\n")
	if res.OK {
		t.Fatal("typo was accepted")
	}
	is := issueFor(t, res, "server.adrr")
	if is.Severity != SeverityError || is.Line != 3 {
		t.Fatalf("issue = %+v", is)
	}
	if !strings.Contains(is.Message, `"server.adrr"`) || !strings.Contains(is.Message, `"server.addr"`) {
		t.Errorf("message = %q, want key and suggestion", is.Message)
	}
	if !strings.Contains(is.Accepted, "server.addr") {
		t.Errorf("accepted = %q", is.Accepted)
	}
}

func TestCheckUnknownTableAtRoot(t *testing.T) {
	res := checkBody(t, "[servr]\naddr = \"x\"\n")
	is := issueFor(t, res, "servr")
	if is.Line != 1 || !strings.Contains(is.Message, `"server"`) {
		t.Fatalf("issue = %+v", is)
	}
	if n := countKey(res.Issues, "servr.addr"); n != 0 {
		t.Errorf("reported %d issues inside an unknown table", n)
	}
}

func countKey(issues []Issue, key string) int {
	n := 0
	for _, is := range issues {
		if is.Key == key {
			n++
		}
	}
	return n
}

func TestCheckInvalidValueHasLineAndAccepted(t *testing.T) {
	cases := []struct {
		name, body, key, accepted string
		line                      int
	}{
		{"enum", "[logs]\nformat = \"xml\"\n", "logs.format", `"text" or "json"`, 2},
		{"queue limit", "[queue]\nmax_concurrent = -1\n", "queue.max_concurrent", "integer >= 1", 2},
		{"backend", "[runtime]\nbackend = \"tmux\"\n", "runtime.backend", `"direct" or "herdr"`, 2},
		{"container network", "[container]\nnetwork = \"none\"\n", "container.network", `"full", "allowlist" or "host"`, 2},
		{"quiet hours start", "[notifications.quiet_hours]\nstart = \"25:00\"\nend = \"07:00\"\n", "notifications.quiet_hours.start", "24-hour HH:MM time", 2},
		{"quiet timezone", "[notifications.quiet_hours]\ntimezone = \"Not/AZone\"\n", "notifications.quiet_hours.timezone", "IANA time zone name; empty uses this machine's zone", 2},
		{"auth require", "[auth]\nrequire = \"sometimes\"\n", "auth.require", `"any" or "strong"`, 2},
		{"oidc accounts", "[auth.oidc]\naccounts = \"maybe\"\n", "auth.oidc.accounts", `"link" or "create"`, 2},
		{"storage retention", "[storage]\nretention_days = -2\n", "storage.retention_days", "integer >= 0; 0 disables retention", 2},
		{"task scope size", "[task_scope]\nmemory_high = \"lots\"\n", "task_scope.memory_high", "systemd size (e.g. 4G)", 2},
		{"support url", "[support]\nissue_url = \"github.com/a/b\"\n", "support.issue_url", "http(s) issue tracker URL with no credentials", 2},
		{"voice url", "[voice]\ntranscribe_url = \"http://speech.example.test/v1\"\n", "voice.transcribe_url", "https:// URL (http:// only for a loopback host) with no credentials; empty turns dictation off", 2},
		{"updates url", "[updates]\nurl = \"github.com/a/b/latest.json\"\n", "updates.url", "http(s) URL; empty uses the release manifest URL the build shipped with", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := checkBody(t, tc.body)
			if res.OK {
				t.Fatalf("expected an error: %+v", res.Issues)
			}
			is := issueFor(t, res, tc.key)
			if is.Severity != SeverityError || is.Line != tc.line {
				t.Fatalf("issue = %+v", is)
			}
			if !strings.Contains(is.Accepted, tc.accepted) {
				t.Errorf("accepted = %q, want %q", is.Accepted, tc.accepted)
			}
			if is.Message == "" {
				t.Error("empty message")
			}
		})
	}
}

// The typed decode stops at one type error, picked by map order; Check
// reports every one, in file order.
func TestCheckTypeError(t *testing.T) {
	res := checkBody(t, "[server]\naddr = 5\n[queue]\nmax_concurrent = \"many\"\n")
	if res.OK {
		t.Fatal("accepted wrong type")
	}
	want := []Issue{
		{Key: "server.addr", Line: 2, Message: "destination has type string", Accepted: "host:port listen address"},
		{Key: "queue.max_concurrent", Line: 4, Message: "destination has type integer", Accepted: "integer >= 1"},
	}
	assertIssues(t, res, want)
}

func TestCheckTypeErrorsInTablesAndArrays(t *testing.T) {
	body := `queue = 3

[server]
addr = 5
adrr = 6

[[notifications.webhooks]]
name = "ops"
url = 1

[[notifications.webhooks]]
name = 2
url = "https://example.test/hook"

[agents]
custom = ["aider"]
`
	res := checkBody(t, body)
	if res.OK {
		t.Fatal("accepted wrong types")
	}
	assertIssues(t, res, []Issue{
		{Key: "queue", Line: 1, Message: "expected table"},
		{Key: "server.addr", Line: 4, Message: "destination has type string"},
		{Key: "server.adrr", Line: 5, Message: "unknown key"},
		{Key: "notifications.webhooks[0].url", Line: 9, Message: "destination has type string"},
		{Key: "notifications.webhooks[1].name", Line: 12, Message: "destination has type string"},
		{Key: "agents.custom[0]", Line: 16, Message: "expected table"},
	})
}

// assertIssues checks that res holds exactly the errors in want, in order;
// Message and Accepted match as substrings.
func assertIssues(t *testing.T, res CheckResult, want []Issue) {
	t.Helper()
	if len(res.Issues) != len(want) {
		t.Fatalf("got %d issues, want %d: %+v", len(res.Issues), len(want), res.Issues)
	}
	for i, w := range want {
		is := res.Issues[i]
		if is.Severity != SeverityError || is.Key != w.Key || is.Line != w.Line ||
			!strings.Contains(is.Message, w.Message) || !strings.Contains(is.Accepted, w.Accepted) {
			t.Errorf("issue %d = %+v, want %+v", i, is, w)
		}
	}
}

func TestCheckSyntaxError(t *testing.T) {
	res := checkBody(t, "[server]\naddr = \"x\n")
	if res.OK || len(res.Issues) != 1 {
		t.Fatalf("issues = %+v", res.Issues)
	}
	if res.Issues[0].Line != 2 || res.Issues[0].Severity != SeverityError {
		t.Fatalf("issue = %+v", res.Issues[0])
	}
}

func TestCheckDeprecatedKeys(t *testing.T) {
	res := checkBody(t, "[notifications]\nwebhook_url = \"https://hooks.example.test/services/T/B/secret\"\nwebhook_format = \"generic\"\nwebhook_events = [\"done\"]\n")
	if !res.OK {
		t.Fatalf("warnings changed OK: %+v", res)
	}
	for _, key := range []string{"notifications.webhook_url", "notifications.webhook_format", "notifications.webhook_events"} {
		is := issueFor(t, res, key)
		if is.Severity != SeverityWarning {
			t.Errorf("%s severity = %q", key, is.Severity)
		}
		if !strings.Contains(is.Message, "deprecated") {
			t.Errorf("%s message = %q", key, is.Message)
		}
	}
	if res.Issues[0].Line < 2 || res.Issues[0].Line > 4 {
		t.Errorf("line = %d", res.Issues[0].Line)
	}
	if strings.Contains(res.Issues[0].Message, "secret") || strings.Contains(res.Issues[0].Message, "example.test") {
		t.Errorf("deprecated message echoed the URL: %q", res.Issues[0].Message)
	}

	// Default-equivalent values give no warnings.
	res = checkBody(t, "[notifications]\nwebhook_url = \"\"\nwebhook_format = \"slack\"\nwebhook_events = [\"needs_input\", \"review\", \"done\", \"failed\", \"schedule_blocked\", \"pause\", \"spend_alert\", \"bake_off_ready\", \"agent_schedule\", \"agent_waiting\"]\n")
	if !res.OK || len(res.Issues) != 0 {
		t.Fatalf("default-equivalent deprecated keys warned: %+v", res.Issues)
	}
}

func TestCheckNestedUnknownAndArrayLines(t *testing.T) {
	body := `[server]
addr = "127.0.0.1:8789"

[[notifications.webhooks]]
name = "ops"
url = "https://example.test/hook"
formatt = "generic"

[[agents.custom]]
kind = "aider"
binary = "aider"
bogus = true
`
	res := checkBody(t, body)
	webhook := issueFor(t, res, "notifications.webhooks[0].formatt")
	if webhook.Line != 7 || !strings.Contains(webhook.Message, `"notifications.webhooks[0].format"`) {
		t.Fatalf("webhook issue = %+v", webhook)
	}
	custom := issueFor(t, res, "agents.custom[0].bogus")
	if custom.Line != 12 {
		t.Fatalf("custom issue = %+v", custom)
	}
}

func TestCheckWebhookValidationLineAndNoSecret(t *testing.T) {
	body := `[notifications]
[[notifications.webhooks]]
name = "ops"
url = "ftp://example.test/private-token"
`
	res := checkBody(t, body)
	is := issueFor(t, res, "notifications.webhooks[0].url")
	if is.Line != 4 || is.Severity != SeverityError {
		t.Fatalf("issue = %+v", is)
	}
	if is.Message == "" || strings.Contains(is.Message, "private-token") {
		t.Errorf("message = %q", is.Message)
	}
	if !strings.Contains(is.Accepted, "http(s) URL") && !strings.Contains(is.Accepted, "smtp(s)") {
		t.Errorf("accepted = %q", is.Accepted)
	}
}

func TestCheckMissingWebhookNameUsesTableLine(t *testing.T) {
	res := checkBody(t, "[notifications]\n[[notifications.webhooks]]\nurl = \"https://example.test/h\"\n")
	is := issueFor(t, res, "notifications.webhooks[0].name")
	if is.Line != 2 || !strings.Contains(is.Message, "name is required") {
		t.Fatalf("issue = %+v", is)
	}
}

func TestCheckCustomAgentMissingBinaryAndValidation(t *testing.T) {
	res := checkBody(t, "[agents]\n[[agents.custom]]\nkind = \"aider\"\n")
	is := issueFor(t, res, "agents.custom[0].binary")
	if is.Line != 2 || !strings.Contains(is.Message, "binary is required") {
		t.Fatalf("issue = %+v", is)
	}

	res = checkBody(t, "[agents]\n[[agents.custom]]\nkind = \"aider\"\nbinary = \"aider\"\nprotocol = \"bogus\"\n")
	is = issueFor(t, res, "agents.custom[0].protocol")
	if is.Line != 5 || is.Severity != SeverityError {
		t.Fatalf("issue = %+v", is)
	}
}

func TestCheckMultilineValuesDoNotConfuseLines(t *testing.T) {
	body := `[server]
addr = "127.0.0.1:8789"
allowed_hosts = [
  "a.example",
  "b.example",
]

[logs]
format = "json"

[support]
issue_url = """
https://example.test/issues
"""
`
	res := checkBody(t, body)
	if !res.OK || len(res.Issues) != 0 {
		t.Fatalf("issues = %+v", res.Issues)
	}
}

func TestLoadErrorIsAnnotated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	body := "[queue]\nmax_concurrent = -1\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadReadOnly(path)
	if err == nil {
		t.Fatal("expected validation error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "queue.max_concurrent must be >= 1") {
		t.Errorf("lost original error: %q", msg)
	}
	if !strings.Contains(msg, "(line 2; accepted: integer >= 1)") {
		t.Errorf("missing annotation: %q", msg)
	}
}
