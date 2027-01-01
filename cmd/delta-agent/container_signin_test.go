package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// Only a project with the sandbox on makes the agents' sign-in folders a
// subject, and only for the agents that have one.
func TestSandboxSignInCheck(t *testing.T) {
	cfg := config.Defaults()
	cfg.Storage.DataDir = t.TempDir()
	cfg.Server.DB = filepath.Join(cfg.Storage.DataDir, "delta-agent.db")
	cfg.Agents.Allowed = []string{"claude", "codex", "opencode", "agy"}
	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	p, err := st.CreateProject(t.Context(), model.Project{Name: "shop", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	run := func() map[string]health.Check {
		t.Helper()
		var c health.Collector
		checkSandboxSignIns(t.Context(), cfg, &c)
		got := map[string]health.Check{}
		for _, ch := range c.Report(time.Now(), health.Options{}).Checks {
			got[ch.ID] = ch
		}
		return got
	}
	if got := run(); len(got) != 0 {
		t.Fatalf("no project has the sandbox on: %+v", got)
	}
	if err := st.SetProjectSandbox(t.Context(), p.ID, true); err != nil {
		t.Fatal(err)
	}
	login, err := taskhome.NewLogin(cfg.Storage.DataDir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(login.Home, ".codex", "auth.json"), []byte("stand-in"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := login.Close(); err != nil {
		t.Fatal(err)
	}
	got := run()
	if len(got) != 2 || got["container.codex.sandbox_signed_in"].Status != health.OK {
		t.Fatalf("checks = %+v", got)
	}
	agy := got["container.agy.sandbox_signed_in"]
	if agy.Status != health.Info || agy.Fix == nil || agy.Fix.Command != "delta-agent container login agy --sandbox" {
		t.Fatalf("agy = %+v", agy)
	}
}

func TestSandboxLoginRefusal(t *testing.T) {
	for kind, want := range map[string]string{"codex": "", "agy": "", "claude": "Settings", "opencode": "container login opencode", "aider": "container login aider"} {
		got := sandboxLoginRefusal(t.TempDir(), kind)
		if (got == "") != (want == "") || !strings.Contains(got, want) {
			t.Errorf("%s: %q", kind, got)
		}
	}
}

// Without containers the machine's own CLI signs in, in a home made for it
// alone and without what this process has of the person's.
func TestMachineSandboxLogin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in CLI is a shell script")
	}
	cfg := config.Defaults()
	cfg.Storage.DataDir = t.TempDir()
	t.Setenv("CODEX_HOME", "/the/persons")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/bus")
	write := `#!/bin/sh
[ -z "$CODEX_HOME$DBUS_SESSION_BUS_ADDRESS" ] && [ "$PWD" = "$HOME" ] && [ "$1" = login ] || exit 3
echo stand-in > "$HOME/.codex/auth.json"
echo more > "$HOME/.codex/history"
`
	cli := func(script string) []string {
		path := filepath.Join(t.TempDir(), "codex")
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return []string{path, "login"}
	}
	for script, want := range map[string]int{"#!/bin/sh\nexit 7\n": 7, "#!/bin/sh\nexit 0\n": 1} {
		if code := machineSandboxLogin(t.Context(), cfg, "codex", cli(script)); code != want {
			t.Errorf("code = %d, want %d for %q", code, want, script)
		}
	}
	if code := machineSandboxLogin(t.Context(), cfg, "codex", cli(write)); code != 0 {
		t.Fatalf("code = %d", code)
	}
	if in, _ := taskhome.SignedIn(cfg.Storage.DataDir, "codex"); !in {
		t.Error("codex is not signed in")
	}
	dir := taskhome.SignInDir(cfg.Storage.DataDir, "codex")
	kept, err := filepath.Glob(filepath.Join(filepath.Dir(dir), "*", "*"))
	if err != nil || len(kept) != 1 || kept[0] != filepath.Join(dir, "auth.json") {
		t.Errorf("kept %v, %v; want the sign-in alone", kept, err)
	}
}

func TestSignsInHere(t *testing.T) {
	off, on := config.Defaults(), config.Defaults()
	on.Container.Enabled = true
	if !signsInHere(off, "linux", "") || signsInHere(on, "linux", "") || signsInHere(off, "darwin", "") || signsInHere(off, "linux", "/runner") {
		t.Error("only a Linux server without containers signs in with its own CLI")
	}
}
