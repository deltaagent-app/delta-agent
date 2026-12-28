package main

import (
	"context"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func TestEffectiveRuntimeConfigFollowsStoredOverride(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := config.Defaults()
	cfg.Storage.DataDir = dir
	cfg.Server.DB = filepath.Join(dir, "delta-agent.db")

	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.ApplySettingsChange(ctx, store.SettingsChange{Set: []model.SettingOverride{{
		Key: config.KeyRuntimeBackend, Value: []byte(`"direct"`),
	}}}); err != nil {
		t.Fatalf("ApplySettingsChange: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got, fromSettings, err := effectiveRuntimeConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("effectiveRuntimeConfig: %v", err)
	}
	if !fromSettings || !got.Runtime.Direct() {
		t.Fatalf("backend = %q, from Settings = %v; want the stored direct backend", got.Runtime.Backend, fromSettings)
	}
	if got.Runtime.HostSocket == "" {
		t.Fatal("host socket was not finalized")
	}
}

func TestEffectiveRuntimeConfigFallsBackToFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := config.Defaults()
	cfg.Storage.DataDir = dir
	cfg.Server.DB = filepath.Join(dir, "delta-agent.db")

	// Before the database exists there is no override.
	got, fromSettings, err := effectiveRuntimeConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("effectiveRuntimeConfig without a database: %v", err)
	}
	if fromSettings || got.Runtime.Backend != config.BackendHerdr {
		t.Fatalf("backend = %q, from Settings = %v; want the file's herdr", got.Runtime.Backend, fromSettings)
	}

	// A database without a runtime.backend row leaves the file in charge.
	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	got, fromSettings, err = effectiveRuntimeConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("effectiveRuntimeConfig with an empty database: %v", err)
	}
	if fromSettings || got.Runtime.Backend != config.BackendHerdr {
		t.Fatalf("backend = %q, from Settings = %v; want the file's herdr", got.Runtime.Backend, fromSettings)
	}
}

func TestEffectiveRuntimeConfigFallsBackOnInvalidOverride(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := config.Defaults()
	cfg.Storage.DataDir = dir
	cfg.Server.DB = filepath.Join(dir, "delta-agent.db")

	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.ApplySettingsChange(ctx, store.SettingsChange{Set: []model.SettingOverride{{
		Key: config.KeyRuntimeBackend, Value: []byte(`"inproc"`),
	}}}); err != nil {
		t.Fatalf("ApplySettingsChange: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got, fromSettings, err := effectiveRuntimeConfig(ctx, cfg)
	if err == nil {
		t.Fatal("effectiveRuntimeConfig accepted an invalid stored backend")
	}
	if fromSettings || got.Runtime.Backend != config.BackendHerdr {
		t.Fatalf("backend = %q, from Settings = %v; want the file's herdr", got.Runtime.Backend, fromSettings)
	}
}
