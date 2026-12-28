package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/instancelock"
	"deltaagent.app/delta-agent/internal/store"
)

func runDB(args []string) {
	if len(args) == 0 {
		dbUsage(os.Stderr)
		os.Exit(2)
	}
	switch args[0] {
	case "compact":
		runDBCompact(args[1:])
	case "help", "-h", "--help":
		dbUsage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "delta-agent db: unknown subcommand %q (delta-agent db help lists them)\n", args[0])
		os.Exit(2)
	}
}

func dbUsage(w io.Writer) {
	fmt.Fprint(w, `usage: delta-agent db compact [--config PATH]

Shrink the database file after deletions freed pages inside it: VACUUM INTO a
copy beside the database, check the copy's integrity and search indexes, then
swap it in. The server must be stopped first; nothing else is stopped.

The replaced file is kept as <db>.pre-compact until the next server start
opens the compacted database successfully.
`)
}

func runDBCompact(args []string) {
	fs := flag.NewFlagSet("db compact", flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file")
	fs.Usage = func() { dbUsage(fs.Output()) }
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "db compact: unexpected argument %q\n", fs.Arg(0))
		os.Exit(2)
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "db compact: %v\n", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := compactDatabase(ctx, cfg, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "db compact: %v\n", err)
		os.Exit(1)
	}
}

// compactDatabase takes the database lock, compacts the database at
// cfg.Server.DB and reports what changed. It refuses while a server holds the
// lock: compaction replaces the file, which must not happen under the
// running server's open connection.
func compactDatabase(ctx context.Context, cfg config.Config, w io.Writer) error {
	locks, err := instancelock.AcquireDatabase(cfg)
	if err != nil {
		if errors.Is(err, instancelock.ErrLocked) {
			return fmt.Errorf("a Delta Agent server%s is using %s: stop it first and run this again. "+
				"Compaction swaps the database file and must not touch a running server's connection; "+
				"stopping the server leaves agents running in herdr or the terminal host; compact stops nothing",
				lockHolder(cfg.Server.DB+".lock"), cfg.Server.DB)
		}
		return err
	}
	defer locks.Release()

	res, err := store.Compact(ctx, cfg.Server.DB)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "OK    compacted %s (schema %d)\n", cfg.Server.DB, res.SchemaVersion)
	fmt.Fprintf(w, "      %s -> %s (%s freed; %s of free pages before)\n",
		humanBytes(res.BeforeBytes), humanBytes(res.AfterBytes),
		humanBytes(max(res.BeforeBytes-res.AfterBytes, 0)), humanBytes(res.Before.FreeBytes))
	for _, warn := range res.Warnings {
		fmt.Fprintf(w, "WARN  %s\n", warn)
	}
	if res.OldPath != "" {
		fmt.Fprintf(w, "      old database kept at %s until the next server start removes it\n", res.OldPath)
	}
	fmt.Fprintln(w, "Start the server again: delta-agent serve")
	return nil
}
