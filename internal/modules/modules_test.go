package modules

import (
	"slices"
	"testing"
)

func TestCatalogKeysAreUniqueAndKnown(t *testing.T) {
	seen := map[string]bool{}
	for _, m := range Catalog() {
		if seen[m.Key] {
			t.Fatalf("module %q listed twice", m.Key)
		}
		seen[m.Key] = true
		if !Known(m.Key) || m.Label == "" || m.Description == "" {
			t.Fatalf("module %+v is incomplete", m)
		}
	}
	if Known("core") || Known("") {
		t.Fatal("unknown keys must not be known")
	}
}

func TestStarterIsSmallAndKnown(t *testing.T) {
	starter := Starter()
	if len(starter) == 0 || len(starter) >= len(Keys())/2 {
		t.Fatalf("starter set should be small and not empty, got %v", starter)
	}
	for _, key := range starter {
		if !Known(key) {
			t.Fatalf("starter key %q is unknown", key)
		}
	}
}

func TestNormalize(t *testing.T) {
	got, _, ok := Normalize([]string{" insights", "issues", "insights", ""})
	if !ok || !slices.Equal(got, []string{Issues, Insights}) {
		t.Fatalf("Normalize = %v, %v", got, ok)
	}
	if _, unknown, ok := Normalize([]string{"issues", "rockets"}); ok || unknown != "rockets" {
		t.Fatalf("unknown key not reported: %q %v", unknown, ok)
	}
	if got, _, ok := Normalize(nil); !ok || got == nil || len(got) != 0 {
		t.Fatalf("Normalize(nil) = %#v", got)
	}
}

func TestSetWithOverrides(t *testing.T) {
	global := NewSet([]string{Issues, GitReview})
	eff := global.With(map[string]bool{Issues: false, Fleet: true, "rockets": true})
	if eff.On(Issues) || !eff.On(Fleet) || !eff.On(GitReview) || eff.On(Library) {
		t.Fatalf("effective set = %v", eff.Keys())
	}
	if !global.On(Issues) {
		t.Fatal("With must not change the receiver")
	}
	if !slices.Equal(All().Keys(), Keys()) {
		t.Fatalf("All = %v", All().Keys())
	}
	var zero Set
	if zero.On(Issues) || len(zero.Keys()) != 0 {
		t.Fatal("the zero set has every module off")
	}
}

// The Fleet page and rail roster retired, but config.toml, settings
// overrides and project rows store "fleet": the key stays and names the
// Subtasks module, so an upgrade keeps every stored on/off choice.
func TestFleetKeyNamesSubtasks(t *testing.T) {
	if Fleet != "fleet" || !Known("fleet") {
		t.Fatalf("fleet key = %q, known %v", Fleet, Known("fleet"))
	}
	for _, m := range Catalog() {
		if m.Key == Fleet && (m.Label != "Subtasks" || m.Agents == "") {
			t.Fatalf("fleet module = %+v", m)
		}
	}
	if got, _, ok := Normalize([]string{"fleet", "git_review"}); !ok || !slices.Equal(got, []string{Fleet, GitReview}) {
		t.Fatalf("stored fleet choice = %v %v", got, ok)
	}
}
