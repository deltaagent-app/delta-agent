package limits

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Only the disposable macOS runner opts in. Every command names the test
// keychain explicitly, including the lookup expected to miss.
func TestClaudeTemporaryKeychain(t *testing.T) {
	if os.Getenv("DELTA_AGENT_TEST_KEYCHAIN") != "1" {
		t.Skip("requires a disposable macOS runner")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	username := claudeKeychainUser(home)
	if username == "" {
		t.Fatal("login user not found")
	}
	dir := t.TempDir()
	keychain := filepath.Join(dir, "test.keychain-db")
	security := func(args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := exec.CommandContext(ctx, "/usr/bin/security", append(args, keychain)...).Run(); err != nil {
			t.Fatalf("security %s: %v", args[0], err)
		}
	}
	security("create-keychain", "-p", "fixture")
	t.Cleanup(func() { security("delete-keychain") })
	security("unlock-keychain", "-p", "fixture")
	security("add-generic-password", "-a", username, "-s", claudeKeychainService(dir, false),
		"-w", `{"claudeAiOauth":{"accessToken":"fixture-token"}}`)

	probe, cancel := newClaudeKeychainProbe(t.Context(), username, func(cmd *exec.Cmd) error {
		cmd.Args = append(cmd.Args, keychain)
		return cmd.Run()
	})
	defer cancel()
	if !probe(dir, false) || probe(dir, true) {
		t.Fatal("metadata did not distinguish named and default accounts")
	}
	c := New(Options{Home: home})
	c.claudeKeychain = func(ctx context.Context, service string) ([]byte, error) {
		return readClaudeKeychain(ctx, username, service, keychain)
	}
	creds, err := c.readClaudeCredentials(t.Context(), dir)
	if err != nil || creds.OAuth.AccessToken != "fixture-token" {
		t.Fatalf("named account read failed: %v", err)
	}
	if _, err := c.readClaudeCredentials(t.Context(), filepath.Join(dir, "other")); !errors.Is(err, errClaudeNotSignedIn) {
		t.Fatalf("missing item: %v", err)
	}
}
