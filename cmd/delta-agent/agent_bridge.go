package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"deltaagent.app/delta-agent/internal/agentbridge"
)

// agentBridgeCommand is the internal subcommand the server types into the
// pane of a task whose agent runs over structured messages. It is not meant to
// be run by hand.
const agentBridgeCommand = agentbridge.Subcommand

func runAgentBridge(args []string) {
	fs := flag.NewFlagSet(agentBridgeCommand, flag.ExitOnError)
	path := fs.String("spec", "", "the description the server wrote")
	_ = fs.Parse(args)
	if *path == "" || fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "delta-agent codex-bridge --spec FILE (internal: the server starts it in a task's pane)")
		os.Exit(2)
	}
	// The pane closing (SIGHUP) ends the agent; Ctrl-C typed in it does not.
	signal.Ignore(os.Interrupt)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGTERM)
	defer stop()
	if err := agentbridge.RunFile(ctx, *path, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "agent bridge:", err)
		os.Exit(1)
	}
}
