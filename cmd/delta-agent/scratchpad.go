package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"deltaagent.app/delta-agent/internal/scratchpad"
)

// scratchpadCleanCommand is the internal subcommand the server starts as a
// separate agent user to clean that user's Claude scratchpads. It is not
// meant to be run by hand: it reads one JSON request on stdin and writes one
// JSON result on stdout.
const scratchpadCleanCommand = "scratchpad-clean"

// scratchpadCleanTimeout keeps a stray child from outliving the server's own
// cleanup deadline.
const scratchpadCleanTimeout = 60 * time.Second

func runScratchpadClean(args []string) {
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "delta-agent scratchpad-clean takes no arguments (internal: request on stdin)")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, scratchpadCleanTimeout)
	defer cancel()
	if err := scratchpad.DefaultCleaner().ServeRemote(ctx, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
