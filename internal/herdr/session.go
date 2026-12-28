package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// SocketPath returns the unix socket path for a Herdr session.
//
// The default session ("default" or an empty name) lives at
// $XDG_CONFIG_HOME/herdr/herdr.sock, falling back to
// ~/.config/herdr/herdr.sock. Named sessions live at
// <config-dir>/herdr/sessions/<name>/herdr.sock.
func SocketPath(session string) (string, error) {
	if err := validateSession(session); err != nil {
		return "", err
	}
	// herdr uses XDG on macOS, where os.UserConfigDir points at
	// Library/Application Support instead.
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("herdr: resolve config directory: %w", err)
		}
		dir = filepath.Join(home, ".config")
	}
	if session == "" || session == "default" {
		return filepath.Join(dir, "herdr", "herdr.sock"), nil
	}
	return filepath.Join(dir, "herdr", "sessions", session, "herdr.sock"), nil
}

// EnsureSession makes a Herdr session available, starting a headless server
// when necessary.
//
// An already-running server is reused. When the socket is missing, the client
// starts "herdr --session <name> server" (or, when Config.Remote is set,
// "herdr --remote <target> --session <name> server"; Config.ServerArgs
// replaces either) detached in its own session, with output appended to
// Config.LogPath or <user-cache-dir>/platform/herdr-<session>.log, and waits up to
// Config.StartTimeout for the socket and a successful protocol-checked ping.
// EnsureSession never stops or kills a server, even when ctx is cancelled while
// waiting.
func EnsureSession(ctx context.Context, cfg Config) error {
	cfg = cfg.withDefaults()
	if err := validateSession(cfg.Session); err != nil {
		return err
	}

	socket := cfg.Socket
	if socket == "" {
		var err error
		socket, err = SocketPath(cfg.Session)
		if err != nil {
			return err
		}
	}
	deadline := time.Now().Add(cfg.StartTimeout)

	if _, err := os.Stat(socket); err == nil {
		// A server is (or should be) running: wait for it to answer. Do not
		// spawn a second one for the same session, unless the socket is a
		// dead server's leftover and the server knows how to replace it.
		if !cfg.ReplaceStaleSocket || !staleSocket(ctx, socket) {
			if err := waitForServer(ctx, socket, cfg, deadline); err != nil {
				return fmt.Errorf("herdr: session %q is running but not ready: %w", cfg.Session, err)
			}
			return nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("herdr: stat socket %s: %w", socket, err)
	}

	bin, err := exec.LookPath(cfg.Binary)
	if err != nil {
		return &BinaryError{Binary: cfg.Binary, Err: err}
	}
	startErr := startServer(cfg, bin)
	if err := waitForServer(ctx, socket, cfg, deadline); err != nil {
		if startErr != nil {
			return fmt.Errorf("herdr: start session %q: %w (while waiting for %s: %v)",
				cfg.Session, startErr, socket, err)
		}
		return fmt.Errorf("herdr: session %q did not become ready: %w", cfg.Session, err)
	}
	return nil
}

func validateSession(session string) error {
	if session == "" {
		return nil
	}
	if session == "." || session == ".." || strings.ContainsAny(session, "/\\\x00") {
		return fmt.Errorf("herdr: invalid session name %q", session)
	}
	return nil
}

// staleSocket reports whether socket refuses connections: the file exists
// but no server listens on it.
func staleSocket(ctx context.Context, socket string) bool {
	d := net.Dialer{Timeout: 500 * time.Millisecond}
	conn, err := d.DialContext(ctx, "unix", socket)
	if err == nil {
		_ = conn.Close()
		return false
	}
	return errors.Is(err, syscall.ECONNREFUSED)
}

// startServer launches the headless server in a new session. The child is
// deliberately not tied to ctx: cancelling the wait must never kill a server.
func startServer(cfg Config, bin string) error {
	logPath := cfg.LogPath
	if logPath == "" {
		var err error
		logPath, err = sessionLogPath(cfg.Session)
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return fmt.Errorf("herdr: create log directory: %w", err)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("herdr: open server log %s: %w", logPath, err)
	}
	defer logFile.Close()

	args := cfg.ServerArgs
	if len(args) == 0 {
		args = serverArgs(cfg.Remote, cfg.Session)
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = detachedSysProcAttr()
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// serverArgs builds the headless server argv. Remote is experimental and is
// deliberately absent unless configured, so the default command is exactly the
// Phase 1 form.
func serverArgs(remote, session string) []string {
	args := make([]string, 0, 5)
	if remote != "" {
		args = append(args, "--remote", remote)
	}
	return append(args, "--session", session, "server")
}

// SessionLogPath is where a herdr server Delta Agent starts for session writes
// its log. A server started some other way logs wherever that chose.
func SessionLogPath(session string) (string, error) { return sessionLogPath(session) }

func sessionLogPath(session string) (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("herdr: resolve cache directory: %w", err)
	}
	name := session
	if name == "" {
		name = "default"
	}
	name = strings.NewReplacer("/", "_", "\\", "_", "\x00", "_").Replace(name)
	return filepath.Join(dir, "platform", "herdr-"+name+".log"), nil
}

// waitForServer polls the socket until a protocol-checked ping succeeds or the
// deadline passes.
func waitForServer(ctx context.Context, socket string, cfg Config, deadline time.Time) error {
	var lastErr error
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if lastErr != nil {
				return fmt.Errorf("no response from %s within the start timeout: %w", socket, lastErr)
			}
			return fmt.Errorf("no response from %s within the start timeout", socket)
		}

		attempt := remaining
		if attempt > 500*time.Millisecond {
			attempt = 500 * time.Millisecond
		}
		pong, err := probe(ctx, socket, attempt)
		if err == nil {
			return cfg.checkProtocol(pong)
		}
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			return err
		}
		lastErr = err

		sleep := 50 * time.Millisecond
		if remaining < sleep {
			sleep = remaining
		}
		timer := time.NewTimer(sleep)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// probe opens a throwaway connection, pings it, and returns the pong.
func probe(ctx context.Context, socket string, timeout time.Duration) (*Pong, error) {
	if timeout <= 0 {
		timeout = 250 * time.Millisecond
	}
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return nil, err
	}

	line, err := json.Marshal(wireRequest{
		ID:     "probe",
		Method: "ping",
		Params: json.RawMessage(`{}`),
	})
	if err != nil {
		return nil, err
	}
	line = append(line, '\n')
	if _, err := conn.Write(line); err != nil {
		return nil, err
	}

	br := bufio.NewReader(conn)
	frameLine, err := br.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var frame wireFrame
	if err := json.Unmarshal(frameLine, &frame); err != nil {
		return nil, fmt.Errorf("decode ping response: %w", err)
	}
	if frame.Error != nil {
		return nil, &APIError{Code: frame.Error.Code, Message: frame.Error.Message}
	}
	var res pongResult
	if err := json.Unmarshal(frame.Result, &res); err != nil {
		return nil, fmt.Errorf("decode ping result: %w", err)
	}
	if res.Type != "pong" {
		return nil, fmt.Errorf("unexpected ping response type %q", res.Type)
	}
	return &Pong{Version: res.Version, Protocol: res.Protocol, Capabilities: res.Capabilities}, nil
}
