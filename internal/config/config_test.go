package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestLoadMissingCreatesDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "config.toml")

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Addr != "127.0.0.1:8789" {
		t.Errorf("addr = %q", cfg.Server.Addr)
	}
	if cfg.Herdr.Session != "delta-agent" || cfg.Herdr.Protocol != 22 || !cfg.Herdr.AutoStart {
		t.Errorf("herdr defaults = %+v", cfg.Herdr)
	}
	// No agent platform is configured until one is added explicitly.
	if cfg.Agents.Default != "claude" || cfg.Agents.Allowed == nil || len(cfg.Agents.Allowed) != 0 {
		t.Errorf("agent defaults = %+v", cfg.Agents)
	}
	if !cfg.Agents.LearningsEnabled() {
		t.Error("learning capture should default to enabled")
	}
	if cfg.Server.DB == "" {
		t.Error("db path should be populated")
	}
	if cfg.Queue.MaxConcurrent != 4 || cfg.Queue.MaxPerRepo != 2 {
		t.Errorf("queue defaults = %+v", cfg.Queue)
	}
	if !cfg.TaskScope.TaskScopeEnabled() {
		t.Error("task scope should default to enabled")
	}
	if cfg.TaskScope.MemoryHigh != "4G" || cfg.TaskScope.MemoryMax != "6G" ||
		cfg.TaskScope.MemorySwapMax != "1G" || cfg.TaskScope.OOMScoreAdjust != 500 ||
		cfg.TaskScope.Slice != "deltaagent-tasks.slice" {
		t.Errorf("task scope defaults = %+v", cfg.TaskScope)
	}
	if !cfg.UI.Notifications {
		t.Error("notifications should default to true")
	}
	if !cfg.Git.Worktrees {
		t.Error("worktrees should default to true")
	}
	if cfg.Git.WorktreeRoot == "" || !filepath.IsAbs(cfg.Git.WorktreeRoot) {
		t.Errorf("worktree root = %q, want an absolute default", cfg.Git.WorktreeRoot)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("config file was not created: %v", err)
	}
}

func TestLoadReadOnlyDoesNotCreateMissingConfig(t *testing.T) {
	installationHome(t)
	dir := filepath.Join(t.TempDir(), "missing-dir")
	path := filepath.Join(dir, "config.toml")
	cfg, err := LoadReadOnly(path)
	if err != nil {
		t.Fatalf("LoadReadOnly: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("LoadReadOnly created %s (stat err %v)", path, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("LoadReadOnly created %s (stat err %v)", dir, err)
	}
	if cfg.Server.Addr != "127.0.0.1:8789" || cfg.Herdr.Session != "delta-agent" ||
		cfg.Herdr.Protocol != 22 || cfg.Agents.Default != "claude" ||
		cfg.Agents.Allowed == nil || len(cfg.Agents.Allowed) != 0 ||
		cfg.Runtime.Backend != FreshBackend() || cfg.Server.Auth != AuthOn ||
		!cfg.TaskScope.TaskScopeEnabled() || cfg.Git.WorktreeRoot == "" ||
		cfg.Storage.DataDir == "" || cfg.Server.DB == "" ||
		cfg.Pricing.CachePath == "" || cfg.Runtime.HostSocket == "" {
		t.Fatalf("LoadReadOnly defaults = %+v", cfg)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(cfg, loaded) {
		t.Fatalf("LoadReadOnly and Load defaults differ:\nread-only: %+v\nload:      %+v", cfg, loaded)
	}
}

func TestLearningsCanBeDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	body := `
[agents]
learnings = false
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agents.LearningsEnabled() {
		t.Error("learnings = false was not honoured")
	}
}

func TestLearningsDefaultFileRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Agents.LearningsEnabled() {
		t.Error("learnings should stay enabled after writing and reading the default file")
	}
}

func TestSubtasksDefaultOnAndCanBeDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Agents.SubtasksEnabled() {
		t.Error("subtasks should default to enabled and survive the default file")
	}
	off := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(off, []byte("[agents]\nsubtasks = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(off)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agents.SubtasksEnabled() {
		t.Error("subtasks = false was not honoured")
	}
}

func TestLoadPartialFillsDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	body := `
[server]
addr = "127.0.0.1:9000"

[herdr]
session = "custom"

[queue]
max_concurrent = 1
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Addr != "127.0.0.1:9000" {
		t.Errorf("addr = %q", cfg.Server.Addr)
	}
	if cfg.Herdr.Session != "custom" {
		t.Errorf("session = %q", cfg.Herdr.Session)
	}
	if cfg.Herdr.Binary != "herdr" || cfg.Herdr.Protocol != 22 {
		t.Errorf("unfilled herdr defaults = %+v", cfg.Herdr)
	}
	if cfg.UI.ConcurrencyWarning != 2 || !cfg.UI.Notifications {
		t.Errorf("ui defaults = %+v", cfg.UI)
	}
	if cfg.Queue.MaxConcurrent != 1 || cfg.Queue.MaxPerRepo != 2 {
		t.Errorf("queue = %+v, want 1/2", cfg.Queue)
	}
}

func TestQueueLimitsValidation(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"negative concurrent", "[queue]\nmax_concurrent = -1\n"},
		{"negative per repo", "[queue]\nmax_per_repo = -3\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
}

func TestWorktreeConfigExpandsHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	body := "[git]\nworktrees = true\nworktree_root = \"~/wt\"\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Git.Worktrees {
		t.Error("worktrees = false, want true")
	}
	if got, want := cfg.Git.WorktreeRoot, filepath.Join(home, "wt"); got != want {
		t.Errorf("worktree root = %q, want %q", got, want)
	}
}

