package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/modules"
)

// A new install starts with the starter modules, and the written file loads
// back to the same list.
func TestNewInstallStartsWithTheStarterModules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Modules.Keys(); !reflect.DeepEqual(got, modules.Starter()) {
		t.Fatalf("new install modules = %v, want %v", got, modules.Starter())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "\n[modules]\n") {
		t.Fatalf("written config has no [modules] section:\n%s", raw)
	}
	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Modules.Keys(); !reflect.DeepEqual(got, modules.Starter()) {
		t.Fatalf("reloaded modules = %v, want %v", got, modules.Starter())
	}
}

// A config.toml written before modules existed keeps every module on; an
// explicit list is checked and put in catalogue order.
func TestModulesSection(t *testing.T) {
	dir := t.TempDir()
	load := func(body string) (Config, error) {
		t.Helper()
		path := filepath.Join(dir, "config.toml")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	old, err := load("[agents]\ndefault = \"claude\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if old.Modules.Enabled != nil || !reflect.DeepEqual(old.Modules.Keys(), modules.Keys()) {
		t.Fatalf("missing [modules] = %v, want every module", old.Modules.Keys())
	}
	listed, err := load("[modules]\nenabled = [\"insights\", \" issues\", \"insights\"]\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := *listed.Modules.Enabled; !reflect.DeepEqual(got, []string{"issues", "insights"}) {
		t.Fatalf("listed modules = %v", got)
	}
	none, err := load("[modules]\nenabled = []\n")
	if err != nil {
		t.Fatal(err)
	}
	if none.Modules.Enabled == nil || len(none.Modules.Keys()) != 0 {
		t.Fatalf("empty list = %v, want every module off", none.Modules.Enabled)
	}
	if _, err := load("[modules]\nenabled = [\"rockets\"]\n"); err == nil || !strings.Contains(err.Error(), "rockets") {
		t.Fatalf("unknown module = %v, want an error naming it", err)
	}
}

func TestModulesOverride(t *testing.T) {
	base := overrideBase(t)
	if base.Modules.Enabled != nil {
		t.Fatal("the override base should have every module on")
	}
	keys := []string{"fleet", "issues"}
	got, err := Overrides{ModulesEnabled: &keys}.Apply(base)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Modules.Keys(), []string{"issues", "fleet"}) || base.Modules.Enabled != nil {
		t.Fatalf("override = %v, base %v", got.Modules.Keys(), base.Modules.Enabled)
	}
	empty := []string{}
	if got, err := (Overrides{ModulesEnabled: &empty}).Apply(base); err != nil || len(got.Modules.Keys()) != 0 {
		t.Fatalf("empty override = %v %v", got.Modules.Keys(), err)
	}
	bad := []string{"issues", "rockets"}
	if _, err := (Overrides{ModulesEnabled: &bad}).Apply(base); err == nil || !strings.Contains(err.Error(), KeyModulesEnabled) {
		t.Fatalf("unknown module override = %v", err)
	}

	for _, list := range [][]string{keys, empty} {
		raw, err := Overrides{ModulesEnabled: &list}.Encode(KeyModulesEnabled)
		if err != nil {
			t.Fatal(err)
		}
		var back Overrides
		if err := back.Decode(KeyModulesEnabled, raw); err != nil {
			t.Fatal(err)
		}
		if back.ModulesEnabled == nil || !reflect.DeepEqual(*back.ModulesEnabled, list) {
			t.Fatalf("round trip of %v = %v", list, back.ModulesEnabled)
		}
		if !back.Has(KeyModulesEnabled) {
			t.Fatal("Has after Decode")
		}
		clone := back.Clone()
		if err := clone.Clear(KeyModulesEnabled); err != nil || clone.Has(KeyModulesEnabled) || !back.Has(KeyModulesEnabled) {
			t.Fatal("Clear must drop the clone's override only")
		}
	}
	if !SameModules([]string{"issues", "fleet"}, []string{"fleet", "issues"}) || SameModules([]string{"issues"}, nil) {
		t.Fatal("SameModules")
	}
}
