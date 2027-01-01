package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
)

// The container checks the server words.
var (
	msgEngineTitle = i18n.Define("server.health.container.engine.title", "Container engine",
		"Settings › Health: the title of the check of Docker or Podman, which run task containers.")
	msgEngineMissing = i18n.Define("server.health.container.engine.missing", "no container engine answers",
		"Settings › Health: a check's finding, in lower case like the other findings.")
	msgEngineMissingExplain = i18n.Define("server.health.container.engine.missing.explain",
		"[container] is on, so every task runs in a container: none can start until Docker or Podman answers.",
		"Settings › Health: what a missing container engine means. [container] is a config.toml section: keep it.")
	msgEngineMissingFix = i18n.Define("server.health.container.engine.missing.fix",
		"Install and start Docker or Podman, or turn [container] off in config.toml",
		"Settings › Health: a fix. [container] and config.toml are a setting and a file: keep them.")
	msgEngineOK = i18n.Define("server.health.container.engine.ok",
		"container runtime {engine} at {binary} ({mode, select, "+
			"podmanRootless {rootless; agents run as uid {uid} (keep-id)} "+
			"podman {agents run as uid {uid} (keep-id)} "+
			"rootless {rootless; agents run as its root, which is you on the host} "+
			"other {agents run as uid {uid}}})",
		"Settings › Health: the container engine answers. {engine} is docker or podman, {binary} its path, {uid} a user id. keep-id is Podman's option: keep it.")
	msgImageTitle = i18n.Define("server.health.container.image.title", "Container image",
		"Settings › Health: the title of the check of the image task containers run in.")
	msgImageUnread = i18n.Define("server.health.container.image.unread", "container image {image} could not be inspected",
		"Settings › Health: a check's finding. {image} is an image name.")
	msgImageOK = i18n.Define("server.health.container.image.ok", "container image {image}",
		"Settings › Health: the image task containers run in exists. {image} is an image name.")
	msgImageAbsent = i18n.Define("server.health.container.image.absent",
		"container image {image} {builtin, select, yes {is not built yet: the first task builds it (minutes)} other {is not here yet: the first task pulls it}}",
		"Settings › Health: the image is not on this machine yet. {image} is an image name.")
	msgImageBuildFix = i18n.Define("server.health.container.image.fix", "Build it now so the first task does not wait",
		"Settings › Health: a fix; the build command is shown beside it.")
	msgHomeTitle = i18n.Define("server.health.container.home.title", "Container home",
		"Settings › Health: the title of the check of the home folder agents have inside task containers.")
	msgHomeLater = i18n.Define("server.health.container.home.later", "container home {home} is created on first use",
		"Settings › Health: a check's finding. {home} is a folder.")
	msgHomeLoose = i18n.Define("server.health.container.home.loose", "container home {home} is readable by other users ({mode})",
		"Settings › Health: a check's finding. {home} is a folder, {mode} its permissions such as 0755.")
	msgHomeLooseExplain = i18n.Define("server.health.container.home.loose.explain",
		"It holds the agents' sign-ins inside containers; other accounts on this machine can read them.",
		"Settings › Health: what a container home readable by others means.")
	msgHomeLooseFix = i18n.Define("server.health.container.home.loose.fix", "Restrict it to the server's user",
		"Settings › Health: a fix the server can perform with a button; the command is shown beside it too.")
	msgHomeOK = i18n.Define("server.health.container.home.ok", "container home {home}",
		"Settings › Health: the container home exists and is private. {home} is a folder.")
	msgInContainersTitle = i18n.Define("server.health.container.signIn.title", "{agent} in containers",
		"Settings › Health: the title of an agent CLI's sign-in check inside task containers. {agent} is a product name.")
	msgInContainersSignedIn = i18n.Define("server.health.container.signedIn", "container: {kind} is signed in",
		"Settings › Health: an agent CLI is signed in inside task containers. {kind} is the agent's kind (claude, codex, opencode, agy).")
	msgInContainersSignedOut = i18n.Define("server.health.container.signedOut", "container: {kind} is not signed in inside the container",
		"Settings › Health: an agent CLI is not signed in inside task containers. {kind} is the agent's kind.")
	msgInContainersSignedOutExplain = i18n.Define("server.health.container.signedOut.explain",
		"{agent} tasks stop at its sign-in screen: the container home has a sign-in of its own, apart from yours.",
		"Settings › Health: what a signed-out agent inside containers means.")
	msgInContainersFix = i18n.Define("server.health.container.signedOut.fix", "Sign it in inside a container",
		"Settings › Health: a fix; the command is shown beside it.")
	msgProbesTitle = i18n.Define("server.health.container.probes.title", "Container probes",
		"Settings › Health: the title of the checks that start containers to test isolation, the CLI sandbox and the run gateway.")
	msgProbesNotRun = i18n.Define("server.health.container.probes.notRun", "the probes that start containers did not run",
		"Settings › Health: a check's finding.")
	msgProbesNotRunExplain = i18n.Define("server.health.container.probes.notRun.explain",
		"They check from inside a container like a task's that your home, the server's state and the engine are out of reach, "+
			"that the agents' own sandbox runs, and that the run gateway works.",
		"Settings › Health: what the container probes check. The run gateway is how a task's container reaches Delta Agent's API.")
	msgProbesFix = i18n.Define("server.health.container.probes.fix", "Run them (they start a few short-lived containers)",
		"Settings › Health: a fix: a button runs them, or the command beside it.")
	msgProbesAction = i18n.Define("server.health.container.probes.action", "Run container probes",
		"Settings › Health: a button that runs the probes that start containers.")
	msgProbesNoImage = i18n.Define("server.health.container.probes.noImage", "container isolation probe skipped until the image exists",
		"Settings › Health: a check's finding.")
)

