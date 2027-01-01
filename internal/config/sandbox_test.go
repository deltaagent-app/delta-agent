package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFinalizeSandbox(t *testing.T) {
	home := filepath.Join(t.TempDir(), "people", "me")
	if err := os.MkdirAll(filepath.Join(home, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(home, link); err != nil {
		t.Skip(err)
	}
	c := SandboxConfig{ToolFolders: []string{" ~/tools ", "", filepath.Join(home, "tools"), "/opt/gone/"}}
	if err := finalizeSandbox(&c); err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(home, "tools"), "/opt/gone"}; !slices.Equal(c.ToolFolders, want) {
		t.Errorf("tool folders = %q, want %q", c.ToolFolders, want)
	}
	for entry, want := range map[string]string{
		"~": "whole home", home: "whole home", filepath.Dir(home): "whole home", "/": "whole home", link: "whole home",
		"tools": "absolute", "./x": "absolute", "~other/x": "absolute",
	} {
		c := SandboxConfig{ToolFolders: []string{entry}}
		if err := finalizeSandbox(&c); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want one with %q", entry, err, want)
		}
	}
}
