package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/instancelock"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
)

// runRestore is `delta-agent restore [BACKUP]`: without BACKUP it lists the
// copies in [storage] backup_dir; with one it puts that copy in place of the
// database.
func runRestore(args []string) {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file")
	force := fs.Bool("force", false, "restore even when tasks have agents running that the backup does not know")
	checkOnly := fs.Bool("check", false, "check the backup and say what a restore would do; change nothing")
	user := fs.String("user", "", "open a locked secrets key with this admin's password, read from stdin, to check it opens the backup's values")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `usage: delta-agent restore [--config PATH] [--check] [--force] [--user NAME] [BACKUP]

Without BACKUP, list the database copies in [storage] backup_dir.
With BACKUP (a path, or a file name in backup_dir), replace the database with
that copy. The server must be stopped first; nothing else is stopped, and the
current database is copied into backup_dir before it is replaced.
With --user, an admin's password (stdin) opens a locked secrets key, so the
restore can check that the key opens the backup's sealed values.

`)
		fs.PrintDefaults()
	}
	_ = fs.Parse(reorderFlags(args))
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "restore: %v\n", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch fs.NArg() {
	case 0:
		if err := listBackups(ctx, cfg, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "restore: %v\n", err)
			os.Exit(1)
		}
		return
	case 1:
	default:
		fs.Usage()
		os.Exit(2)
	}
	opts := restoreArgs{backup: fs.Arg(0), force: *force, checkOnly: *checkOnly, user: *user}
	if opts.user != "" {
		if opts.password, err = readAdminPassword(bufio.NewReader(os.Stdin), os.Stderr, isTerminal(os.Stdin), sttyEcho, opts.user); err != nil {
			fmt.Fprintf(os.Stderr, "restore: %v\n", err)
			os.Exit(1)
		}
	}
	if err := restore(ctx, cfg, opts, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "restore: %v\n", err)
		os.Exit(1)
	}
}

// reorderFlags moves flags ahead of the one positional argument, so
// `delta-agent restore FILE --force` works as well as `--force FILE`.
func reorderFlags(args []string) []string {
	flags := make([]string, 0, len(args))
	rest := make([]string, 0, 1)
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			rest = append(rest, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-"):
			flags = append(flags, a)
			if (a == "--config" || a == "-config" || a == "--user" || a == "-user") && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
		default:
			rest = append(rest, a)
		}
	}
	return append(flags, rest...)
}

type restoreArgs struct {
	backup    string
	force     bool
	checkOnly bool
	now       time.Time
	// user and password name an admin whose password opens a locked
	// secrets key, for the key check.
	user, password string
}

// listBackups prints the backup directory, newest first.
func listBackups(ctx context.Context, cfg config.Config, w io.Writer) error {
	backups, err := store.ListBackups(ctx, cfg.Storage.BackupDir)
	if err != nil {
		return err
	}
	known := store.SchemaVersion()
	fmt.Fprintf(w, "Backups in %s (this build runs schema %d and older):\n\n", cfg.Storage.BackupDir, known)
	if len(backups) == 0 {
		fmt.Fprintln(w, "  none yet: `delta-agent backup` or the daily schedule writes one, and every upgrade that migrates the database takes one first")
		return nil
	}
	for _, b := range backups {
		schema := "schema " + strconv.Itoa(b.SchemaVersion)
		switch {
		case b.Error != "":
			schema = "unreadable: " + b.Error
		case !b.Restorable:
			schema += ", too new for this build"
		}
		fmt.Fprintf(w, "  %s  %10s  %-9s  %s  (%s)\n", b.ModifiedAt.Local().Format("2006-01-02 15:04"),
			humanBytes(b.Bytes), b.Kind, b.Name, schema)
	}
	fmt.Fprintf(w, "\nStop the server, then: delta-agent restore FILE   (--check first to only check it)\n")
	return nil
}