// The probes that start containers, and the agent's process name. {engine}
// is docker or podman; {error} is a raw error, in English.
var (
	msgAgentNameTitle = i18n.Define("server.health.container.agentName.title", "Agent process name",
		"Settings › Health: the title of the check that the container engine, started under an agent's name, shows up under that name, which is how herdr and the terminal host recognise the agent.")
	msgAgentNameUnchecked = i18n.Define("server.health.container.agentName.unchecked",
		"container: not checked here that {engine} shows up under the agent's name; `delta-agent doctor --e2e` with [container] on starts a real agent",
		"Settings › Health: a check's finding, in lower case like the other findings. The command in backticks and [container] (a setting) stay as they are.")
	msgAgentNameError = i18n.Define("server.health.container.agentName.error", "container agent name: {error}",
		"Settings › Health: a check's finding when the check itself failed.")
	msgAgentNameStart = i18n.Define("server.health.container.agentName.start",
		"container agent name: start {engine} through a link: {error}",
		"Settings › Health: a check's finding: the engine did not start through a link named after the agent.")
	msgAgentNameOK = i18n.Define("server.health.container.agentName.ok",
		"container: {engine} started as the agent shows up under the agent's name",
		"Settings › Health: a check's finding.")
	msgAgentNameWrong = i18n.Define("server.health.container.agentName.wrong",
		"container: {engine} started through a link named claude shows up as {name}; herdr would not detect the agent",
		"Settings › Health: a check's finding. claude is the agent's name and herdr a program: keep both. {name} is a process name, in quotes.")
	msgIsolationInTitle = i18n.Define("server.health.container.isolation.title", "Container isolation",
		"Settings › Health: the title of the check that an agent in a task container cannot reach the server user's home, the server's state or a container engine.")
	msgIsolationInError = i18n.Define("server.health.container.isolation.error",
		"container isolation: could not probe inside a container: {error}",
		"Settings › Health: a check's finding.")
	msgIsolationInRisk = i18n.Define("server.health.container.isolation.risk",
		"container isolation (inside the container): {risk}",
		"Settings › Health: a check's finding. {risk} is what an agent in a task container can reach, worded by its own message.")
	msgIsolationInOK = i18n.Define("server.health.container.isolation.ok",
		"container isolation: an agent in the container cannot reach your home, the server's state or a container engine",
		"Settings › Health: a check's finding.")
	msgSandboxTitle = i18n.Define("server.health.container.sandbox.title", "Container sandbox",
		"Settings › Health: the title of the check that an agent CLI's own command sandbox (bubblewrap) runs inside a task container.")
	msgSandboxError = i18n.Define("server.health.container.sandbox.error", "container sandbox: {error}",
		"Settings › Health: a check's finding when the check itself failed.")
	msgSandboxFails = i18n.Define("server.health.container.sandbox.fails",
		"container sandbox: {kind}'s own sandbox (bubblewrap) cannot run in a container here, so "+sandboxTasks+" fail at start: {error}",
		"Settings › Health: a check's finding. {kind} is the agent's kind (claude, codex); bubblewrap is a program. Sandboxed and Full auto are permission modes: word them as the panel does.")
	msgSandboxOK = i18n.Define("server.health.container.sandbox.ok",
		"container sandbox: {kind}'s own sandbox (bubblewrap) runs inside a container, so "+sandboxTasks+" are confined as on the host",
		"Settings › Health: a check's finding. {kind} is the agent's kind (claude, codex); bubblewrap is a program. Sandboxed and Full auto are permission modes: word them as the panel does.")
)

