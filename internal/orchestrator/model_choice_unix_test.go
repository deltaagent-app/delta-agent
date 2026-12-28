//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// On a remote runner the runner's own files decide.
func TestFamilyOnARunner(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", t.TempDir())
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	o.modelCatalog = claudeCatalog(t, "opus 5.6", "opus 5.5")
	noManagedSettings(t, o)
	m := connectMachineRunner(t, o, "rnr_a", nil)
	writeTestFile(t, filepath.Join(m.m.Home, ".claude", "settings.json"), `{"availableModels":["claude-opus-5-5"]}`)
	writeTestFile(t, filepath.Join(m.m.Home, ".codex", "models_cache.json"), testCodexCache)

	if got, err := o.ResolveModel(ctx, ModelRequest{Kind: "claude", RunnerID: "rnr_a", Model: "claude-opus,newest"}); err != nil || got.ID != "claude-opus-5-5" {
		t.Fatalf("on the runner = %+v, %v", got, err)
	}
	if got, err := o.ResolveModel(ctx, ModelRequest{Kind: "claude", Model: "claude-opus,newest"}); err != nil || got.ID != "claude-opus-5-6" {
		t.Fatalf("on this server = %+v, %v", got, err)
	}
	if got, err := o.ResolveModel(ctx, ModelRequest{Kind: "codex", RunnerID: "rnr_a", Model: "gpt-sol,newest"}); err != nil || got.ID != "gpt-6.2-sol" {
		t.Fatalf("codex on the runner = %+v, %v", got, err)
	}
	if _, err := o.ResolveModel(ctx, ModelRequest{Kind: "codex", Model: "gpt-sol,newest"}); err == nil {
		t.Fatal("codex on this server resolved from the runner's list")
	}

	// The picker's menu for the runner, and for one that cannot be asked.
	menu, err := o.AgentModelsFor(ctx, AgentModelsQuery{Kind: "claude", RunnerID: "rnr_a"})
	if err != nil || len(menu.Families) != 1 || menu.Families[0].Model != "claude-opus-5-5" || menu.Error != "" {
		t.Fatalf("runner menu = %+v, %v", menu, err)
	}
	menu, err = o.AgentModelsFor(ctx, AgentModelsQuery{Kind: "claude", RunnerID: "rnr_gone"})
	if err != nil || len(menu.Families) != 1 || menu.Families[0].Model != "claude-opus-5-6" || !strings.Contains(menu.Error, "this server's are listed") {
		t.Fatalf("menu for an offline runner = %+v, %v", menu, err)
	}

	// The start's own step, and a runner too old to be asked.
	task := model.Task{ID: "tsk_r", AgentKind: "claude", AgentModel: "claude-opus,newest", RunnerID: "rnr_a"}
	run := model.Run{ID: "run_r", AgentKind: "claude", AgentModelChoice: "claude-opus,newest"}
	if err := o.resolveRunModel(ctx, nil, true, task, nil, &run); !errors.Is(err, ErrConflict) || run.AgentModel != "" {
		t.Fatalf("older runner = %q, %v", run.AgentModel, err)
	}
	pinned := model.Run{ID: "run_p", AgentKind: "claude", AgentModel: "claude-opus-5-5"}
	if err := o.resolveRunModel(ctx, nil, true, task, nil, &pinned); err != nil || pinned.AgentModel != "claude-opus-5-5" {
		t.Fatalf("pin on an older runner = %q, %v", pinned.AgentModel, err)
	}
}