func TestDefaultWriterIncludesPhase3Sections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[queue]", "max_concurrent = 4", "max_per_repo = 2",
		"[git]", "worktrees = true", "notifications = true"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("default config is missing %q:\n%s", want, raw)
		}
	}
}

func TestDefaultWriterIncludesPhase4Sections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[server]", "token = \"\"", "allowed_origins = []", "allowed_hosts = []",
		"[logs]", "format = \"text\"",
		"[storage]", "retention_days = 0", "backup_dir = \"\"",
		"[notifications]", "webhook_url = \"\"",
		"webhook_events = [\"needs_input\", \"review\", \"done\", \"failed\", \"schedule_blocked\", \"pause\", \"spend_alert\", \"bake_off_ready\", \"agent_schedule\", \"agent_waiting\"]",
		"webhook_format = \"slack\"", "schedule_blocked_after = 2",
		"# [[notifications.webhooks]]", "# name = \"ops\"", "# events = [\"needs_input\", \"failed\"]",
		"remote = \"\"",
		"# [[agents.custom]]",
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("default config is missing %q:\n%s", want, raw)
		}
	}
}

func TestPhase4Defaults(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Token != "" || len(cfg.Server.AllowedOrigins) != 0 || len(cfg.Server.AllowedHosts) != 0 {
		t.Errorf("auth defaults = token %q origins %v hosts %v, want disabled",
			cfg.Server.Token, cfg.Server.AllowedOrigins, cfg.Server.AllowedHosts)
	}
	if cfg.Logs.Format != "text" {
		t.Errorf("logs format = %q, want text", cfg.Logs.Format)
	}
	if cfg.Storage.RetentionDays != 0 {
		t.Errorf("retention_days = %d, want 0", cfg.Storage.RetentionDays)
	}
	if cfg.Storage.BackupDir == "" || !filepath.IsAbs(cfg.Storage.BackupDir) {
		t.Errorf("backup dir = %q, want an absolute default", cfg.Storage.BackupDir)
	}
	if cfg.Herdr.Remote != "" {
		t.Errorf("remote = %q, want disabled", cfg.Herdr.Remote)
	}
}

func TestLogsFormatValidation(t *testing.T) {
	for _, format := range []string{"text", "json", " JSON ", ""} {
		path := filepath.Join(t.TempDir(), "config.toml")
		body := "[logs]\nformat = \"" + format + "\"\n"
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("format %q: %v", format, err)
		}
		if cfg.Logs.Format != "text" && cfg.Logs.Format != "json" {
			t.Errorf("format %q normalized to %q", format, cfg.Logs.Format)
		}
	}

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[logs]\nformat = \"xml\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("expected an invalid log format error")
	}
}

func TestStorageRetentionValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[storage]\nretention_days = -1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("expected a negative retention error")
	}
}

func TestStorageBackupKeepSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Storage.KeepMigrationBackups() != DefaultMigrationBackups ||
		cfg.Storage.KeepManualBackups() != DefaultManualBackups {
		t.Fatalf("defaults = %d, %d", cfg.Storage.KeepMigrationBackups(), cfg.Storage.KeepManualBackups())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), fmt.Sprintf("manual_backups = %d", DefaultManualBackups)) {
		t.Errorf("default config lacks manual_backups:\n%s", raw)
	}
	zero := filepath.Join(t.TempDir(), "zero.toml")
	if err := os.WriteFile(zero, []byte("[storage]\nmanual_backups = 0\nmigration_backups = 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(zero)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Storage.KeepManualBackups() != 0 || cfg.Storage.KeepMigrationBackups() != 0 {
		t.Fatalf("explicit zeros = %d, %d", cfg.Storage.KeepManualBackups(), cfg.Storage.KeepMigrationBackups())
	}
	for _, key := range []string{"manual_backups", "migration_backups"} {
		bad := filepath.Join(t.TempDir(), "bad.toml")
		if err := os.WriteFile(bad, []byte("[storage]\n"+key+" = -1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(bad); err == nil {
			t.Errorf("negative %s was accepted", key)
		}
	}
}

func TestHerdrRemoteValidation(t *testing.T) {
	for _, remote := range []string{"devbox.tailnet", "user@host:22"} {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte("[herdr]\nremote = \""+remote+"\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("remote %q: %v", remote, err)
		}
		if cfg.Herdr.Remote != remote {
			t.Errorf("remote = %q, want %q", cfg.Herdr.Remote, remote)
		}
	}
	for _, remote := range []string{"--socket", "two words"} {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte("[herdr]\nremote = \""+remote+"\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Errorf("remote %q was accepted", remote)
		}
	}
}

const customAgentsConfig = `
[[agents.custom]]
kind = "aider"
label = "Aider"
binary = "aider"
args = ["--yes"]
transcripts = "terminal"
capabilities = ["structured_tools"]

[[agents.custom]]
kind = "goose"
binary = "goose-bin"
`

func TestCustomAgentConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(customAgentsConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AllowedAgent("aider") || !cfg.AllowedAgent("goose") {
		t.Fatal("custom kinds must be allowed automatically")
	}
	if cfg.AllowedAgent("gemini") {
		t.Fatal("an undefined kind must not be allowed")
	}
	aider, ok := cfg.CustomAgent("aider")
	if !ok || aider.Label != "Aider" || aider.Binary != "aider" || strings.Join(aider.Args, " ") != "--yes" {
		t.Fatalf("aider descriptor = %+v", aider)
	}
	goose, ok := cfg.CustomAgent("goose")
	if !ok || goose.Label != "goose" || goose.Transcripts != "terminal" {
		t.Fatalf("goose defaults = %+v", goose)
	}
	// The file lists no built-in platform, so only the custom kinds are
	// configured.
	if kinds := cfg.AgentKinds(); !reflect.DeepEqual(kinds, []string{"aider", "goose"}) {
		t.Errorf("AgentKinds = %v, want [aider goose]", kinds)
	}
}

func TestCustomAgentValidation(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"built-in kind", "[[agents.custom]]\nkind = \"claude\"\nbinary = \"claude\"\n"},
		{"bad kind", "[[agents.custom]]\nkind = \"Aider!\"\nbinary = \"aider\"\n"},
		{"empty binary", "[[agents.custom]]\nkind = \"aider\"\n"},
		{"duplicate kind", "[[agents.custom]]\nkind = \"aider\"\nbinary = \"aider\"\n\n[[agents.custom]]\nkind = \"aider\"\nbinary = \"aider2\"\n"},
		{"native transcripts unsupported", "[[agents.custom]]\nkind = \"aider\"\nbinary = \"aider\"\ntranscripts = \"native\"\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
}

func TestServerTokenWhitespaceIsDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[server]\ntoken = \"   \"\nallowed_origins = [\"\", \" https://ui.example \"]\nallowed_hosts = [\"\", \" machine.tailnet:8789 \"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Token != "" {
		t.Errorf("token = %q, want disabled", cfg.Server.Token)
	}
	if len(cfg.Server.AllowedOrigins) != 1 || cfg.Server.AllowedOrigins[0] != "https://ui.example" {
		t.Errorf("allowed origins = %v", cfg.Server.AllowedOrigins)
	}
	if len(cfg.Server.AllowedHosts) != 1 || cfg.Server.AllowedHosts[0] != "machine.tailnet:8789" {
		t.Errorf("allowed hosts = %v", cfg.Server.AllowedHosts)
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Notifications.WebhookURL != "" || cfg.Notifications.WebhookEnabled() {
		t.Errorf("webhook URL = %q, want disabled", cfg.Notifications.WebhookURL)
	}
	if got := strings.Join(cfg.Notifications.WebhookEvents, ","); got != "needs_input,review,done,failed,schedule_blocked,pause,spend_alert,bake_off_ready,agent_schedule,agent_waiting" {
		t.Errorf("webhook events = %q", got)
	}
	if cfg.Notifications.ScheduleBlockedAfter != DefaultScheduleBlockedAfter {
		t.Errorf("schedule_blocked_after = %d, want %d", cfg.Notifications.ScheduleBlockedAfter, DefaultScheduleBlockedAfter)
	}
	if cfg.Notifications.WebhookFormat != "slack" {
		t.Errorf("webhook format = %q, want slack", cfg.Notifications.WebhookFormat)
	}
	if cfg.Notifications.WantsWebhookEvent("done") {
		t.Error("a disabled webhook should not want events")
	}
}

func TestNotificationsValidation(t *testing.T) {
	valid := []struct {
		name string
		body string
	}{
		{"generic", "[notifications]\nwebhook_url = \"https://example.test/hook\"\nwebhook_format = \"generic\"\n"},
		{"slack default", "[notifications]\nwebhook_url = \"http://127.0.0.1:9999/hook\"\n"},
	}
	for _, c := range valid {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if !cfg.Notifications.WebhookEnabled() {
				t.Fatal("webhook should be enabled")
			}
			if cfg.Notifications.WebhookFormat != "generic" && cfg.Notifications.WebhookFormat != "slack" {
				t.Fatalf("format = %q", cfg.Notifications.WebhookFormat)
			}
			if !cfg.Notifications.WantsWebhookEvent("needs_input") ||
				!cfg.Notifications.WantsWebhookEvent("done") ||
				!cfg.Notifications.WantsWebhookEvent("failed") {
				t.Fatalf("default events = %v", cfg.Notifications.WebhookEvents)
			}
		})
	}

	invalid := []struct {
		name string
		body string
	}{
		{"bad scheme", "[notifications]\nwebhook_url = \"ftp://example.test/hook\"\n"},
		{"missing host", "[notifications]\nwebhook_url = \"https:///hook\"\n"},
		{"bad format", "[notifications]\nwebhook_url = \"https://example.test/hook\"\nwebhook_format = \"xml\"\n"},
		{"bad event", "[notifications]\nwebhook_url = \"https://example.test/hook\"\nwebhook_events = [\"running\"]\n"},
		{"negative schedule_blocked_after", "[notifications]\nschedule_blocked_after = -1\n"},
	}
	for _, c := range invalid {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
}

