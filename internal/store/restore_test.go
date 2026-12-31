package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// stagedDB writes a database at schema version into dir/delta-agent.db with one
// task, tsk_<label>, and returns its path.
func stagedDB(t *testing.T, dir string, version int, label string) string {
	t.Helper()
	path := filepath.Join(dir, "delta-agent.db")
	writeTestSchema(t, path, version)
	execRaw(t, path, `INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at)
		VALUES (?, ?, 'p', '/repo', 'claude', 'review', ?, ?)`, "tsk_"+label, label, testBase.UnixMilli(), testBase.UnixMilli())
	return path
}

// previousSchemaVersion is the migration before the newest one: the schema
// an upgrade to this build starts from. Versions may skip a number (another
// branch's migration), so it is not SchemaVersion()-1.
func previousSchemaVersion(t *testing.T) int {
	t.Helper()
	migrations, err := loadMigrations()
	if err != nil || len(migrations) < 2 {
		t.Fatalf("migrations: %d, %v", len(migrations), err)
	}
	versions := make([]int, 0, len(migrations))
	for _, m := range migrations {
		versions = append(versions, m.version)
	}
	slices.Sort(versions)
	return versions[len(versions)-2]
}

// execRaw runs one statement on the database at path without migrating it.
func execRaw(t *testing.T, path, query string, args ...any) {
	t.Helper()
	ctx := context.Background()
	st, err := openDB(ctx, path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = st.Close() }()
	if _, err := st.db.ExecContext(ctx, query, args...); err != nil {
		t.Fatalf("exec on %s: %v", path, err)
	}
}

