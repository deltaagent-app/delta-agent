package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/store"
)

// artifactTimestamp keeps backup/export filenames sortable.
const artifactTimestamp = store.BackupTimestamp

// storeOptions opens the database the way the configuration asks: a copy
// before any migration goes to [storage] backup_dir, keeping the configured
// number. log reports the copy; nil reports it on stderr.
func storeOptions(cfg config.Config, log *slog.Logger) []store.OpenOption {
	if log == nil {
		log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}
	return []store.OpenOption{
		store.WithBackupDir(cfg.Storage.BackupDir),
		store.WithMigrationBackups(cfg.Storage.KeepMigrationBackups()),
		store.WithLogger(log),
	}
}

func runBackup(args []string) {
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file")
	out := fs.String("out", "", "output path (default: a compressed backup in backup_dir)")
	_ = fs.Parse(args)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "backup: %v\n", err)
		os.Exit(1)
	}
	path := *out
	explicit := path != ""
	if path == "" {
		path = filepath.Join(cfg.Storage.BackupDir, store.BackupFileName(time.Now(), ""))
	}
	path = config.Expand(path)

	// The copy is taken without migrating: a backup must not change the
	// database it copies, and a database a newer build migrated can still be
	// copied before it is replaced. The default and .zst outputs are
	// compressed archives without the search index; an explicit non-.zst
	// --out keeps the older raw SQLite copy for scripts that open it directly.
	ctx := context.Background()
	if explicit && !strings.HasSuffix(strings.ToLower(path), ".zst") {
		err = store.BackupFile(ctx, cfg.Server.DB, path)
	} else {
		err = store.BackupFileCompressed(ctx, cfg.Server.DB, path)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "backup: %v\n", err)
		os.Exit(1)
	}
	if removed, err := store.PruneManualBackups(cfg.Storage.BackupDir, cfg.Storage.KeepManualBackups()); err != nil {
		fmt.Fprintf(os.Stderr, "backup: prune older manual backups: %v\n", err)
	} else if len(removed) > 0 {
		for _, name := range removed {
			fmt.Fprintf(os.Stderr, "removed older manual backup %s\n", filepath.Join(cfg.Storage.BackupDir, name))
		}
	}
	fi, err := os.Stat(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "backup: stat %s: %v\n", path, err)
		os.Exit(1)
	}
	fmt.Printf("backup written to %s (%d bytes)\n", path, fi.Size())
}

func runExport(args []string) {
	fs := flag.NewFlagSet("export", flag.ExitOnError)
	cfgPath := fs.String("config", "", "configuration file")
	out := fs.String("out", "", "output JSON path, or - for stdout")
	_ = fs.Parse(args)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "export: %v\n", err)
		os.Exit(1)
	}
	st, err := store.Open(cfg.Server.DB, storeOptions(cfg, nil)...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "export: open database: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = st.Close() }()

	doc, err := st.Export(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "export: %v\n", err)
		os.Exit(1)
	}

	if *out == "-" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			fmt.Fprintf(os.Stderr, "export: write stdout: %v\n", err)
			os.Exit(1)
		}
		return
	}
	path := *out
	if path == "" {
		path = filepath.Join(cfg.Storage.BackupDir, "delta-agent-export-"+time.Now().UTC().Format(artifactTimestamp)+".json")
	}
	path = config.Expand(path)
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "export: create directory: %v\n", err)
			os.Exit(1)
		}
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "export: marshal: %v\n", err)
		os.Exit(1)
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "export: write %s: %v\n", path, err)
		os.Exit(1)
	}
	fmt.Printf("export written to %s (%d bytes)\n", path, len(raw))
}
