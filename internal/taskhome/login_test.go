package taskhome

import (
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// Signing in leaves only the sign-in in the agent's folder, whether the CLI
// writes through the link or puts a file in its place, and a task then starts
// with it.
func TestLogin(t *testing.T) {
	for _, tc := range []struct {
		agent, link, file, access string
		replaces                  bool
	}{
		{agent: "codex", link: ".codex/auth.json", file: "auth.json", access: model.SandboxWrite},
		{agent: "agy", link: ".gemini/antigravity-cli/antigravity-oauth-token", file: "antigravity-oauth-token", access: model.SandboxRead, replaces: true},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			data := t.TempDir()
			l, err := NewLogin(data, tc.agent)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := l.Finish(); ok || err != nil {
				t.Fatalf("signed in before the agent did: %v, %v", ok, err)
			}
			path := filepath.Join(l.Home, tc.link)
			if tc.replaces {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(path, []byte("stand-in"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(l.Home, "history"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if ok, err := l.Finish(); !ok || err != nil {
				t.Fatalf("signed in = %v, %v", ok, err)
			}
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(l.Home); !os.IsNotExist(err) {
				t.Fatalf("the home of the sign-in is still there: %v", err)
			}
			entries, err := os.ReadDir(SignInDir(data, tc.agent))
			if err != nil || len(entries) != 1 || entries[0].Name() != tc.file {
				t.Fatalf("sign-in folder = %v, %v", entries, err)
			}
			if err := checkSignInDir(SignInDir(data, tc.agent), tc.agent); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLoginWithoutAFolder(t *testing.T) {
	for _, agent := range []string{"claude", "opencode", "custom"} {
		if _, err := NewLogin(t.TempDir(), agent); err == nil {
			t.Errorf("%s got a sign-in folder", agent)
		}
	}
}
