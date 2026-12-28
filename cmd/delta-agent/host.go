package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/runtimebackend"
	"deltaagent.app/delta-agent/internal/termhost"
)

// runHost runs the built-in terminal host, or reports on or stops one.
//
//	delta-agent host [--socket PATH] [--rows N] [--cols N]   serve (normally started by `delta-agent serve`)
//	delta-agent host status                                   is it running, and where
//	delta-agent host stop                                     hang up every pane and exit
func runHost(args []string) {
	action := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("host", flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file (for the default socket and size)")
	socket := fs.String("socket", "", "unix socket to serve (default [runtime] host_socket)")
	rows := fs.Int("rows", 0, "terminal rows (default [runtime] host_rows or 40)")
	cols := fs.Int("cols", 0, "terminal columns (default [runtime] host_cols or 120)")
	level := fs.String("log-level", "info", "log level")
	_ = fs.Parse(args)

	if *socket == "" || *rows == 0 || *cols == 0 {
		cfg, err := config.Load(*cfgPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "load config:", err)
			os.Exit(1)
		}
		if *socket == "" {
			*socket = cfg.Runtime.HostSocket
		}
		if *rows == 0 {
			*rows = cfg.Runtime.HostRows
		}
		if *cols == 0 {
			*cols = cfg.Runtime.HostCols
		}
	}

	switch action {
	case "serve":
		logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel(*level)}))
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		// The host is detached; a hangup is never a reason to end the agents.
		signal.Ignore(syscall.SIGHUP)
		err := termhost.Run(ctx, termhost.Options{
			Socket: *socket, Rows: *rows, Cols: *cols, Version: version, Logger: logger,
			Build: buildid.Self(version),
		})
		if err != nil {
			logger.Error("terminal host", "err", err)
			os.Exit(1)
		}
	case "status":
		os.Exit(hostStatus(*socket))
	case "stop":
		os.Exit(hostStop(*socket))
	default:
		fmt.Fprintf(os.Stderr, "unknown host command %q (serve, status, stop)\n", action)
		os.Exit(2)
	}
}

// hostStatus pings the host and prints its version and pid.
func hostStatus(socket string) int {
	pid := termhost.PID(socket)
	if _, err := os.Stat(socket); err != nil && pid <= 0 {
		fmt.Printf("terminal host not running (socket %s)\n", socket)
		return 1
	}
	c, err := herdr.New(herdr.Config{Socket: socket, Protocol: termhost.Protocol, StartTimeout: 2 * time.Second})
	if err != nil {
		fmt.Printf("terminal host not reachable (socket %s, pid %d): %v\n", socket, pid, err)
		return 1
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	pong, err := c.Ping(ctx)
	if err != nil {
		fmt.Printf("terminal host at %s does not answer: %v\n", socket, err)
		return 1
	}
	agents, _ := c.AgentList(ctx)
	host, reported := buildid.FromCapabilities(pong.Version, pong.Capabilities)
	fmt.Printf("terminal host %s running (pid %d, protocol %d, socket %s, %d agent(s)%s)\n",
		pong.Version, pid, pong.Protocol, socket, len(agents), startedText(host.Started))
	if buildid.Compare(buildid.Self(version), host, reported) != buildid.Current {
		fmt.Printf("it does not run this build (%s): `delta-agent doctor` says more\n", version)
	}
	return 0
}

// hostStop asks the host to exit. Every pane is hung up, so every agent in
// it ends.
func hostStop(socket string) int {
	pid := termhost.PID(socket)
	if pid <= 0 {
		fmt.Printf("terminal host not running (socket %s)\n", socket)
		return 0
	}
	if err := terminate(pid); err != nil {
		fmt.Fprintf(os.Stderr, "stop terminal host (pid %d): %v\n", pid, err)
		return 1
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if termhost.PID(socket) <= 0 {
			fmt.Printf("terminal host stopped (pid %d)\n", pid)
			return 0
		}
		time.Sleep(100 * time.Millisecond)
	}
	fmt.Fprintf(os.Stderr, "terminal host (pid %d) did not stop within 10s\n", pid)
	return 1
}

// runtimeClientConfig is the client configuration for the configured
// backend. It lives in internal/runtimebackend so the orchestrator can build
// the same configuration when Settings switches backends live.
func runtimeClientConfig(cfg config.Config) (herdr.Config, error) {
	return runtimebackend.ClientConfig(cfg)
}

// backendName names the runtime in logs and messages.
func backendName(cfg config.Config) string {
	return runtimebackend.Name(cfg)
}
