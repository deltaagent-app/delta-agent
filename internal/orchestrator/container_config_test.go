package orchestrator

import (
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
)

// containerConfig turns containers on with dataDir as the data directory. A
// test's data directory can be too long a path for the gateway's socket, so
// XDG_RUNTIME_DIR (the fallback) points at a short temporary folder.
func containerConfig(t *testing.T, dataDir string) func(*config.Config) {
	t.Helper()
	short, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	t.Setenv("XDG_RUNTIME_DIR", short)
	return func(c *config.Config) {
		c.Storage.DataDir = dataDir
		c.Container = config.ContainerConfig{
			Enabled: true, Network: config.ContainerNetworkFull, Home: filepath.Join(dataDir, "container-home"),
		}
	}
}
