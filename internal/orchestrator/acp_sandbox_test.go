//go:build linux

package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/acp"
	"deltaagent.app/delta-agent/internal/agentbridge"
	"deltaagent.app/delta-agent/internal/agentbridge/fakeacp"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// In a project with the sandbox an ACP agent runs in there, in the home that
// its tasks share, and its session's log stays outside it. It gets no MCP
// server: their values never go into the sandbox.
func TestACPSessionInTheSandbox(t *testing.T) {
	needBubblewrap(t)
	c := newACPTest(t)
	_, change := bridgeInSandbox(t, c, acpKind, fakeacp.EnvLog, model.PermissionAsk)
	c.connections()
	home := taskhome.AgentDir(c.deps.Config.Storage.DataDir, acpKind)
	const id = "tsk_acp_box"
	c.start(id, "say hello", func(task *model.Task) {
		change(task)
		task.AgentModel = "fake/two"
		c.log = filepath.Join(home, "agent.log")
	})
	waitTaskStatus(t, c.st, id, model.TaskReview)
	run := c.lastRun(id)
	if run.Transport != model.TransportACP || run.Sandbox == nil || c.o.runHome(run) != home {
		t.Fatalf("run = transport %q, recipe %v, home %s", run.Transport, run.Sandbox, c.o.runHome(run))
	}
	c.conversation(run.ID, "Hello from ACP.")
	if len(c.acpPrompts()) != 1 {
		t.Errorf("the agent in the sandbox got %q", c.acpPrompts())
	}
	if got := c.opened("session/new"); got != "" {
		t.Errorf("MCP servers = %s", got)
	}
	if got := c.models(); got != "fake/two" {
		t.Errorf("models set = %q", got)
	}
	if got := strings.Join(c.timeline(id, "connections.loaded"), ""); !strings.Contains(got, "custom agents do not load MCP servers") {
		t.Errorf("connections.loaded = %s", got)
	}
	c.noSecret(id)
	h := c.o.localHost()
	spec, err := agentbridge.ReadSpec(bridgeFiles(h, run.ID).Spec)
	if err != nil {
		t.Fatal(err)
	}
	if !within(spec.Command, filepath.Join(h.dataDir(), taskScopeRootName, id)) {
		t.Errorf("the agent started as %s, not through the run's wrapper", spec.Command)
	}
	if log := acpLogDir(h, run); within(log, home) || func() bool { _, err := os.Stat(acp.LogPath(log, run.AgentSessionID)); return err != nil }() {
		t.Errorf("no log of the session in %s", log)
	}
	if _, err := c.o.StopTask(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	c.noScreen()
}
