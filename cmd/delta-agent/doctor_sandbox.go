package main

import (
	"context"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/sandbox"
)

// What it means for the projects here that bubblewrap does not work. The
// finding itself is orchestrator.BubblewrapCheck, which a project's move into
// the sandbox shows too.
var (
	msgProjectSandboxStopsExplain = i18n.Define("server.health.security.projectSandbox.stops",
		"{count, plural, =0 {No project uses the sandbox now. Tasks of a project that switches it on would fail} one {# project runs tasks in the sandbox. They fail} other {# projects run tasks in the sandbox. They fail}} at start; they never run outside it.",
		"Settings › Health: what it means that the sandbox does not work where it needs containers.")
	msgProjectSandboxUsedExplain = i18n.Define("server.health.security.projectSandbox.used",
		"{count, plural, one {# project runs} other {# projects run}} tasks in the sandbox. Without containers Delta Agent starts it with bubblewrap, so those tasks fail at start; they never run outside it.",
		"Settings › Health: what it means that the sandbox does not work while projects use it. bubblewrap is a program.")
	msgProjectSandboxUnusedExplain = i18n.Define("server.health.security.projectSandbox.unused",
		"No project uses the sandbox now. Without containers Delta Agent starts it with bubblewrap, so tasks of a project that switches it on would fail at start.",
		"Settings › Health: what it means that the sandbox does not work while no project uses it. bubblewrap is a program.")
)

// sandboxBubblewrap is sandbox.Bubblewrap; a test stubs it.
var sandboxBubblewrap = sandbox.Bubblewrap

// checkProjectSandbox reports whether bubblewrap can carry out a project's
// sandbox on this machine with containers off. Elsewhere than on Linux it
// cannot.
func checkProjectSandbox(ctx context.Context, env checkEnv, rep health.Reporter) {
	used := 0
	// An unreadable database is the storage checks' to report.
	projects, _ := storedProjects(ctx, env.cfg)
	for _, p := range projects {
		if p.Sandbox && p.RunnerID == "" && !p.RunnerPool {
			used++
		}
	}
	rep.Check(projectSandboxCheck(ctx, env.cfg, used))
}

// projectSandboxCheck is the finding with used projects that have the
// sandbox on. Without any, one that does not work is a note.
func projectSandboxCheck(ctx context.Context, cfg config.Config, used int) health.Check {
	c := orchestrator.BubblewrapCheck(ctx, cfg, hostOS, func(ctx context.Context) error {
		_, err := sandboxBubblewrap(ctx, "bwrap")
		return err
	})
	if c.Status == health.OK {
		return c
	}
	if hostOS != "linux" {
		if used == 0 {
			c.Status = health.Info
		}
		c.Explain, c.ExplainMsg = msgProjectSandboxStopsExplain.Say(i18n.Args{"count": used})
		return c
	}
	if used == 0 {
		c.Status = health.Info
		c.Explain, c.ExplainMsg = msgProjectSandboxUnusedExplain.Say(nil)
		return c
	}
	c.Explain, c.ExplainMsg = msgProjectSandboxUsedExplain.Say(i18n.Args{"count": used})
	return c
}
