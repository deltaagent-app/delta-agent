package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

func testCustomAgent(kind, binary string) config.CustomAgent {
	return config.CustomAgent{
		Kind:         kind,
		Label:        "Aider",
		Binary:       binary,
		Args:         []string{"--model", "test"},
		Transcripts:  "terminal",
		Capabilities: []string{"structured_tools", "resume", "approvals"},
	}
}

// writeFakeBinary puts an executable on PATH for installed checks. Windows is
// out of scope for this local unix-only application.
func writeFakeBinary(t *testing.T, dir, name string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
}

func TestCustomAgentAgentsMerge(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{})
	setConfig(o, func(c *config.Config) {
		c.Agents.Custom = []config.CustomAgent{
			testCustomAgent("aider", "platform-test-aider-not-installed"),
		}
	})

	agents := o.Agents()
	if len(agents) != 4 {
		t.Fatalf("agents = %+v, want three built-ins plus aider", agents)
	}
	var custom *model.AgentDescriptor
	for i := range agents {
		if agents[i].Kind == "aider" {
			custom = &agents[i]
		}
	}
	if custom == nil {
		t.Fatal("custom agent missing from Agents()")
	}
	if !custom.Custom || custom.Label != "Aider" || custom.Transcripts != "terminal" {
		t.Fatalf("custom descriptor = %+v", custom)
	}
	if custom.Installed {
		t.Fatal("missing custom binary reported installed")
	}
	if got := strings.Join(custom.Capabilities, ","); got != "structured_tools" {
		t.Fatalf("custom capabilities = %v, want only the configured ones", custom.Capabilities)
	}
	for _, cap := range custom.Capabilities {
		if cap == "resume" || cap == "approvals" {
			t.Fatalf("custom agent advertised built-in capability %q", cap)
		}
	}

	settings := o.Settings(context.Background())
	found := false
	for _, kind := range settings.AllowedAgents {
		if kind == "aider" {
			found = true
		}
	}
	if !found {
		t.Fatalf("settings allowed_agents = %v, missing custom kind", settings.AllowedAgents)
	}
}

