package main

import (
	"context"
	"errors"
	"io/fs"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
)

// effectiveRuntimeConfig returns the runtime configuration `serve` uses: the
// file's values with the runtime.backend override the settings page stored on
// top. `serve` applies the same override before it builds its first client, so
// attach reads the database to follow a switch made in Settings. A
// database that does not exist yet has no override. The second result reports
// whether the stored override changed the backend.
func effectiveRuntimeConfig(ctx context.Context, cfg config.Config) (config.Config, bool, error) {
	st, err := store.OpenReadOnly(ctx, cfg.Server.DB)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, false, nil
	}
	if err != nil {
		return cfg, false, err
	}
	defer st.Close()
	effective, err := orchestrator.StoredRuntimeConfig(ctx, st, cfg)
	if err != nil {
		return cfg, false, err
	}
	return effective, effective.Runtime.Backend != cfg.Runtime.Backend, nil
}

// effectiveConfig returns the configuration `serve` runs with: the file's
// values with every setting the settings page stored on top, the agent
// platforms and the runtime backend among them. Doctor checks that, so its
// verdict is about the server the operator has and not about the file alone.
// The second result reports whether Settings changed the backend. With an
// error the configuration is still usable: the settings the error names keep
// the file's value.
func effectiveConfig(ctx context.Context, cfg config.Config) (config.Config, bool, error) {
	st, err := store.OpenReadOnly(ctx, cfg.Server.DB)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, false, nil
	}
	if err != nil {
		return cfg, false, err
	}
	defer st.Close()
	effective, err := orchestrator.StoredConfig(ctx, st, cfg)
	return effective, effective.Runtime.Backend != cfg.Runtime.Backend, err
}
