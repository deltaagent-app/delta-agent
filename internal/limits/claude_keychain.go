package limits

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"time"
)

// The Keychain belongs to the login user. A collector pointed at another
// home (including a test fixture) must only see that home's files.
func claudeKeychainUser(home string) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	u, err := user.Current()
	if err != nil || home == "" || filepath.Clean(u.HomeDir) != filepath.Clean(home) {
		return ""
	}
	return u.Username
}

// Plain claude uses the bare service. With CLAUDE_CONFIG_DIR set, Claude
// Code appends the first eight hex digits of the directory's SHA-256.
func claudeKeychainService(dir string, isDefault bool) string {
	const service = "Claude Code-credentials"
	if isDefault {
		return service
	}
	sum := sha256.Sum256([]byte(dir))
	return fmt.Sprintf("%s-%x", service, sum[:4])
}

func claudeKeychainCommand(ctx context.Context, username, service string) *exec.Cmd {
	return exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-a", username, "-s", service)
}

// ClaudeKeychainProbe checks only for the presence of a host account's item.
// All lookups in a list share a deadline. Off macOS or with an alternate
// home the probe is nil and callers only check files.
func ClaudeKeychainProbe(ctx context.Context) (func(string, bool) bool, context.CancelFunc) {
	home, _ := os.UserHomeDir()
	username := claudeKeychainUser(home)
	if username == "" {
		return nil, func() {}
	}
	return newClaudeKeychainProbe(ctx, username, (*exec.Cmd).Run)
}

func newClaudeKeychainProbe(ctx context.Context, username string, run func(*exec.Cmd) error) (func(string, bool) bool, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	return func(dir string, isDefault bool) bool {
		if ctx.Err() != nil {
			return false
		}
		// Without -w or -g security only looks up metadata. Discard both streams.
		return run(claudeKeychainCommand(ctx, username, claudeKeychainService(dir, isDefault))) == nil
	}, cancel
}

func readClaudeKeychain(ctx context.Context, username, service string, keychains ...string) ([]byte, error) {
	cmd := claudeKeychainCommand(ctx, username, service)
	cmd.Args = append(cmd.Args, "-w")
	cmd.Args = append(cmd.Args, keychains...)
	data, err := cmd.Output()
	var exit *exec.ExitError
	// errSecItemNotFound (-25300) as an eight-bit exit status.
	if errors.As(err, &exit) && exit.ExitCode() == 44 {
		return nil, errClaudeNotSignedIn
	}
	return data, err
}