func loadConfigBody(t *testing.T, body string) (Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

// A config file written before [[notifications.webhooks]] existed loads
// unchanged and delivers through one implicit destination named "default".
func TestLegacyWebhookIsImplicitDestination(t *testing.T) {
	cfg, err := loadConfigBody(t, "[notifications]\n"+
		"webhook_url = \"https://hooks.example.test/services/T1/B2/secret\"\n"+
		"webhook_events = [\"done\", \"failed\"]\n"+
		"webhook_format = \"generic\"\n")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	n := cfg.Notifications
	if !n.WebhookEnabled() || !n.AnyWebhook() {
		t.Fatal("legacy webhook should be enabled")
	}
	dests := n.WebhookDestinations()
	if len(dests) != 1 {
		t.Fatalf("destinations = %+v", dests)
	}
	d := dests[0]
	if d.Name != LegacyWebhookName || !d.Legacy || d.Format != "generic" ||
		d.URL != "https://hooks.example.test/services/T1/B2/secret" ||
		strings.Join(d.Events, ",") != "done,failed" {
		t.Fatalf("legacy destination = %+v", d)
	}
	if d.Wants("needs_input") || !d.Wants("DONE") {
		t.Fatalf("legacy event filter wrong: %+v", d)
	}
	if got, ok := n.WebhookDestination("default"); !ok || got.URL != d.URL {
		t.Fatalf("lookup default = %+v %v", got, ok)
	}
}

func TestNamedWebhookDestinations(t *testing.T) {
	cfg, err := loadConfigBody(t, "[notifications]\n"+
		"webhook_url = \"https://hooks.example.test/legacy\"\n"+
		"[[notifications.webhooks]]\nname = \"ops\"\nurl = \" https://ops.example.test/hook?token=abc \"\n"+
		"format = \"GENERIC\"\nevents = [\"failed\", \"Failed\"]\n"+
		"[[notifications.webhooks]]\nname = \"team_chat\"\nurl = \"http://127.0.0.1:9000/x\"\n")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	dests := cfg.Notifications.WebhookDestinations()
	var names []string
	for _, d := range dests {
		names = append(names, d.Name)
	}
	if strings.Join(names, ",") != "default,ops,team_chat" {
		t.Fatalf("names = %v", names)
	}
	ops := dests[1]
	if ops.Legacy || ops.Format != "generic" || ops.URL != "https://ops.example.test/hook?token=abc" ||
		strings.Join(ops.Events, ",") != "failed" {
		t.Fatalf("ops = %+v", ops)
	}
	chat := dests[2]
	if chat.Format != "slack" || strings.Join(chat.Events, ",") != "needs_input,review,done,failed,schedule_blocked,pause,spend_alert,bake_off_ready,agent_schedule,agent_waiting" {
		t.Fatalf("team_chat defaults = %+v", chat)
	}
	if _, ok := cfg.Notifications.WebhookDestination("nope"); ok {
		t.Fatal("unknown destination found")
	}

	// Without a legacy URL, "default" is an ordinary name.
	cfg, err = loadConfigBody(t, "[[notifications.webhooks]]\nname = \"default\"\nurl = \"https://a.example.test/\"\n")
	if err != nil {
		t.Fatalf("named default: %v", err)
	}
	if d := cfg.Notifications.WebhookDestinations(); len(d) != 1 || d[0].Legacy || cfg.Notifications.WebhookEnabled() {
		t.Fatalf("named default = %+v", d)
	}
}

func TestNamedWebhookValidation(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{"missing name", "[[notifications.webhooks]]\nurl = \"https://a.test/\"\n", "name is required"},
		{"bad name", "[[notifications.webhooks]]\nname = \"Ops Team\"\nurl = \"https://a.test/\"\n", "lower-case slug"},
		{"duplicate", "[[notifications.webhooks]]\nname = \"ops\"\nurl = \"https://a.test/\"\n" +
			"[[notifications.webhooks]]\nname = \"ops\"\nurl = \"https://b.test/\"\n", "duplicate name"},
		{"default taken", "[notifications]\nwebhook_url = \"https://a.test/\"\n" +
			"[[notifications.webhooks]]\nname = \"default\"\nurl = \"https://b.test/\"\n", "taken by notifications.webhook_url"},
		{"missing url", "[[notifications.webhooks]]\nname = \"ops\"\n", "url is required"},
		{"bad scheme", "[[notifications.webhooks]]\nname = \"ops\"\nurl = \"ftp://a.test/secret\"\n", "http or https"},
		{"no host", "[[notifications.webhooks]]\nname = \"ops\"\nurl = \"https:///secret\"\n", "no host"},
		{"bad format", "[[notifications.webhooks]]\nname = \"ops\"\nurl = \"https://a.test/\"\nformat = \"xml\"\n", "format"},
		{"bad event", "[[notifications.webhooks]]\nname = \"ops\"\nurl = \"https://a.test/\"\nevents = [\"running\"]\n", "unknown event"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadConfigBody(t, c.body)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("error echoes the URL: %v", err)
			}
		})
	}
}

