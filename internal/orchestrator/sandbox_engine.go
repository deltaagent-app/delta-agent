package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/sandbox"
)

// Whether what carries out a project's sandbox works on this machine, and what
// to do when it does not. Doctor, Settings › Health and a project's move into
// the sandbox say the same.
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
	msgProjectSandboxFailed = i18n.Define("server.health.security.projectSandbox.failed", "bubblewrap cannot start a sandbox here",
		"Settings › Health: a check's finding; what the program said is shown beside it. bubblewrap is a program.")
	msgProjectSandboxAgentUser = i18n.Define("server.health.security.projectSandbox.agentUser",
		"agents run as another user ([agent_user] name), and bubblewrap cannot start as that user",
		"Settings › Health: a check's finding. [agent_user] name is a setting: keep it. bubblewrap is a program.")
	msgProjectSandboxInstallFix = i18n.Define("server.health.security.projectSandbox.fix.install",
		"Install bubblewrap {min} or later, or turn on [container]",
		"Settings › Health: a fix; the install command is shown beside it. {min} is a version. [container] is a config.toml section: keep it.")
	msgProjectSandboxAppArmorFix = i18n.Define("server.health.security.projectSandbox.fix.apparmor",
		"Load the AppArmor profile for bwrap that Ubuntu ships, or turn on [container]",
		"Settings › Health: a fix; the command is shown beside it. AppArmor, bwrap and Ubuntu are names. [container] is a config.toml section: keep it.")
	msgProjectSandboxKernelFix = i18n.Define("server.health.security.projectSandbox.fix.kernel",
		"Allow unprivileged user namespaces in the kernel's settings (sysctl), or turn on [container]",
		"Settings › Health: a fix. sysctl is a program; [container] is a config.toml section: keep both.")
	msgProjectSandboxContainerFix = i18n.Define("server.health.security.projectSandbox.fix.container",
		"Add compose.sandbox.yaml to the compose files the container starts with; docs/guides/remote.md says what its settings open",
		"Settings › Health: a fix. compose.sandbox.yaml and docs/guides/remote.md are files: keep both names.")
	msgProjectSandboxMacFix = i18n.Define("server.health.security.projectSandbox.fix.mac",
		"Install and start Docker Desktop or Podman, and turn on [container]",
		"Settings › Health: a fix. Docker Desktop and Podman are programs; [container] is a config.toml section: keep them.")
	msgProjectSandboxContainersFix = i18n.Define("server.health.security.projectSandbox.fix.containers",
		"Install Docker or Podman, and turn on [container]",
		"Settings › Health: a fix. Docker and Podman are programs; [container] is a config.toml section: keep them.")
	msgProjectSandboxOtherFix = i18n.Define("server.health.security.projectSandbox.fix.other",
		"Solve what bwrap reports, or turn on [container]",
		"Settings › Health: a fix. bwrap is a program; [container] is a config.toml section: keep both.")
	msgProjectSandboxAgentUserFix = i18n.Define("server.health.security.projectSandbox.fix.agentUser",
		"Take [agent_user] name out of the configuration, or turn on [container]",
		"Settings › Health: a fix. [agent_user] name and [container] are settings: keep them.")
)

// The same for containers.
var (
	ContainerEngineTitle = i18n.Define("server.health.container.engine.title", "Container engine",
		"Settings › Health: the title of the check of Docker or Podman, which run task containers.")
	msgEngineMissing = i18n.Define("server.health.container.engine.missing", "no container engine answers",
		"Settings › Health: a check's finding, in lower case like the other findings.")
	msgEngineMissingExplain = i18n.Define("server.health.container.engine.missing.explain",
		"[container] is on, so every task runs in a container: none can start until Docker or Podman answers.",
		"Settings › Health: what a missing container engine means. [container] is a config.toml section: keep it.")
	msgEngineMissingFix = i18n.Define("server.health.container.engine.missing.fix",
		"Install and start Docker or Podman, or turn [container] off in config.toml",
		"Settings › Health: a fix. [container] and config.toml are a setting and a file: keep them.")
)

