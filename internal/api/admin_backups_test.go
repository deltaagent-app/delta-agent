package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func TestAdminBackupsListAndDownload(t *testing.T) {
	backups := filepath.Join(t.TempDir(), "backups")
	srv, _, st := newPhase4Server(t, Options{}, func(c *config.Config) {
		c.Storage.BackupDir = backups
	})

	// Empty before the first backup.
	code, _, raw := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/admin/backups", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("list = %d (%s)", code, raw)
	}
	var list model.BackupList
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	if list.Dir != backups || list.SchemaVersion != store.SchemaVersion() || len(list.Backups) != 0 ||
		list.KeepMigrationBackups != config.DefaultMigrationBackups ||
		list.KeepManualBackups != config.DefaultManualBackups || list.DB == "" ||
		list.DBBytes <= 0 || list.DBFreeBytes < 0 || list.BackupTime != config.DefaultBackupTime ||
		list.KeepDailyBackups != config.DefaultDailyBackups ||
		list.KeepWeeklyBackups != config.DefaultWeeklyBackups || list.NextBackupAt == nil {
		t.Fatalf("empty list = %+v", list)
	}

	code, _, raw = doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/admin/backup", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("backup = %d (%s)", code, raw)
	}
	var made model.Backup
	if err := json.Unmarshal(raw, &made); err != nil {
		t.Fatal(err)
	}
	if made.Kind != model.BackupManual || !made.Compressed || !made.Restorable || made.SchemaVersion != store.SchemaVersion() ||
		made.Path != filepath.Join(backups, made.Name) || made.Bytes <= 0 || !strings.HasSuffix(made.Name, ".db.zst") {
		t.Fatalf("backup = %+v", made)
	}

	code, _, raw = doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/admin/backups", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("list = %d (%s)", code, raw)
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Backups) != 1 || list.Backups[0].Name != made.Name || !list.Backups[0].Restorable ||
		!list.Backups[0].Compressed {
		t.Fatalf("list = %+v", list.Backups)
	}

	code, hdr, body := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/admin/backups/"+made.Name, nil, nil)
	if code != http.StatusOK {
		t.Fatalf("download = %d (%s)", code, body)
	}
	if int64(len(body)) != made.Bytes || !strings.HasPrefix(string(body), "PLTBAK01") {
		t.Fatalf("download = %d bytes", len(body))
	}
	if ct := hdr.Get("Content-Type"); ct != "application/zstd" {
		t.Fatalf("content-type = %q", ct)
	}
	if cd := hdr.Get("Content-Disposition"); cd != `attachment; filename=`+made.Name {
		t.Fatalf("content-disposition = %q", cd)
	}
	// The downloaded archive is a checked Delta Agent backup.
	downloadPath := filepath.Join(t.TempDir(), made.Name)
	if err := os.WriteFile(downloadPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	checked, err := store.CheckBackup(t.Context(), downloadPath)
	if err != nil || checked.SchemaVersion != store.SchemaVersion() || !checked.Compressed {
		t.Fatalf("downloaded backup check = %+v, %v", checked, err)
	}

	// An older gzip copy remains downloadable under application/gzip.
	legacy := filepath.Join(backups, "delta-agent-20261201-000000.db.gz")
	if err := st.Backup(t.Context(), legacy); err != nil {
		t.Fatalf("legacy gzip backup: %v", err)
	}
	code, hdr, body = doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/admin/backups/"+filepath.Base(legacy), nil, nil)
	if code != http.StatusOK || len(body) == 0 || hdr.Get("Content-Type") != "application/gzip" {
		t.Fatalf("legacy download = %d %q (%d bytes)", code, hdr.Get("Content-Type"), len(body))
	}
	if err := os.Remove(legacy); err != nil {
		t.Fatal(err)
	}

	// Nothing outside the directory, nothing that is not a backup.
	secret := filepath.Join(filepath.Dir(backups), "outside.db")
	if err := os.WriteFile(secret, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(backups, "link.db")); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{
		"absent.db":          http.StatusNotFound,
		"absent.db.gz":       http.StatusNotFound,
		"absent.db.zst":      http.StatusNotFound,
		"link.db":            http.StatusBadRequest,
		"notes.txt":          http.StatusBadRequest,
		".hidden.db":         http.StatusBadRequest,
		"..%2Foutside.db":    http.StatusBadRequest,
		"..%2Foutside.db.gz": http.StatusBadRequest,
	} {
		code, _, body := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/admin/backups/"+name, nil, nil)
		if code != want {
			t.Errorf("download %s = %d (%s), want %d", name, code, body, want)
		}
		if strings.Contains(string(body), "outside") && !strings.Contains(string(body), "error") {
			t.Errorf("download %s leaked the file outside the directory", name)
		}
	}

	// Delete removes one copy and nothing else; repeating it is not found.
	var deleted map[string]any
	code, _, raw = doRequest(t, http.DefaultClient, "DELETE", srv.URL+"/api/admin/backups/"+made.Name, nil, nil)
	if code != http.StatusOK {
		t.Fatalf("delete = %d (%s)", code, raw)
	}
	if err := json.Unmarshal(raw, &deleted); err != nil {
		t.Fatal(err)
	}
	if deleted["deleted"] != true || deleted["name"] != made.Name {
		t.Fatalf("delete response = %v", deleted)
	}
	if _, err := os.Stat(made.Path); !os.IsNotExist(err) {
		t.Fatalf("deleted backup still exists: %v", err)
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatalf("delete touched the file outside the directory: %v", err)
	}
	code, _, raw = doRequest(t, http.DefaultClient, "DELETE", srv.URL+"/api/admin/backups/"+made.Name, nil, nil)
	if code != http.StatusNotFound {
		t.Fatalf("delete again = %d (%s), want 404", code, raw)
	}
	for name, want := range map[string]int{
		"notes.txt":       http.StatusBadRequest,
		".hidden.db":      http.StatusBadRequest,
		"..%2Foutside.db": http.StatusBadRequest,
		"link.db":         http.StatusBadRequest,
	} {
		code, _, body := doRequest(t, http.DefaultClient, "DELETE", srv.URL+"/api/admin/backups/"+name, nil, nil)
		if code != want {
			t.Errorf("delete %s = %d (%s), want %d", name, code, body, want)
		}
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatalf("refused delete touched the file outside the directory: %v", err)
	}
}