func TestRedactWebhookURL(t *testing.T) {
	cases := map[string]string{
		"https://hooks.slack.com/services/T1/B2/abc": "https://hooks.slack.com/…",
		"https://user:pw@example.test/":              "https://example.test",
		"http://127.0.0.1:9000":                      "http://127.0.0.1:9000",
		"https://example.test/?token=x":              "https://example.test/…",
		"not a url":                                  "…",
	}
	for in, want := range cases {
		if got := RedactWebhookURL(in); got != want {
			t.Errorf("RedactWebhookURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNotificationsEventsFilter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	body := "[notifications]\nwebhook_url = \"https://example.test/hook\"\nwebhook_events = [\"done\", \"DONE\", \"failed\"]\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.Notifications.WebhookEvents, ","); got != "done,failed" {
		t.Fatalf("events = %q", got)
	}
	if cfg.Notifications.WantsWebhookEvent("needs_input") {
		t.Error("needs_input should be filtered out")
	}
	if !cfg.Notifications.WantsWebhookEvent("DONE") {
		t.Error("event matching should be case-insensitive")
	}
}

func TestExpand(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	if got := Expand("~/x"); got != filepath.Join(home, "x") {
		t.Errorf("Expand(~/x) = %q", got)
	}
	if got := Expand("/tmp/x"); got != "/tmp/x" {
		t.Errorf("Expand(/tmp/x) = %q", got)
	}
}

func TestAllowedAgent(t *testing.T) {
	c := Defaults()
	if !c.AllowedAgent("claude") || !c.AllowedAgent("codex") || !c.AllowedAgent("opencode") {
		t.Error("default agents should be allowed")
	}
	if c.AllowedAgent("gemini") {
		t.Error("gemini should not be allowed by default")
	}
}

func TestStorageDataDirMovesDefaults(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "second")
	path := filepath.Join(t.TempDir(), "config.toml")
	body := "[storage]\ndata_dir = \"" + dataDir + "\"\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Storage.DataDir != dataDir {
		t.Errorf("data dir = %q, want %q", cfg.Storage.DataDir, dataDir)
	}
	want := map[string]string{
		"db":            filepath.Join(dataDir, "delta-agent.db"),
		"worktree_root": filepath.Join(dataDir, "worktrees"),
		"backup_dir":    filepath.Join(dataDir, "backups"),
	}
	got := map[string]string{
		"db":            cfg.Server.DB,
		"worktree_root": cfg.Git.WorktreeRoot,
		"backup_dir":    cfg.Storage.BackupDir,
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %q, want %q", k, got[k], w)
		}
	}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dataDir); err != nil || !info.IsDir() {
		t.Errorf("data dir not created: %v", err)
	}
}

func TestStorageDataDirKeepsExplicitPaths(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	body := "[server]\ndb = \"" + filepath.Join(dir, "elsewhere.db") + "\"\n" +
		"[storage]\ndata_dir = \"" + filepath.Join(dir, "data") + "\"\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.Server.DB, filepath.Join(dir, "elsewhere.db"); got != want {
		t.Errorf("db = %q, want %q", got, want)
	}
}

func TestStorageDataDirDefaultsToXDG(t *testing.T) {
	_, xdg := installationHome(t)
	cfg, err := Load(filepath.Join(t.TempDir(), "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.Storage.DataDir, filepath.Join(xdg, "delta-agent"); got != want {
		t.Errorf("data dir = %q, want %q", got, want)
	}
	if got, want := cfg.Server.DB, filepath.Join(xdg, "delta-agent", "delta-agent.db"); got != want {
		t.Errorf("db = %q, want %q", got, want)
	}
}

// token_sha256 keeps only the token's hash in the file; it is validated and
// cannot be combined with a plaintext token.
func TestLoadTokenSHA256(t *testing.T) {
	const hash = "9F86D081884C7D659A2FEAA0C55AD015A3BF4F1B2B0B822CD15D6C15B0F00A08" // sha256("test")
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"hash", "token_sha256 = \"" + hash + "\"", true},
		{"short", "token_sha256 = \"abc\"", false},
		{"not hex", "token_sha256 = \"" + strings.Repeat("z", 64) + "\"", false},
		{"both", "token = \"test\"\ntoken_sha256 = \"" + hash + "\"", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte("[server]\n"+tc.body+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if tc.ok != (err == nil) {
				t.Fatalf("Load = %v, want ok=%v", err, tc.ok)
			}
			if tc.ok && cfg.Server.TokenSHA256 != strings.ToLower(hash) {
				t.Fatalf("token_sha256 = %q", cfg.Server.TokenSHA256)
			}
		})
	}
}

func TestTaskScopeConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	body := `
[task_scope]
enabled = false
memory_high = "2G"
memory_max = "3G"
memory_swap_max = "512M"
oom_score_adjust = 0
slice = "clip-tasks.slice"
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TaskScope.TaskScopeEnabled() {
		t.Error("enabled = false was not honoured")
	}
	if cfg.TaskScope.MemoryHigh != "2G" || cfg.TaskScope.MemoryMax != "3G" ||
		cfg.TaskScope.MemorySwapMax != "512M" || cfg.TaskScope.OOMScoreAdjust != 0 ||
		cfg.TaskScope.Slice != "clip-tasks.slice" {
		t.Errorf("task scope = %+v", cfg.TaskScope)
	}
}

func TestTaskScopeValidation(t *testing.T) {
	cases := []struct{ name, body string }{
		{"bad high", "[task_scope]\nmemory_high = \"4GB\"\n"},
		{"bad max", "[task_scope]\nmemory_max = \"lots\"\n"},
		{"high above max", "[task_scope]\nmemory_high = \"8G\"\nmemory_max = \"6G\"\n"},
		{"slice without suffix", "[task_scope]\nslice = \"platform-tasks\"\n"},
		{"slice path", "[task_scope]\nslice = \"/tmp/p.slice\"\n"},
		{"oom too high", "[task_scope]\noom_score_adjust = 1001\n"},
		{"oom too low", "[task_scope]\noom_score_adjust = -1001\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatalf("%s was accepted", c.name)
			}
		})
	}

	// A partial section keeps the other defaults.
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[task_scope]\nmemory_max = \"8G\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TaskScope.MemoryHigh != "4G" || cfg.TaskScope.MemoryMax != "8G" {
		t.Errorf("partial task scope = %+v", cfg.TaskScope)
	}
}

// A new install runs agents in the built-in terminal host where there is one.
func TestRuntimeFreshInstall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := BackendHerdr
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		want = BackendDirect
	}
	if cfg.Runtime.Backend != want || FreshBackend() != want {
		t.Errorf("backend = %q (FreshBackend %q), want %q", cfg.Runtime.Backend, FreshBackend(), want)
	}
	// The choice is in the file, so the next start does not choose again.
	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if again.Runtime.Backend != want {
		t.Errorf("second load: backend = %q, want %q", again.Runtime.Backend, want)
	}
}

// A config.toml from before [runtime] existed keeps its agents in herdr.
func TestRuntimeDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[herdr]\nsession = \"work\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime.Backend != BackendHerdr || cfg.Runtime.Direct() {
		t.Errorf("backend = %q, want herdr", cfg.Runtime.Backend)
	}
	if want := filepath.Join(cfg.Storage.DataDir, "host.sock"); cfg.Runtime.HostSocket != want {
		t.Errorf("host socket = %q, want %q", cfg.Runtime.HostSocket, want)
	}
	if cfg.RuntimeSession() != cfg.Herdr.Session {
		t.Errorf("runtime session = %q, want the herdr session", cfg.RuntimeSession())
	}
}

func TestRuntimeDirect(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	body := `
[runtime]
backend = " Direct "
host_socket = "` + filepath.Join(dir, "h.sock") + `"
host_rows = 50
host_cols = 200
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Runtime.Direct() || cfg.Runtime.Backend != BackendDirect {
		t.Errorf("backend = %q, want direct", cfg.Runtime.Backend)
	}
	if cfg.Runtime.HostSocket != filepath.Join(dir, "h.sock") || cfg.Runtime.HostRows != 50 || cfg.Runtime.HostCols != 200 {
		t.Errorf("runtime = %+v", cfg.Runtime)
	}
	if cfg.RuntimeSession() != HostSession {
		t.Errorf("runtime session = %q, want %q", cfg.RuntimeSession(), HostSession)
	}
}

func TestRuntimeValidation(t *testing.T) {
	long := "/tmp/" + strings.Repeat("x", 120) + ".sock"
	cases := []struct{ name, body string }{
		{"unknown backend", "[runtime]\nbackend = \"tmux\"\n"},
		{"too few rows", "[runtime]\nhost_rows = 5\n"},
		{"too few cols", "[runtime]\nhost_cols = 20\n"},
		{"too many rows", "[runtime]\nhost_rows = 501\n"},
		{"too many cols", "[runtime]\nhost_cols = 70000\n"},
		{"negative rows", "[runtime]\nhost_rows = -1\n"},
		{"socket too long", "[runtime]\nbackend = \"direct\"\nhost_socket = \"" + long + "\"\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
	// A long socket path only matters when the host uses it.
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[runtime]\nhost_socket = \""+long+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("long socket under herdr: %v", err)
	}
}

func TestDefaultWriterIncludesRuntime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "[runtime]") || !strings.Contains(string(data), fmt.Sprintf("\nbackend = %q\n", FreshBackend())) {
		t.Errorf("default config lacks the [runtime] section:\n%s", data)
	}
}

func TestPricingDefaultsAndOverrides(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Pricing.RefreshEnabled() || cfg.Pricing.URL != DefaultPricingURL {
		t.Errorf("default pricing = %+v, want refresh from %s", cfg.Pricing, DefaultPricingURL)
	}
	if want := filepath.Join(cfg.Storage.DataDir, "pricing.json"); cfg.Pricing.CachePath != want {
		t.Errorf("cache path = %q, want %q", cfg.Pricing.CachePath, want)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[pricing]", "refresh = true", `url = "` + DefaultPricingURL + `"`, `cache_path = ""`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("default config is missing %q:\n%s", want, raw)
		}
	}

	// A config without [pricing] keeps refreshing; refresh = false stops it.
	write := func(body string) (Config, error) {
		p := filepath.Join(dir, "custom.toml")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return Load(p)
	}
	cfg, err = write("[server]\naddr = \"127.0.0.1:8789\"\n")
	if err != nil || !cfg.Pricing.RefreshEnabled() || cfg.Pricing.URL != DefaultPricingURL {
		t.Errorf("config without [pricing] = %+v, %v", cfg.Pricing, err)
	}
	cfg, err = write("[pricing]\nrefresh = false\ncache_path = \"" + filepath.Join(dir, "p.json") + "\"\n")
	if err != nil || cfg.Pricing.RefreshEnabled() || cfg.Pricing.CachePath != filepath.Join(dir, "p.json") {
		t.Errorf("refresh = false = %+v, %v", cfg.Pricing, err)
	}
	if _, err := write("[pricing]\nurl = \"file:///etc/passwd\"\n"); err == nil {
		t.Error("a non-http pricing url was accepted")
	}
}

