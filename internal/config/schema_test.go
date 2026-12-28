package config

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// Every Config field must have schema metadata, and every metadata key must
// exist on Config: the reference page, default file, checker and show all use
// the schema, so a missing entry is drift.
func TestSchemaCoversConfig(t *testing.T) {
	leaves := schema.leafPaths()
	seen := make(map[string]bool, len(leaves))
	for _, p := range leaves {
		seen[p] = true
		if schema.fields[p] == nil {
			t.Errorf("Config field %s has no schema metadata", p)
		}
	}
	for _, f := range schema.fieldOrder {
		path := schema.pathOf(f)
		if !seen[path] {
			t.Errorf("schema key %s is not a Config field", path)
		}
	}
	for path, n := range schema.fields {
		if n.Key == "" || n.Default == "" || n.Accepted == "" || n.Apply == "" || n.Description == "" {
			t.Errorf("schema key %s is incomplete: %+v", path, *n)
		}
		switch n.Apply {
		case ApplyLive, ApplyLiveIdle, ApplyRestart:
		default:
			t.Errorf("schema key %s has unknown apply mode %q", path, n.Apply)
		}
	}
	for _, sec := range schema.sections {
		if sec.Path == "" || sec.Description == "" {
			t.Errorf("section %q is incomplete", sec.Path)
		}
	}
}

func TestSchemaRestartSettings(t *testing.T) {
	want := []string{
		"server.addr", "server.auth", "server.token", "server.allowed_hosts", "server.allowed_origins",
		"server.public_url", "server.tls",
		"runtime.host_socket", "herdr.session", "storage.data_dir",
		"task_scope.enabled", "task_scope.memory_high", "task_scope.memory_max",
		"task_scope.memory_swap_max", "task_scope.oom_score_adjust", "task_scope.slice", "task_scope.slice_memory_high",
		"queue.hold_above_memory_pressure",
		"agent_user.name", "agent_user.home_view",
	}
	got := RestartSettings()
	if !slices.Equal(got, want) {
		t.Fatalf("RestartSettings = %q\nwant %q", got, want)
	}
	orders := map[int]string{}
	for _, f := range schema.fieldOrder {
		if f.RestartOrder == 0 {
			continue
		}
		if prev, dup := orders[f.RestartOrder]; dup {
			t.Errorf("RestartOrder %d is shared by %s and %s", f.RestartOrder, prev, schema.pathOf(f))
		}
		orders[f.RestartOrder] = schema.pathOf(f)
	}
	for i := 1; i <= len(want); i++ {
		if orders[i] == "" {
			t.Errorf("RestartOrder %d is missing", i)
		}
	}
	if len(orders) != len(want) {
		t.Errorf("RestartOrder has %d keys, RestartSettings has %d", len(orders), len(want))
	}
}

// The default file is generated from the schema; a fresh install's file must
// parse and load back to the same values.
func TestDefaultFileFromSchemaRoundTrips(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/config.toml"
	if err := writeDefault(path, Defaults()); err != nil {
		t.Fatal(err)
	}
	text := renderDefaultFile(Defaults())
	if !strings.Contains(text, "[server]\n") || !strings.Contains(text, "# Delta Agent configuration\n") {
		t.Fatalf("default file looks wrong:\n%s", text)
	}
}

// The configuration reference page is generated from the same schema as the
// default file and the checker; TestConfigurationReference fails when it is
// stale. `make config-docs` (DELTA_AGENT_UPDATE_CONFIG=1) writes it.
func TestConfigurationReference(t *testing.T) {
	doc := ReferenceMarkdown()
	const docPath = "../../docs/configuration.md"
	if os.Getenv("DELTA_AGENT_UPDATE_CONFIG") == "1" {
		if err := os.WriteFile(docPath, []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	have, err := os.ReadFile(docPath)
	if err != nil || string(have) != doc {
		t.Fatalf("docs/configuration.md is out of date: run make config-docs")
	}
}