func TestAdminBackupPrunesOlderManualCopies(t *testing.T) {
	backups := filepath.Join(t.TempDir(), "backups")
	keep := 1
	srv, _, _ := newPhase4Server(t, Options{}, func(c *config.Config) {
		c.Storage.BackupDir = backups
		c.Storage.ManualBackups = &keep
	})
	if err := os.MkdirAll(backups, 0o700); err != nil {
		t.Fatal(err)
	}
	oldManual := filepath.Join(backups, "delta-agent-20260101-000000.db.gz")
	migration := filepath.Join(backups, "delta-agent-20260101-000001-migrate-v1-to-v2.db.gz")
	restore := filepath.Join(backups, "delta-agent-20260101-000002-before-restore.db.gz")
	for _, path := range []string{oldManual, migration, restore} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	code, _, raw := doRequest(t, http.DefaultClient, "POST", srv.URL+"/api/admin/backup", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("backup = %d (%s)", code, raw)
	}
	var made model.Backup
	if err := json.Unmarshal(raw, &made); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldManual); !os.IsNotExist(err) {
		t.Fatalf("older manual backup was not pruned: %v", err)
	}
	for _, path := range []string{made.Path, migration, restore} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s was removed: %v", filepath.Base(path), err)
		}
	}
	code, _, raw = doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/admin/backups", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("list = %d (%s)", code, raw)
	}
	var list model.BackupList
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	if list.KeepManualBackups != keep || len(list.Backups) != 3 {
		t.Fatalf("list = %+v", list)
	}
}
