package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentUserConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	data := filepath.Join(dir, "data")
	body := "[storage]\ndata_dir = \"" + data + "\"\n[agent_user]\nname = \"platform-agent\"\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AgentUser.Enabled() || cfg.AgentUser.HomeView != filepath.Join(data, "agent-home") {
		t.Fatalf("agent user = %+v", cfg.AgentUser)
	}
	if Defaults().AgentUser.Enabled() {
		t.Fatal("agent user on by default")
	}
	for _, bad := range []string{"root", "Bad Name", "-x"} {
		au := AgentUserConfig{Name: bad}
		if err := finalizeAgentUser(&au, data); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	au := AgentUserConfig{Name: "a", HomeView: "~/view"}
	if err := finalizeAgentUser(&au, data); err != nil || !strings.HasSuffix(au.HomeView, "/view") || !filepath.IsAbs(au.HomeView) {
		t.Errorf("home_view = %q, %v", au.HomeView, err)
	}
}

// The state directory and the files directly in it become the server's
// only; directories keep the group execute bit (an ACL mask) and nothing
// below the top level is touched.
func TestSecureStateDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	wt := filepath.Join(dir, "worktrees", "tsk_a")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]os.FileMode{"delta-agent.db": 0o644, "secrets.key": 0o600, "server.log": 0o664}
	for name, mode := range files {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, nil, mode); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(p, mode)
	}
	inner := filepath.Join(wt, "README")
	if err := os.WriteFile(inner, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SecureStateDir(dir); err != nil {
		t.Fatal(err)
	}
	mode := func(p string) os.FileMode {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	if got := mode(dir); got != 0o710&0o755 {
		t.Errorf("data dir = %04o, want 0710", got)
	}
	for name := range files {
		if got := mode(filepath.Join(dir, name)); got&0o077 != 0 {
			t.Errorf("%s = %04o", name, got)
		}
	}
	if got := mode(filepath.Join(dir, "worktrees")); got != 0o710 {
		t.Errorf("worktrees = %04o, want 0710", got)
	}
	if got := mode(inner); got != 0o644 {
		t.Errorf("worktree file changed to %04o", got)
	}
}