func TestScheduleBlockedAfter(t *testing.T) {
	for _, c := range []struct {
		body string
		want int
	}{
		{"", DefaultScheduleBlockedAfter},
		{"[notifications]\nschedule_blocked_after = 0\n", 0},
		{"[notifications]\nschedule_blocked_after = 5\n", 5},
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		if c.body != "" {
			if err := os.WriteFile(path, []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load(%q): %v", c.body, err)
		}
		if got := cfg.Notifications.ScheduleBlockedAfter; got != c.want {
			t.Errorf("Load(%q) schedule_blocked_after = %d, want %d", c.body, got, c.want)
		}
	}
	// A destination that names the event gets it; one that lists only task
	// transitions does not.
	dest := WebhookDestination{URL: "https://example.test/hook", Events: []string{"failed"}}
	if dest.Wants(WebhookEventScheduleBlocked) {
		t.Error("a failed-only destination wants schedule_blocked")
	}
	dest.Events = []string{"schedule_blocked"}
	if !dest.Wants(WebhookEventScheduleBlocked) {
		t.Error("a schedule_blocked destination does not want it")
	}
	dest.Events = nil
	if !dest.Wants(WebhookEventScheduleBlocked) {
		t.Error("a destination with the default events does not want schedule_blocked")
	}
}

func TestDefaultConfigFileConfiguresNoAgentPlatform(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "\nallowed = []\n") {
		t.Fatalf("written config does not start with no agent platform:\n%s", raw)
	}
	// The written file loads back to the same empty list.
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.AgentKinds()) != 0 || cfg.AllowedAgent("claude") {
		t.Fatalf("reloaded agents = %v", cfg.AgentKinds())
	}
}

func TestAgentPlatformsAreExplicit(t *testing.T) {
	dir := t.TempDir()
	load := func(body string) Config {
		t.Helper()
		path := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}

	// No allowed key: no platform, and the default kind is refused later.
	none := load("[agents]\ndefault = \"claude\"\n")
	if len(none.AgentKinds()) != 0 || none.AllowedAgent("claude") || none.DefaultAgentKind() != "claude" {
		t.Fatalf("missing allowed = %v default %q", none.AgentKinds(), none.DefaultAgentKind())
	}

	// An explicit list is trimmed and de-duplicated, in its own order.
	listed := load("[agents]\ndefault = \"claude\"\nallowed = [\" codex \", \"claude\", \"codex\", \"\"]\n")
	if got := listed.AgentKinds(); !reflect.DeepEqual(got, []string{"codex", "claude"}) {
		t.Fatalf("listed = %v", got)
	}
	if listed.DefaultAgentKind() != "claude" {
		t.Fatalf("default = %q, want the configured default", listed.DefaultAgentKind())
	}

	// A default that is not configured falls back to the first platform.
	fallback := load("[agents]\ndefault = \"opencode\"\nallowed = [\"codex\"]\n")
	if fallback.DefaultAgentKind() != "codex" {
		t.Fatalf("fallback default = %q, want codex", fallback.DefaultAgentKind())
	}

	// A custom agent is configured by defining it.
	custom := load("[agents]\n[[agents.custom]]\nkind = \"aider\"\nbinary = \"aider\"\n")
	if got := custom.AgentKinds(); !reflect.DeepEqual(got, []string{"aider"}) || custom.DefaultAgentKind() != "aider" {
		t.Fatalf("custom = %v default %q", got, custom.DefaultAgentKind())
	}
}