// restore checks the backup, takes the database lock (refusing while a
// server holds it), replaces the database and says what to do next.
func restore(ctx context.Context, cfg config.Config, a restoreArgs, w io.Writer) error {
	backup, err := filepath.Abs(resolveBackup(cfg, a.backup))
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "Checking %s\n", backup)
	check, err := store.CheckBackup(ctx, backup)
	if err != nil {
		return err
	}
	known := store.SchemaVersion()
	fmt.Fprintf(w, "OK    a Delta Agent database at schema %d (this build: %d); integrity check passed\n", check.SchemaVersion, known)
	var box *secretbox.Box
	if a.user != "" {
		if box, err = restoreKey(ctx, cfg, backup, a.user, a.password); err != nil {
			return err
		}
		fmt.Fprintf(w, "OK    %s's password opens the secrets key\n", a.user)
	}

	locks, err := instancelock.AcquireDatabase(cfg)
	if err != nil {
		if !errors.Is(err, instancelock.ErrLocked) {
			return err
		}
		running := fmt.Sprintf("a Delta Agent server%s is using %s: stop it first and run this again. "+
			"Stopping the server leaves agents running in herdr or the terminal host; restore stops nothing",
			lockHolder(cfg.Server.DB+".lock"), cfg.Server.DB)
		if !a.checkOnly {
			return errors.New(running)
		}
		fmt.Fprintf(w, "WARN  %s\n", running)
	} else {
		defer locks.Release()
	}

	if a.checkOnly {
		return previewRestore(ctx, cfg, check, box, w)
	}

	res, err := store.Restore(ctx, store.RestoreOptions{
		Backup:    backup,
		DB:        cfg.Server.DB,
		BackupDir: cfg.Storage.BackupDir,
		Force:     a.force,
		Now:       a.now,
		Checked:   &check,
	})
	for _, warn := range res.Warnings {
		fmt.Fprintf(w, "WARN  %s\n", warn)
	}
	if err != nil {
		return err
	}
	switch {
	case res.Previous == "":
		fmt.Fprintf(w, "OK    there was no database at %s yet\n", cfg.Server.DB)
	case res.PreviousRaw:
		fmt.Fprintf(w, "OK    the replaced database was unreadable; its file was copied as it is to %s\n", res.Previous)
	case res.PreviousSchema > known:
		fmt.Fprintf(w, "OK    the replaced database (schema %d) was copied to %s; the build that wrote it can restore it\n", res.PreviousSchema, res.Previous)
	default:
		fmt.Fprintf(w, "OK    the replaced database (schema %d) was copied to %s; restore that to undo this\n", res.PreviousSchema, res.Previous)
	}
	fmt.Fprintf(w, "OK    restored %s to %s\n", backup, cfg.Server.DB)
	if len(res.Orphaned) > 0 {
		fmt.Fprintf(w, "WARN  --force: the server will close the workspaces of %d agent(s) the backup does not know when it starts\n", len(res.Orphaned))
	}

	fmt.Fprintln(w)
	fmt.Fprintln(w, "Everything the database holds is now as it was in the backup: tasks, conversation, issues,")
	fmt.Fprintln(w, "settings changed in the UI, the library. Worktrees, branches and artifact files on disk were not touched.")
	switch {
	case check.SchemaVersion >= known:
	case cfg.Storage.KeepMigrationBackups() > 0:
		fmt.Fprintf(w, "The next start migrates it from schema %d to %d, after copying it into %s.\n", check.SchemaVersion, known, cfg.Storage.BackupDir)
	default:
		fmt.Fprintf(w, "The next start migrates it from schema %d to %d ([storage] migration_backups = 0: without a copy).\n", check.SchemaVersion, known)
	}
	writeSecretsAdvice(w, cfg, check, box)
	fmt.Fprintln(w, "\nStart the server again: delta-agent serve")
	return nil
}

// restoreKey opens the locked secrets key with the slot of the admin
// username names, before anything changes: a refused password stops the
// restore. The account is read from the current database, whose accounts
// the key's slots follow, or from the backup when there is none yet.
func restoreKey(ctx context.Context, cfg config.Config, backup, username, password string) (*secretbox.Box, error) {
	keyPath, err := orchestrator.SecretsKeyPath(cfg)
	if err != nil {
		return nil, err
	}
	db := cfg.Server.DB
	if !fileExists(db) {
		db = backup
	}
	st, err := store.OpenReadOnlyBackup(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("open %s to find %s: %w", db, username, err)
	}
	defer func() { _ = st.Close() }()
	return orchestrator.OpenKeyAsAdmin(ctx, st, keyPath, username, password)
}