// taskTitles lists the task titles in the database or compressed backup at
// path, read-only.
func taskTitles(t *testing.T, path string) []string {
	t.Helper()
	st, err := OpenReadOnlyBackup(context.Background(), path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = st.Close() }()
	rows, err := st.db.Query(`SELECT title FROM task ORDER BY title`)
	if err != nil {
		t.Fatalf("read tasks: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var title string
		if err := rows.Scan(&title); err != nil {
			t.Fatal(err)
		}
		out = append(out, title)
	}
	return out
}

func backupNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// TestUpgradeRollsBackWithOneRestore is the upgrade promise: an upgrade that
// migrates the database copies it first, and restoring that copy returns the
// database to the schema and rows it had before the upgrade.
func TestUpgradeRollsBackWithOneRestore(t *testing.T) {
	ctx := context.Background()
	known := SchemaVersion()
	prev := previousSchemaVersion(t)
	dir := t.TempDir()
	backups := filepath.Join(dir, "backups")
	path := stagedDB(t, dir, prev, "before upgrade")

	st, err := OpenContext(ctx, path, WithBackupDir(backups))
	if err != nil {
		t.Fatalf("open (upgrade): %v", err)
	}
	if err := st.CreateTask(ctx, model.Task{ID: "tsk_after", Title: "after upgrade", Prompt: "p",
		RepoPath: "/repo", AgentKind: "claude", Status: model.TaskReview, CreatedAt: testBase, UpdatedAt: testBase}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	names := backupNames(t, backups)
	suffix := fmt.Sprintf("-migrate-v%d-to-v%d%s", prev, known, BackupArchiveExt)
	if len(names) != 1 || !strings.HasSuffix(names[0], suffix) {
		t.Fatalf("backups = %v, want one ending %s", names, suffix)
	}
	copyPath := filepath.Join(backups, names[0])
	if v, err := FileSchemaVersion(ctx, copyPath); err != nil || v != prev {
		t.Fatalf("copy schema = %d, %v; want %d", v, err, prev)
	}

	res, err := Restore(ctx, RestoreOptions{Backup: copyPath, DB: path, BackupDir: backups,
		Now: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if v, err := FileSchemaVersion(ctx, path); err != nil || v != prev {
		t.Fatalf("restored schema = %d, %v; want %d", v, err, prev)
	}
	if got := taskTitles(t, path); !slices.Equal(got, []string{"before upgrade"}) {
		t.Fatalf("restored tasks = %v", got)
	}
	if res.Previous != filepath.Join(backups, "delta-agent-20261208-120000-before-restore"+BackupArchiveExt) || res.PreviousRaw || res.PreviousSchema != known {
		t.Fatalf("previous = %q raw=%v schema=%d", res.Previous, res.PreviousRaw, res.PreviousSchema)
	}
	if got := taskTitles(t, res.Previous); !slices.Equal(got, []string{"after upgrade", "before upgrade"}) {
		t.Fatalf("replaced database copy tasks = %v", got)
	}
	for _, name := range backupNames(t, dir) {
		if name != "delta-agent.db" && name != "backups" {
			t.Errorf("%s left next to the database", name)
		}
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("restored file mode = %v, %v; want the replaced file's 0600", fi.Mode().Perm(), err)
	}

	// The restored database opens and migrates again, taking another copy.
	again, err := OpenContext(ctx, path, WithBackupDir(backups))
	if err != nil {
		t.Fatalf("reopen restored: %v", err)
	}
	_ = again.Close()
}

func TestOpenTakesNoBackupWithoutPendingMigrations(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	backups := filepath.Join(dir, "backups")

	// A new database has nothing to lose.
	fresh, err := OpenContext(ctx, filepath.Join(dir, "fresh.db"), WithBackupDir(backups))
	if err != nil {
		t.Fatal(err)
	}
	_ = fresh.Close()
	// A current one has nothing to migrate.
	current := stagedDB(t, dir, SchemaVersion(), "current")
	st, err := OpenContext(ctx, current, WithBackupDir(backups))
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	// A pending migration with copies turned off.
	older := stagedDB(t, filepath.Join(dir, "older"), previousSchemaVersion(t), "older")
	st, err = OpenContext(ctx, older, WithBackupDir(backups), WithMigrationBackups(0))
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if names := backupNames(t, backups); len(names) != 0 {
		t.Fatalf("backups = %v, want none", names)
	}
}

func TestOpenDefaultsMigrationBackupsNextToTheDatabase(t *testing.T) {
	dir := t.TempDir()
	path := stagedDB(t, dir, previousSchemaVersion(t), "older")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if names := backupNames(t, filepath.Join(dir, "backups")); len(names) != 1 {
		t.Fatalf("default backups = %v, want one", names)
	}
}

func TestOpenRefusesToMigrateWithoutItsBackup(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := stagedDB(t, dir, previousSchemaVersion(t), "older")
	// A file where the backup directory should be.
	blocked := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := OpenContext(ctx, path, WithBackupDir(blocked))
	if err == nil || !strings.Contains(err.Error(), "nothing was migrated") {
		t.Fatalf("open = %v, want the backup failure", err)
	}
	if v, err := FileSchemaVersion(ctx, path); err != nil || v != previousSchemaVersion(t) {
		t.Fatalf("schema after refused open = %d, %v; want it untouched", v, err)
	}
}

func TestPruneMigrationBackupsKeepsTheNewestOnly(t *testing.T) {
	dir := t.TempDir()
	files := []string{
		"delta-agent-20261201-000000-migrate-v48-to-v49.db",
		"delta-agent-20261202-000000-migrate-v49-to-v50.db",
		"delta-agent-20261203-000000-migrate-v50-to-v51.db",
		"delta-agent-20261204-000000-migrate-v51-to-v52.db",
		"delta-agent-20261205-000000-migrate-v52-to-v53.db",
		"delta-agent-20261101-000000.db",
		"delta-agent-20261101-000000-before-restore.db",
		"delta-agent-20261101-000000-before-fix-usage.db",
		"mine.db",
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := pruneMigrationBackups(dir, 3)
	if err != nil {
		t.Fatal(err)
	}
	if want := files[:2]; !slices.Equal(removed, want) {
		t.Fatalf("removed = %v, want %v", removed, want)
	}
	left := backupNames(t, dir)
	for _, f := range files[2:] {
		if !slices.Contains(left, f) {
			t.Errorf("%s was removed", f)
		}
	}
}

// TestOpenRefusesANewerSchema is the downgrade guard: an older build stops
// before touching a database a newer one migrated, and names both versions
// and the copy to restore.
func TestOpenRefusesANewerSchema(t *testing.T) {
	ctx := context.Background()
	known := SchemaVersion()
	prev := previousSchemaVersion(t)
	dir := t.TempDir()
	backups := filepath.Join(dir, "backups")
	if err := os.MkdirAll(backups, 0o700); err != nil {
		t.Fatal(err)
	}
	// The copies an upgrade from prev to known and one from known to
	// known+1 left: the second is the one to restore.
	older := filepath.Join(backups, fmt.Sprintf("delta-agent-20261201-000000-migrate-v%d-to-v%d.db", prev, known))
	wanted := filepath.Join(backups, fmt.Sprintf("delta-agent-20261202-000000-migrate-v%d-to-v%d.db", known, known+1))
	tooNew := filepath.Join(backups, fmt.Sprintf("delta-agent-20261203-000000-migrate-v%d-to-v%d.db", known+1, known+2))
	for _, f := range []string{older, wanted, tooNew} {
		writeTestSchema(t, f, known)
	}

	path := stagedDB(t, dir, known, "newer")
	execRaw(t, path, `INSERT INTO schema_migrations(version, applied_at) VALUES (?, 0)`, known+1)

	_, err := OpenContext(ctx, path, WithBackupDir(backups))
	var refused *SchemaTooNewError
	if !errors.As(err, &refused) || !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("open = %v, want SchemaTooNewError", err)
	}
	if refused.Version != known+1 || refused.Known != known || refused.Backup != wanted {
		t.Fatalf("refused = %+v, want version %d, known %d, backup %s", refused, known+1, known, wanted)
	}
	msg := err.Error()
	for _, want := range []string{fmt.Sprint(known + 1), fmt.Sprint(known), "a newer Delta Agent upgraded it", "delta-agent restore " + wanted} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
	if names := backupNames(t, backups); len(names) != 3 {
		t.Fatalf("a refused open wrote a backup: %v", names)
	}

	// Without a pre-migration copy, a manual one at a schema this build runs
	// is named instead; without any, the message says how to find one.
	for _, f := range []string{older, wanted, tooNew} {
		_ = os.Remove(f)
	}
	manual := filepath.Join(backups, "delta-agent-20261130-000000.db")
	writeTestSchema(t, manual, known)
	if _, err := OpenContext(ctx, path, WithBackupDir(backups)); !errors.As(err, &refused) || refused.Backup != manual {
		t.Fatalf("open = %v, want the manual backup named", err)
	}
	_ = os.Remove(manual)
	if _, err := OpenContext(ctx, path, WithBackupDir(backups)); !errors.As(err, &refused) || refused.Backup != "" ||
		!strings.Contains(err.Error(), "`delta-agent restore` lists the backups") {
		t.Fatalf("open = %v, want no backup named", err)
	}
}

func TestRestoreRefusesBadBackups(t *testing.T) {
	ctx := context.Background()
	known := SchemaVersion()
	dir := t.TempDir()
	live := stagedDB(t, filepath.Join(dir, "live"), known, "live")

	newer := stagedDB(t, filepath.Join(dir, "newer"), known, "newer")
	execRaw(t, newer, `INSERT INTO schema_migrations(version, applied_at) VALUES (?, 0)`, known+1)
	garbage := filepath.Join(dir, "garbage.db")
	if err := os.WriteFile(garbage, []byte(strings.Repeat("not sqlite ", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(dir, "foreign.db")
	execRaw(t, foreign, `CREATE TABLE notes (body TEXT)`)

	for name, tc := range map[string]struct{ path, want string }{
		"newer":   {newer, "newer than the"},
		"garbage": {garbage, "not a SQLite database"},
		"foreign": {foreign, "not a Delta Agent database"},
		"missing": {filepath.Join(dir, "missing.db"), "no such file"},
		"itself":  {live, "the live database itself"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Restore(ctx, RestoreOptions{Backup: tc.path, DB: live, BackupDir: filepath.Join(dir, "backups")})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("restore = %v, want %q", err, tc.want)
			}
		})
	}
	if got := taskTitles(t, live); !slices.Equal(got, []string{"live"}) {
		t.Fatalf("live tasks after refused restores = %v", got)
	}
	if names := backupNames(t, filepath.Join(dir, "backups")); len(names) != 0 {
		t.Fatalf("refused restores wrote %v", names)
	}
}

// TestRestoreRefusesToOrphanLiveAgents: a run live now that the backup does
// not have live would have its workspace closed by the next reconcile.
func TestRestoreRefusesToOrphanLiveAgents(t *testing.T) {
	ctx := context.Background()
	known := SchemaVersion()
	dir := t.TempDir()
	backup := stagedDB(t, filepath.Join(dir, "old"), known, "old")
	live := stagedDB(t, filepath.Join(dir, "live"), known, "live")
	execRaw(t, live, `INSERT INTO run (id, task_id, attempt, herdr_session, agent_kind, status, last_activity_at)
		VALUES ('run_live', 'tsk_live', 1, 's', 'claude', 'running', 0)`)

	_, err := Restore(ctx, RestoreOptions{Backup: backup, DB: live, BackupDir: filepath.Join(dir, "backups")})
	var orphan *LiveRunsError
	if !errors.As(err, &orphan) || len(orphan.Runs) != 1 || orphan.Runs[0].TaskID != "tsk_live" ||
		!strings.Contains(err.Error(), `tsk_live ("live")`) || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("restore = %v, want the live run refused", err)
	}
	if got := taskTitles(t, live); !slices.Equal(got, []string{"live"}) {
		t.Fatalf("refused restore changed the database: %v", got)
	}

	res, err := Restore(ctx, RestoreOptions{Backup: backup, DB: live, BackupDir: filepath.Join(dir, "backups"), Force: true})
	if err != nil {
		t.Fatalf("forced restore: %v", err)
	}
	if len(res.Orphaned) != 1 || res.Orphaned[0].RunID != "run_live" {
		t.Fatalf("orphaned = %+v", res.Orphaned)
	}
	if got := taskTitles(t, live); !slices.Equal(got, []string{"old"}) {
		t.Fatalf("restored tasks = %v", got)
	}
}

func TestRestoreOntoAMissingDatabaseClearsStaleSidecars(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	backup := stagedDB(t, filepath.Join(dir, "old"), SchemaVersion(), "old")
	db := filepath.Join(dir, "new", "delta-agent.db")
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, side := range []string{db + "-wal", db + "-shm"} {
		if err := os.WriteFile(side, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	res, err := Restore(ctx, RestoreOptions{Backup: backup, DB: db, BackupDir: filepath.Join(dir, "backups")})
	if err != nil {
		t.Fatal(err)
	}
	if res.Previous != "" {
		t.Fatalf("previous = %q, want none", res.Previous)
	}
	for _, side := range []string{db + "-wal", db + "-shm"} {
		if _, err := os.Stat(side); err == nil {
			t.Errorf("stale %s kept", side)
		}
	}
	st, err := Open(db)
	if err != nil {
		t.Fatalf("open restored: %v", err)
	}
	defer func() { _ = st.Close() }()
	if _, err := st.GetTask(ctx, "tsk_old"); err != nil {
		t.Fatalf("restored task: %v", err)
	}
}

func TestRestoreCopiesAnUnreadableDatabaseAsItIs(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	backup := stagedDB(t, filepath.Join(dir, "old"), SchemaVersion(), "old")
	db := filepath.Join(dir, "live", "delta-agent.db")
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	broken := []byte(strings.Repeat("corrupt ", 512))
	if err := os.WriteFile(db, broken, 0o640); err != nil {
		t.Fatal(err)
	}
	res, err := Restore(ctx, RestoreOptions{Backup: backup, DB: db, BackupDir: filepath.Join(dir, "backups")})
	if err != nil {
		t.Fatal(err)
	}
	if !res.PreviousRaw || len(res.Warnings) == 0 {
		t.Fatalf("result = %+v, want a raw copy with a warning", res)
	}
	if got, err := os.ReadFile(res.Previous); err != nil || string(got) != string(broken) {
		t.Fatalf("raw copy = %d bytes, %v", len(got), err)
	}
	if got := taskTitles(t, db); !slices.Equal(got, []string{"old"}) {
		t.Fatalf("restored tasks = %v", got)
	}
	if fi, _ := os.Stat(db); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want the replaced file's 0640", fi.Mode().Perm())
	}
}

func TestListBackupsDescribesEachCopy(t *testing.T) {
	ctx := context.Background()
	known := SchemaVersion()
	prev := previousSchemaVersion(t)
	dir := t.TempDir()
	write := func(name string, version int) {
		writeTestSchema(t, filepath.Join(dir, name), version)
	}
	write("delta-agent-20261201-000000.db", known)
	write(fmt.Sprintf("delta-agent-20261203-000000-migrate-v%d-to-v%d.db", prev, known), prev)
	write("delta-agent-20261202-000000-before-restore.db", known)
	write("delta-agent-20261204-000000-before-fix-usage.db", known)
	// A compressed copy records its schema in the gzip header.
	if err := compressFile(filepath.Join(dir, "delta-agent-20261204-000000-before-fix-usage.db"), filepath.Join(dir, "delta-agent-20261205-000000-before-fix-usage.db.gz"), known); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.db"), []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A name Delta Agent did not write sorts by its modification time.
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(dir, "broken.db"), old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("not a backup"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := ListBackups(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	var summary []string
	for _, b := range got {
		summary = append(summary, fmt.Sprintf("%s %s %d %d %v %v", b.Name, b.Kind, b.SchemaVersion, b.MigratedTo, b.Restorable, b.Error != ""))
	}
	want := []string{
		fmt.Sprintf("delta-agent-20261205-000000-before-fix-usage.db.gz other %d 0 true false", known),
		fmt.Sprintf("delta-agent-20261204-000000-before-fix-usage.db other %d 0 true false", known),
		fmt.Sprintf("delta-agent-20261203-000000-migrate-v%d-to-v%d.db migration %d %d true false", prev, known, prev, known),
		fmt.Sprintf("delta-agent-20261202-000000-before-restore.db restore %d 0 true false", known),
		fmt.Sprintf("delta-agent-20261201-000000.db manual %d 0 true false", known),
		"broken.db other 0 0 false true",
	}
	if !slices.Equal(summary, want) {
		t.Fatalf("list =\n%s\nwant\n%s", strings.Join(summary, "\n"), strings.Join(want, "\n"))
	}

	if missing, err := ListBackups(ctx, filepath.Join(dir, "absent")); err != nil || len(missing) != 0 {
		t.Fatalf("missing dir = %v, %v", missing, err)
	}
}

func TestRestoreCompressedBackup(t *testing.T) {
	ctx := context.Background()
	known := SchemaVersion()
	dir := t.TempDir()
	backups := filepath.Join(dir, "backups")
	if err := os.MkdirAll(backups, 0o700); err != nil {
		t.Fatal(err)
	}
	live := stagedDB(t, filepath.Join(dir, "live"), known, "live")
	execRaw(t, live, `INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at)
		VALUES ('tsk_later', 'later', 'p', '/repo', 'claude', 'review', ?, ?)`, testBase.UnixMilli(), testBase.UnixMilli())
	backup := filepath.Join(backups, "delta-agent-20261201-000000.db.gz")
	ro, err := OpenReadOnly(ctx, live)
	if err != nil {
		t.Fatal(err)
	}
	if err := ro.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	_ = ro.Close()
	// Modify the live database after the copy: the restore must drop it.
	execRaw(t, live, `INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at)
		VALUES ('tsk_after', 'after', 'p', '/repo', 'claude', 'review', ?, ?)`, testBase.UnixMilli(), testBase.UnixMilli())

	check, err := CheckBackup(ctx, backup)
	if err != nil || check.SchemaVersion != known || len(check.LiveRuns) != 0 {
		t.Fatalf("check compressed = %+v, %v", check, err)
	}
	for _, name := range backupNames(t, backups) {
		if strings.HasPrefix(name, ".platform-backup-") {
			t.Fatalf("checking left temp file %s", name)
		}
	}

	res, err := Restore(ctx, RestoreOptions{Backup: backup, DB: live, BackupDir: backups,
		Now: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC), Checked: &check})
	if err != nil {
		t.Fatalf("restore compressed: %v", err)
	}
	if got := taskTitles(t, live); !slices.Equal(got, []string{"later", "live"}) {
		t.Fatalf("restored tasks = %v", got)
	}
	previous := filepath.Join(backups, "delta-agent-20261208-120000-before-restore.db.zst")
	if res.Previous != previous || res.PreviousRaw || res.PreviousSchema != known {
		t.Fatalf("previous = %q raw=%v schema=%d", res.Previous, res.PreviousRaw, res.PreviousSchema)
	}
	if got := taskTitles(t, previous); !slices.Equal(got, []string{"after", "later", "live"}) {
		t.Fatalf("previous tasks = %v", got)
	}
	if v, err := FileSchemaVersion(ctx, previous); err != nil || v != known {
		t.Fatalf("previous schema = %d, %v", v, err)
	}
	for _, name := range backupNames(t, backups) {
		if strings.HasPrefix(name, ".platform-backup-") {
			t.Fatalf("restore left temp file %s", name)
		}
	}

	bad := filepath.Join(backups, "delta-agent-20261202-000000.db.gz")
	if err := os.WriteFile(bad, []byte("not gzip"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckBackup(ctx, bad); err == nil {
		t.Fatal("CheckBackup accepted a corrupt compressed backup")
	}
}

func TestBackupFileCopiesWithoutMigrating(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := stagedDB(t, dir, previousSchemaVersion(t), "older")
	out := filepath.Join(dir, "copy.db")
	if err := BackupFile(ctx, path, out); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, out} {
		if v, err := FileSchemaVersion(ctx, p); err != nil || v != previousSchemaVersion(t) {
			t.Fatalf("%s schema = %d, %v; want it unmigrated", p, v, err)
		}
	}
	if err := BackupFile(ctx, filepath.Join(dir, "absent.db"), out); err == nil {
		t.Fatal("backup of a missing database succeeded")
	}
	if _, err := os.Stat(filepath.Join(dir, "absent.db")); err == nil {
		t.Fatal("backup created the missing database")
	}
}

// TestBackupAsideLeavesTheConnectionFree: the copy Settings › Data takes must
// not wait for, or hold, the store's single connection.
func TestBackupAsideLeavesTheConnectionFree(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	if err := st.CreateTask(ctx, model.Task{ID: "tsk_kept", Title: "kept", Prompt: "p", RepoPath: "/repo",
		AgentKind: "claude", Status: model.TaskReview, CreatedAt: testBase, UpdatedAt: testBase}); err != nil {
		t.Fatal(err)
	}
	// An open write transaction holds the only connection.
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE task SET title = 'uncommitted' WHERE id = 'tsk_kept'`); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "aside.db")
	done := make(chan error, 1)
	go func() { done <- st.BackupAside(ctx, out) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("backup aside: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("BackupAside waited for the store's connection")
	}
	if got := taskTitles(t, out); !slices.Equal(got, []string{"kept"}) {
		t.Fatalf("copy tasks = %v, want the committed row only", got)
	}
	if fi, err := os.Stat(out); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("copy mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
	if err := st.BackupAside(ctx, st.Path()); err == nil {
		t.Fatal("BackupAside overwrote the live database")
	}
}
