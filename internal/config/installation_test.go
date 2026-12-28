package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// installationHome gives one test its own empty home (see isolate), for a
// test that creates an installation in the default locations.
func installationHome(t *testing.T) (string, string) {
	t.Helper()
	return isolate(t.TempDir(), t.Setenv)
}

func installationFile(t *testing.T, file, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestInstallationSelection(t *testing.T) {
	cfg, data := installationHome(t)
	file := filepath.Join(cfg, "delta-agent", "config.toml")
	db := filepath.Join(data, "delta-agent", "delta-agent.db")
	// The second load reads the config the first one wrote.
	for range 2 {
		got, err := Load("")
		if err != nil {
			t.Fatal(err)
		}
		path, err := DefaultPath()
		if err != nil || path != file || got.Server.DB != db || got.Storage.DataDir != filepath.Dir(db) || got.Herdr.Session != "delta-agent" {
			t.Fatalf("unexpected installation %s %s %s %v", path, got.Server.DB, got.Herdr.Session, err)
		}
		if got.Server.Auth != AuthOn || got.Runtime.Backend != FreshBackend() {
			t.Fatal("new defaults lost")
		}
	}
}

func TestBrokenInstallationFailsBeforeWriting(t *testing.T) {
	for _, mode := range []string{"unreadable", "missing config", "orphan key", "broken link"} {
		t.Run(mode, func(t *testing.T) {
			cfg, data := installationHome(t)
			file := filepath.Join(cfg, "delta-agent", "config.toml")
			db := filepath.Join(data, "delta-agent", "delta-agent.db")
			key := filepath.Join(data, "delta-agent", "secrets.key")
			switch mode {
			case "unreadable":
				installationFile(t, file, "# config\n")
				installationFile(t, db, "data")
				if err := os.Chmod(db, 0); err != nil {
					t.Fatal(err)
				}
			case "missing config":
				installationFile(t, db, "data")
			case "orphan key":
				installationFile(t, key, "key")
			case "broken link":
				installationFile(t, file, "# config\n")
				if err := os.MkdirAll(filepath.Dir(db), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("missing", db); err != nil {
					t.Skip(err)
				}
			}
			if _, err := LoadReadOnly(""); err == nil {
				t.Fatal("read-only selection ignored a broken installation")
			}
			if _, err := Load(""); err == nil || !strings.Contains(err.Error(), "--config") {
				t.Fatalf("unsafe selection: %v", err)
			}
			if mode != "orphan key" {
				if _, err := os.Stat(key); !os.IsNotExist(err) {
					t.Fatal("unexpected key")
				}
			}
			if mode == "missing config" || mode == "orphan key" {
				if _, err := os.Stat(file); !os.IsNotExist(err) {
					t.Fatal("replacement config created")
				}
			}
		})
	}
}

func TestExplicitInstallationPrecedence(t *testing.T) {
	cfg, data := installationHome(t)
	flag := filepath.Join(cfg, "other", "config.toml")
	env := filepath.Join(cfg, "delta-agent", "config.toml")
	custom := filepath.Join(data, "custom")
	installationFile(t, flag, "[storage]\ndata_dir='"+custom+"'\n[herdr]\nsession='production'\n")
	installationFile(t, env, "[storage]\ndata_dir='"+custom+"'\n[server]\ndb='"+filepath.Join(custom, "pinned.db")+"'\n")
	t.Setenv("DELTA_AGENT_CONFIG", env)
	got, err := Load("")
	if err != nil || got.Server.DB != filepath.Join(custom, "pinned.db") {
		t.Fatalf("environment: %v %s", err, got.Server.DB)
	}
	got, err = Load(flag)
	if err != nil || got.Server.DB != filepath.Join(custom, "delta-agent.db") || got.Herdr.Session != "production" {
		t.Fatalf("flag: %v %s", err, got.Server.DB)
	}
}