// previewRestore is --check: what a restore would do, with nothing changed.
func previewRestore(ctx context.Context, cfg config.Config, check store.BackupCheck, box *secretbox.Box, w io.Writer) error {
	if _, err := os.Stat(cfg.Server.DB); err == nil {
		fmt.Fprintf(w, "OK    %s would be copied into %s first\n", cfg.Server.DB, cfg.Storage.BackupDir)
		live, err := store.FileLiveRuns(ctx, cfg.Server.DB)
		if err != nil {
			fmt.Fprintf(w, "WARN  could not read which runs are live in the current database: %v\n", err)
		} else if orphaned := store.OrphanedRuns(live, check.LiveRuns); len(orphaned) > 0 {
			fmt.Fprintf(w, "WARN  %s\n", (&store.LiveRunsError{Runs: orphaned}).Error())
		}
	}
	writeSecretsAdvice(w, cfg, check, box)
	fmt.Fprintln(w, "\n--check: nothing was changed")
	return nil
}

// schemaStatus is doctor's schema line: the database's version against this
// build's, and what to do when the database is newer.
func schemaStatus(ctx context.Context, cfg config.Config) (string, *i18n.Msg) {
	known := strconv.Itoa(store.SchemaVersion())
	if !fileExists(cfg.Server.DB) {
		return msgSchemaNone.Say(i18n.Args{"build": known})
	}
	v, err := store.FileSchemaVersion(ctx, cfg.Server.DB)
	args := i18n.Args{"db": strconv.Itoa(v), "build": known, "dir": cfg.Storage.BackupDir}
	switch {
	case err != nil:
		return msgSchemaUnreadable.Say(i18n.Args{"error": err.Error()})
	case v > store.SchemaVersion():
		return msgSchemaNewer.Say(args)
	case v < store.SchemaVersion():
		return msgSchemaOlder.Say(args)
	default:
		return msgSchemaCurrent.Say(args)
	}
}

// storedSettingsWarning is doctor's line about stored settings it could not
// apply. On a database a newer build migrated they are that build's settings,
// not faulty ones. Either way doctor makes no outbound request, so its network
// lines say offline whatever the server's setting is.
func storedSettingsWarning(ctx context.Context, cfg config.Config, err error) string {
	const suppressed = "outbound probes are off for this run, and the network line says offline because of it"
	if v, verr := store.FileSchemaVersion(ctx, cfg.Server.DB); verr == nil && v > store.SchemaVersion() {
		return fmt.Sprintf("a newer Delta Agent stored settings this build does not know (%v); %s", err, suppressed)
	}
	return fmt.Sprintf("stored settings not applied (%v); %s", err, suppressed)
}

// The schema fact of doctor and Settings › Health.
var (
	msgSchemaNone = i18n.Define("server.health.fact.schema.none", "no database yet (this build: {build})",
		"Settings › Health, the database schema fact. {build} is the schema version this build knows, a number.")
	msgSchemaUnreadable = i18n.Define("server.health.fact.schema.unreadable", "unreadable ({error})",
		"Settings › Health, the database schema fact: its version could not be read. {error} is the raw error, in English.")
	msgSchemaNewer = i18n.Define("server.health.fact.schema.newer",
		"{db}, NEWER than this build's {build}: the server refuses to start; run the newer build, or `delta-agent restore` a backup",
		"Settings › Health, the database schema fact. {db} and {build} are schema version numbers. Keep the command in backticks as it is.")
	msgSchemaOlder = i18n.Define("server.health.fact.schema.older",
		"{db} (this build: {build}; the next start backs it up to {dir} and migrates it)",
		"Settings › Health, the database schema fact. {db} and {build} are schema version numbers; {dir} is a folder.")
	msgSchemaCurrent = i18n.Define("server.health.fact.schema.current", "{db} (current)",
		"Settings › Health, the database schema fact: the database is at this build's version. {db} is a number.")
)

