package limits

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestClaudeKeychainUsageAndRefresh(t *testing.T) {
	srv := claudeServer(t, `{"five_hour":{"utilization":42}}`)
	c := New(Options{Home: t.TempDir(), ClaudeURL: srv.URL})
	if c.claudeKeychain != nil {
		t.Fatal("test collector can read the login Keychain")
	}
	reads, refreshes := 0, 0
	c.claudeKeychain = func(ctx context.Context, service string) ([]byte, error) {
		if _, ok := ctx.Deadline(); !ok || service != "Claude Code-credentials" {
			t.Fatal("unbounded read or wrong service")
		}
		reads++
		if reads == 1 {
			return []byte(`{"claudeAiOauth":{"accessToken":"old","expiresAt":1}}`), nil
		}
		return []byte(`{"claudeAiOauth":{"accessToken":"test-token"}}`), nil
	}
	c.claudeRefresh = func(context.Context, Account) error { refreshes++; return nil }
	got := c.claude(t.Context())
	if got.Status != StatusOK || len(got.Windows) != 1 || got.Windows[0].Percent != 42 || reads != 2 || refreshes != 1 {
		t.Fatalf("usage %+v, %d reads, %d refreshes", got, reads, refreshes)
	}
}

func TestClaudeKeychainIsolationAndErrors(t *testing.T) {
	home := t.TempDir()
	writeClaudeCredentials(t, home, time.Now().Add(time.Hour))
	c := New(Options{Home: home})
	var lookup string
	c.claudeKeychain = func(_ context.Context, s string) ([]byte, error) { lookup = s; return nil, errClaudeNotSignedIn }
	if _, err := c.claudeCredentials(t.Context(), c.defaultClaudeAccount()); err != nil {
		t.Fatalf("file fallback: %v", err)
	}
	_, err := c.claudeCredentials(t.Context(), Account{ID: "work", ConfigDir: "/Users/amy/.claude-work"})
	if !errors.Is(err, errClaudeNotSignedIn) || lookup != "Claude Code-credentials-70779ca0" {
		t.Fatalf("work account lookup %q: %v", lookup, err)
	}
	for _, err := range []error{errors.New("private output"), nil} {
		c.claudeKeychain = func(context.Context, string) ([]byte, error) { return []byte("private output"), err }
		got := c.claude(t.Context())
		if got.Status != StatusUnavailable || strings.Contains(got.Reason, "private") {
			t.Fatalf("unexpected failure: %s", got.Reason)
		}
	}
	c.heldLogins = func() map[string]HeldLogin { return map[string]HeldLogin{"default": {Method: "api_key"}} }
	c.claudeKeychain = func(context.Context, string) ([]byte, error) {
		t.Fatal("read Keychain for held API key")
		return nil, nil
	}
	c.claude(t.Context())
}

func TestClaudeKeychainMetadata(t *testing.T) {
	const base = "Claude Code-credentials"
	const work = "/Users/test/.claude-work"
	services := []string{base, base + "-03abf0ee"}
	probe, cancel := newClaudeKeychainProbe(context.Background(), "test", func(cmd *exec.Cmd) error {
		if len(services) == 0 {
			t.Fatal("unexpected security call")
		}
		want := []string{"/usr/bin/security", "find-generic-password", "-a", "test", "-s", services[0]}
		if !slices.Equal(cmd.Args, want) || cmd.Stdout != nil || cmd.Stderr != nil || cmd.Cancel == nil {
			t.Fatalf("unexpected security command %v", cmd.Args)
		}
		services = services[1:]
		if len(services) == 0 {
			return os.ErrNotExist
		}
		return nil
	})
	defer cancel()
	if !probe("/Users/test/.claude", true) || probe(work, false) || len(services) != 0 {
		t.Fatal("only the default account should be signed in")
	}
	cancel()
	if probe(work, false) {
		t.Fatal("cancelled lookup succeeded")
	}
}
