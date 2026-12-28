package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/runner"
)

// runRunner runs this machine as a remote runner of a Delta Agent server.
//
//	DELTA_AGENT_RUNNER_TOKEN=plr_… delta-agent runner --server URL [--name NAME]
//	delta-agent runner --server URL --token-file PATH
//
// The token is never taken from the command line, where every user of the
// machine could read it in the process list.
func runRunner(args []string) {
	fs := flag.NewFlagSet("runner", flag.ExitOnError)
	server := fs.String("server", "", "the server's address, http(s)://host[:port] (required)")
	name := fs.String("name", "", "this runner's name, shown beside the server's own (default the host name)")
	tokenFile := fs.String("token-file", "", "read the runner token from this file instead of "+runner.TokenEnv)
	dataDir := fs.String("data-dir", "", "the runner's data directory: terminal host, worktrees (default $XDG_DATA_HOME/delta-agent-runner)")
	backend := fs.String("backend", config.BackendDirect, "terminal runtime: direct (the built-in host) or herdr")
	session := fs.String("herdr-session", "", "herdr session to use with --backend herdr (default delta-agent)")
	level := fs.String("log-level", "info", "debug|info|warn|error")
	format := fs.String("log-format", "text", "text|json")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: %s=plr_… delta-agent runner --server URL [flags]\n\n", runner.TokenEnv)
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)

	logger, err := newLogger(*format, logLevel(*level))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	token, err := runnerToken(*tokenFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *name == "" {
		*name, _ = os.Hostname()
	}
	r, err := runner.New(runner.Options{
		ServerURL:    *server,
		Token:        token,
		Name:         *name,
		DataDir:      *dataDir,
		Backend:      *backend,
		HerdrSession: *session,
		Version:      version,
		Build:        buildid.Self(version).ID,
		Logger:       logger,
	})
	if err != nil {
		logger.Error("runner", "err", err)
		os.Exit(1)
	}
	defer r.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := r.Run(ctx); err != nil {
		logger.Error("runner", "err", err)
		r.Close()
		os.Exit(1)
	}
}

// runnerToken reads the token from a file or the environment, and removes
// it from the environment either way: the terminal host and every agent it
// starts inherit this process's environment.
func runnerToken(file string) (string, error) {
	env := strings.TrimSpace(os.Getenv(runner.TokenEnv))
	clearTaskEnv()
	if file != "" {
		data, err := os.ReadFile(config.Expand(file))
		if err != nil {
			return "", fmt.Errorf("read the runner token: %w", err)
		}
		return strings.TrimSpace(string(data)), nil
	}
	if env == "" {
		return "", fmt.Errorf("set %s to the runner's token (Settings › Runners shows it once), or pass --token-file", runner.TokenEnv)
	}
	return env, nil
}
