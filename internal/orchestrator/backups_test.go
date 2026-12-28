package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func backupDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func TestRunScheduledBackupsWritesDailyAndWeeklyCompressedCopies(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_scheduled", Title: "Scheduled data", Prompt: "p",
		RepoPath: "/repo/scheduled", AgentKind: "claude", Status: model.TaskReview,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	loc := time.FixedZone("Test", 2*60*60)
	setConfig(o, func(c *config.Config) {
		c.Storage.BackupDir = dir
		c.Storage.BackupTime = "03:00"
		c.Storage.DailyBackups = 7
		c.Storage.WeeklyBackups = 4
	})

	// Before the configured time nothing is due.
	thursday := time.Date(2026, 12, 17, 2, 59, 0, 0, loc)
	if taken, err := o.runScheduledBackups(ctx, thursday); err != nil || len(taken) != 0 {
		t.Fatalf("before the time: taken=%v err=%v", taken, err)
	}
	if names := backupDirNames(t, dir); len(names) != 0 {
		t.Fatalf("backups before the time = %v", names)
	}

	// At 03:00 on Thursday the first run takes both today's daily copy and
	// this week's weekly copy.
	at := time.Date(2026, 12, 17, 3, 0, 0, 0, loc)
	taken, err := o.runScheduledBackups(ctx, at)
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	want := []string{"delta-agent-20261217-010000-daily.db.zst", "delta-agent-20261217-010000-weekly.db.zst"}
	if !slices.Equal(taken, want) {
		t.Fatalf("first run took %v, want %v", taken, want)
	}
	// The same day and week is not taken twice.
	if again, err := o.runScheduledBackups(ctx, at.Add(time.Hour)); err != nil || len(again) != 0 {
		t.Fatalf("same day: taken=%v err=%v", again, err)
	}
	// Friday takes a daily copy only.
	friday := time.Date(2026, 12, 18, 3, 0, 0, 0, loc)
	taken, err = o.runScheduledBackups(ctx, friday)
	if err != nil || !slices.Equal(taken, []string{"delta-agent-20261218-010000-daily.db.zst"}) {
		t.Fatalf("Friday: taken=%v err=%v", taken, err)
	}
	// Monday starts a new ISO week and takes both.
	monday := time.Date(2026, 12, 21, 3, 0, 0, 0, loc)
	taken, err = o.runScheduledBackups(ctx, monday)
	if err != nil || !slices.Equal(taken, []string{
		"delta-agent-20261221-010000-daily.db.zst", "delta-agent-20261221-010000-weekly.db.zst",
	}) {
		t.Fatalf("Monday: taken=%v err=%v", taken, err)
	}

	// The copies are compressed archives carrying the task.
	for _, name := range backupDirNames(t, dir) {
		path := filepath.Join(dir, name)
		if !strings.HasSuffix(name, ".db.zst") {
			t.Errorf("%s is not a compressed backup", name)
		}
		copied, err := store.OpenReadOnly(ctx, path)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		if _, err := copied.GetTask(ctx, "tsk_scheduled"); err != nil {
			t.Errorf("%s missing task: %v", name, err)
		}
		_ = copied.Close()
	}
}

func TestRunScheduledBackupsPrunesEachKind(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	dir := t.TempDir()
	loc := time.UTC
	setConfig(o, func(c *config.Config) {
		c.Storage.BackupDir = dir
		c.Storage.BackupTime = "03:00"
		c.Storage.DailyBackups = 2
		c.Storage.WeeklyBackups = 1
	})
	// Thursday through Monday: Monday's run takes a new weekly copy, and the
	// daily rotation keeps only the two newest.
	for day := 17; day <= 21; day++ {
		at := time.Date(2026, 12, day, 3, 0, 0, 0, loc)
		if _, err := o.runScheduledBackups(ctx, at); err != nil {
			t.Fatalf("day %d: %v", day, err)
		}
	}
	names := backupDirNames(t, dir)
	want := []string{
		"delta-agent-20261220-030000-daily.db.zst",
		"delta-agent-20261221-030000-daily.db.zst",
		"delta-agent-20261221-030000-weekly.db.zst",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("backups = %v, want %v", names, want)
	}
}