// ContainerEngineMissing is the finding that neither Docker nor Podman
// answers, as err says.
func ContainerEngineMissing(err error) health.Check {
	c := health.Check{ID: "container.engine", Group: health.GroupContainer, Status: health.Fail, Detail: err.Error()}
	c.Title, c.TitleMsg = ContainerEngineTitle.Say(nil)
	c.Summary, c.SummaryMsg = msgEngineMissing.Say(nil)
	c.Explain, c.ExplainMsg = msgEngineMissingExplain.Say(nil)
	c.Fix = health.NewFix(msgEngineMissingFix, nil).WithCommand("docker info")
	return c
}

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

// BubblewrapCheck is the finding of probe, which starts bubblewrap as a run
// does (sandbox.Bubblewrap), on a server with cfg and containers off. goos is
// its system: off Linux only containers carry out the sandbox.
func BubblewrapCheck(ctx context.Context, cfg config.Config, goos string, probe func(context.Context) error) health.Check {
	c := health.Check{ID: "security.project_sandbox", Group: health.GroupSecurity, Status: health.Fail}
	c.Title, c.TitleMsg = msgProjectSandboxTitle.Say(nil)
	if goos != "linux" {
		finding, fix := msgProjectSandboxNoneHere, msgProjectSandboxContainersFix
		if goos == "darwin" {
			finding, fix = msgProjectSandboxMac, msgProjectSandboxMacFix
		}
		c.Summary, c.SummaryMsg = finding.Say(nil)
		c.Fix = health.NewFix(fix, nil)
		return c
	}
	if cfg.AgentUser.Enabled() {
		c.Summary, c.SummaryMsg = msgProjectSandboxAgentUser.Say(nil)
		c.Fix = health.NewFix(msgProjectSandboxAgentUserFix, nil)
		return c
	}
	err := probe(ctx)
	if err == nil {
		c.Status = health.OK
		c.Summary, c.SummaryMsg = msgProjectSandboxOK.Say(nil)
		return c
	}
	args := i18n.Args{"min": sandbox.MinBubblewrap}
	u := &sandbox.Unusable{Kind: sandbox.BwrapFailed, Detail: err.Error()}
	_ = errors.As(err, &u)
	c.Detail = u.Detail
	switch u.Kind {
	case sandbox.BwrapMissing:
		c.Summary, c.SummaryMsg = msgProjectSandboxMissing.Say(nil)
		c.Fix = health.NewFix(msgProjectSandboxInstallFix, args).WithCommand(health.InstallCommand("bubblewrap"))
	case sandbox.BwrapOld:
		c.Detail = ""
		c.Summary, c.SummaryMsg = msgProjectSandboxOld.Say(i18n.Args{"min": sandbox.MinBubblewrap, "version": u.Detail})
		c.Fix = health.NewFix(msgProjectSandboxInstallFix, args)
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
	return c
}

// What stops a project from moving into the sandbox, beside what doctor finds.
var (
	msgMoveDirect = i18n.Define("server.sandboxMove.direct",
		"this project gives its tasks a direct network, which only a sandbox in containers has",
		"The preview of moving a project into the sandbox: a finding, in lower case like those in Settings › Health.")
	msgMoveDirectFix = i18n.Define("server.sandboxMove.direct.fix",
		"Set the project's network to “Through Delta Agent”, or turn on [container]",
		"The preview of moving a project into the sandbox: a fix. “Through Delta Agent” is the option’s label in the project's sandbox settings; [container] is a config.toml section: keep it.")
	msgMoveRunner = i18n.Define("server.sandboxMove.runner",
		"this project runs on a remote runner, where the sandbox needs containers",
		"The preview of moving a project into the sandbox: a finding, in lower case like those in Settings › Health.")
	msgMoveContainersFix = i18n.Define("server.sandboxMove.containers.fix",
		"Turn on [container] in config.toml",
		"The preview of moving a project into the sandbox: a fix. [container] and config.toml are a setting and a file: keep them.")
	msgMoveRunnerUnknown = i18n.Define("server.sandboxMove.runnerUnknown",
		"this project runs on remote runners, so whether the sandbox starts shows only when a task does",
		"The preview of moving a project into the sandbox: a finding, in lower case like those in Settings › Health.")
	msgMoveEngineOK = i18n.Define("server.sandboxMove.engineOk", "{engine} can start a project's sandbox here",
		"The preview of moving a project into the sandbox: a finding, in lower case like those in Settings › Health. {engine} is Docker or Podman's program name.")
	msgMoveBlocked = i18n.Define("server.sandboxMove.blocked",
		"No task of this project would start, so it cannot move until this is solved.",
		"The preview of moving a project into the sandbox: what a finding that stops the move means.")
)

// sandboxEngineProbe bounds the programs sandboxEngineCheck starts.
const sandboxEngineProbe = 30 * time.Second

// sandboxEngineCheck is the finding whether the sandbox of p's tasks can start
// where they run. Failed stops the project's move; a runner that is away only
// warns, as its tasks fail at their start and never run without.
func (o *Orchestrator) sandboxEngineCheck(ctx context.Context, p *model.Project) health.Check {
	ctx, cancel := context.WithTimeout(ctx, sandboxEngineProbe)
	defer cancel()
	cfg := o.conf()
	check := func(status health.Status, m i18n.Message, args i18n.Args) health.Check {
		c := health.Check{ID: "security.project_sandbox", Group: health.GroupSecurity, Status: status}
		c.Title, c.TitleMsg = msgProjectSandboxTitle.Say(nil)
		c.Summary, c.SummaryMsg = m.Say(args)
		return c
	}
	blocked := func(c health.Check, fix *i18n.Message) health.Check {
		c.Status = health.Fail
		c.Explain, c.ExplainMsg = msgMoveBlocked.Say(nil)
		if fix != nil {
			c.Fix = health.NewFix(*fix, nil)
		}
		return c
	}
	switch remote := p.RunnerID != "" || p.RunnerPool; {
	case remote && !cfg.Container.Enabled:
		return blocked(check(health.Fail, msgMoveRunner, nil), &msgMoveContainersFix)
	case remote:
		if rc := o.runnerConn(p.RunnerID); rc != nil {
			// Asked now: a person who just started the engine there tries again.
			if _, err := o.askRunnerSandbox(ctx, rc); err != nil {
				o.log.Warn("ask a runner for its sandbox", "runner", rc.id, "err", err)
			} else if c := runnerSandboxCheck(rc.id, o.runnerName(ctx, rc.id), true, o.runnerSandboxView(rc)); c.Status == health.Fail {
				return blocked(c, nil)
			} else if c.Status == health.OK {
				return c
			}
		}
		return check(health.Warn, msgMoveRunnerUnknown, nil)
	case cfg.Container.Enabled:
		rt, err := o.containerRuntime(ctx)
		if err != nil {
			return blocked(ContainerEngineMissing(err), nil)
		}
		return check(health.OK, msgMoveEngineOK, i18n.Args{"engine": rt.Name})
	}
	c := BubblewrapCheck(ctx, *cfg, sandboxOS, func(ctx context.Context) error {
		_, err := sandbox.Bubblewrap(ctx, sandboxBwrap)
		return err
	})
	if c.Status != health.OK {
		return blocked(c, nil)
	}
	if p.SandboxSettings.Network == model.SandboxDirect {
		return blocked(check(health.Fail, msgMoveDirect, nil), &msgMoveDirectFix)
	}
	return c
}

// sandboxEngineRefusal is why a move is refused for c.
func sandboxEngineRefusal(c health.Check) error {
	text := c.Summary
	if c.Fix != nil {
		text += ". " + c.Fix.Text
		if c.Fix.Command != "" {
			text += ": " + c.Fix.Command
		}
	}
	return conflict("the sandbox cannot start here, so the project was not moved: %s", text)
}