func TestCustomAgentInstalledCheckUsesConfiguredBinary(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	setConfig(o, func(c *config.Config) {
		c.Agents.Custom = []config.CustomAgent{testCustomAgent("aider", "platform-test-aider-missing")}
	})

	autostart := false
	_, err := o.CreateTask(context.Background(), CreateTaskInput{
		Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "aider", Autostart: &autostart,
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("CreateTask with a missing binary = %v, want invalid input", err)
	}
	if !strings.Contains(err.Error(), "platform-test-aider-missing") {
		t.Fatalf("error does not name the configured binary: %v", err)
	}

	// The kind name is not a binary: only the configured executable counts.
	dir := t.TempDir()
	writeFakeBinary(t, dir, "configured-aider")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	setConfig(o, func(c *config.Config) {
		c.Agents.Custom = []config.CustomAgent{testCustomAgent("aider", "configured-aider")}
	})

	view, err := o.CreateTask(context.Background(), CreateTaskInput{
		Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "aider", Autostart: &autostart,
	})
	if err != nil {
		t.Fatalf("CreateTask with the configured binary: %v", err)
	}
	if view.AgentKind != "aider" {
		t.Fatalf("created agent kind = %q", view.AgentKind)
	}
}

func TestCustomAgentStartArgsPassedToHerdr(t *testing.T) {
	dir := t.TempDir()
	writeFakeBinary(t, dir, "aider")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Agents.Custom = []config.CustomAgent{testCustomAgent("aider", "aider")}
	})
	autostart := false
	view, err := o.CreateTask(context.Background(), CreateTaskInput{
		Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "aider", Autostart: &autostart,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	started, err := o.StartTask(context.Background(), view.ID)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if started.Run == nil || started.Run.Resumed {
		t.Fatalf("started run = %+v, want a fresh run", started.Run)
	}
	args := fake.startArgs()
	if len(args) != 1 {
		t.Fatalf("agent.start calls = %d, want 1", len(args))
	}
	if got := strings.Join(args[0], " "); got != "--model test" {
		t.Fatalf("custom start args = %v, want the configured args", args[0])
	}
	if kinds := fake.startKinds(); len(kinds) != 1 || kinds[0] != "aider" {
		t.Fatalf("agent.start kinds = %v, want [aider]", kinds)
	}
	if binaries := fake.startBinaries(); len(binaries) != 1 || binaries[0] != "" {
		t.Fatalf("agent.start binaries = %v, want [\"\"] when binary equals kind", binaries)
	}

	// Custom kinds cannot resume: retry starts fresh and reuses the args.
	if _, err := o.StopTask(context.Background(), view.ID); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	waitTaskStatus(t, st, view.ID, model.TaskStopped)
	retried, err := o.RetryTask(context.Background(), view.ID)
	if err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	if retried.Run == nil || retried.Run.Resumed {
		t.Fatalf("retried run = %+v, want a fresh run", retried.Run)
	}
	args = fake.startArgs()
	if len(args) != 2 {
		t.Fatalf("agent.start calls = %d, want 2", len(args))
	}
	if got := strings.Join(args[1], " "); got != "--model test" {
		t.Fatalf("retry args = %v, want the configured args", args[1])
	}
}

// A custom agent whose configured binary is not named after its kind must
// start that binary: the built-in host receives it (or its wrapper name) in
// agent.start's binary field while the kind stays the agent's kind.
func TestCustomAgentStartUsesConfiguredBinary(t *testing.T) {
	dir := t.TempDir()
	writeFakeBinary(t, dir, "configured-sleeper")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	o, _, fake := newPhase3Test(t, func(c *config.Config) {
		c.Agents.Custom = []config.CustomAgent{testCustomAgent("sleeper", "configured-sleeper")}
		disabled := false
		c.TaskScope.Enabled = &disabled
	})
	autostart := false
	view, err := o.CreateTask(context.Background(), CreateTaskInput{
		Prompt: "do work", RepoPath: t.TempDir(), AgentKind: "sleeper", Autostart: &autostart,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := o.StartTask(context.Background(), view.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	kinds := fake.startKinds()
	binaries := fake.startBinaries()
	if len(kinds) != 1 || kinds[0] != "sleeper" {
		t.Fatalf("agent.start kinds = %v, want [sleeper]", kinds)
	}
	if len(binaries) != 1 || binaries[0] != "configured-sleeper" {
		t.Fatalf("agent.start binaries = %v, want [configured-sleeper]", binaries)
	}
	if args := fake.startArgs(); len(args) != 1 || strings.Join(args[0], " ") != "--model test" {
		t.Fatalf("agent.start args = %v, want the configured args", args)
	}
}

// A scoped custom run installs its wrapper under the configured binary's name
// (what the built-in host types) and, on herdr, also under the kind (what
// herdr types for its supported kinds), and clears a shell override for both.
func TestCustomAgentScopedStartUsesConfiguredBinary(t *testing.T) {
	stubTaskScopeRuntime(t)
	stubTaskScopeLookPath(t)
	dir := t.TempDir()
	writeFakeBinary(t, dir, "configured-sleeper")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	dataDir := t.TempDir()
	repo := newGitRepo(t)

	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Agents.Custom = []config.CustomAgent{testCustomAgent("sleeper", "configured-sleeper")}
		c.Storage.DataDir = dataDir
		enabled := true
		c.TaskScope.Enabled = &enabled
	})
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	if err := st.CreateTask(context.Background(), model.Task{
		ID: "tsk_custom_scope", Title: "custom", Prompt: "do", RepoPath: repo,
		AgentKind: "sleeper", Status: model.TaskQueued,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.StartTask(context.Background(), "tsk_custom_scope"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	kinds := fake.startKinds()
	binaries := fake.startBinaries()
	if len(kinds) != 1 || kinds[0] != "sleeper" {
		t.Fatalf("agent.start kinds = %v, want [sleeper]", kinds)
	}
	if len(binaries) != 1 || binaries[0] != "configured-sleeper" {
		t.Fatalf("agent.start binaries = %v, want [configured-sleeper]", binaries)
	}
	wrapperDir := filepath.Join(dataDir, "task-scope", "tsk_custom_scope", "bin")
	for _, name := range []string{"configured-sleeper", "sleeper"} {
		body, err := os.ReadFile(filepath.Join(wrapperDir, name))
		if err != nil {
			t.Fatalf("read wrapper %s: %v", name, err)
		}
		if !strings.Contains(string(body), filepath.Join(dir, "configured-sleeper")) {
			t.Errorf("wrapper %s does not start the configured binary:\n%s", name, body)
		}
	}
	cleared := false
	for _, call := range fake.paneCallLog() {
		if strings.Contains(call, "unalias configured-sleeper") && strings.Contains(call, "unalias sleeper") {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("pane calls did not clear both wrapper names: %q", fake.paneCallLog())
	}
}

func TestRetentionDeletesOldTerminalTasks(t *testing.T) {
	o, st := newTestOrchestrator(t)
	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	ctx := context.Background()
	old := time.Now().UTC().AddDate(0, 0, -30)
	recent := time.Now().UTC().Add(-time.Hour)

	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_ret_old", Title: "old", Prompt: "old", RepoPath: "/repo/ret",
		AgentKind: "claude", Status: model.TaskDone, CreatedAt: old, UpdatedAt: old,
		FinishedAt: &old,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_ret_recent", Title: "recent", Prompt: "recent", RepoPath: "/repo/ret",
		AgentKind: "claude", Status: model.TaskDone, CreatedAt: recent, UpdatedAt: recent,
		FinishedAt: &recent,
	}); err != nil {
		t.Fatal(err)
	}

	o.runRetention(ctx)
	if _, err := st.GetTask(ctx, "tsk_ret_old"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old task error = %v, want not found", err)
	}
	if _, err := st.GetTask(ctx, "tsk_ret_recent"); err != nil {
		t.Fatalf("recent task was deleted: %v", err)
	}

	// Disabled retention is a no-op.
	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 0 })
	o.runRetention(ctx)
	if _, err := st.GetTask(ctx, "tsk_ret_recent"); err != nil {
		t.Fatalf("disabled retention deleted a task: %v", err)
	}
}
