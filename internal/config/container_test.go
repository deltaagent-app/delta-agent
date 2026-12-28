package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// One setting turns container isolation on; the rest takes defaults: the
// full network and a home in the data directory.
func TestContainerConfigDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	data := filepath.Join(dir, "data")
	body := "[storage]\ndata_dir = \"" + data + "\"\n[container]\nenabled = true\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Container
	if !c.Enabled || c.Network != ContainerNetworkFull || c.Home != filepath.Join(data, "container-home") || c.Runtime != "" || c.Image != "" {
		t.Fatalf("container = %+v", c)
	}
	if AgentReadHome(cfg) != c.Home {
		t.Errorf("AgentReadHome = %q, want the container home", AgentReadHome(cfg))
	}
	if Defaults().Container.Enabled {
		t.Fatal("container isolation on by default")
	}
	if AgentReadHome(Defaults()) != "" {
		t.Error("AgentReadHome without isolation is not the server's own home")
	}
}

func TestContainerConfigValidation(t *testing.T) {
	data := t.TempDir()
	for _, tc := range []struct {
		name string
		c    ContainerConfig
		au   AgentUserConfig
		want string
	}{
		{"runtime", ContainerConfig{Runtime: "lxc"}, AgentUserConfig{}, "container.runtime"},
		{"network", ContainerConfig{Network: "none"}, AgentUserConfig{}, "container.network"},
		{"image option", ContainerConfig{Image: "--privileged"}, AgentUserConfig{}, "container.image"},
		{"image space", ContainerConfig{Image: "a b"}, AgentUserConfig{}, "container.image"},
		{"cpus word", ContainerConfig{CPUs: "two"}, AgentUserConfig{}, "container.cpus"},
		{"cpus zero", ContainerConfig{CPUs: "0.0"}, AgentUserConfig{}, "container.cpus"},
		{"both", ContainerConfig{Enabled: true}, AgentUserConfig{Name: "platform-agent"}, "not both"},
	} {
		c := tc.c
		err := finalizeContainer(&c, tc.au, data)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
	c := ContainerConfig{Runtime: " Podman ", Network: "HOST", CPUs: "1.5", Image: "ghcr.io/me/agent:1@sha256:abc", Home: "~/ctr"}
	if err := finalizeContainer(&c, AgentUserConfig{}, data); err != nil {
		t.Fatal(err)
	}
	if c.Runtime != "podman" || c.Network != ContainerNetworkHost || !filepath.IsAbs(c.Home) || !strings.HasSuffix(c.Home, "/ctr") {
		t.Errorf("finalized = %+v", c)
	}
	// An agent user with containers off stays valid.
	off := ContainerConfig{}
	if err := finalizeContainer(&off, AgentUserConfig{Name: "platform-agent"}, data); err != nil {
		t.Errorf("agent user with containers off: %v", err)
	}
}

// The default config file documents the section and loads back.
func TestWriteDefaultHasContainerSection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "[container]\n") || !strings.Contains(string(b), "enabled = false\n") {
		t.Fatalf("default config has no [container] section:\n%s", b)
	}
}

// The allowlist network takes a list of hosts, checked and written back in
// canonical form without duplicates; a bad entry names itself.
func TestContainerAllowlist(t *testing.T) {
	data := t.TempDir()
	c := ContainerConfig{Network: " Allowlist ", Allow: []string{"GitHub.com", " ", "*.npmjs.org", "github.com.", "[2001:DB8::1]:443"}}
	if err := finalizeContainer(&c, AgentUserConfig{}, data); err != nil {
		t.Fatal(err)
	}
	want := []string{"github.com", "*.npmjs.org", "[2001:db8::1]:443"}
	if c.Network != ContainerNetworkAllowlist || strings.Join(c.Allow, " ") != strings.Join(want, " ") {
		t.Errorf("finalized = %q %q, want allowlist %q", c.Network, c.Allow, want)
	}
	for _, bad := range []string{"https://github.com", "*", "host:99999"} {
		c := ContainerConfig{Network: "allowlist", Allow: []string{bad}}
		err := finalizeContainer(&c, AgentUserConfig{}, data)
		if err == nil || !strings.Contains(err.Error(), "container.allow") || !strings.Contains(err.Error(), bad) {
			t.Errorf("allow %q: err = %v, want one naming container.allow and the entry", bad, err)
		}
	}

	// It loads from a file, and the written default lists it.
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	body := "[storage]\ndata_dir = \"" + filepath.Join(dir, "data") + "\"\n[container]\nenabled = true\nnetwork = \"allowlist\"\nallow = [\"github.com\", \"*.pypi.org\"]\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Container.Network != ContainerNetworkAllowlist || strings.Join(cfg.Container.Allow, ",") != "github.com,*.pypi.org" {
		t.Errorf("loaded container = %+v", cfg.Container)
	}
	out := filepath.Join(dir, "written.toml")
	if err := writeDefault(out, cfg); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `allow = ["github.com", "*.pypi.org"]`) {
		t.Errorf("written config lacks the allowlist:\n%s", b)
	}
	again, err := Load(out)
	if err != nil || strings.Join(again.Container.Allow, ",") != "github.com,*.pypi.org" {
		t.Errorf("written config loads back as %+v, %v", again.Container, err)
	}
}