// sandboxTasks names the tasks whose CLI sandboxes its commands, by {kind}.
const sandboxTasks = "{kind, select, claude {Sandboxed Claude tasks} codex {Codex tasks in every mode but Full auto} other {{kind} tasks}}"

// containerCheck is a container finding titled by title and summed up by m,
// both worded with args.
func containerCheck(id string, status health.Status, title, m i18n.Message, args i18n.Args) health.Check {
	c := health.Check{ID: "container." + id, Group: health.GroupContainer, Status: status}
	c.Title, c.TitleMsg = title.Say(args)
	c.Summary, c.SummaryMsg = m.Say(args)
	return c
}

// probeFailed is the warning of a container probe that could not run: m
// words err, the raw error, as {error}.
func probeFailed(id string, title, m i18n.Message, err error) health.Check {
	return containerCheck(id, health.Warn, title, m, i18n.Args{"error": err.Error()})
}

// checkContainer reports the [container] checks: the engine answers, the
// image is there or will be, which image each project runs in, the agents
// are signed in inside the container (by the sign-in Delta Agent holds, or in
// the container home), the engine shows up under the agent's name in the
// pane, and, with opts.Deep, from inside a container like a task's the
// operator's home, the server's state and the engine's socket are out of
// reach and the run gateway works there (the API with a run token; on the
// allowlist network, only allowed hosts).
func checkContainer(ctx context.Context, env checkEnv, rep health.Reporter) {
	cfg := env.cfg
	cc := cfg.Container
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rt, err := container.Find(cctx, cc.Runtime)
	if err != nil {
		c := containerCheck("engine", health.Fail, msgEngineTitle, msgEngineMissing, nil)
		c.Explain, c.ExplainMsg = msgEngineMissingExplain.Say(nil)
		c.Detail = err.Error()
		c.Fix = health.NewFix(msgEngineMissingFix, nil).WithCommand("docker info")
		rep.Check(c)
		return
	}
	rep.Check(containerCheck("engine", health.OK, msgEngineTitle, msgEngineOK, containerEngineArgs(rt)))
	for _, c := range containerNetworkChecks(cfg, rt) {
		rep.Check(c)
	}

	image, builtin := containerImage(cfg)
	haveImage, err := container.ImageExists(cctx, rt, image)
	imageArgs := i18n.Args{"image": image, "builtin": yesNo(builtin)}
	switch {
	case err != nil:
		c := containerCheck("image", health.Warn, msgImageTitle, msgImageUnread, imageArgs)
		c.Detail = err.Error()
		rep.Check(c)
	case haveImage:
		rep.Check(containerCheck("image", health.OK, msgImageTitle, msgImageOK, imageArgs))
	default:
		c := containerCheck("image", health.Info, msgImageTitle, msgImageAbsent, imageArgs)
		c.Fix = health.NewFix(msgImageBuildFix, nil).WithCommand("delta-agent container build")
		rep.Check(c)
	}

	home := cc.Home
	homeArgs := i18n.Args{"home": home}
	if info, err := os.Stat(home); err != nil {
		rep.Check(containerCheck("home", health.Info, msgHomeTitle, msgHomeLater, homeArgs))
	} else if info.Mode().Perm()&0o077 != 0 {
		homeArgs["mode"] = fmt.Sprintf("%04o", info.Mode().Perm())
		c := containerCheck("home", health.Warn, msgHomeTitle, msgHomeLoose, homeArgs)
		c.Explain, c.ExplainMsg = msgHomeLooseExplain.Say(nil)
		c.Fix = health.NewFix(msgHomeLooseFix, nil).WithCommand("chmod 700 "+shellArg(home)).WithAction("container.home.secure", actionRestrictNow)
		rep.Check(c)
	} else {
		rep.Check(containerCheck("home", health.OK, msgHomeTitle, msgHomeOK, homeArgs))
	}
	held := heldAgentLogins(ctx, cfg)
	for _, kind := range cfg.AgentKinds() {
		if c, ok := containerSignInCheck(home, kind, held[kind]); ok {
			rep.Check(c)
		}
	}
	checkSandboxSignIns(ctx, cfg, rep)

	checkProjectImages(cfg, &rt, rep)
	rep.Check(checkContainerAgentName(rt))
	switch {
	case !env.opts.Deep:
		c := containerCheck("probes", health.Info, msgProbesTitle, msgProbesNotRun, nil)
		c.Explain, c.ExplainMsg = msgProbesNotRunExplain.Say(nil)
		c.Fix = health.NewFix(msgProbesFix, nil).WithAction("deep", msgProbesAction).WithCommand("delta-agent doctor")
		rep.Check(c)
	case !haveImage:
		rep.Check(containerCheck("probes", health.Info, msgProbesTitle, msgProbesNoImage, nil))
	default:
		checkContainerIsolation(cfg, rt, rep)
		checkContainerSandbox(cfg, rt, rep)
		checkContainerGateway(cfg, rt, rep)
	}
}

