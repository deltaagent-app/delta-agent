package orchestrator

import (
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
)

// enginesInVM reports a machine on which every engine runs its containers in
// a VM: any but Linux.
func enginesInVM() bool { return container.Runtime{}.InVM() }

// containerConfig turns containers on with dataDir as the data directory. A
// test's data directory can be too long a path for the gateway's socket, so
// XDG_RUNTIME_DIR (the fallback) points at a short temporary folder. Where
// every engine runs in a VM (macOS), a container on the full network starts
// only when the server takes a token, so it takes one there.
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
		if enginesInVM() {
			c.Server.Token = "operator-secret"
		}
	}
}
