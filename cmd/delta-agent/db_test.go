package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/instancelock"
	"deltaagent.app/delta-agent/internal/store"
)

func TestCompactCommandRefusesWhileAServerRuns(t *testing.T) {
	ctx := context.Background()
	cfg, st := restoreConfig(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	locks, err := instancelock.AcquireDatabase(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer locks.Release()

	var out bytes.Buffer
	err = compactDatabase(ctx, cfg, &out)
	if err == nil || !strings.Contains(err.Error(), "stop it first") ||
		!strings.Contains(err.Error(), fmt.Sprintf("(pid %d)", os.Getpid())) ||
		!strings.Contains(err.Error(), "running server's connection") ||
		!strings.Contains(err.Error(), "leaves agents running") {
		t.Fatalf("compact while locked = %v", err)
	}
	if _, err := os.Stat(cfg.Server.DB + store.CompactOldSuffix); !os.IsNotExist(err) {
		t.Fatalf("a refused compaction kept an old file: %v", err)
	}
	if n := countTasks(t, cfg.Server.DB); n != 1 {
		t.Fatalf("database after refused compaction has %d tasks, want 1", n)
	}
}

func TestCompactCommandSwapsAndKeepsOld(t *testing.T) {
	ctx := context.Background()
	cfg, st := restoreConfig(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(cfg.Server.DB)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := compactDatabase(ctx, cfg, &out); err != nil {
		t.Fatalf("compact: %v\n%s", err, out.String())
	}
	oldPath := filepath.Join(filepath.Dir(cfg.Server.DB), "delta-agent.db"+store.CompactOldSuffix)
	for _, want := range []string{
		"compacted " + cfg.Server.DB,
		"old database kept at " + oldPath,
		"Start the server again",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if n := countTasks(t, cfg.Server.DB); n != 1 {
		t.Fatalf("compacted database has %d tasks, want 1", n)
	}
	if n := countTasks(t, oldPath); n != 1 {
		t.Fatalf("old database has %d tasks, want 1", n)
	}
	if fi, err := os.Stat(oldPath); err != nil || fi.Size() != before.Size() {
		t.Fatalf("old database = %+v, %v; want %d bytes", fi, err, before.Size())
	}
	if removed, err := store.RemoveCompactPrevious(cfg.Server.DB); err != nil || removed != oldPath {
		t.Fatalf("RemoveCompactPrevious = %q, %v; want %q", removed, err, oldPath)
	}
}