// TestSupportIssueURL: a missing key takes the build's tracker, "" switches it
// off, and the file a new install gets chooses neither.
func TestSupportIssueURL(t *testing.T) {
	const own = "https://git.example.com/acme/platform/-/issues"
	for _, build := range []struct{ name, url string }{{"source", ""}, {"release", PublicIssueURL}} {
		t.Run(build.name, func(t *testing.T) {
			old := defaultIssueURL
			defaultIssueURL = build.url
			t.Cleanup(func() { defaultIssueURL = old })
			dir := t.TempDir()
			for _, tc := range []struct{ name, body, want string }{
				{"no table", "", build.url},
				{"no key", "[support]\n", build.url},
				{"off", "[support]\nissue_url = \"\"\n", ""},
				{"blank", "[support]\nissue_url = \"  \"\n", ""},
				{"set", "[support]\nissue_url = \" " + own + " \"\n", own},
			} {
				p := filepath.Join(dir, "custom.toml")
				if err := os.WriteFile(p, []byte(tc.body), 0o644); err != nil {
					t.Fatal(err)
				}
				cfg, err := Load(p)
				if err != nil || cfg.Support.IssueURL != tc.want {
					t.Errorf("%s: issue_url = %q, %v; want %q", tc.name, cfg.Support.IssueURL, err, tc.want)
				}
				if got := IssueURLFrom(tc.body + "[runtime]\nbackend = \"tmux\"\n"); got != tc.want {
					t.Errorf("%s, in a file that does not load: %q, want %q", tc.name, got, tc.want)
				}
			}
			for _, bad := range []string{"[support\n", "[support]\nissue_url = 3\n", "[support]\nissue_url = \"github.com/a/b\"\n"} {
				if got := IssueURLFrom(bad); got != "" {
					t.Errorf("IssueURLFrom(%q) = %q, want none", bad, got)
				}
			}

			// A new install: the first load writes the file, the next reads it.
			path := filepath.Join(dir, "fresh", "config.toml")
			for _, load := range []string{"first", "second"} {
				if cfg, err := Load(path); err != nil || cfg.Support.IssueURL != build.url {
					t.Errorf("%s load: issue_url = %q, %v; want %q", load, cfg.Support.IssueURL, err, build.url)
				}
			}
			if have, err := Presence(path); err != nil || !have["support"] || have["support.issue_url"] {
				t.Errorf("the default file must hold [support] without issue_url: %v, %v", have, err)
			}
			for _, step := range []struct {
				edit Edit
				want string
			}{
				{Edit{Key: "support.issue_url", Value: own}, own},
				{Edit{Key: "support.issue_url", Value: ""}, ""},
				{Edit{Key: "support.issue_url", Unset: true}, build.url},
			} {
				if cfg, err := Set(path, []Edit{step.edit}); err != nil || cfg.Support.IssueURL != step.want {
					t.Errorf("%+v: issue_url = %q, %v; want %q", step.edit, cfg.Support.IssueURL, err, step.want)
				}
			}
		})
	}
	for _, bad := range []string{"github.com/acme/platform", "ftp://example.com/issues", "https://user:pw@example.com/issues"} {
		p := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(p, []byte("[support]\nissue_url = \""+bad+"\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "support.issue_url") {
			t.Errorf("issue_url %q: err = %v", bad, err)
		}
	}
}

// TestVoiceEndpoint: dictation is off by default, and audio crosses the
// network in the clear only to this machine.
func TestVoiceEndpoint(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Voice != (VoiceConfig{}) {
		t.Errorf("default [voice] = %+v, want off", cfg.Voice)
	}
	if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), "[voice]\n") || !strings.Contains(string(raw), `transcribe_url = ""`) {
		t.Errorf("default config lacks [voice]:\n%s", raw)
	}
	write := func(body string) (Config, error) {
		p := filepath.Join(dir, "custom.toml")
		if err := os.WriteFile(p, []byte("[voice]\n"+body), 0o644); err != nil {
			t.Fatal(err)
		}
		return Load(p)
	}
	for _, good := range []string{
		"http://127.0.0.1:8178/v1/audio/transcriptions",
		"http://localhost:8178/inference",
		"http://[::1]:8178/inference",
		"https://api.example.test/v1/audio/transcriptions",
	} {
		cfg, err := write("transcribe_url = \" " + good + " \"\nlanguage = \"NL\"\napi_key_file = \"~/speech.key\"\n")
		if err != nil || cfg.Voice.TranscribeURL != good || cfg.Voice.Language != "nl" || strings.HasPrefix(cfg.Voice.APIKeyFile, "~") {
			t.Errorf("%s: %+v, %v", good, cfg.Voice, err)
		}
	}
	for body, key := range map[string]string{
		"transcribe_url = \"http://192.168.1.5:8178/inference\"\n":         "voice.transcribe_url",
		"transcribe_url = \"http://speech.example.test/inference\"\n":      "voice.transcribe_url",
		"transcribe_url = \"https://user:pw@api.example.test/v1\"\n":       "voice.transcribe_url",
		"transcribe_url = \"127.0.0.1:8178\"\n":                            "voice.transcribe_url",
		"language = \"english\"\n":                                         "voice.language",
		"provider = \"" + strings.Repeat("x", MaxVoiceProvider+1) + "\"\n": "voice.provider",
	} {
		if _, err := write(body); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%q: err = %v, want %s", body, err, key)
		}
	}
}

// TestCompactionWindowBounds: no window above the 300k ceiling is accepted,
// and an unset one means the default, which a fresh file writes out.
func TestCompactionWindowBounds(t *testing.T) {
	dir := t.TempDir()
	load := func(body string) (Config, error) {
		t.Helper()
		path := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	cfg, err := load("[agents]\n")
	if err != nil || cfg.Agents.CompactionWindow() != DefaultAutocompactTokens {
		t.Fatalf("unset: %d, %v", cfg.Agents.CompactionWindow(), err)
	}
	cfg, err = load("[agents]\nautocompact_tokens = 200000\n")
	if err != nil || cfg.Agents.CompactionWindow() != 200_000 {
		t.Fatalf("200000: %d, %v", cfg.Agents.CompactionWindow(), err)
	}
	for _, bad := range []string{"300001", "1000000", "50000", "-1"} {
		if _, err := load("[agents]\nautocompact_tokens = " + bad + "\n"); err == nil {
			t.Errorf("autocompact_tokens = %s was accepted", bad)
		}
	}
	fresh := filepath.Join(dir, "fresh.toml")
	if err := writeDefault(fresh, Defaults()); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(fresh); err != nil ||
		!strings.Contains(string(data), fmt.Sprintf("autocompact_tokens = %d\n", DefaultAutocompactTokens)) {
		t.Errorf("a fresh config file does not write the default window: %v", err)
	}
}