// checkContainerSandbox runs each enabled agent's own command sandbox
// (bubblewrap on Linux) in a container started the way Delta Agent starts one
// for a Claude task in Sandboxed or a Codex task in any mode but Full auto,
// with the probe the start runs. When it cannot run there, those tasks fail
// at start.
func checkContainerSandbox(cfg config.Config, rt container.Runtime, rep health.Reporter) {
	probes := []struct {
		kind string
		argv []string
	}{
		{"claude", container.SandboxProbe()},
		{"codex", []string{"codex", "sandbox", "--", "true"}},
	}
	kinds := cfg.AgentKinds()
	var profile string
	for _, p := range probes {
		if !slices.Contains(kinds, p.kind) {
			continue
		}
		if profile == "" {
			var err error
			if profile, err = container.WriteSandboxProfile(filepath.Join(cfg.Storage.DataDir, "container")); err != nil {
				rep.Check(probeFailed("sandbox", msgSandboxTitle, msgSandboxError, err))
				return
			}
		}
		_, err := containerRunOutputWith(context.Background(), cfg, rt, profile, p.argv...)
		rep.Check(sandboxCheck(p.kind, err))
	}
}

// sandboxCheck is the finding of kind's sandbox probe, which failed with
// err or ran.
func sandboxCheck(kind string, err error) health.Check {
	if err != nil {
		return containerCheck("sandbox."+kind, health.Warn, msgSandboxTitle, msgSandboxFails, i18n.Args{"kind": kind, "error": err.Error()})
	}
	return containerCheck("sandbox."+kind, health.OK, msgSandboxTitle, msgSandboxOK, i18n.Args{"kind": kind})
}

// containerEngineArgs are the engine check's values: the engine, and whom
// the agent runs as ({mode} and {uid}).
func containerEngineArgs(rt container.Runtime) i18n.Args {
	mode := "other"
	switch {
	case rt.Name == container.Podman && rt.Rootless:
		mode = "podmanRootless"
	case rt.Name == container.Podman:
		mode = "podman"
	case rt.Rootless:
		mode = "rootless"
	}
	return i18n.Args{"engine": rt.Name, "binary": rt.Binary, "mode": mode, "uid": strconv.Itoa(os.Getuid())}
}

