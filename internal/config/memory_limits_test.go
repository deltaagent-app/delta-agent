package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadBody(t *testing.T, body string) (Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

// Neither option is on by default: an install that leaves them out runs as
// before.
func TestMemoryLimitsDefaultOff(t *testing.T) {
	cfg, err := loadBody(t, "[queue]\nmax_concurrent = 3\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TaskScope.SliceMemoryHigh != "" || cfg.Queue.HoldAboveMemoryPressure != 0 {
		t.Fatalf("slice_memory_high = %q, hold_above_memory_pressure = %d; want both off",
			cfg.TaskScope.SliceMemoryHigh, cfg.Queue.HoldAboveMemoryPressure)
	}
}

func TestSliceMemoryHigh(t *testing.T) {
	for _, v := range []string{"16G", "8192M", "50%", "1%", "100%"} {
		cfg, err := loadBody(t, "[task_scope]\nslice_memory_high = \" "+v+" \"\n")
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if cfg.TaskScope.SliceMemoryHigh != v {
			t.Fatalf("slice_memory_high = %q, want %q", cfg.TaskScope.SliceMemoryHigh, v)
		}
	}
	for _, v := range []string{"16GB", "lots", "0%", "101%", "50.5%", "-1G", "%"} {
		if _, err := loadBody(t, "[task_scope]\nslice_memory_high = \""+v+"\"\n"); err == nil {
			t.Fatalf("slice_memory_high %q was accepted", v)
		}
	}
}

func TestSliceMemoryHighBytes(t *testing.T) {
	const total = 32 << 30
	cases := []struct {
		value string
		total uint64
		want  uint64
		ok    bool
	}{
		{"", total, 0, false},
		{"16G", total, 16 << 30, true},
		{"16G", 0, 16 << 30, true},
		{"50%", total, 16 << 30, true},
		{"100%", total, 32 << 30, true},
		{"50%", 0, 0, false},
		{"0", total, 0, false},
	}
	for _, c := range cases {
		got, ok := TaskScopeConfig{SliceMemoryHigh: c.value}.SliceMemoryHighBytes(c.total)
		if got != c.want || ok != c.ok {
			t.Errorf("%q of %d = %d, %t; want %d, %t", c.value, c.total, got, ok, c.want, c.ok)
		}
	}
}

func TestHoldAboveMemoryPressure(t *testing.T) {
	cfg, err := loadBody(t, "[queue]\nhold_above_memory_pressure = 20\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Queue.HoldAboveMemoryPressure != 20 {
		t.Fatalf("hold_above_memory_pressure = %d, want 20", cfg.Queue.HoldAboveMemoryPressure)
	}
	for _, v := range []string{"-1", "101"} {
		if _, err := loadBody(t, "[queue]\nhold_above_memory_pressure = "+v+"\n"); err == nil {
			t.Fatalf("hold_above_memory_pressure = %s was accepted", v)
		}
	}
}

// A new install's config names both options, off, and loads back the same.
func TestWriteDefaultHasMemoryLimits(t *testing.T) {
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
	for _, want := range []string{"slice_memory_high = \"\"\n", "hold_above_memory_pressure = 0\n"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("default config lacks %q:\n%s", want, b)
		}
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TaskScope.SliceMemoryHigh != "" || cfg.Queue.HoldAboveMemoryPressure != 0 {
		t.Fatalf("written defaults load as %q and %d", cfg.TaskScope.SliceMemoryHigh, cfg.Queue.HoldAboveMemoryPressure)
	}
}
