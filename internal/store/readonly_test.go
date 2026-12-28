package store

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestOpenReadOnlyReadsWithoutWriting(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "platform data.db")
	w, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() {
		if err := w.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	if err := w.ApplySettingsChange(ctx, SettingsChange{Set: []model.SettingOverride{{
		Key: "runtime.backend", Value: []byte(`"direct"`), UpdatedAt: time.Now(),
	}}}); err != nil {
		t.Fatalf("ApplySettingsChange: %v", err)
	}

	// doctor and attach read this while serve still holds the writable store.
	ro, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer ro.Close()
	rows, err := ro.ListSettingOverrides(ctx)
	if err != nil {
		t.Fatalf("ListSettingOverrides: %v", err)
	}
	if len(rows) != 1 || rows[0].Key != "runtime.backend" || string(rows[0].Value) != `"direct"` {
		t.Fatalf("setting overrides = %+v", rows)
	}
	if err := ro.ApplySettingsChange(ctx, SettingsChange{Delete: []string{"runtime.backend"}}); err == nil {
		t.Fatal("write through the read-only store succeeded")
	}

	missing := filepath.Join(t.TempDir(), "missing.db")
	if _, err := OpenReadOnly(ctx, missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("OpenReadOnly(missing) error = %v, want fs.ErrNotExist", err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("OpenReadOnly created %s: %v", missing, err)
	}
}