// resolveBackup takes a path, or a bare file name in the backup directory.
func resolveBackup(cfg config.Config, arg string) string {
	arg = strings.TrimSpace(arg)
	if !strings.ContainsRune(arg, os.PathSeparator) && !fileExists(arg) {
		if candidate := filepath.Join(cfg.Storage.BackupDir, arg); fileExists(candidate) {
			return candidate
		}
	}
	return config.Expand(arg)
}

func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// lockHolder names the pid the lock file records, as " (pid N)", when that
// process is alive: the file keeps the pid of whoever took the lock last.
func lockHolder(lockPath string) string {
	raw, err := os.ReadFile(lockPath)
	if err != nil {
		return ""
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return ""
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return ""
	}
	if err := proc.Signal(syscall.Signal(0)); err != nil && !errors.Is(err, os.ErrPermission) {
		return ""
	}
	return fmt.Sprintf(" (pid %d)", pid)
}

// writeSecretsAdvice says whether the secrets key next to the database opens
// the backup's sealed values, and what to do when it does not. box is the
// locked key opened with an admin's password (--user), or nil.
func writeSecretsAdvice(w io.Writer, cfg config.Config, check store.BackupCheck, box *secretbox.Box) {
	keyPath, err := orchestrator.SecretsKeyPath(cfg)
	if err != nil {
		fmt.Fprintf(w, "WARN  secrets key: %v\n", err)
		return
	}
	n := check.SealedValues
	if n == 0 {
		fmt.Fprintf(w, "OK    the backup holds no connection or secret values, so %s does not matter for it\n", keyPath)
		return
	}
	values := countNoun(n, "sealed connection or secret value", "sealed connection or secret values")
	state, err := secretbox.Inspect(keyPath)
	if err != nil {
		fmt.Fprintf(w, "WARN  the backup holds %s, and %s cannot be read: %v\n", values, keyPath, err)
		return
	}
	switch state {
	case secretbox.KeyMissing:
		fmt.Fprintf(w, "WARN  the backup holds %s, and there is no secrets key at %s.\n"+
			"      They open only with the key that sealed them: copy that instance's secrets.key there before\n"+
			"      starting the server (a locked key also needs its operator token), or enter the values again\n"+
			"      under Settings > Connections and Secrets.\n", values, keyPath)
	case secretbox.KeyPlain:
		plain, err := secretbox.Load(keyPath, "")
		if err != nil {
			fmt.Fprintf(w, "WARN  the backup holds %s, and %s cannot be opened: %v\n", values, keyPath, err)
			return
		}
		writeKeyOpens(w, plain, keyPath, values, check)
	default:
		info, err := secretbox.Describe(keyPath)
		passwordsOnly := err == nil && !info.Token
		if box != nil {
			writeKeyOpens(w, box, keyPath, values, check)
		} else {
			fmt.Fprintf(w, "INFO  the backup holds %s. %s is locked, so this command cannot check that it\n"+
				"      opens them. If it is the key this instance had when the backup was taken, nothing needs doing;\n"+
				"      if it was replaced since, put the old one back before starting.\n", values, keyPath)
			if err == nil && info.Count(secretbox.SlotPassword) > 0 {
				fmt.Fprintln(w, "      To check it, run this again with --user NAME, an admin whose password opens the key,\n"+
					"      and give that password on stdin.")
			}
		}
		if passwordsOnly {
			fmt.Fprintln(w, "      Only admins' passwords and passkeys open it, each the one the admin had when their slot was\n"+
				"      made: an admin whose password changed after the backup sets it back to the newer one with\n"+
				"      `delta-agent user passwd NAME`, then signs in with it. A passkey added after the backup is gone.")
		}
	}
}

// writeKeyOpens says whether box, the key at keyPath, opens the backup's
// sealed values.
func writeKeyOpens(w io.Writer, box *secretbox.Box, keyPath, values string, check store.BackupCheck) {
	if _, err := box.Open(check.SealedSample); err == nil {
		fmt.Fprintf(w, "OK    %s opens the backup's %s\n", keyPath, values)
		return
	}
	fmt.Fprintf(w, "WARN  %s does not open the backup's %s: another key sealed them.\n"+
		"      Put the secrets.key from when the backup was taken at that path (keep the current file\n"+
		"      aside: it opens what was stored since), or enter the values again in Settings.\n", keyPath, values)
}

func countNoun(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
