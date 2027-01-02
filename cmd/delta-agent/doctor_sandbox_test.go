package main

import (
	"context"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/sandbox"
)

// stubBubblewrap makes this a Linux machine whose bubblewrap answers err.
func stubBubblewrap(t *testing.T, err error) {
	t.Helper()
	old, oldOS := sandboxBubblewrap, hostOS
	hostOS = "linux"
	sandboxBubblewrap = func(context.Context, string) (string, error) { return "/usr/bin/bwrap", err }
	t.Cleanup(func() { sandboxBubblewrap, hostOS = old, oldOS })
}

// projectSandboxFindings reports every finding of the check to rep.
func projectSandboxFindings(t *testing.T, ctx context.Context, rep health.Reporter) {
	stubBubblewrap(t, nil)
	rep.Check(projectSandboxCheck(ctx, config.Config{}, 1))
	for _, kind := range []string{sandbox.BwrapMissing, sandbox.BwrapOld, sandbox.BwrapAppArmor, sandbox.BwrapKernel, sandbox.BwrapContainer, sandbox.BwrapFailed} {
		stubBubblewrap(t, &sandbox.Unusable{Kind: kind, Detail: "detail"})
		rep.Check(projectSandboxCheck(ctx, config.Config{}, 0))
		rep.Check(projectSandboxCheck(ctx, config.Config{}, 2))
	}
	var other config.Config
	other.AgentUser.Name = "agent"
	rep.Check(projectSandboxCheck(ctx, other, 1))
}

// An unusable bubblewrap fails the check once a project uses the sandbox, is
// a note before, and always comes with a fix.
func TestProjectSandboxCheck(t *testing.T) {
	ctx := context.Background()
	stubBubblewrap(t, nil)
	if c := projectSandboxCheck(ctx, config.Config{}, 1); c.Status != health.OK || c.Fix != nil {
		t.Fatalf("usable: %+v", c)
	}
	for kind, want := range map[string]string{
		sandbox.BwrapMissing:   "not installed",
		sandbox.BwrapOld:       "bubblewrap 0.6.1 is too old: " + sandbox.MinBubblewrap,
		sandbox.BwrapAppArmor:  "AppArmor",
		sandbox.BwrapKernel:    "kernel settings",
		sandbox.BwrapFailed:    "cannot start",
		sandbox.BwrapContainer: "the container Delta Agent runs in",
	} {
		stubBubblewrap(t, &sandbox.Unusable{Kind: kind, Detail: "bubblewrap 0.6.1"})
		for used, status := range map[int]health.Status{0: health.Info, 2: health.Fail} {
			c := projectSandboxCheck(ctx, config.Config{}, used)
			if c.Status != status || !strings.Contains(c.Summary, want) || c.Fix == nil || c.Explain == "" {
				t.Errorf("%s with %d projects: %+v", kind, used, c)
			}
		}
	}
}

// Off Linux only containers carry out the sandbox: doctor names the engines
// of a Mac.
func TestProjectSandboxCheckOffLinux(t *testing.T) {
	old := hostOS
	t.Cleanup(func() { hostOS = old })
	hostOS = "darwin"
	for used, status := range map[int]health.Status{0: health.Info, 1: health.Fail} {
		c := projectSandboxCheck(context.Background(), config.Config{}, used)
		if c.Status != status || c.Fix == nil || !strings.Contains(c.Fix.Text, "Docker Desktop or Podman") || !strings.Contains(c.Explain, "never run on the host") {
			t.Errorf("%d projects: %+v", used, c)
		}
	}
}

// Agents with their own user stay that way on the host; for the sandbox doctor
// names containers, which go with neither.
func TestProjectSandboxCheckWithAnAgentUser(t *testing.T) {
	old := hostOS
	t.Cleanup(func() { hostOS = old })
	hostOS = "linux"
	cfg := config.Config{}
	cfg.AgentUser.Name = "agents"
	for used, status := range map[int]health.Status{0: health.Info, 1: health.Fail} {
		c := projectSandboxCheck(context.Background(), cfg, used)
		if c.Status != status || c.Fix == nil || !strings.Contains(c.Explain, "[agent_user] is for projects on the host") || !strings.Contains(c.Explain, "[container] is its alternative") {
			t.Errorf("%d projects: %+v", used, c)
		}
	}
}
