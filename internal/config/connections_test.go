package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectionsCatalogFile(t *testing.T) {
	dir := t.TempDir()
	catalog := filepath.Join(dir, "my-catalog.json")
	cfgPath := filepath.Join(dir, "config.toml")
	body := "[storage]\ndata_dir = \"" + filepath.Join(dir, "data") + "\"\n" +
		"[connections]\ncatalog_file = \"" + catalog + "\"\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Connections.CatalogFile != catalog {
		t.Fatalf("catalog_file = %q, want %q", cfg.Connections.CatalogFile, catalog)
	}
}

func TestDefaultConfigIncludesConnections(t *testing.T) {
	out := filepath.Join(t.TempDir(), "config.toml")
	if err := writeDefault(out, Defaults()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "[connections]\n") || !strings.Contains(string(b), "catalog_file = \"\"") {
		t.Fatalf("default config lacks the connections section:\n%s", b)
	}
}
