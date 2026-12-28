package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setTestFile(t *testing.T, content string) string {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSetWritesDefaultFileThenEditsInPlace(t *testing.T) {
	path := setTestFile(t, "")
	cfg, err := Set(path, []Edit{
		{Key: "server.public_url", Value: "https://platform.example.com/"},
		{Key: "server.addr", Value: "0.0.0.0:8789"},
		{Key: "server.token_sha256", Value: strings.Repeat("ab", 32)},
		{Key: "runtime.backend", Value: "direct"},
		{Key: "server.https_addr", Value: ":8443"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.PublicURL != "https://platform.example.com" || cfg.Server.Addr != "0.0.0.0:8789" ||
		cfg.Runtime.Backend != BackendDirect || cfg.Server.HTTPSAddr != ":8443" {
		t.Fatalf("loaded %+v / runtime %q", cfg.Server, cfg.Runtime.Backend)
	}
	text := readFile(t, path)
	// The default file's comments survive, and a commented-out setting is
	// replaced where its explanation is, keeping its own comment.
	for _, want := range []string{
		"# Delta Agent configuration",
		"# Where agents run:",
		`public_url = "https://platform.example.com/"`,
		`https_addr = ":8443"` + "\n# http_addr",
		`backend = "direct"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("file lacks %q:\n%s", want, text)
		}
	}
	if strings.Count(text, "public_url = \"https:") != 1 || strings.Count(text, "\n[server]\n") != 1 {
		t.Errorf("a setting or table was duplicated:\n%s", text)
	}
}

func TestSetKeepsTrailingCommentAndMode(t *testing.T) {
	path := setTestFile(t, "[server]\naddr = \"127.0.0.1:8789\"   # where it listens\nallowed_hosts = [] # names\n\n[logs]\nformat = \"text\"\n")
	if _, err := Set(path, []Edit{{Key: "server.allowed_hosts", Value: "a.example, b.example"}, {Key: "server.addr", Value: "127.0.0.1:9000"}}); err != nil {
		t.Fatal(err)
	}
	text := readFile(t, path)
	if !strings.Contains(text, `allowed_hosts = ["a.example", "b.example"] # names`) ||
		!strings.Contains(text, `addr = "127.0.0.1:9000"   # where it listens`) {
		t.Fatalf("edited lines:\n%s", text)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", info.Mode().Perm())
	}
}

func TestSetAddsMissingKeyAndTable(t *testing.T) {
	path := setTestFile(t, "[server]\naddr = \"127.0.0.1:8789\"\n# a closing comment\n\n[logs]\nformat = \"text\"\n")
	cfg, err := Set(path, []Edit{{Key: "server.acme_email", Value: "ops@example.com"}, {Key: "queue.max_concurrent", Value: "3"}, {Key: "agents.learnings", Value: "false"}})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.ACMEEmail != "ops@example.com" || cfg.Queue.MaxConcurrent != 3 || cfg.Agents.LearningsEnabled() {
		t.Fatalf("loaded server %+v queue %+v", cfg.Server, cfg.Queue)
	}
	text := readFile(t, path)
	if !strings.Contains(text, "addr = \"127.0.0.1:8789\"\nacme_email = \"ops@example.com\"\n# a closing comment") {
		t.Errorf("new key not placed after the table's last setting:\n%s", text)
	}
	if !strings.Contains(text, "\n[queue]\nmax_concurrent = 3\n") {
		t.Errorf("missing table not appended:\n%s", text)
	}
}

func TestSetUnsetRemovesKey(t *testing.T) {
	path := setTestFile(t, "[server]\naddr = \"127.0.0.1:8789\"\ntoken = \"plain\"\n")
	cfg, err := Set(path, []Edit{{Key: "server.token", Unset: true}, {Key: "server.token_sha256", Value: strings.Repeat("cd", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Token != "" || cfg.Server.TokenSHA256 != strings.Repeat("cd", 32) {
		t.Fatalf("loaded %+v", cfg.Server)
	}
	if strings.Contains(readFile(t, path), "plain") {
		t.Error("unset key still in the file")
	}
}

func TestSetRefusesAndLeavesFileAlone(t *testing.T) {
	const original = "[server]\naddr = \"127.0.0.1:8789\"\nallowed_hosts = [\n  \"a\",\n]\n"
	cases := []struct {
		name  string
		edits []Edit
		want  string
	}{
		{"invalid value", []Edit{{Key: "server.public_url", Value: "ftp://x"}}, "public_url"},
		{"not a setting", []Edit{{Key: "server.nope", Value: "x"}}, "not a setting"},
		{"no table", []Edit{{Key: "addr", Value: "x"}}, "name a table"},
		{"table", []Edit{{Key: "notifications.webhooks", Value: "x"}}, "by hand"},
		{"bad bool", []Edit{{Key: "git.worktrees", Value: "maybe"}}, "true or false"},
		{"multi-line", []Edit{{Key: "server.allowed_hosts", Value: "b"}}, "spans several lines"},
		{"acme without url", []Edit{{Key: "server.tls", Value: "acme"}}, "public_url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := setTestFile(t, original)
			_, err := Set(path, tc.edits)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
			if got := readFile(t, path); got != original {
				t.Fatalf("file changed:\n%s", got)
			}
			entries, _ := os.ReadDir(filepath.Dir(path))
			if len(entries) != 1 {
				t.Errorf("temporary file left behind: %v", entries)
			}
		})
	}
}

func TestSetEscapesStrings(t *testing.T) {
	path := setTestFile(t, "[server]\n")
	cfg, err := Set(path, []Edit{{Key: "server.acme_email", Value: `a"b\c@example.com`}})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.ACMEEmail != `a"b\c@example.com` {
		t.Fatalf("round trip gave %q", cfg.Server.ACMEEmail)
	}
}

// A file without a final newline gets the new key on a line of its own.
func TestSetFileWithoutFinalNewline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[server]\naddr = \"127.0.0.1:8789\""), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Set(path, []Edit{{Key: "server.public_url", Value: "https://p.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Addr != "127.0.0.1:8789" || cfg.Server.PublicURL != "https://p.example.com" {
		t.Fatalf("addr %q public_url %q", cfg.Server.Addr, cfg.Server.PublicURL)
	}
}

// A linked config.toml keeps its link; the file it points at changes.
func TestSetFollowsALink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.toml")
	if err := os.WriteFile(target, []byte("[server]\naddr = \"127.0.0.1:8789\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.toml")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if _, err := Set(link, []Edit{{Key: "server.addr", Value: "127.0.0.1:9000"}}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", info, err)
	}
	raw, err := os.ReadFile(target)
	if err != nil || !strings.Contains(string(raw), `addr = "127.0.0.1:9000"`) {
		t.Fatalf("target = %q, %v", raw, err)
	}
}
