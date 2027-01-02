package main

import (
	"context"
	"errors"
	"os"
	"os/exec"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/sandbox"
)

// The check of what carries out a project's sandbox without containers.
var (
	msgProjectSandboxTitle = i18n.Define("server.health.security.projectSandbox.title", "Project sandbox",
		"Settings › Health: the title of the check that the sandbox a project can run its tasks in works on this machine.")
	msgProjectSandboxOK = i18n.Define("server.health.security.projectSandbox.ok",
		"bubblewrap can start a project's sandbox here, without containers",
		"Settings › Health: a check's finding, in lower case like the other findings. bubblewrap is a program: keep its name.")
	msgProjectSandboxMissing = i18n.Define("server.health.security.projectSandbox.missing", "bubblewrap (bwrap) is not installed",
		"Settings › Health: a check's finding. bubblewrap and bwrap are a program: keep both names.")
	msgProjectSandboxOld = i18n.Define("server.health.security.projectSandbox.old", "{version} is too old: {min} or later is needed",
		"Settings › Health: a check's finding. {version} is what the program says, such as bubblewrap 0.6.1; {min} is a version.")
	msgProjectSandboxAppArmor = i18n.Define("server.health.security.projectSandbox.apparmor",
		"AppArmor does not let bubblewrap make user namespaces",
		"Settings › Health: a check's finding. AppArmor and bubblewrap are programs; user namespaces are a Linux kernel feature.")
	msgProjectSandboxKernel = i18n.Define("server.health.security.projectSandbox.kernel",
		"this system's kernel settings do not allow user namespaces, which bubblewrap needs",
		"Settings › Health: a check's finding. bubblewrap is a program; user namespaces are a Linux kernel feature.")
	msgProjectSandboxContainer = i18n.Define("server.health.security.projectSandbox.container",
		"the container Delta Agent runs in does not let bubblewrap start a sandbox",
		"Settings › Health: a check's finding. bubblewrap is a program.")
	msgProjectSandboxMac = i18n.Define("server.health.security.projectSandbox.mac",
		"on a Mac the sandbox needs containers, and [container] is off",
		"Settings › Health: a check's finding. [container] is a config.toml section: keep it.")
	msgProjectSandboxNoneHere = i18n.Define("server.health.security.projectSandbox.otherSystem",
		"on this system the sandbox needs containers, and [container] is off",
		"Settings › Health: a check's finding. [container] is a config.toml section: keep it.")
	msgProjectSandboxStopsExplain = i18n.Define("server.health.security.projectSandbox.stops",
		"{count, plural, =0 {No project uses the sandbox now. Tasks of a project that switches it on would fail} one {# project runs tasks in the sandbox. They fail} other {# projects run tasks in the sandbox. They fail}} at start; they never run outside it.",
		"Settings › Health: what it means that the sandbox does not work where it needs containers.")
	msgProjectSandboxContainerFix = i18n.Define("server.health.security.projectSandbox.fix.container",
		"Add compose.sandbox.yaml to the compose files the container starts with; docs/guides/remote.md says what its settings open",
		"Settings › Health: a fix. compose.sandbox.yaml and docs/guides/remote.md are files: keep both names.")
	msgProjectSandboxMacFix = i18n.Define("server.health.security.projectSandbox.fix.mac",
		"Install and start Docker Desktop or Podman, and turn on [container]",
		"Settings › Health: a fix. Docker Desktop and Podman are programs; [container] is a config.toml section: keep them.")
	msgProjectSandboxContainersFix = i18n.Define("server.health.security.projectSandbox.fix.containers",
		"Install Docker or Podman, and turn on [container]",
		"Settings › Health: a fix. Docker and Podman are programs; [container] is a config.toml section: keep them.")
	msgProjectSandboxFailed = i18n.Define("server.health.security.projectSandbox.failed", "bubblewrap cannot start a sandbox here",
		"Settings › Health: a check's finding; what the program said is shown beside it. bubblewrap is a program.")
	msgProjectSandboxAgentUser = i18n.Define("server.health.security.projectSandbox.agentUser",
		"agents run as another user ([agent_user] name), and bubblewrap cannot start as that user",
		"Settings › Health: a check's finding. [agent_user] name is a setting: keep it. bubblewrap is a program.")
	msgProjectSandboxUsedExplain = i18n.Define("server.health.security.projectSandbox.used",
		"{count, plural, one {# project runs} other {# projects run}} tasks in the sandbox. Without containers Delta Agent starts it with bubblewrap, so those tasks fail at start; they never run outside it.",
		"Settings › Health: what it means that the sandbox does not work while projects use it. bubblewrap is a program.")
	msgProjectSandboxUnusedExplain = i18n.Define("server.health.security.projectSandbox.unused",
		"No project uses the sandbox now. Without containers Delta Agent starts it with bubblewrap, so tasks of a project that switches it on would fail at start.",
		"Settings › Health: what it means that the sandbox does not work while no project uses it. bubblewrap is a program.")
	msgProjectSandboxInstallFix = i18n.Define("server.health.security.projectSandbox.fix.install",
		"Install bubblewrap {min} or later, or turn on [container]",
		"Settings › Health: a fix; the install command is shown beside it. {min} is a version. [container] is a config.toml section: keep it.")
	msgProjectSandboxAppArmorFix = i18n.Define("server.health.security.projectSandbox.fix.apparmor",
		"Load the AppArmor profile for bwrap that Ubuntu ships, or turn on [container]",
		"Settings › Health: a fix; the command is shown beside it. AppArmor, bwrap and Ubuntu are names. [container] is a config.toml section: keep it.")
	msgProjectSandboxKernelFix = i18n.Define("server.health.security.projectSandbox.fix.kernel",
		"Allow unprivileged user namespaces in the kernel's settings (sysctl), or turn on [container]",
		"Settings › Health: a fix. sysctl is a program; [container] is a config.toml section: keep both.")
	msgProjectSandboxOtherFix = i18n.Define("server.health.security.projectSandbox.fix.other",
		"Solve what bwrap reports, or turn on [container]",
		"Settings › Health: a fix. bwrap is a program; [container] is a config.toml section: keep both.")
	msgProjectSandboxAgentUserFix = i18n.Define("server.health.security.projectSandbox.fix.agentUser",
		"Take [agent_user] name out of the configuration, or turn on [container]",
		"Settings › Health: a fix. [agent_user] name and [container] are settings: keep them.")
)

