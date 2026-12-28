package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// seedBackupContent stores one task, run, message and library item carrying
// "pelican", so backup and restore can be checked through search.
func seedBackupContent(t *testing.T, st *Store) {
	t.Helper()
	ctx := context.Background()
	project, err := st.CreateProject(ctx, model.Project{ID: "prj_bak", Name: "Backups", Path: "/repo/backup"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_backup_search", Title: "Pelican task", Prompt: "pelican prompt",
		RepoPath: project.Path, AgentKind: "claude", Status: model.TaskReview,
		ProjectID: project.ID, CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	mustCreateRun(t, st, "run_backup_search", "tsk_backup_search", 1, model.RunRunning, testBase)
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: "run_backup_search", Role: model.RoleAssistant, Kind: model.KindText,
		Content: "the pelican conversation", CreatedAt: testBase,
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if _, err := st.CreateSkill(ctx, model.Skill{
		ID: "skl_backup_search", ProjectID: project.ID, Name: "Pelican skill",
		Description: "pelican release", Instructions: "do it",
	}); err != nil {
		t.Fatalf("CreateSkill: %v", err)
	}
	if _, err := st.CreateMemory(ctx, model.Memory{
		ID: "mem_backup_search", ProjectID: project.ID, Content: "pelican memory",
		Scope: model.MemoryScopeGlobal,
	}); err != nil {
		t.Fatalf("CreateMemory: %v", err)
	}
	if _, err := st.CreateArtifact(ctx, model.Artifact{
		ID: "art_backup_search", ProjectID: project.ID, Type: "doc", Title: "Pelican report",
		HTML: `<p>pelican artifact</p>`,
	}); err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}
}

func assertSearchFindsEverything(t *testing.T, st *Store) {
	t.Helper()
	ctx := context.Background()
	hits, err := st.Search(ctx, "", "pelican", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits.Tasks) != 1 || hits.Tasks[0].Task.ID != "tsk_backup_search" {
		t.Fatalf("task hits = %+v", hits.Tasks)
	}
	if len(hits.Messages) != 1 || hits.Messages[0].MessageID == "" ||
		hits.Messages[0].TaskID != "tsk_backup_search" {
		t.Fatalf("message hits = %+v", hits.Messages)
	}
	lib, err := st.SearchLibrary(ctx, "", "pelican", 10)
	if err != nil {
		t.Fatalf("SearchLibrary: %v", err)
	}
	if len(lib[LibrarySkill]) != 1 || lib[LibrarySkill][0].ID != "skl_backup_search" {
		t.Fatalf("skill hits = %+v", lib[LibrarySkill])
	}
	if len(lib[LibraryMemory]) != 1 || lib[LibraryMemory][0].ID != "mem_backup_search" {
		t.Fatalf("memory hits = %+v", lib[LibraryMemory])
	}
	if len(lib[LibraryArtifact]) != 1 || lib[LibraryArtifact][0].ID != "art_backup_search" {
		t.Fatalf("artifact hits = %+v", lib[LibraryArtifact])
	}
}

func TestCompressedBackupOmitsSearchIndexAndRestoreRebuildsIt(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	seedBackupContent(t, st)
	// Make the live database's search tables carry rows in both kinds.
	assertSearchFindsEverything(t, st)

	dir := t.TempDir()
	backup := filepath.Join(dir, "delta-agent-20261217-030000.db.zst")
	if err := st.BackupCompressed(ctx, backup); err != nil {
		t.Fatalf("BackupCompressed: %v", err)
	}
	fi, err := os.Stat(backup)
	if err != nil {
		t.Fatalf("stat backup: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("backup mode = %v, want 0600", fi.Mode().Perm())
	}
	if v, err := FileSchemaVersion(ctx, backup); err != nil || v != SchemaVersion() {
		t.Fatalf("backup schema = %d, %v; want %d", v, err, SchemaVersion())
	}
	check, err := CheckBackup(ctx, backup)
	if err != nil {
		t.Fatalf("CheckBackup: %v", err)
	}
	if !check.Compressed || check.SchemaVersion != SchemaVersion() || len(check.LiveRuns) != 1 {
		t.Fatalf("check = %+v", check)
	}

	// The archive carries the base rows but no search rows.
	raw, compressed, cleanup, err := materializeBackup(ctx, backup)
	if err != nil || !compressed {
		t.Fatalf("materialize: compressed=%v err=%v", compressed, err)
	}
	defer cleanup()
	inspect, err := OpenReadOnly(ctx, raw)
	if err != nil {
		t.Fatalf("open materialized backup: %v", err)
	}
	for _, table := range []string{"task_fts", "message_fts", "library_fts"} {
		if n := searchRows(t, inspect, table); n != 0 {
			t.Errorf("%s has %d rows in the backup, want 0", table, n)
		}
	}
	if n := countRows(t, inspect, "task", "1"); n != 1 {
		t.Fatalf("backup tasks = %d, want 1", n)
	}
	if n := countRows(t, inspect, "message", "1"); n != 1 {
		t.Fatalf("backup messages = %d, want 1", n)
	}
	_ = inspect.Close()

	// Restoring fills the search index in the staged copy, and the restored
	// database searches normally.
	restored := filepath.Join(t.TempDir(), "delta-agent.db")
	res, err := Restore(ctx, RestoreOptions{Backup: backup, DB: restored, BackupDir: filepath.Join(t.TempDir(), "backups")})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if res.Check.Compressed != true {
		t.Fatalf("restore check = %+v, want compressed", res.Check)
	}
	opened, err := Open(restored)
	if err != nil {
		t.Fatalf("open restored: %v", err)
	}
	defer func() { _ = opened.Close() }()
	assertSearchFindsEverything(t, opened)
	// The rebuilt index holds every message on its rowid, which its
	// triggers' deletes rely on.
	assertMessageSearchInStep(t, opened)
}

func TestOpenRebuildsAnOmittedSearchIndex(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	live := filepath.Join(dir, "live.db")
	writeTestStore(t, live)
	st, err := Open(live)
	if err != nil {
		t.Fatal(err)
	}
	seedBackupContent(t, st)
	copyPath := filepath.Join(dir, "copy.db")
	if err := st.Backup(ctx, copyPath); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	// A raw copy with its search tables dropped and recreated is what a
	// restore or a copied backup leaves behind.
	if err := stripSearchIndexFile(ctx, copyPath); err != nil {
		t.Fatalf("stripSearchIndexFile: %v", err)
	}
	raw, err := OpenReadOnly(ctx, copyPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"task_fts", "message_fts", "library_fts"} {
		if n := searchRows(t, raw, table); n != 0 {
			t.Fatalf("%s is not empty before open: %d rows", table, n)
		}
	}
	_ = raw.Close()

	rebuilt, err := Open(copyPath)
	if err != nil {
		t.Fatalf("Open with omitted index: %v", err)
	}
	defer func() { _ = rebuilt.Close() }()
	assertSearchFindsEverything(t, rebuilt)

	// The library triggers still keep library_fts in step after the tables
	// were dropped and recreated in the copy.
	if _, err := rebuilt.CreateSkill(context.Background(), model.Skill{
		ID: "skl_after_restore", Name: "Albatross skill", Description: "albatross",
		Instructions: "migrate", ProjectID: "prj_bak",
	}); err != nil {
		t.Fatalf("CreateSkill after restore: %v", err)
	}
	if hits, err := rebuilt.SearchLibrary(context.Background(), "", "albatross", 10); err != nil ||
		len(hits[LibrarySkill]) != 1 || hits[LibrarySkill][0].ID != "skl_after_restore" {
		t.Fatalf("library search after restore = %+v, %v", hits, err)
	}
}

func TestCompressedBackupAsideLeavesTheConnectionFree(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	seedBackupContent(t, st)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE task SET title = 'uncommitted'`); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "delta-agent-20261217-030000.db.zst")
	done := make(chan error, 1)
	go func() { done <- st.BackupCompressedAside(ctx, out) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("BackupCompressedAside: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("BackupCompressedAside waited for the store's connection")
	}
	if err := st.BackupCompressedAside(ctx, st.Path()); err == nil {
		t.Fatal("compressed backup overwrote the live database")
	}
	// The copy has the committed title, not the uncommitted one.
	copied, err := OpenReadOnly(ctx, out)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = copied.Close() }()
	task, err := copied.GetTask(ctx, "tsk_backup_search")
	if err != nil {
		t.Fatal(err)
	}
	if task.Title != "Pelican task" {
		t.Fatalf("copy title = %q, want the committed title", task.Title)
	}
}

func TestListBackupsDescribesCompressedCopies(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	seedBackupContent(t, st)
	dir := t.TempDir()
	known := SchemaVersion()
	prev := previousSchemaVersion(t)

	manual := filepath.Join(dir, "delta-agent-20261201-000000.db.zst")
	if err := st.BackupCompressed(ctx, manual); err != nil {
		t.Fatal(err)
	}
	if err := CopyBackupFile(manual, filepath.Join(dir, "delta-agent-20261203-000000-daily.db.zst")); err != nil {
		t.Fatal(err)
	}
	if err := CopyBackupFile(manual, filepath.Join(dir, "delta-agent-20261204-000000-weekly.db.zst")); err != nil {
		t.Fatal(err)
	}
	// Legacy raw copies remain listable and restorable.
	writeTestSchema(t, filepath.Join(dir, "delta-agent-20261202-000000-before-restore.db"), known)
	writeTestSchema(t, filepath.Join(dir, fmt.Sprintf("delta-agent-20261101-000000-migrate-v%d-to-v%d.db", prev, known)), prev)
	if err := os.WriteFile(filepath.Join(dir, "delta-agent-20261205-000000-other.db.zst"), []byte("not an archive"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := ListBackups(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]model.Backup, len(got))
	for _, b := range got {
		byName[b.Name] = b
	}
	if b := byName["delta-agent-20261203-000000-daily.db.zst"]; b.Kind != model.BackupDaily || !b.Compressed ||
		b.SchemaVersion != known || !b.Restorable || b.Error != "" {
		t.Errorf("daily = %+v", b)
	}
	if b := byName["delta-agent-20261204-000000-weekly.db.zst"]; b.Kind != model.BackupWeekly || !b.Compressed ||
		b.SchemaVersion != known || !b.Restorable {
		t.Errorf("weekly = %+v", b)
	}
	if b := byName["delta-agent-20261202-000000-before-restore.db"]; b.Kind != model.BackupRestore || b.Compressed ||
		b.SchemaVersion != known || !b.Restorable {
		t.Errorf("legacy restore copy = %+v", b)
	}
	if b := byName[fmt.Sprintf("delta-agent-20261101-000000-migrate-v%d-to-v%d.db", prev, known)]; b.Kind != model.BackupMigration ||
		b.Compressed || b.SchemaVersion != prev || b.MigratedTo != known {
		t.Errorf("legacy migration copy = %+v", b)
	}
	if b := byName["delta-agent-20261205-000000-other.db.zst"]; b.Error == "" || b.Restorable {
		t.Errorf("broken archive = %+v, want an error and not restorable", b)
	}
	if len(got) != 6 {
		t.Fatalf("list length = %d, want 6: %+v", len(got), got)
	}
}

func TestPruneScheduledBackupsKeepsNewestPerKind(t *testing.T) {
	dir := t.TempDir()
	names := []string{
		"delta-agent-20261201-030000-daily.db.zst",
		"delta-agent-20261202-030000-daily.db.zst",
		"delta-agent-20261203-030000-daily.db.zst",
		"delta-agent-20261204-030000-daily.db.zst",
		"delta-agent-20261201-030000-weekly.db.zst",
		"delta-agent-20261208-030000-weekly.db.zst",
		"delta-agent-20261215-030000-weekly.db.zst",
		"delta-agent-20261201-030000.db.zst",
		"delta-agent-20261201-030000-before-restore.db.zst",
		"delta-agent-20261201-030000-daily.db",
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := PruneScheduledBackups(dir, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	wantRemoved := []string{
		"delta-agent-20261201-030000-daily.db",
		"delta-agent-20261201-030000-daily.db.zst",
		"delta-agent-20261201-030000-weekly.db.zst",
		"delta-agent-20261202-030000-daily.db.zst",
		"delta-agent-20261208-030000-weekly.db.zst",
	}
	if !slices.Equal(removed, wantRemoved) {
		t.Fatalf("removed = %v, want %v", removed, wantRemoved)
	}
	left := backupNames(t, dir)
	for _, kept := range []string{
		"delta-agent-20261203-030000-daily.db.zst",
		"delta-agent-20261204-030000-daily.db.zst",
		"delta-agent-20261215-030000-weekly.db.zst",
		"delta-agent-20261201-030000.db.zst",
		"delta-agent-20261201-030000-before-restore.db.zst",
	} {
		if !slices.Contains(left, kept) {
			t.Errorf("%s was removed", kept)
		}
	}

	// 0 keeps existing copies rather than deleting them.
	removed, err = PruneScheduledBackups(dir, 0, 0)
	if err != nil || len(removed) != 0 {
		t.Fatalf("prune with 0 = %v, %v; want nothing removed", removed, err)
	}
}

func TestPruneMigrationBackupsHandlesCompressedCopies(t *testing.T) {
	dir := t.TempDir()
	files := []string{
		"delta-agent-20261201-000000-migrate-v48-to-v49.db.zst",
		"delta-agent-20261202-000000-migrate-v49-to-v50.db",
		"delta-agent-20261203-000000-migrate-v50-to-v51.db.zst",
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := pruneMigrationBackups(dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := files[:2]; !slices.Equal(removed, want) {
		t.Fatalf("removed = %v, want %v", removed, want)
	}
	left := backupNames(t, dir)
	if !slices.Contains(left, files[2]) || len(left) != 1 {
		t.Fatalf("left = %v, want only %s", left, files[2])
	}
}

func TestScheduledBackupNamingAndKind(t *testing.T) {
	now := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)
	name := BackupFileName(now, model.BackupDaily)
	if name != "delta-agent-20261217-030000-daily.db.zst" {
		t.Fatalf("daily name = %q", name)
	}
	kind, _, _, compressed, ok := parseBackupName(name)
	if !ok || kind != model.BackupDaily || !compressed {
		t.Fatalf("parse %q = %q %v %v", name, kind, compressed, ok)
	}
	if strings.Contains(MigrationBackupName(now, 1, 2), ".db.zst") == false {
		t.Fatal("migration backup name is not compressed")
	}
}
