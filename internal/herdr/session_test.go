package herdr

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSocketPath(t *testing.T) {
	xdg := t.TempDir()
	home := t.TempDir()

	cases := []struct {
		name    string
		xdg     string
		home    string
		session string
		want    string
		wantErr bool
	}{
		{
			name:    "default session under xdg",
			xdg:     xdg,
			home:    home,
			session: "default",
			want:    filepath.Join(xdg, "herdr", "herdr.sock"),
		},
		{
			name:    "empty session means default",
			xdg:     xdg,
			home:    home,
			session: "",
			want:    filepath.Join(xdg, "herdr", "herdr.sock"),
		},
		{
			name:    "named session under xdg",
			xdg:     xdg,
			home:    home,
			session: "platform",
			want:    filepath.Join(xdg, "herdr", "sessions", "platform", "herdr.sock"),
		},
		{
			name:    "home fallback without xdg",
			xdg:     "",
			home:    home,
			session: "platform",
			want:    filepath.Join(home, ".config", "herdr", "sessions", "platform", "herdr.sock"),
		},
		{
			name:    "home fallback default session",
			xdg:     "",
			home:    home,
			session: "default",
			want:    filepath.Join(home, ".config", "herdr", "herdr.sock"),
		},
		{
			name:    "reject path separator",
			xdg:     xdg,
			home:    home,
			session: "a/b",
			wantErr: true,
		},
		{
			name:    "reject dot dot",
			xdg:     xdg,
			home:    home,
			session: "..",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", tc.xdg)
			t.Setenv("HOME", tc.home)
			got, err := SocketPath(tc.session)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("SocketPath(%q) = %q, want error", tc.session, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("SocketPath(%q): %v", tc.session, err)
			}
			if got != tc.want {
				t.Fatalf("SocketPath(%q) = %q, want %q", tc.session, got, tc.want)
			}
		})
	}
}

func TestConfigDefaults(t *testing.T) {
	cfg := Config{}.withDefaults()
	if cfg.Session != "delta-agent" {
		t.Errorf("Session = %q, want platform", cfg.Session)
	}
	if cfg.Binary != "herdr" {
		t.Errorf("Binary = %q, want herdr", cfg.Binary)
	}
	if cfg.Protocol != 22 {
		t.Errorf("Protocol = %d, want 22", cfg.Protocol)
	}
	if cfg.StartTimeout != 5*time.Second {
		t.Errorf("StartTimeout = %v, want 5s", cfg.StartTimeout)
	}
	if cfg.CallTimeout != 30*time.Second {
		t.Errorf("CallTimeout = %v, want 30s", cfg.CallTimeout)
	}
}

func TestEnsureSessionReusesRunningServer(t *testing.T) {
	srv := newFakeServer(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := EnsureSession(ctx, Config{
		Socket:       srv.socket,
		Session:      "platform",
		Protocol:     22,
		StartTimeout: time.Second,
	}); err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	waitRequest(t, srv, "ping")
}

func TestEnsureSessionProtocolMismatch(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "ping" {
			fc.respond(req.ID, pongPayload(23))
			return true
		}
		return false
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := EnsureSession(ctx, Config{
		Socket:       srv.socket,
		Session:      "platform",
		Protocol:     22,
		StartTimeout: time.Second,
	})
	if err == nil {
		t.Fatal("expected a protocol mismatch error")
	}
	if !strings.Contains(err.Error(), "22") || !strings.Contains(err.Error(), "23") {
		t.Fatalf("error %q does not name both protocols", err)
	}
}

func TestEnsureSessionMissingBinary(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "absent.sock")
	err := EnsureSession(context.Background(), Config{
		Socket:       socket,
		Session:      "platform",
		Binary:       "herdr-binary-that-does-not-exist",
		StartTimeout: 200 * time.Millisecond,
	})
	if err == nil {
		t.Fatal("expected an error for a missing binary")
	}
	if !strings.Contains(err.Error(), "find binary") {
		t.Fatalf("error = %v, want a find binary error", err)
	}
	var missing *BinaryError
	if !errors.As(err, &missing) || missing.Binary != "herdr-binary-that-does-not-exist" || !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("error = %#v, want a *BinaryError wrapping exec.ErrNotFound", err)
	}
}

func TestServerArgs(t *testing.T) {
	cases := []struct {
		name    string
		remote  string
		session string
		want    string
	}{
		{"local default", "", "platform", "--session platform server"},
		{"named local", "", "work", "--session work server"},
		{"remote experimental", "devbox.tailnet", "platform", "--remote devbox.tailnet --session platform server"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(serverArgs(tc.remote, tc.session), " ")
			if got != tc.want {
				t.Fatalf("serverArgs(%q, %q) = %q, want %q", tc.remote, tc.session, got, tc.want)
			}
		})
	}
}

func TestSessionLogPath(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}

	got, err := sessionLogPath("platform")
	if err != nil {
		t.Fatalf("sessionLogPath: %v", err)
	}
	want := filepath.Join(cache, "platform", "herdr-platform.log")
	if got != want {
		t.Fatalf("sessionLogPath = %q, want %q", got, want)
	}
}

// TestEnsureSessionUsesExplicitSocket proves that an explicit socket wins over
// session-name derivation.
func TestEnsureSessionUsesExplicitSocket(t *testing.T) {
	srv := newFakeServer(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := EnsureSession(ctx, Config{
		Socket:       srv.socket,
		Session:      "anything",
		Protocol:     22,
		StartTimeout: 500 * time.Millisecond,
	}); err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	waitRequest(t, srv, "ping")
}

// staleSocketFile leaves a unix socket file nobody listens on, as a crashed
// server does.
func staleSocketFile(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()
	if _, err := os.Stat(socket); err != nil {
		t.Fatalf("stale socket file missing: %v", err)
	}
	return socket
}

func TestEnsureSessionReplacesStaleSocket(t *testing.T) {
	socket := staleSocketFile(t)
	logPath := filepath.Join(filepath.Dir(socket), "server.log")
	err := EnsureSession(context.Background(), Config{
		Socket:             socket,
		Session:            "host",
		Binary:             "/bin/sh",
		ServerArgs:         []string{"-c", "echo started-with-server-args"},
		LogPath:            logPath,
		ReplaceStaleSocket: true,
		StartTimeout:       300 * time.Millisecond,
	})
	// The stand-in server never listens, so the wait fails; what matters is
	// that a server was started with ServerArgs and logged to LogPath.
	if err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Fatalf("err = %v, want a not-ready error after a start", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		data, _ := os.ReadFile(logPath)
		if strings.Contains(string(data), "started-with-server-args") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("server log %s = %q, want the ServerArgs output", logPath, data)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestEnsureSessionKeepsStaleSocketByDefault(t *testing.T) {
	socket := staleSocketFile(t)
	logPath := filepath.Join(filepath.Dir(socket), "server.log")
	err := EnsureSession(context.Background(), Config{
		Socket:       socket,
		Session:      "platform",
		Binary:       "/bin/sh",
		ServerArgs:   []string{"-c", "echo should-not-run"},
		LogPath:      logPath,
		StartTimeout: 200 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "running but not ready") {
		t.Fatalf("err = %v, want running-but-not-ready", err)
	}
	if _, err := os.Stat(logPath); err == nil {
		t.Fatal("a server was started although ReplaceStaleSocket is off")
	}
}