// apparmorProfile is Ubuntu's profile for bwrap where AppArmor loads it from.
// A test has its own.
var apparmorProfile = "/etc/apparmor.d/bwrap-userns-restrict"

// apparmorProfileCommand loads that profile. Ubuntu 24.04 holds it in the
// package apparmor-profiles, out of use. Later versions have it in place, and
// no copy of it in that package.
func apparmorProfileCommand() string {
	load := "sudo apparmor_parser -r " + apparmorProfile
	if _, err := os.Stat(apparmorProfile); err == nil {
		return load
	}
	return "sudo apt-get install apparmor-profiles && " +
		"sudo install -m 644 /usr/share/apparmor/extra-profiles/bwrap-userns-restrict /etc/apparmor.d/ && " + load
}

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
	c := health.Check{ID: "security.project_sandbox", Group: health.GroupSecurity, Status: health.OK}
	c.Title, c.TitleMsg = msgProjectSandboxTitle.Say(nil)
	args := i18n.Args{"min": sandbox.MinBubblewrap}
	if hostOS != "linux" {
		finding, fix := msgProjectSandboxNoneHere, msgProjectSandboxContainersFix
		if hostOS == "darwin" {
			finding, fix = msgProjectSandboxMac, msgProjectSandboxMacFix
		}
		c.Summary, c.SummaryMsg = finding.Say(nil)
		c.Fix = health.NewFix(fix, nil)
		c.Status = health.Info
		if used > 0 {
			c.Status = health.Fail
		}
		c.Explain, c.ExplainMsg = msgProjectSandboxStopsExplain.Say(i18n.Args{"count": used})
		return c
	}
	if cfg.AgentUser.Enabled() {
		c.Summary, c.SummaryMsg = msgProjectSandboxAgentUser.Say(nil)
		c.Fix = health.NewFix(msgProjectSandboxAgentUserFix, nil)
	} else {
		_, err := sandboxBubblewrap(ctx, "bwrap")
		if err == nil {
			c.Summary, c.SummaryMsg = msgProjectSandboxOK.Say(nil)
			return c
		}
		u := &sandbox.Unusable{Kind: sandbox.BwrapFailed, Detail: err.Error()}
		_ = errors.As(err, &u)
		c.Detail = u.Detail
		switch u.Kind {
		case sandbox.BwrapMissing:
			c.Summary, c.SummaryMsg = msgProjectSandboxMissing.Say(nil)
			c.Fix = health.NewFix(msgProjectSandboxInstallFix, args).WithCommand(installCommand("bubblewrap"))
		case sandbox.BwrapOld:
			args["version"] = u.Detail
			c.Detail = ""
			c.Summary, c.SummaryMsg = msgProjectSandboxOld.Say(args)
			c.Fix = health.NewFix(msgProjectSandboxInstallFix, i18n.Args{"min": sandbox.MinBubblewrap})
		case sandbox.BwrapAppArmor:
			c.Summary, c.SummaryMsg = msgProjectSandboxAppArmor.Say(nil)
			c.Fix = health.NewFix(msgProjectSandboxAppArmorFix, nil)
			if _, err := exec.LookPath("apt-get"); err == nil {
				c.Fix = c.Fix.WithCommand(apparmorProfileCommand())
			}
		case sandbox.BwrapKernel:
			c.Summary, c.SummaryMsg = msgProjectSandboxKernel.Say(nil)
			c.Fix = health.NewFix(msgProjectSandboxKernelFix, nil)
		case sandbox.BwrapContainer:
			c.Summary, c.SummaryMsg = msgProjectSandboxContainer.Say(nil)
			c.Fix = health.NewFix(msgProjectSandboxContainerFix, nil)
		default:
			c.Summary, c.SummaryMsg = msgProjectSandboxFailed.Say(nil)
			c.Fix = health.NewFix(msgProjectSandboxOtherFix, nil)
		}
	}
	if used == 0 {
		c.Status = health.Info
		c.Explain, c.ExplainMsg = msgProjectSandboxUnusedExplain.Say(nil)
		return c
	}
	c.Status = health.Fail
	c.Explain, c.ExplainMsg = msgProjectSandboxUsedExplain.Say(i18n.Args{"count": used})
	return c
}
