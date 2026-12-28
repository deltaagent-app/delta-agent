package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func configCLIFile(t *testing.T, body string) string {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	if body != "" {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestConfigCheckCommand(t *testing.T) {
	path := configCLIFile(t, `[server]
addr = "127.0.0.1:8789"
adrr = "127.0.0.1:9000"
`)
	var out, errOut bytes.Buffer
	code := runConfigCheck([]string{"--config", path}, &out, &errOut)
	if code != 1 {
		t.Fatalf("code = %d, want 1; stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	wantLine := fmt.Sprintf(`%s:3: error: unknown key "server.adrr"; did you mean "server.addr"? (accepted: server.addr`, path)
	if !strings.Contains(out.String(), wantLine) {
		t.Errorf("text output lacks %q:\n%s", wantLine, out.String())
	}
	if !strings.Contains(out.String(), "1 error(s), 0 warning(s)") {
		t.Errorf("summary missing:\n%s", out.String())
	}
	if errOut.Len() != 0 {
		t.Errorf("stderr = %q", errOut.String())
	}

	out.Reset()
	errOut.Reset()
	code = runConfigCheck([]string{"--config", path, "--json"}, &out, &errOut)
	if code != 1 {
		t.Fatalf("JSON code = %d; stderr %q", code, errOut.String())
	}
	var res config.CheckResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("JSON: %v\n%s", err, out.String())
	}
	if res.OK || len(res.Issues) != 1 || res.Issues[0].Key != "server.adrr" || res.Issues[0].Line != 3 ||
		!strings.Contains(res.Issues[0].Accepted, "server.addr") {
		t.Errorf("JSON result = %+v", res)
	}

	// A clean file exits 0.
	clean := configCLIFile(t, "[server]\naddr = \"127.0.0.1:8789\"\n")
	out.Reset()
	errOut.Reset()
	code = runConfigCheck([]string{"--config", clean}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), clean+": no problems found") {
		t.Fatalf("clean config: code %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	out.Reset()
	code = runConfigCheck([]string{"--config", clean, "--json"}, &out, &errOut)
	if code != 0 || strings.Contains(out.String(), `"issues": null`) {
		t.Fatalf("clean JSON: code %d, stdout %q", code, out.String())
	}

	// A missing file is clean and is not created.
	missing := filepath.Join(t.TempDir(), "missing", "config.toml")
	out.Reset()
	code = runConfigCheck([]string{"--config", missing}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), missing+": no problems found") {
		t.Fatalf("missing config: code %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("config check created the file: %v", err)
	}

	// Deprecations are warnings and exit 0; the URL is not echoed.
	deprecated := configCLIFile(t, "[notifications]\nwebhook_url = \"https://hooks.example.test/services/T/B/secret\"\n")
	out.Reset()
	errOut.Reset()
	code = runConfigCheck([]string{"--config", deprecated}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), ":2: warning: notifications.webhook_url is deprecated") ||
		!strings.Contains(out.String(), "0 error(s), 1 warning(s)") {
		t.Fatalf("deprecated config: code %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	if strings.Contains(out.String(), "secret") || strings.Contains(out.String(), "hooks.example.test") {
		t.Errorf("deprecated warning echoed the URL:\n%s", out.String())
	}

	// Invalid values carry their line and accepted values.
	invalid := configCLIFile(t, "[queue]\nmax_concurrent = -1\n")
	out.Reset()
	errOut.Reset()
	code = runConfigCheck([]string{"--config", invalid}, &out, &errOut)
	if code != 1 || !strings.Contains(out.String(), invalid+":2: error: queue.max_concurrent must be >= 1") ||
		!strings.Contains(out.String(), "(accepted: integer >= 1)") {
		t.Fatalf("invalid config: code %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}

	// Flag and argument errors exit 2.
	out.Reset()
	errOut.Reset()
	if code := runConfigCheck([]string{"--bogus"}, &out, &errOut); code != 2 {
		t.Fatalf("bad flag code = %d", code)
	}
	out.Reset()
	errOut.Reset()
	if code := runConfigCheck([]string{"extra"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "unexpected argument") {
		t.Fatalf("extra argument: code %d, stderr %q", code, errOut.String())
	}
}

func TestConfigIssueText(t *testing.T) {
	got := configIssueText("/c.toml", config.Issue{Severity: config.SeverityWarning, Key: "x", Message: "deprecated"})
	if got != "/c.toml: warning: deprecated" {
		t.Errorf("line-less issue = %q", got)
	}
	got = configIssueText("/c.toml", config.Issue{Severity: config.SeverityError, Line: 7, Message: "bad", Accepted: "a, b"})
	if got != "/c.toml:7: error: bad (accepted: a, b)" {
		t.Errorf("line issue = %q", got)
	}
}

func TestConfigShowCommand(t *testing.T) {
	dataDir := t.TempDir()
	path := configCLIFile(t, fmt.Sprintf(`[server]
token = "plain-token-secret"

[storage]
data_dir = %q

[queue]
max_concurrent = 8

[[notifications.webhooks]]
name = "ops"
url = "https://ops.example.test/hook/opsecret"
format = "generic"
`, dataDir))
	cfg, err := config.LoadReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code := runConfigShow([]string{"--config", path}, &out, &errOut)
	if code != 0 {
		t.Fatalf("config show code %d, stderr %q", code, errOut.String())
	}
	text := out.String()
	for _, want := range []string{
		"# config.toml with defaults",
		"# config: " + path,
		"# source: file\nmax_concurrent = 8",
		`token = "<redacted>"`,
		`url = "https://ops.example.test/…"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("config show lacks %q:\n%s", want, text)
		}
	}
	for _, leak := range []string{"plain-token-secret", "opsecret"} {
		if strings.Contains(text, leak) {
			t.Errorf("config show leaked %q:\n%s", leak, text)
		}
	}
	if strings.Contains(text, "# source: settings override") {
		t.Errorf("non-effective show claimed a settings override:\n%s", text)
	}

	// JSON without --effective carries the same values and sources.
	out.Reset()
	code = runConfigShow([]string{"--config", path, "--json"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("config show --json code %d, stderr %q", code, errOut.String())
	}
	var report config.ShowReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Effective || report.Values["queue.max_concurrent"].Source != "file" ||
		report.Values["queue.max_concurrent"].Value != float64(8) {
		t.Errorf("non-effective JSON: effective %v, queue %+v", report.Effective, report.Values["queue.max_concurrent"])
	}
	if report.Values["server.token"].Value != "<redacted>" {
		t.Errorf("JSON token = %+v", report.Values["server.token"])
	}

	// Store Settings overrides for --effective, plus one that no longer applies.
	ctx := context.Background()
	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	err = st.ApplySettingsChange(ctx, store.SettingsChange{Set: []model.SettingOverride{
		{Key: config.KeyQueueMaxConcurrent, Value: []byte(`3`)},
		{Key: config.KeyQueueMaxPerRepo, Value: []byte(`0`)},
		{Key: config.KeyRetentionDays, Value: []byte(`5`)},
		{Key: config.KeyQuietHours, Value: []byte(`{"enabled":true,"start":"22:00","end":"07:00","all_day":["sat"],"timezone":""}`)},
		{Key: config.WebhookSettingKey("ops"), Value: []byte(`{"removed":true}`)},
		{Key: config.WebhookSettingKey("added"), Value: []byte(`{"url":"https://added.example.test/hook/secretadded","format":"generic","events":["review"]}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errOut.Reset()
	code = runConfigShow([]string{"--config", path, "--effective"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("config show --effective code %d, stderr %q", code, errOut.String())
	}
	text = out.String()
	for _, want := range []string{
		"# effective configuration (config.toml with Settings overrides)",
		"# source: settings override (config.toml: 8)\nmax_concurrent = 3",
		"# source: settings override (not in config.toml)\nretention_days = 5",
		"# warning: skipped settings override: queue.max_per_repo",
		"# removed by settings override: notifications.webhooks.ops",
		`# source: settings override (not in config.toml)` + "\n" + `name = "added"`,
		`url = "https://added.example.test/…"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("effective config show lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(text, "max_per_repo must be >= 1") {
		t.Errorf("skipped override lacks its reason:\n%s", text)
	}
	for _, leak := range []string{"plain-token-secret", "opsecret", "secretadded"} {
		if strings.Contains(text, leak) {
			t.Errorf("effective config show leaked %q:\n%s", leak, text)
		}
	}

	out.Reset()
	errOut.Reset()
	code = runConfigShow([]string{"--config", path, "--effective", "--json"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("effective JSON code %d, stderr %q", code, errOut.String())
	}
	report = config.ShowReport{}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if !report.Effective {
		t.Error("JSON effective = false")
	}
	q := report.Values["queue.max_concurrent"]
	if q.Source != "settings override" || q.Value != float64(3) || q.FileValue != float64(8) {
		t.Errorf("queue.max_concurrent = %+v", q)
	}
	r := report.Values["storage.retention_days"]
	if r.Source != "settings override" || r.Value != float64(5) || r.FileValue != nil {
		t.Errorf("storage.retention_days = %+v", r)
	}
	if len(report.SkippedOverrides) != 1 || !strings.Contains(report.SkippedOverrides[0], "queue.max_per_repo") ||
		!strings.Contains(report.SkippedOverrides[0], "must be >= 1") {
		t.Errorf("skipped overrides = %+v", report.SkippedOverrides)
	}
	if ops := report.Values["notifications.webhooks.ops"]; !ops.Removed || ops.Source != "settings override" || ops.FileValue == nil {
		t.Errorf("ops webhook = %+v", ops)
	}
	if added := report.Values["notifications.webhooks.added"]; added.Source != "settings override" || added.FileValue != nil || added.Value == nil {
		t.Errorf("added webhook = %+v", added)
	}
	for _, leak := range []string{"plain-token-secret", "opsecret", "secretadded"} {
		if strings.Contains(out.String(), leak) {
			t.Errorf("effective JSON leaked %q:\n%s", leak, out.String())
		}
	}

	// With no database there are no overrides and --effective succeeds.
	emptyDir := t.TempDir()
	noDBPath := configCLIFile(t, fmt.Sprintf("[storage]\ndata_dir = %q\n", emptyDir))
	out.Reset()
	errOut.Reset()
	code = runConfigShow([]string{"--config", noDBPath, "--effective", "--json"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("effective without database: code %d, stderr %q", code, errOut.String())
	}
	report = config.ShowReport{}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if !report.Effective || len(report.SkippedOverrides) != 0 || report.Values["queue.max_per_repo"].Source != "default" {
		t.Errorf("without database: %+v", report)
	}

	// A missing config shows defaults without creating the file.
	missing := filepath.Join(t.TempDir(), "missing", "config.toml")
	out.Reset()
	errOut.Reset()
	code = runConfigShow([]string{"--config", missing}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "# config.toml with defaults") {
		t.Fatalf("missing config show: code %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("config show created the file: %v", err)
	}

	// Flag and argument errors exit 2.
	out.Reset()
	errOut.Reset()
	if code := runConfigShow([]string{"--bogus"}, &out, &errOut); code != 2 {
		t.Fatalf("bad flag code = %d", code)
	}
	out.Reset()
	errOut.Reset()
	if code := runConfigShow([]string{"extra"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "unexpected argument") {
		t.Fatalf("extra argument: code %d, stderr %q", code, errOut.String())
	}
}

func TestConfigKeysCheck(t *testing.T) {
	clean := configKeysCheck(checkEnv{cfg: config.Defaults(), configPath: "/c.toml", configIssuesChecked: true})
	if clean.ID != "server.config_keys" || clean.Group != health.GroupServer || clean.Status != health.OK ||
		clean.Title != "Configuration keys" || clean.Summary != "no unknown or deprecated keys in config.toml" {
		t.Errorf("clean check = %+v", clean)
	}

	warn := configKeysCheck(checkEnv{
		cfg: config.Defaults(), configPath: "/c.toml", configIssuesChecked: true,
		configIssues: []config.Issue{{
			Severity: config.SeverityWarning, Key: "notifications.webhook_url", Line: 2,
			Message: "notifications.webhook_url is deprecated: use [[notifications.webhooks]]",
		}},
	})
	if warn.Status != health.Warn || warn.Summary != "no errors, 1 warning in config.toml" ||
		warn.Detail != "/c.toml:2: warning: notifications.webhook_url is deprecated: use [[notifications.webhooks]]" ||
		warn.Explain == "" || warn.Fix == nil || warn.Fix.Command != "delta-agent config check --config /c.toml" {
		t.Errorf("warning check = %+v", warn)
	}

	fail := configKeysCheck(checkEnv{
		cfg: config.Defaults(), configPath: "/c.toml", configIssuesChecked: true,
		configIssues: []config.Issue{
			{Severity: config.SeverityWarning, Key: "notifications.webhook_url", Line: 2, Message: "deprecated"},
			{Severity: config.SeverityError, Key: "server.adrr", Line: 3,
				Message: `unknown key "server.adrr"; did you mean "server.addr"?`, Accepted: "server.addr"},
		},
	})
	if fail.Status != health.Fail || fail.Summary != "1 error, 1 warning in config.toml" {
		t.Errorf("fail summary = %+v", fail)
	}
	wantDetail := "/c.toml:2: warning: deprecated\n" +
		`/c.toml:3: error: unknown key "server.adrr"; did you mean "server.addr"? (accepted: server.addr)`
	if fail.Detail != wantDetail {
		t.Errorf("fail detail = %q, want %q", fail.Detail, wantDetail)
	}

	// The findings come from the same config.Check as config check.
	path := configCLIFile(t, "[server]\naddr = \"127.0.0.1:8789\"\nadrr = \"127.0.0.1:9000\"\n")
	issues, checked := configIssuesFor(path)
	if !checked {
		t.Fatal("configIssuesFor did not inspect the file")
	}
	actual := configKeysCheck(checkEnv{cfg: config.Defaults(), configPath: path, configIssues: issues, configIssuesChecked: checked})
	if actual.Status != health.Fail || !strings.Contains(actual.Detail,
		fmt.Sprintf(`%s:3: error: unknown key "server.adrr"; did you mean "server.addr"? (accepted: server.addr`, path)) {
		t.Errorf("actual typo check = %+v", actual)
	}

	// A deprecated key is a warning with its line, and the URL stays hidden.
	deprecated := configCLIFile(t, "[notifications]\nwebhook_url = \"https://hooks.example.test/services/T/B/secret\"\n")
	issues, checked = configIssuesFor(deprecated)
	actual = configKeysCheck(checkEnv{cfg: config.Defaults(), configPath: deprecated, configIssues: issues, configIssuesChecked: checked})
	if !checked || actual.Status != health.Warn || !strings.Contains(actual.Detail, deprecated+":2: warning: notifications.webhook_url is deprecated") ||
		strings.Contains(actual.Detail, "secret") || strings.Contains(actual.Detail, "hooks.example.test") {
		t.Errorf("deprecated check = %+v", actual)
	}

	// Invalid values are errors with line and accepted values.
	invalid := configCLIFile(t, "[queue]\nmax_concurrent = -1\n")
	issues, checked = configIssuesFor(invalid)
	actual = configKeysCheck(checkEnv{cfg: config.Defaults(), configPath: invalid, configIssues: issues, configIssuesChecked: checked})
	if !checked || actual.Status != health.Fail ||
		!strings.Contains(actual.Detail, invalid+":2: error: queue.max_concurrent must be >= 1 (accepted: integer >= 1)") {
		t.Errorf("invalid value check = %+v", actual)
	}
}

func TestCheckServerIncludesConfigKeysOnlyWhenChecked(t *testing.T) {
	stubLoginService(t, loginService{})
	cfg := config.Defaults()
	cfg.Server.Addr = "127.0.0.1:0"
	find := func(checked bool) bool {
		var col health.Collector
		env := checkEnv{cfg: cfg, configPath: "/c.toml", configIssuesChecked: checked,
			configIssues: []config.Issue{{Severity: config.SeverityError, Key: "server.adrr", Line: 2, Message: "unknown key"}}}
		checkServer(context.Background(), env, &col)
		rep := col.Report(time.Now(), health.Options{})
		for _, c := range rep.Checks {
			if c.ID == "server.config_keys" {
				return true
			}
		}
		return false
	}
	if !find(true) {
		t.Error("checked env did not report server.config_keys")
	}
	if find(false) {
		t.Error("unchecked env reported server.config_keys")
	}
}
