package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"sort"
	"syscall"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
)

// runScrub is `delta-agent secrets scrub` (and its older spelling `platform
// doctor --mask-messages`): it masks secret and connection values, and text
// shaped like a credential, in older text stored before Delta Agent masked it:
// messages, artifacts and their history, issues and comments,
// memories, learnings, check output, webhook deliveries and the timeline. It
// refreshes their search rows and records the counts on the timeline. It can
// run beside the server: it only rewrites existing rows, and the server masks
// new text itself.
func runScrub(cfg config.Config, dryRun bool, key orchestrator.OfflineKey) error {
	st, err := store.Open(cfg.Server.DB, storeOptions(cfg, nil)...)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = st.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	return scrubStoredText(ctx, cfg, st, log, dryRun, key, os.Stdout)
}

// scrubStoredText runs the pass and prints counts per table and project. It
// never prints a value. No backup is taken: a fresh copy would hold the very
// values the pass removes. key opens a locked secrets key: the operator
// token, or an admin's name and password.
func scrubStoredText(ctx context.Context, cfg config.Config, st *store.Store, log *slog.Logger, dryRun bool, key orchestrator.OfflineKey, w io.Writer) error {
	fmt.Fprintln(w, "\nMasking secret values and credentials in stored text")
	rep, err := orchestrator.ScrubStoredTextOffline(ctx, cfg, st, log, dryRun, key)
	if errors.Is(err, orchestrator.ErrSecretsLocked) {
		return fmt.Errorf("%w; %s", err, lockedKeyAdvice(ctx, cfg, st))
	}
	verb := "masked"
	if dryRun {
		verb = "to mask"
	}
	for _, t := range rep.Tables {
		if t.Masked > 0 {
			fmt.Fprintf(w, "FIX   %-19s %d of %d row(s) %s\n", t.Table, t.Masked, t.Scanned, verb)
		} else {
			fmt.Fprintf(w, "OK    %-19s %d row(s), none hold a value\n", t.Table, t.Scanned)
		}
	}
	pids := make([]string, 0, len(rep.Projects))
	for pid := range rep.Projects {
		pids = append(pids, pid)
	}
	sort.Strings(pids)
	for _, pid := range pids {
		n := rep.Projects[pid]
		label := pid
		if label == "" {
			label = "(unfiled or deleted tasks)"
		} else if proj, perr := st.GetProject(ctx, pid); perr == nil && proj.Name != "" {
			label = fmt.Sprintf("%s (%s)", proj.Name, pid)
		}
		fmt.Fprintf(w, "INFO  %s: %d row(s) %s\n", label, n, verb)
	}
	if err != nil {
		if !dryRun && rep.Masked > 0 {
			return fmt.Errorf("masked %d row(s) before failing; run again to finish: %w", rep.Masked, err)
		}
		return err
	}
	switch {
	case rep.Masked == 0:
		fmt.Fprintf(w, "OK    nothing to mask (%d row(s) checked)\n", rep.Scanned)
	case dryRun:
		fmt.Fprintf(w, "INFO  dry run: %d row(s) would be masked; nothing written\n", rep.Masked)
	default:
		fmt.Fprintf(w, "OK    masked %d row(s) and refreshed their search entries; counts are on the timeline\n", rep.Masked)
	}
	fmt.Fprintln(w, "NOTE  backups and exports made before this pass still contain the values")
	return nil
}

// lockedKeyAdvice says what opens cfg's locked secrets key: admins'
// passwords alone for one locked under accounts without token_sha256,
// the operator token, or either when admins hold slots too. A
// passkey opens it in a browser only, so never here.
// Under accounts without token_sha256 a token opens nothing, as on the
// server: config.toml would hold it.
func lockedKeyAdvice(ctx context.Context, cfg config.Config, st *store.Store) string {
	const token, user = "pass the operator token with --token-stdin", "give an admin's name with --user and their password on stdin"
	path, err := orchestrator.SecretsKeyPath(cfg)
	if err != nil {
		return token
	}
	info, err := secretbox.Describe(path)
	switch {
	case err != nil || info.State != secretbox.KeyLocked:
		return token
	case !info.Token && info.Count(secretbox.SlotPassword) == 0:
		return "only an admin's passkey opens it, and that takes a browser: sign in with the passkey, " +
			"let an admin's password open the key too by signing in with it, then " + user
	case !info.Token:
		return "only admins' passwords open it: " + user
	}
	if n, _, err := st.CountUsers(ctx); err == nil && n > 0 && cfg.Server.TokenSHA256 == "" {
		return user + "; the operator token opens it here only once [server] token_sha256 holds its SHA-256"
	}
	if info.Count(secretbox.SlotPassword) > 0 {
		return token + ", or " + user
	}
	return token
}
