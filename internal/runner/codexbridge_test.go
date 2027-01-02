//go:build unix

package runner

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/codexbridge"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
)

func TestCodexBridgeStream(t *testing.T) {
	dir, err := os.MkdirTemp("", "cxb") // a socket path has to be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.MkdirAll(filepath.Join(dir, codexbridge.Dir), 0o700); err != nil {
		t.Fatal(err)
	}
	r := &Runner{opts: Options{DataDir: dir}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+runnerapi.PathCodexBridge, r.codexBridge)
	a, b := tcpPair(t)
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	go func() { _ = tunnel.Serve(ctx, a, mux) }()
	peer := tunnel.NewPeer(b)
	t.Cleanup(func() { _ = peer.Close() })

	live := codexbridge.FilesOf(dir, "run_live").Socket
	ln, err := net.Listen("unix", live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		line, _ := bufio.NewReader(conn).ReadString('\n')
		_, _ = io.WriteString(conn, "got "+line)
	}()
	conn, err := peer.Stream(ctx, runnerapi.CodexBridgePath("run_live"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "hello\n"); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(conn); err != nil || string(got) != "got hello\n" {
		t.Fatalf("stream = %q, %v", got, err)
	}

	// A socket nobody listens on any more is as gone as none at all.
	dead, err := net.ListenUnix("unix", &net.UnixAddr{Name: codexbridge.FilesOf(dir, "run_dead").Socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	dead.SetUnlinkOnClose(false)
	_ = dead.Close()
	for key, want := range map[string]int{
		"run_none": http.StatusGone, "run_dead": http.StatusGone,
		"": http.StatusBadRequest, "../bridge/run_live": http.StatusBadRequest, live: http.StatusBadRequest,
	} {
		_, err := peer.Stream(ctx, runnerapi.CodexBridgePath(key))
		var refused *tunnel.StreamError
		if !errors.As(err, &refused) || refused.Status != want {
			t.Errorf("stream of %q: %v, want status %d", key, err, want)
		}
	}
}

func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	a, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	return a, b
}

// An agent driven over messages gets a container without a terminal, which
// would garble them.
func TestContainerStdinOnly(t *testing.T) {
	newFakeEngine(t, false)
	r := containerRunner(t, "http://127.0.0.1:1")
	for _, stdinOnly := range []bool{false, true} {
		var prep runnerapi.ContainerPrepareResponse
		if status := post(t, r, runnerapi.PathContainerPrepare, runnerapi.ContainerPrepareRequest{
			Policy: runnerapi.ContainerPolicy{Home: filepath.Join(t.TempDir(), "home"), Network: "host", Instance: "inst"},
			TaskID: "tsk_x", RunID: "run_x", AgentKind: "codex", Cwd: t.TempDir(), Name: "platform-run_x", StdinOnly: stdinOnly,
		}, &prep); status != http.StatusOK {
			t.Fatalf("prepare: %d", status)
		}
		if !slices.Contains(prep.Opts, "-i") || slices.Contains(prep.Opts, "-t") == stdinOnly {
			t.Errorf("stdin only %v: options %q", stdinOnly, prep.Opts)
		}
	}
}
