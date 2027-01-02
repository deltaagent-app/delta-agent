package config

import (
	"slices"
	"strings"
	"testing"
)

func TestFinalizeContainerSandbox(t *testing.T) {
	c := ContainerConfig{MaxCPUs: " 4 ", MaxMemory: "16G", ModelAddresses: []string{
		"claude=http://192.0.2.20:11434/v1", " codex = https://models.example.com/openai ", "claude=llm.example:8443",
		"claude=http://[2001:db8::1]/", "claude=llm.example:8443", "",
	}}
	if err := finalizeContainerSandbox(&c); err != nil {
		t.Fatal(err)
	}
	if c.MaxCPUs != "4" {
		t.Errorf("max_cpus = %q", c.MaxCPUs)
	}
	if got := c.ModelHosts("claude"); !slices.Equal(got, []string{"192.0.2.20:11434", "llm.example:8443", "[2001:db8::1]:80"}) {
		t.Errorf("claude = %v", got)
	}
	if got := c.ModelHosts("codex"); !slices.Equal(got, []string{"models.example.com:443"}) {
		t.Errorf("codex = %v", got)
	}
	if got := c.ModelHosts("opencode"); got != nil {
		t.Errorf("opencode = %v", got)
	}
	// Once more over its own result, as a saved configuration is read again.
	before := slices.Clone(c.ModelAddresses)
	if err := finalizeContainerSandbox(&c); err != nil || !slices.Equal(before, c.ModelAddresses) {
		t.Errorf("a second pass: %v, %v", c.ModelAddresses, err)
	}
	for _, bad := range []ContainerConfig{
		{MaxCPUs: "0"}, {MaxCPUs: "two"}, {MaxMemory: "lots"}, {MaxMemory: "0"},
		{ModelAddresses: []string{"http://192.0.2.20"}}, {ModelAddresses: []string{"claude="}},
		{ModelAddresses: []string{"claude=ftp://a.example"}}, {ModelAddresses: []string{"claude=*.example.com"}},
	} {
		if err := finalizeContainerSandbox(&bad); err == nil {
			t.Errorf("%+v passed", bad)
		}
	}
	err := finalizeContainerSandbox(&ContainerConfig{ModelAddresses: []string{"claude=ftp://user:hunter2@a.example"}})
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("the error repeats the address: %v", err)
	}
}

func TestMinimums(t *testing.T) {
	for _, tc := range [][3]string{{"8G", "4G", "4G"}, {"4G", "8G", "4G"}, {"", "8G", "8G"}, {"8G", "", "8G"}, {"", "", ""}, {"1024M", "1G", "1024M"}} {
		if got := MinSize(tc[0], tc[1]); got != tc[2] {
			t.Errorf("MinSize(%q, %q) = %q", tc[0], tc[1], got)
		}
	}
	for _, tc := range [][3]string{{"2", "1.5", "1.5"}, {"", "2", "2"}, {"2", "", "2"}, {"", "", ""}, {"10", "9", "9"}} {
		if got := MinCPUs(tc[0], tc[1]); got != tc[2] {
			t.Errorf("MinCPUs(%q, %q) = %q", tc[0], tc[1], got)
		}
	}
}
