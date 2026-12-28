package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPresence(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	missing := filepath.Join(t.TempDir(), "missing", "config.toml")
	have, err := Presence(missing)
	if err != nil || len(have) != 0 {
		t.Fatalf("missing file: presence %v, err %v", have, err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("Presence created the file: %v", err)
	}

	path := setTestFile(t, `[server]
addr = "127.0.0.1:8800"

[notifications.quiet_hours]
enabled = false

[[notifications.webhooks]]
name = "ops"
url = "https://hooks.example.test/x"

[[agents.custom]]
kind = "aider"
binary = "aider"

[agents.custom.transcript]
format = "jsonl"
`)
	have, err = Presence(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"server", "server.addr",
		"notifications", "notifications.quiet_hours", "notifications.quiet_hours.enabled",
		"notifications.webhooks", "notifications.webhooks[0]",
		"notifications.webhooks[0].name", "notifications.webhooks[0].url",
		"agents", "agents.custom", "agents.custom[0]",
		"agents.custom[0].kind", "agents.custom[0].binary",
		"agents.custom[0].transcript", "agents.custom[0].transcript.format",
	} {
		if !have[key] {
			t.Errorf("presence lacks %s: %v", key, have)
		}
	}
	for _, key := range []string{
		"server.auth", "notifications.webhooks[0].format", "agents.custom[0].label",
		"notifications.webhooks[1]",
	} {
		if have[key] {
			t.Errorf("presence has unset %s", key)
		}
	}

	bad := setTestFile(t, "[server\n")
	if _, err := Presence(bad); err == nil {
		t.Fatal("invalid TOML was accepted")
	}
}

func showDataFor(t *testing.T, path string, effective bool, ov Overrides) ShowData {
	t.Helper()
	file, err := LoadReadOnly(path)
	if err != nil {
		t.Fatalf("LoadReadOnly: %v", err)
	}
	presence, err := Presence(path)
	if err != nil {
		t.Fatalf("Presence: %v", err)
	}
	data := ShowData{Path: path, Effective: effective, File: file, Active: file, Presence: presence}
	if effective {
		active, err := ov.Apply(file)
		if err != nil {
			t.Fatalf("Overrides.Apply: %v", err)
		}
		data.Active, data.Overrides = active, ov
	}
	return data
}

func TestConfigShowSourcesRedactionAndCustomAgents(t *testing.T) {
	path := setTestFile(t, `[server]
addr = "127.0.0.1:9000"
token = "plain-secret-token"

[queue]
max_concurrent = 8

[notifications]
webhook_url = "https://hooks.example.test/services/T/B/legacysecret"

[[notifications.webhooks]]
name = "ops"
url = "https://hooks.slack.com/services/T0/B0/opssecret"
format = "generic"

[[agents.custom]]
kind = "aider"
binary = "aider"

[agents.custom.transcript]
format = "jsonl"
path_template = "{{home}}/log.jsonl"
`)
	data := showDataFor(t, path, false, Overrides{})
	text := RenderShow(data)
	for _, want := range []string{
		`# source: file` + "\n" + `addr = "127.0.0.1:9000"`,
		`# source: default` + "\n" + `auth = ""`,
		`# source: file` + "\n" + `max_concurrent = 8`,
		`# source: default` + "\n" + `max_per_repo = 2`,
		`token = "<redacted>"`,
		`webhook_url = "https://hooks.example.test/…"`,
		`url = "https://hooks.slack.com/…"`,
		`[[agents.custom]]`,
		`kind = "aider"`,
		`binary = "aider"`,
		`[agents.custom.transcript]`,
		`format = "jsonl"`,
		`# client_secret:`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("config show lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "[agents.custom.status]") {
		t.Errorf("inactive nested table was printed:\n%s", text)
	}
	for _, leak := range []string{"plain-secret-token", "legacysecret", "opssecret"} {
		if strings.Contains(text, leak) {
			t.Errorf("config show leaked %q:\n%s", leak, text)
		}
	}
	if strings.Contains(text, "client_secret =") {
		t.Errorf("client_secret was printed as a key:\n%s", text)
	}

	// The token hash is redacted too.
	hashPath := setTestFile(t, `[server]
token_sha256 = "`+strings.Repeat("ab", 32)+`"
`)
	hashed := showDataFor(t, hashPath, false, Overrides{})
	hashText := RenderShow(hashed)
	if !strings.Contains(hashText, `token_sha256 = "<redacted>"`) || strings.Contains(hashText, strings.Repeat("ab", 32)) {
		t.Errorf("token_sha256 not redacted:\n%s", hashText)
	}

	raw, err := RenderShowJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	var report ShowReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	if sv := report.Values["server.addr"]; sv.Source != showSourceFile || sv.Value != "127.0.0.1:9000" {
		t.Errorf("server.addr = %+v", sv)
	}
	if sv := report.Values["server.auth"]; sv.Source != showSourceDefault || sv.Value != "" {
		t.Errorf("server.auth = %+v", sv)
	}
	if sv := report.Values["server.token"]; sv.Value != "<redacted>" {
		t.Errorf("server.token = %+v", sv)
	}
	if sv := report.Values["notifications.webhook_url"]; sv.Value != "https://hooks.example.test/…" {
		t.Errorf("notifications.webhook_url = %+v", sv)
	}
	wh, ok := report.Values["notifications.webhooks.ops"]
	if !ok || wh.Source != showSourceFile {
		t.Fatalf("notifications.webhooks.ops = %+v (present %v)", wh, ok)
	}
	if m, ok := wh.Value.(map[string]any); !ok || m["url"] != "https://hooks.slack.com/…" {
		t.Errorf("ops value = %+v", wh.Value)
	}
	custom, ok := report.Values["agents.custom"]
	if !ok || custom.Source != showSourceFile {
		t.Fatalf("agents.custom = %+v (present %v)", custom, ok)
	}
	list, ok := custom.Value.([]any)
	if !ok || len(list) != 1 || list[0].(map[string]any)["kind"] != "aider" {
		t.Errorf("agents.custom value = %+v", custom.Value)
	}
	if _, ok := report.Values["auth.oidc.client_secret"]; ok {
		t.Error("auth.oidc.client_secret is in the JSON report")
	}
	for _, leak := range []string{"plain-secret-token", "legacysecret", "opssecret"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("config show JSON leaked %q:\n%s", leak, raw)
		}
	}
}

func TestConfigShowEffectiveProvenance(t *testing.T) {
	path := setTestFile(t, `[runtime]
backend = "herdr"

[queue]
max_concurrent = 8

[storage]
retention_days = 1

[notifications.quiet_hours]
enabled = false
start = "21:00"
end = "06:00"

[auth.oidc]
issuer = "https://issuer.example.test"
client_id = "client"
`)
	maxConcurrent, retention, require := 3, 5, RequireStrong
	backend := BackendDirect
	quiet := QuietHours{Enabled: true, Start: "22:00", End: "07:00", AllDay: []string{"sat"}}
	allowed := []string{"claude"}
	oidc := OIDCConfig{Issuer: "https://issuer.example.test", ClientID: "client2", Label: "SSO",
		Scopes: []string{"openid", "email"}, GroupsClaim: "groups", Accounts: OIDCAccountsLink, DefaultRole: "viewer"}
	ov := Overrides{
		MaxConcurrent: &maxConcurrent, RetentionDays: &retention, RuntimeBackend: &backend,
		QuietHours: &quiet, AgentsAllowed: &allowed, AuthRequire: &require, AuthOIDC: &oidc,
	}
	data := showDataFor(t, path, true, ov)
	data.Skipped = []string{"queue.max_per_repo: max_per_repo must be >= 1\nand another line"}
	text := RenderShow(data)

	for _, want := range []string{
		`# source: settings override (config.toml: "herdr")` + "\n" + `backend = "direct"`,
		`# source: settings override (config.toml: 8)` + "\n" + `max_concurrent = 3`,
		`# source: default` + "\n" + `max_per_repo = 2`,
		`# source: settings override (config.toml: 1)` + "\n" + `retention_days = 5`,
		`# source: default` + "\n" + `trim_tool_output_days = 0`,
		`# source: settings override (config.toml: false)` + "\n" + `enabled = true`,
		`# source: settings override (config.toml: "21:00")` + "\n" + `start = "22:00"`,
		`# source: settings override (not in config.toml)` + "\n" + `all_day = ["sat"]`,
		`# source: settings override (not in config.toml)` + "\n" + `allowed = ["claude"]`,
		`# source: settings override (not in config.toml)` + "\n" + `require = "strong"`,
		`# source: settings override (config.toml: "client")` + "\n" + `client_id = "client2"`,
		`# source: settings override (not in config.toml)` + "\n" + `label = "SSO"`,
		`# warning: skipped settings override: queue.max_per_repo: max_per_repo must be >= 1`,
		`# warning: skipped settings override: and another line`,
		`# source: default` + "\n" + `addr = "127.0.0.1:8789"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("effective config show lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(text, "# effective configuration (config.toml with Settings overrides)") {
		t.Errorf("effective header missing:\n%s", text)
	}

	rep := BuildShowReport(data)
	cases := []struct {
		key       string
		value     any
		source    string
		fileValue any
		hasFile   bool
	}{
		{"queue.max_concurrent", 3, showSourceOverride, 8, true},
		{"storage.retention_days", 5, showSourceOverride, 1, true},
		{"runtime.backend", "direct", showSourceOverride, "herdr", true},
		{"agents.allowed", []string{"claude"}, showSourceOverride, nil, false},
		{"queue.max_per_repo", 2, showSourceDefault, nil, false},
		{"server.auth", "", showSourceDefault, nil, false},
		{"server.addr", "127.0.0.1:8789", showSourceDefault, nil, false},
	}
	for _, tc := range cases {
		sv, ok := rep.Values[tc.key]
		if !ok {
			t.Errorf("JSON value lacks %s", tc.key)
			continue
		}
		if sv.Source != tc.source {
			t.Errorf("%s source = %q, want %q", tc.key, sv.Source, tc.source)
		}
		if !equalShowValue(sv.Value, tc.value) {
			t.Errorf("%s value = %#v, want %#v", tc.key, sv.Value, tc.value)
		}
		if tc.hasFile != (sv.FileValue != nil) || (tc.hasFile && !equalShowValue(sv.FileValue, tc.fileValue)) {
			t.Errorf("%s file_value = %#v (want %#v, has %v)", tc.key, sv.FileValue, tc.fileValue, tc.hasFile)
		}
	}
	if sv := rep.Values["notifications.quiet_hours.enabled"]; sv.Source != showSourceOverride || sv.Value != true {
		t.Errorf("quiet_hours.enabled = %+v", sv)
	}
	if len(rep.SkippedOverrides) != 1 || rep.SkippedOverrides[0] != data.Skipped[0] {
		t.Errorf("skipped = %+v", rep.SkippedOverrides)
	}
}

func equalShowValue(a, b any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

func TestConfigShowWebhookOverrides(t *testing.T) {
	path := setTestFile(t, `[notifications]
webhook_url = "https://oldhooks.example.test/services/T/B/legacyold"

[[notifications.webhooks]]
name = "ops"
url = "https://ops.example.test/hook/opsold"
format = "generic"

[[notifications.webhooks]]
name = "old"
url = "https://old.example.test/hook/oldold"
`)
	ov := Overrides{Webhooks: map[string]WebhookOverride{
		LegacyWebhookName: {
			URL: "https://newhooks.example.test/services/T/B/legacynew", Format: WebhookFormatSlack,
			Events: []string{"failed"}, Projects: []string{"prj_1"}, Digest: "30m", IgnoreQuietHours: true,
		},
		"ops":   {Removed: true},
		"added": {URL: "https://added.example.test/hook/addedsecret", Format: WebhookFormatGeneric, Events: []string{"review"}},
	}}
	data := showDataFor(t, path, true, ov)
	text := RenderShow(data)
	for _, want := range []string{
		`# source: settings override (config.toml: "https://oldhooks.example.test/…")` + "\n" + `webhook_url = "https://newhooks.example.test/…"`,
		`# settings override for destination "default": projects = ["prj_1"], digest = "30m", ignore_quiet_hours = true`,
		`# removed by settings override: notifications.webhooks.ops`,
		`# config.toml: name = "ops", url = "https://ops.example.test/…"`,
		`# source: settings override (not in config.toml)` + "\n" + `name = "added"`,
		`url = "https://added.example.test/…"`,
		`# source: file` + "\n" + `name = "old"`,
		`url = "https://old.example.test/…"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("webhook config show lacks %q:\n%s", want, text)
		}
	}
	for _, leak := range []string{"legacyold", "legacynew", "opsold", "addedsecret", "oldold"} {
		if strings.Contains(text, leak) {
			t.Errorf("config show leaked %q:\n%s", leak, text)
		}
	}

	raw, err := RenderShowJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"legacyold", "legacynew", "opsold", "addedsecret", "oldold"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("config show JSON leaked %q:\n%s", leak, raw)
		}
	}
	rep := BuildShowReport(data)
	legacy := rep.Values["notifications.webhooks.default"]
	if legacy.Source != showSourceOverride || legacy.Value == nil || legacy.FileValue == nil {
		t.Fatalf("legacy override = %+v", legacy)
	}
	legacyVal := legacy.Value.(map[string]any)
	if legacyVal["url"] != "https://newhooks.example.test/…" || legacyVal["digest"] != "30m" || legacyVal["ignore_quiet_hours"] != true {
		t.Errorf("legacy active value = %+v", legacyVal)
	}
	if fv := legacy.FileValue.(map[string]any); fv["url"] != "https://oldhooks.example.test/…" {
		t.Errorf("legacy file value = %+v", fv)
	}

	ops := rep.Values["notifications.webhooks.ops"]
	if !ops.Removed || ops.Value != nil || ops.Source != showSourceOverride || ops.FileValue == nil {
		t.Errorf("removed ops = %+v", ops)
	}
	if fv := ops.FileValue.(map[string]any); fv["url"] != "https://ops.example.test/…" {
		t.Errorf("removed ops file value = %+v", fv)
	}
	added := rep.Values["notifications.webhooks.added"]
	if added.Removed || added.Source != showSourceOverride || added.FileValue != nil || added.Value == nil {
		t.Errorf("added destination = %+v", added)
	}
	if av := added.Value.(map[string]any); av["url"] != "https://added.example.test/…" {
		t.Errorf("added value = %+v", av)
	}
	old := rep.Values["notifications.webhooks.old"]
	if old.Source != showSourceFile || old.Value == nil {
		t.Errorf("old destination = %+v", old)
	}

	// A tombstone on the legacy destination removes it too.
	removed := showDataFor(t, path, true, Overrides{Webhooks: map[string]WebhookOverride{
		LegacyWebhookName: {Removed: true},
	}})
	removedText := RenderShow(removed)
	for _, want := range []string{
		`# source: settings override (config.toml: "https://oldhooks.example.test/…")` + "\n" + `webhook_url = ""`,
		`# removed by settings override: notifications.webhooks.default (from notifications.webhook_url)`,
		`# config.toml: url = "https://oldhooks.example.test/…"`,
	} {
		if !strings.Contains(removedText, want) {
			t.Errorf("removed legacy text lacks %q:\n%s", want, removedText)
		}
	}
	removedReport := BuildShowReport(removed)
	entry := removedReport.Values["notifications.webhooks.default"]
	if !entry.Removed || entry.Value != nil || entry.Source != showSourceOverride || entry.FileValue == nil {
		t.Errorf("removed legacy JSON = %+v", entry)
	}
}