// checkContainerAgentName proves the trick the wrapper relies on: the
// engine started through a link named after the agent shows up under that
// name, which is how herdr and the terminal host recognise the agent in its
// pane. It needs /proc, so it runs on Linux only.
func checkContainerAgentName(rt container.Runtime) health.Check {
	args := i18n.Args{"engine": rt.Name}
	check := func(status health.Status, m i18n.Message) health.Check {
		return containerCheck("agent_name", status, msgAgentNameTitle, m, args)
	}
	failed := func(m i18n.Message, err error) health.Check {
		args["error"] = err.Error()
		return check(health.Warn, m)
	}
	if runtime.GOOS != "linux" {
		c := check(health.Info, msgAgentNameUnchecked)
		c.Fix = health.RunCommand("delta-agent doctor --e2e")
		return c
	}
	dir, err := os.MkdirTemp("", "platform-doctor-")
	if err != nil {
		return failed(msgAgentNameError, err)
	}
	defer os.RemoveAll(dir)
	link := filepath.Join(dir, "claude")
	if err := os.Symlink(rt.Binary, link); err != nil {
		return failed(msgAgentNameError, err)
	}
	// `events` streams until killed and needs nothing but the engine.
	cmd := exec.Command(link, "events")
	if err := cmd.Start(); err != nil {
		return failed(msgAgentNameStart, err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	comm := ""
	for i := 0; i < 20 && comm == ""; i++ {
		b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", cmd.Process.Pid))
		comm = strings.TrimSpace(string(b))
		if comm == "" {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if comm == "claude" {
		return check(health.OK, msgAgentNameOK)
	}
	args["name"] = strconv.Quote(comm)
	return check(health.Warn, msgAgentNameWrong)
}

// checkContainerIsolation runs the isolation probe inside a container that
// mounts what a task's does but a workspace: none of the operator's home,
// the server's state or a container engine's socket may be reachable.
func checkContainerIsolation(cfg config.Config, rt container.Runtime, rep health.Reporter) {
	var targets []isolationTarget
	have := map[string]bool{}
	for _, t := range isolationTargets(cfg, true) {
		// The folders above a mount exist in the container, empty but for
		// the path down to it: listing them shows nothing of the host's.
		if t.test == "l" && pathWithin(cfg.Container.Home, t.path) {
			continue
		}
		targets = append(targets, t)
		have[t.path] = true
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, name := range []string{".profile", ".bashrc", ".zshrc", ".gitconfig"} {
			p := filepath.Join(home, name)
			if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
				targets = append(targets, isolationTarget{"r", p, msgRiskHomeFiles, false})
			}
		}
	}
	// The engines' sockets are probed whether or not the host has them: a
	// mounted one would hand the agent the engine.
	for _, s := range []string{"/var/run/docker.sock", "/run/docker.sock", "/run/podman/podman.sock"} {
		if !have[s] {
			targets = append(targets, isolationTarget{"w", s, msgRiskEngineSocket, true})
		}
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		for _, s := range []string{filepath.Join(dir, "docker.sock"), filepath.Join(dir, "podman", "podman.sock")} {
			targets = append(targets, isolationTarget{"w", s, msgRiskEngineSocket, true})
		}
	}
	args := []string{"/bin/sh", "-c", isolationProbe, "probe"}
	for _, t := range targets {
		args = append(args, t.test+":"+t.path)
	}
	out, err := containerRunOutput(context.Background(), cfg, rt, args...)
	if err != nil {
		rep.Check(probeFailed("isolation", msgIsolationInTitle, msgIsolationInError, err))
		return
	}
	rootRisks, exposures := isolationFindings(out, targets)
	for _, c := range containerIsolationChecks(containerRootRisks(rt, rootRisks), exposures) {
		rep.Check(c)
	}
}

// containerIsolationChecks are the findings of the isolation probe inside a
// container: one per risk, or one that all is well.
func containerIsolationChecks(rootRisks, exposures []*i18n.Msg) []health.Check {
	var out []health.Check
	for _, r := range append(rootRisks, exposures...) {
		out = append(out, containerCheck("isolation.risk", health.Warn, msgIsolationInTitle, msgIsolationInRisk, i18n.Args{"risk": r}))
	}
	if len(out) == 0 {
		out = append(out, containerCheck("isolation", health.OK, msgIsolationInTitle, msgIsolationInOK, nil))
	}
	return out
}

// containerRootRisks are the root risks the probe found in a container of
// rt that are risks on the host. A rootless Docker runs the agent as the
// container's root, which is the operator on the host: group root in there
// is the operator's own group, not the host's root.
func containerRootRisks(rt container.Runtime, risks []*i18n.Msg) []*i18n.Msg {
	if !rt.AgentIsRoot() {
		return risks
	}
	return slices.DeleteFunc(risks, func(r *i18n.Msg) bool {
		return r.Code == msgRiskGroup.Key() && r.Params["group"] == "root"
	})
}

// pathWithin reports whether path is root or below it.
func pathWithin(path, root string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
