package bugreport

import (
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
)

// maskShapes stands in for orchestrator.MaskCredentialShapes.
func maskShapes(s string) string { return strings.ReplaceAll(s, "ghp_secretsecret", "[token github]") }

func testRedactor() *Redactor {
	return NewRedactor("/home/alice", []string{"/home/alice/work/acme-app", "/srv/clients/globex"}, maskShapes).
		WithUser("alice")
}

func TestRedactorText(t *testing.T) {
	r := testRedactor()
	for _, tc := range []struct{ in, want string }{
		// Credential shapes go through the mask.
		{"token ghp_secretsecret in a log", "token [token github] in a log"},
		// URLs keep only their scheme, with a sentence's full stop.
		{"posting to https://hooks.slack.com/services/T0/B0/xyz.", "posting to https://[redacted]."},
		{"smtp://user:pass@smtp.example.com:587?from=a@b.co", "smtp://[redacted]"},
		// Loopback addresses keep host and path, not their query or fragment.
		{"open http://127.0.0.1:8789/tasks/tsk_1#token=abc", "open http://127.0.0.1:8789/tasks/tsk_1#[redacted]"},
		{"http://localhost:5173/?q=private", "http://localhost:5173/?[redacted]"},
		{"listening on http://[::1]:8789", "listening on http://[::1]:8789"},
		{"proxy http://[2001:db8::1]:3128/x", "proxy http://[redacted]"},
		{"git clone https://alice:hunter2@[::1]/r.git", "git clone https://[redacted]"},
		// E-mail addresses; not npm scopes or ssh targets without a domain.
		{"from bob.smith@example.co.uk", "from [email]"},
		{"@types/node and git@host:repo", "@types/node and git@host:repo"},
		// Project folders before the home folder; the longer name wins.
		{"cwd=/home/alice/work/acme-app/src", "cwd=[project 1]/src"},
		{"/srv/clients/globex", "[project 2]"},
		{"/home/alice/work/acme-app-old", "~/work/acme-app-old"},
		{"/home/alice/.local/share/delta-agent/server.log", "~/.local/share/delta-agent/server.log"},
		// Only whole folder names: /home/alicex is somebody else.
		{"/home/alicex/file", "/home/alicex/file"},
		// …though the account's name in another folder still goes.
		{"/mnt/home/alice/x", "/mnt/home/[user]/x"},
		// The account name as a word.
		{"agent isolation: alice can become root", "agent isolation: [user] can become root"},
		{"malice", "malice"},
		{"file:///home/alice/notes.txt?x=1", "file://~/notes.txt?[redacted]"},
	} {
		if got := r.Text(tc.in); got != tc.want {
			t.Errorf("Text(%q)\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactorGenericUserStays(t *testing.T) {
	r := NewRedactor("/root", nil, nil).WithUser("root")
	if got := r.Text("root can become root"); got != "root can become root" {
		t.Fatalf("generic account name replaced: %q", got)
	}
	if got := NewRedactor("", nil, nil).WithUser(`CORP\alice`).Text("alice"); got != "[user]" {
		t.Fatalf("domain account name kept: %q", got)
	}
}

func TestRedactorLogWithholdsTitledAttributes(t *testing.T) {
	r := testRedactor()
	for _, tc := range []struct{ in, want string }{
		{`level=INFO msg="agent started" pane=w77:p1 agent=fix-the-login-6dzh kind=claude`,
			`level=INFO msg="agent started" pane=w77:p1 agent=[withheld] kind=claude`},
		{`msg=merged branch="platform/fix the login-x3ok" repo=/home/alice/work/acme-app`,
			`msg=merged branch="[withheld]" repo=[project 1]`},
		{`{"msg":"merged","branch":"platform/fix-the-login","task":"tsk_1"}`,
			`{"msg":"merged","branch":"[withheld]","task":"tsk_1"}`},
		// label is a task id, not a title.
		{`msg="workspace created" workspace=w78 label=task-gwxvhd4p`, `msg="workspace created" workspace=w78 label=task-gwxvhd4p`},
	} {
		if got := r.Log(tc.in); got != tc.want {
			t.Errorf("Log(%q)\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactorConfig(t *testing.T) {
	cfg := config.Defaults()
	cfg.Server.TokenSHA256 = "0123456789abcdef"
	cfg.Server.PublicURL = "https://platform.acme.example"
	cfg.Server.AllowedHosts = []string{"laptop.tailnet", "10.0.0.2"}
	cfg.Server.ACMEEmail = "ops@acme.example"
	cfg.Storage.DataDir = "/home/alice/.local/share/delta-agent"
	cfg.Notifications.Webhooks = []config.WebhookDestination{{Name: "ops", URL: "https://hooks.slack.com/services/T/B/C", Format: "slack"}}
	cfg.Herdr.Remote = "alice@build-box"
	cfg.Auth.OIDC.Issuer = "https://login.acme.example"
	cfg.Auth.OIDC.ClientID = "platform-client"
	cfg.Agents.Custom = []config.CustomAgent{{Kind: "aider", Binary: "aider", Args: []string{"--api-key=sk-live-123"}}}
	cfg.Container.Allow = []string{"git.acme.internal"}

	out, err := testRedactor().Config(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"0123456789abcdef", "platform.acme.example", "laptop.tailnet", "10.0.0.2",
		"ops@acme.example", "hooks.slack.com", "build-box", "login.acme.example", "platform-client",
		"/home/alice", "git.acme.internal"} {
		if strings.Contains(out, leak) {
			t.Errorf("config keeps %q:\n%s", leak, out)
		}
	}
	for _, want := range []string{
		`token_sha256 = "[redacted]"`,
		`public_url = "https://[redacted]"`,
		`allowed_hosts = ["[redacted]", "[redacted]"]`,
		`data_dir = "~/.local/share/delta-agent"`,
		`url = "https://[redacted]"`,
		`name = "ops"`,
		// A public default stays: it says the setting was left alone.
		`url = "https://models.dev/api.json"`,
		`max_concurrent = 4`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("config lacks %q:\n%s", want, out)
		}
	}
}

func TestRedactorConfigTOMLReadsABrokenFile(t *testing.T) {
	// A file Delta Agent refuses (an unknown backend) still shows, redacted.
	out, err := testRedactor().ConfigTOML("[runtime]\nbackend = \"tmux\"\n[server]\ntoken = \"hunter22\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `backend = "tmux"`) || strings.Contains(out, "hunter22") {
		t.Fatalf("redacted file:\n%s", out)
	}
}