func TestRunScheduledBackupsHonorsDisable(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	dir := t.TempDir()
	setConfig(o, func(c *config.Config) {
		c.Storage.BackupDir = dir
		c.Storage.BackupTime = ""
		c.Storage.DailyBackups = 7
		c.Storage.WeeklyBackups = 4
	})
	at := time.Date(2026, 12, 17, 3, 30, 0, 0, time.UTC)
	if taken, err := o.runScheduledBackups(ctx, at); err != nil || len(taken) != 0 {
		t.Fatalf("disabled schedule: taken=%v err=%v", taken, err)
	}
	setConfig(o, func(c *config.Config) {
		c.Storage.BackupTime = "03:00"
		c.Storage.DailyBackups = 0
		c.Storage.WeeklyBackups = 0
	})
	if taken, err := o.runScheduledBackups(ctx, at); err != nil || len(taken) != 0 {
		t.Fatalf("zero copies: taken=%v err=%v", taken, err)
	}
	if names := backupDirNames(t, dir); len(names) != 0 {
		t.Fatalf("disabled schedule wrote %v", names)
	}
}

func TestBackupNowWritesCompressedArchiveAndListDescribesSchedule(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	dir := t.TempDir()
	setConfig(o, func(c *config.Config) {
		c.Storage.BackupDir = dir
		c.Storage.BackupTime = "03:00"
		c.Storage.DailyBackups = 7
		c.Storage.WeeklyBackups = 4
		c.Storage.MigrationBackups = intPtr(1)
	})
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_now", Title: "Now", Prompt: "p", RepoPath: "/repo/now",
		AgentKind: "claude", Status: model.TaskReview,
	}); err != nil {
		t.Fatal(err)
	}
	made, err := o.BackupNow(ctx)
	if err != nil {
		t.Fatalf("BackupNow: %v", err)
	}
	if made.Kind != model.BackupManual || !made.Compressed || !made.Restorable ||
		!strings.HasSuffix(made.Name, ".db.zst") || made.Bytes <= 0 {
		t.Fatalf("made = %+v", made)
	}
	list, err := o.ListBackups(ctx)
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	if list.BackupTime != "03:00" || list.KeepDailyBackups != 7 || list.KeepWeeklyBackups != 4 ||
		list.KeepMigrationBackups != 1 || list.NextBackupAt == nil {
		t.Fatalf("list schedule = %+v", list)
	}
	if len(list.Backups) != 1 || list.Backups[0].Name != made.Name || !list.Backups[0].Compressed {
		t.Fatalf("list backups = %+v", list.Backups)
	}
}

func TestStartBackupsRunsDueBackupAndCloseStopsIt(t *testing.T) {
	o, st := newTestOrchestrator(t)
	dir := t.TempDir()
	// Use the current local minute so the boot pass is due immediately.
	setConfig(o, func(c *config.Config) {
		c.Storage.BackupDir = dir
		c.Storage.BackupTime = time.Now().Format("15:04")
		c.Storage.DailyBackups = 1
		c.Storage.WeeklyBackups = 0
	})
	if err := st.CreateTask(context.Background(), model.Task{
		ID: "tsk_loop", Title: "Loop", Prompt: "p", RepoPath: "/repo/loop",
		AgentKind: "claude", Status: model.TaskReview,
	}); err != nil {
		t.Fatal(err)
	}
	o.StartBackups(context.Background())
	deadline := time.NewTimer(testWaitBound(t))
	defer deadline.Stop()
	for {
		entries, err := os.ReadDir(dir)
		if err == nil && len(entries) > 0 {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("scheduled backup loop did not write a due backup")
		case <-time.After(10 * time.Millisecond):
		}
	}
	o.Close()
	for _, name := range backupDirNames(t, dir) {
		if !strings.Contains(name, "-daily.db.zst") {
			t.Errorf("unexpected backup %s", name)
		}
	}
}

func intPtr(n int) *int { return &n }
