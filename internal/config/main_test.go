package config

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// installationEnv names every variable discover() and resolveStorage()
// read besides HOME and the XDG bases. A test must never inherit them.
var installationEnv = []string{"DELTA_AGENT_CONFIG", "DELTA_AGENT_DATA_DIR"}

// isolate points HOME, XDG_CONFIG_HOME and XDG_DATA_HOME into root and
// clears the explicit overrides, so discovery sees only what a test puts
// there and never the host's own installation (platform, delta-agent or
// both: every host where agents run their worktrees has one).
func isolate(root string, setenv func(key, value string)) (cfg, data string) {
	cfg, data = filepath.Join(root, "cfg"), filepath.Join(root, "data")
	for _, key := range installationEnv {
		setenv(key, "")
	}
	setenv("HOME", root)
	setenv("XDG_CONFIG_HOME", cfg)
	setenv("XDG_DATA_HOME", data)
	return cfg, data
}

// TestMain pins every test in the package to an empty home. A test that
// creates an installation in the default locations takes its own with
// installationHome; one that writes into the shared home instead fails the
// run, since every later test (and every -count repeat) would see it.
func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	root, err := os.MkdirTemp("", "config-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "config tests:", err)
		return 1
	}
	defer os.RemoveAll(root)
	isolate(root, func(key, value string) {
		if err == nil {
			err = os.Setenv(key, value)
		}
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "config tests:", err)
		return 1
	}
	code := m.Run()
	if left := leftovers(root); len(left) > 0 {
		fmt.Fprintf(os.Stderr, "config tests wrote into the shared test home; isolate them with installationHome: %v\n", left)
		code = 1
	}
	return code
}

func leftovers(root string) []string {
	var left []string
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if path != root {
			rel, _ := filepath.Rel(root, path)
			left = append(left, rel)
		}
		return err
	})
	if err != nil {
		left = append(left, err.Error())
	}
	return left
}
